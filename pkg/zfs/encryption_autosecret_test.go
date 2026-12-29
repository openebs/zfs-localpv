package zfs

import (
	"context"
	"testing"

	apis "github.com/openebs/zfs-localpv/v2/pkg/apis/openebs.io/zfs/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestProvisionAutoKeySecret(t *testing.T) {
	client := fake.NewSimpleClientset()
	ns := "openebs"
	vol := "pvc-abc"

	if err := provisionAutoKeySecret(context.Background(), client, ns, vol); err != nil {
		t.Fatalf("provisionAutoKeySecret: %v", err)
	}

	name := AutoKeySecretPrefix + vol
	s, err := client.CoreV1().Secrets(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("secret not created: %v", err)
	}
	if s.Labels[AutoKeySecretLabel] != "true" {
		t.Errorf("secret must be labelled auto-managed, got %v", s.Labels)
	}
	if s.Immutable == nil || !*s.Immutable {
		t.Errorf("auto key secret must be immutable to prevent accidental edits, got %v", s.Immutable)
	}
	// The node deletes the Secret once the dataset is destroyed: no finalizer
	// (stuck-Terminating windows on teardown) and no OwnerReference (deleting the
	// ZFSVolume without destroying its dataset must keep the key).
	if len(s.Finalizers) != 0 {
		t.Errorf("auto key secret must not carry a finalizer, got %v", s.Finalizers)
	}
	if len(s.OwnerReferences) != 0 {
		t.Errorf("auto key secret must not carry an owner reference, got %v", s.OwnerReferences)
	}
	if len(s.Labels) != 1 {
		t.Errorf("auto key secret must carry only the auto-managed label (a volume name can exceed a label value), got %v", s.Labels)
	}
	if got := string(s.Data[autoKeyVolumeField]); got != vol {
		t.Errorf("secret must record its volume in the data, got %q", got)
	}
	key := string(s.Data[encryptionSecretKeyField])
	if err := validateHexKey(key); err != nil {
		t.Errorf("stored key invalid: %v", err)
	}

	// Idempotent: a second call reuses the same Secret without changing the key.
	if err := provisionAutoKeySecret(context.Background(), client, ns, vol); err != nil {
		t.Fatalf("second provision: %v", err)
	}
	s2, _ := client.CoreV1().Secrets(ns).Get(context.Background(), name, metav1.GetOptions{})
	if string(s2.Data[encryptionSecretKeyField]) != key {
		t.Errorf("key changed on retry: %q -> %q", key, string(s2.Data[encryptionSecretKeyField]))
	}
}

func TestProvisionAutoKeySecret_RefusesUnmanaged(t *testing.T) {
	ns := "openebs"
	vol := "pvc-xyz"
	// A pre-existing Secret at the auto-key name that is NOT labelled
	// auto-managed must not be silently adopted as the volume key.
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      AutoKeySecretPrefix + vol,
			Namespace: ns,
		},
		Data: map[string][]byte{encryptionSecretKeyField: []byte("not-ours")},
	})
	if err := provisionAutoKeySecret(context.Background(), client, ns, vol); err == nil {
		t.Error("expected refusal to adopt an unlabelled pre-existing secret, got nil")
	}
}

func TestProvisionAutoKeySecret_CreatedMeanwhile(t *testing.T) {
	ns := "openebs-zfs-encryption-keys"
	vol := "pvc-race"
	for _, labelled := range []bool{true, false} {
		// the Secret appears between the GET and the CREATE
		client := fake.NewSimpleClientset()
		var labels map[string]string
		if labelled {
			labels = map[string]string{AutoKeySecretLabel: "true"}
		}
		client.PrependReactor("create", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
			other := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: AutoKeySecretPrefix + vol, Namespace: ns, Labels: labels}}
			if err := client.Tracker().Add(other); err != nil {
				return true, nil, err
			}
			return true, nil, k8serrors.NewAlreadyExists(corev1.Resource("secrets"), other.Name)
		})
		err := provisionAutoKeySecret(context.Background(), client, ns, vol)
		if labelled && err != nil {
			t.Errorf("a driver-managed Secret created meanwhile must be reused, got %v", err)
		}
		if !labelled && err == nil {
			t.Error("an unlabelled Secret created meanwhile must be refused, got nil")
		}
	}
}

