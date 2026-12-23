package zfs

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	k8sapi "github.com/openebs/lib-csi/pkg/client/k8s"
	apis "github.com/openebs/zfs-localpv/v2/pkg/apis/openebs.io/zfs/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
)

// ZFSLoadKeyArg is the zfs sub-command used to load an encryption key.
const ZFSLoadKeyArg = "load-key"

// PVCEncryptionSecretAnnotation is the PVC annotation naming the Secret that holds
// the volume key.
const PVCEncryptionSecretAnnotation = "encryption.openebs.io/secret-name"

const (
	// AutoKeySecretPrefix prefixes the name of the Secret holding a generated key.
	AutoKeySecretPrefix = "zfs-enc-"
	// AutoKeySecretLabel marks a Secret holding a generated key. The driver never
	// adopts nor deletes a Secret without it.
	AutoKeySecretLabel = "encryption.openebs.io/auto-managed"
	// autoKeySecretLabelValue is the value of AutoKeySecretLabel.
	autoKeySecretLabelValue = "true"
	// autoKeyVolumeField repeats the volume name in the Secret data, for tools that
	// back the keys up to a KMS (a PushSecret template only sees the data).
	autoKeyVolumeField = "volume"

	// EncryptionKeysNamespaceKey is the environment variable naming the namespace
	// of the generated keys.
	EncryptionKeysNamespaceKey = "OPENEBS_ENCRYPTION_KEYS_NAMESPACE"
	// DefaultEncryptionKeysNamespace is the namespace of the generated keys when
	// EncryptionKeysNamespaceKey is not set.
	DefaultEncryptionKeysNamespace = "openebs-zfs-encryption-keys"
)

// EncryptionKeysNamespace is the namespace of the generated keys. It is not the
// driver namespace: the node may create Secrets there, and a namespace without
// privileged ServiceAccounts keeps it from creating a token for one of them.
var EncryptionKeysNamespace = encryptionKeysNamespace()

func encryptionKeysNamespace() string {
	if ns := os.Getenv(EncryptionKeysNamespaceKey); ns != "" {
		return ns
	}
	return DefaultEncryptionKeysNamespace
}

var (
	kubeClientMu sync.Mutex
	kubeClient   kubernetes.Interface
)

// getKubeClient returns a cached Kubernetes clientset. A failed attempt is not
// cached, so it is retried on the next call.
func getKubeClient() (kubernetes.Interface, error) {
	kubeClientMu.Lock()
	defer kubeClientMu.Unlock()
	if kubeClient != nil {
		return kubeClient, nil
	}
	cfg, err := k8sapi.Config().Get()
	if err != nil {
		return nil, fmt.Errorf("zfs: failed to build kubeconfig: %w", err)
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("zfs: failed to build kube client: %w", err)
	}
	kubeClient = c
	return kubeClient, nil
}

// kubeAPITimeout bounds the API calls of the node paths that have no request
// context, such as the ZFSVolume workers.
const kubeAPITimeout = 30 * time.Second

// apiContext returns a context bounded by kubeAPITimeout.
func apiContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), kubeAPITimeout)
}

// autoKeySecretName returns the name of the Secret holding a volume's generated key.
func autoKeySecretName(volName string) string {
	return AutoKeySecretPrefix + volName
}

// provisionAutoKeySecret generates a key and stores it in an immutable Secret, or
// reuses the Secret if it already exists (e.g. on a retry).
func provisionAutoKeySecret(ctx context.Context, client kubernetes.Interface, namespace, volName string) (string, string, error) {
	name := autoKeySecretName(volName)
	if err := reuseAutoKeySecret(ctx, client, namespace, name); err == nil {
		return name, namespace, nil
	} else if !k8serrors.IsNotFound(err) {
		return "", "", err
	}

	key, err := generateHexKey()
	if err != nil {
		return "", "", err
	}
	// the Secret is the only copy of the key: no edit may replace it
	immutable := true
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				AutoKeySecretLabel: autoKeySecretLabelValue,
			},
		},
		Immutable: &immutable,
		Type:      corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			encryptionSecretKeyField: []byte(key),
			autoKeyVolumeField:       []byte(volName),
		},
	}
	if _, err := client.CoreV1().Secrets(namespace).Create(
		ctx, secret, metav1.CreateOptions{}); err != nil {
		if k8serrors.IsAlreadyExists(err) {
			// created meanwhile, maybe by someone else: same checks as above
			if err := reuseAutoKeySecret(ctx, client, namespace, name); err != nil {
				return "", "", err
			}
			return name, namespace, nil
		}
		return "", "", fmt.Errorf("zfs: create auto key secret %s/%s: %w", namespace, name, err)
	}
	klog.Infof("zfs: created the encryption key secret %s/%s for volume %s", namespace, name, volName)
	return name, namespace, nil
}

