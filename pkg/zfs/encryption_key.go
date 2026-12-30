package zfs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	// encryptionSecretKeyField is the Secret data key holding a volume key.
	encryptionSecretKeyField = "key"
	// hexKeyLen is the length of a 32-byte key encoded as hex (keyformat=hex).
	hexKeyLen = 64
)

// generateHexKey returns a new 32-byte key as 64 hex characters.
func generateHexKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate encryption key: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// validateHexKey checks that key is 64 hex characters (32 bytes).
func validateHexKey(key string) error {
	if len(key) != hexKeyLen {
		return fmt.Errorf("encryption key must be %d hex chars (32 bytes), got %d", hexKeyLen, len(key))
	}
	// the decoder error quotes the offending byte: never echo key material
	if _, err := hex.DecodeString(key); err != nil {
		return errors.New("encryption key is not valid hex")
	}
	return nil
}

// fetchKeyFromSecret reads and validates the key held by a Secret.
func fetchKeyFromSecret(ctx context.Context, namespace, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("zfs: no encryption key secret referenced")
	}
	client, err := getKubeClient()
	if err != nil {
		return "", err
	}
	return fetchKeyFromSecretWithClient(ctx, client, namespace, name)
}

// fetchKeyFromSecretWithClient is fetchKeyFromSecret with a given client.
func fetchKeyFromSecretWithClient(ctx context.Context, client kubernetes.Interface, namespace, name string) (string, error) {
	if namespace == "" {
		return "", fmt.Errorf("zfs: encryption key secret %q has no namespace", name)
	}
	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("zfs: get encryption key secret %s/%s: %w", namespace, name, err)
	}
	return keyFromSecret(secret)
}

// keyFromSecret returns the key held by secret, once validated.
func keyFromSecret(secret *corev1.Secret) (string, error) {
	namespace, name := secret.Namespace, secret.Name
	raw, ok := secret.Data[encryptionSecretKeyField]
	if !ok {
		return "", fmt.Errorf("zfs: encryption key secret %s/%s has no %q data key",
			namespace, name, encryptionSecretKeyField)
	}
	key := strings.TrimSpace(string(raw))
	if err := validateHexKey(key); err != nil {
		return "", fmt.Errorf("zfs: encryption key secret %s/%s: %w (check for a trailing newline or extra characters)",
			namespace, name, err)
	}
	return key, nil
}