func TestValidateEncryptionSecret_RefusesGeneratedKey(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	client := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "user-key", Namespace: "apps"},
			Data:       map[string][]byte{encryptionSecretKeyField: key},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: AutoKeySecretPrefix + "pvc-a", Namespace: "apps",
				Labels: map[string]string{AutoKeySecretLabel: "true"}},
			Data: map[string][]byte{encryptionSecretKeyField: key},
		})
	if err := validateEncryptionSecretWithClient(context.Background(), client, "user-key", "apps"); err != nil {
		t.Errorf("a user key Secret must be accepted, got %v", err)
	}
	if err := validateEncryptionSecretWithClient(context.Background(), client, AutoKeySecretPrefix+"pvc-a", "apps"); err == nil {
		t.Error("the generated key of another volume must be refused, got nil")
	}
}

func TestOwnsAutoKeySecret(t *testing.T) {
	saved := EncryptionKeysNamespace
	EncryptionKeysNamespace = "openebs-zfs-encryption-keys"
	defer func() { EncryptionKeysNamespace = saved }()

	withRef := func(volName, secretName, secretNs string) *apis.ZFSVolume {
		v := &apis.ZFSVolume{}
		v.Name = volName
		if secretName != "" {
			v.Spec.EncryptionKeyRef = &apis.EncryptionKeyReference{Name: secretName, Namespace: secretNs}
		}
		return v
	}
	cases := []struct {
		name string
		vol  *apis.ZFSVolume
		want bool
	}{
		{"own auto key", withRef("pvc-a", AutoKeySecretPrefix+"pvc-a", "openebs-zfs-encryption-keys"), true},
		{"clone sharing its parent's key", withRef("pvc-clone", AutoKeySecretPrefix+"pvc-a", "openebs-zfs-encryption-keys"), false},
		{"auto-like name in the driver namespace", withRef("pvc-a", AutoKeySecretPrefix+"pvc-a", "openebs"), false},
		{"user secret in the PVC namespace", withRef("pvc-a", "my-key", "apps"), false},
		{"auto-like name in another namespace", withRef("pvc-a", AutoKeySecretPrefix+"pvc-a", "apps"), false},
		{"no key reference", withRef("pvc-a", "", ""), false},
	}
	for _, c := range cases {
		if got := ownsAutoKeySecret(c.vol); got != c.want {
			t.Errorf("%s: ownsAutoKeySecret = %v, want %v", c.name, got, c.want)
		}
	}

	// disabled: the node never deletes a key, even one it generated earlier
	EncryptionKeysNamespace = ""
	if ownsAutoKeySecret(withRef("pvc-a", AutoKeySecretPrefix+"pvc-a", "")) {
		t.Error("generated keys disabled: ownsAutoKeySecret must be false")
	}
	if ownsAutoKeySecret(withRef("pvc-a", AutoKeySecretPrefix+"pvc-a", "openebs-zfs-encryption-keys")) {
		t.Error("generated keys disabled: ownsAutoKeySecret must be false for an earlier key")
	}
}

func TestRemoveAutoKeySecret(t *testing.T) {
	ns := "openebs"
	t.Run("deletes the driver-managed secret", func(t *testing.T) {
		client := fake.NewSimpleClientset()
		if err := provisionAutoKeySecret(context.Background(), client, ns, "pvc-a"); err != nil {
			t.Fatalf("provision: %v", err)
		}
		if err := removeAutoKeySecret(context.Background(), client, ns, "pvc-a"); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if _, err := client.CoreV1().Secrets(ns).Get(context.Background(), AutoKeySecretPrefix+"pvc-a", metav1.GetOptions{}); err == nil {
			t.Error("driver-managed secret still present after removal")
		}
	})
	t.Run("never deletes an unlabelled secret", func(t *testing.T) {
		client := fake.NewSimpleClientset(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: AutoKeySecretPrefix + "pvc-b", Namespace: ns},
		})
		if err := removeAutoKeySecret(context.Background(), client, ns, "pvc-b"); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if _, err := client.CoreV1().Secrets(ns).Get(context.Background(), AutoKeySecretPrefix+"pvc-b", metav1.GetOptions{}); err != nil {
			t.Errorf("unlabelled secret must be left in place, got %v", err)
		}
	})
	t.Run("already gone is not an error", func(t *testing.T) {
		if err := removeAutoKeySecret(context.Background(), fake.NewSimpleClientset(), ns, "pvc-c"); err != nil {
			t.Errorf("expected nil for a missing secret, got %v", err)
		}
	})
}

func TestListsDataset(t *testing.T) {
	out := []byte("pool\npool/pvc-a\npool/pvc-ab\n")
	cases := map[string]bool{"pool/pvc-a": true, "pool/pvc-ab": true, "pool/pvc-b": false, "pool/pvc": false}
	for dataset, want := range cases {
		if got := listsDataset(out, dataset); got != want {
			t.Errorf("listsDataset(%q) = %v, want %v", dataset, got, want)
		}
	}
	if listsDataset(nil, "pool/pvc-a") {
		t.Error("an empty listing names no dataset")
	}
}