// reuseAutoKeySecret checks that the existing Secret namespace/name is a
// driver-managed key, which can then be reused (e.g. on a retry). It returns the
// NotFound error of the API when there is no such Secret.
func reuseAutoKeySecret(ctx context.Context, client kubernetes.Interface, namespace, name string) error {
	existing, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return err
	}
	if err != nil {
		return fmt.Errorf("zfs: get auto key secret %s/%s: %w", namespace, name, err)
	}
	// never adopt a Secret the driver did not create
	if !isAutoKeySecret(existing) {
		return fmt.Errorf(
			"zfs: secret %s/%s already exists and is not driver-managed (missing %s=true label); refusing to reuse it",
			namespace, name, AutoKeySecretLabel)
	}
	return nil
}

// isAutoKeySecret reports whether s carries the label of a driver-managed key.
func isAutoKeySecret(s *corev1.Secret) bool {
	return s.Labels[AutoKeySecretLabel] == autoKeySecretLabelValue
}

// AutoKeySecretName returns the name of the Secret holding a volume's generated key.
func AutoKeySecretName(volName string) string {
	return autoKeySecretName(volName)
}

// ownsAutoKeySecret reports whether vol's key is its own generated key. A clone
// shares its source's key and does not own it.
func ownsAutoKeySecret(vol *apis.ZFSVolume) bool {
	ref := vol.Spec.EncryptionKeyRef
	return ref != nil && ref.Namespace == EncryptionKeysNamespace && ref.Name == autoKeySecretName(vol.Name)
}

// EnsureAutoKeySecret creates the generated key of vol, right before its dataset.
func EnsureAutoKeySecret(vol *apis.ZFSVolume) error {
	if !ownsAutoKeySecret(vol) {
		return nil
	}
	client, err := getKubeClient()
	if err != nil {
		return err
	}
	ctx, cancel := apiContext()
	defer cancel()
	_, _, err = provisionAutoKeySecret(ctx, client, EncryptionKeysNamespace, vol.Name)
	return err
}

// RemoveAutoKeySecret deletes the generated key of vol once its dataset is
// destroyed. Deleting a key cannot be undone, so it needs proof that the dataset
// is gone: its parent dataset can be listed, and the dataset is not under it.
func RemoveAutoKeySecret(vol *apis.ZFSVolume) error {
	if !ownsAutoKeySecret(vol) {
		return nil
	}
	volume := vol.Spec.PoolName + "/" + vol.Name
	missing, err := datasetMissing(vol.Spec.PoolName, volume)
	if err != nil {
		return fmt.Errorf("zfs: keeping the encryption key of %s, cannot confirm that its dataset is gone: %w", volume, err)
	}
	if !missing {
		return fmt.Errorf("zfs: keeping the encryption key of %s, its dataset still exists", volume)
	}
	return deleteAutoKeySecret(vol)
}

// deleteAutoKeySecret deletes the generated key of vol, without checking its dataset.
func deleteAutoKeySecret(vol *apis.ZFSVolume) error {
	if !ownsAutoKeySecret(vol) {
		return nil
	}
	client, err := getKubeClient()
	if err != nil {
		return err
	}
	ctx, cancel := apiContext()
	defer cancel()
	return removeAutoKeySecret(ctx, client, EncryptionKeysNamespace, vol.Name)
}

// datasetMissing reports whether dataset is absent from the datasets under scope,
// as listed by zfs; a scope that cannot be listed is an error.
func datasetMissing(scope, dataset string) (bool, error) {
	cmd := exec.Command(ZFSVolCmd, ZFSListArg, "-H", "-o", "name", "-r", "-t", "filesystem,volume", scope)
	out, err := runCmd(cmd, scope)
	if err != nil {
		return false, NewZFSError("zfs list", scope, err, out)
	}
	return !listsDataset(out, dataset), nil
}

// listsDataset reports whether the output of `zfs list -H -o name` names dataset.
func listsDataset(out []byte, dataset string) bool {
	for _, name := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(name) == dataset {
			return true
		}
	}
	return false
}

func removeAutoKeySecret(ctx context.Context, client kubernetes.Interface, namespace, volName string) error {
	name := autoKeySecretName(volName)
	s, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("zfs: get auto key secret %s/%s: %w", namespace, name, err)
	}
	if !isAutoKeySecret(s) {
		// Never delete a Secret the driver did not create.
		klog.Warningf("zfs: secret %s/%s is not driver-managed (missing %s=true label); leaving it in place",
			namespace, name, AutoKeySecretLabel)
		return nil
	}
	// Precondition on the UID so a Secret recreated in the meantime is not hit.
	uid := s.UID
	err = client.CoreV1().Secrets(namespace).Delete(ctx, name,
		metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("zfs: delete auto key secret %s/%s: %w", namespace, name, err)
	}
	klog.Infof("zfs: deleted the encryption key secret %s/%s of volume %s, whose dataset does not exist", namespace, name, volName)
	return nil
}

// GetPVC returns the PersistentVolumeClaim identified by namespace/name.
func GetPVC(ctx context.Context, namespace, name string) (*corev1.PersistentVolumeClaim, error) {
	client, err := getKubeClient()
	if err != nil {
		return nil, err
	}
	return client.CoreV1().PersistentVolumeClaims(namespace).Get(ctx, name, metav1.GetOptions{})
}

// UsesManagedKey reports whether vol's key comes from a Secret rather than a
// keylocation file.
func UsesManagedKey(vol *apis.ZFSVolume) bool {
	return vol.Spec.EncryptionKeyRef != nil
}

// ValidateEncryptionSecret checks that the Secret named by a PVC exists and holds
// a valid key. A generated key is refused: it belongs to the volume it was
// generated for, and is deleted with it.
func ValidateEncryptionSecret(ctx context.Context, name, namespace string) error {
	if name == "" || namespace == "" {
		return fmt.Errorf("zfs: no encryption key secret referenced")
	}
	client, err := getKubeClient()
	if err != nil {
		return err
	}
	return validateEncryptionSecretWithClient(ctx, client, name, namespace)
}

// validateEncryptionSecretWithClient is ValidateEncryptionSecret with a given client.
func validateEncryptionSecretWithClient(ctx context.Context, client kubernetes.Interface, name, namespace string) error {
	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("zfs: get encryption key secret %s/%s: %w", namespace, name, err)
	}
	if isAutoKeySecret(secret) {
		return fmt.Errorf("zfs: secret %s/%s is the generated key of another volume (%s=true), "+
			"and is deleted with it: it cannot be named by a PVC", namespace, name, AutoKeySecretLabel)
	}
	_, err = keyFromSecret(secret)
	return err
}

// FetchEncryptionKey returns vol's key, read from its Secret.
func FetchEncryptionKey(ctx context.Context, vol *apis.ZFSVolume) (string, error) {
	ref := vol.Spec.EncryptionKeyRef
	if ref == nil {
		return "", fmt.Errorf("zfs: no encryption key secret referenced")
	}
	if ref.Namespace == "" {
		return "", fmt.Errorf("zfs: volume %s references the encryption key Secret %s without a namespace",
			vol.Name, ref.Name)
	}
	return fetchKeyFromSecret(ctx, ref.Namespace, ref.Name)
}

// getDatasetProperty returns a zfs property of any dataset.
func getDatasetProperty(dataset, prop string) (string, error) {
	cmd := exec.Command(ZFSVolCmd, ZFSGetArg, "-pH", "-o", "value", prop, dataset)
	out, err := runCmd(cmd, dataset)
	if err != nil {
		return "", NewZFSError(fmt.Sprintf("zfs get %s", prop), dataset, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// loadKeyForDataset loads vol's key on the encryption root of dataset, unless it
// is already loaded or the dataset is not encrypted.
func loadKeyForDataset(ctx context.Context, vol *apis.ZFSVolume, dataset string) error {
	keystatus, err := getDatasetProperty(dataset, "keystatus")
	if err != nil {
		return err
	}
	switch keystatus {
	case "", "none":
		// not an encrypted dataset
		return nil
	case "available":
		// key already loaded
		return nil
	}

	// keystatus == "unavailable": load the key on the encryption root.
	root, err := getDatasetProperty(dataset, "encryptionroot")
	if err != nil {
		return err
	}
	if root == "" || root == "-" {
		return nil
	}

	key, err := FetchEncryptionKey(ctx, vol)
	if err != nil {
		return err
	}

	// zfs load-key reads the key from stdin for keylocation=prompt datasets.
	cmd := exec.Command(ZFSVolCmd, ZFSLoadKeyArg, root)
	cmd.Stdin = strings.NewReader(key + "\n")
	out, err := runCmd(cmd, root)
	if err != nil {
		// a concurrent load-key (clones, mounts after a reboot) may have won the race
		if status, serr := getDatasetProperty(root, "keystatus"); serr == nil && status == "available" {
			klog.Infof("zfs: encryption key already loaded for %s", root)
			return nil
		}
		ref := vol.Spec.EncryptionKeyRef
		zerr := NewZFSError("zfs load-key", root, err, out)
		klog.Errorf("zfs: could not load the encryption key of %s from Secret %s/%s: %s", root, ref.Namespace, ref.Name, zerr)
		return fmt.Errorf("zfs: could not load the encryption key of %s from Secret %s/%s: %w", root, ref.Namespace, ref.Name, zerr)
	}
	klog.Infof("zfs: loaded encryption key for %s", root)
	return nil
}

// checkManagedKeySpec rejects a volume that references a key Secret without
// enabling encryption, which the controller never creates (e.g. a hand-edited CR).
func checkManagedKeySpec(vol *apis.ZFSVolume) error {
	if UsesManagedKey(vol) && !EncryptionEnabled(vol.Spec.Encryption) {
		ref := vol.Spec.EncryptionKeyRef
		return fmt.Errorf("zfs: volume %s references the encryption key Secret %s/%s but its encryption is %q",
			vol.Name, ref.Namespace, ref.Name, vol.Spec.Encryption)
	}
	return nil
}

// EnsureKeyLoaded loads vol's key before it is mounted: the keys of
// keylocation=prompt datasets are not loaded on pool import, e.g. after a reboot.
func EnsureKeyLoaded(ctx context.Context, vol *apis.ZFSVolume) error {
	if !UsesManagedKey(vol) {
		return nil
	}
	if err := loadKeyForDataset(ctx, vol, vol.Spec.PoolName+"/"+vol.Name); err != nil {
		return err
	}
	// udev creates the zvol device asynchronously after load-key
	if vol.Spec.VolumeType != VolTypeDataset {
		return waitForZvolDevice(ctx, vol)
	}
	return nil
}

const (
	// zvolDeviceWaitDefaultTimeout bounds the wait for an encrypted zvol's device.
	zvolDeviceWaitDefaultTimeout = 10 * time.Second
	// zvolDeviceWaitInterval is the poll interval while waiting for the device.
	zvolDeviceWaitInterval = 100 * time.Millisecond
	// ZvolDeviceWaitTimeoutEnv overrides the wait timeout with a Go duration.
	ZvolDeviceWaitTimeoutEnv = "ZFS_ZVOL_DEVICE_WAIT_TIMEOUT"
)

// zvolDeviceWaitTimeout returns the wait timeout, set by ZFS_ZVOL_DEVICE_WAIT_TIMEOUT.
func zvolDeviceWaitTimeout() time.Duration {
	if v := os.Getenv(ZvolDeviceWaitTimeoutEnv); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		klog.Warningf("zfs: ignoring invalid %s=%q, using default %s", ZvolDeviceWaitTimeoutEnv, v, zvolDeviceWaitDefaultTimeout)
	}
	return zvolDeviceWaitDefaultTimeout
}

// waitForZvolDevice waits for the device node of an encrypted zvol.
func waitForZvolDevice(ctx context.Context, vol *apis.ZFSVolume) error {
	return waitForDevice(ctx, ZFSDevPath+vol.Spec.PoolName+"/"+vol.Name, zvolDeviceWaitTimeout())
}

// waitForDevice polls for device until it exists, the timeout elapses or ctx is done.
func waitForDevice(ctx context.Context, device string, timeout time.Duration) error {
	if _, err := os.Stat(device); err == nil {
		return nil
	}
	ticker := time.NewTicker(zvolDeviceWaitInterval)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("zfs: interrupted waiting for encrypted zvol device %s: %w", device, ctx.Err())
		case <-timer.C:
			return fmt.Errorf("zfs: encrypted zvol device %s did not appear within %s after load-key", device, timeout)
		case <-ticker.C:
			if _, err := os.Stat(device); err == nil {
				klog.Infof("zfs: encrypted zvol device %s ready", device)
				return nil
			}
		}
	}
}
