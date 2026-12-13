package boilerplates

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ErrSecretKeyMismatch means the value was sealed under a different key than the one configured.
var ErrSecretKeyMismatch = errors.New("the secret was encrypted with another key")

// ErrSecretDecryptionFailed means the value was tampered with or belongs to another context.
var ErrSecretDecryptionFailed = errors.New("the secret cannot be decrypted")

// ErrSecretsKeyMissing means SECRETS_ENCRYPTION_KEY is not set.
var ErrSecretsKeyMissing = errors.New("SECRETS_ENCRYPTION_KEY is not set")

// ErrSecretsKeyInvalid means SECRETS_ENCRYPTION_KEY is not 64 hex characters (32 bytes).
var ErrSecretsKeyInvalid = errors.New("SECRETS_ENCRYPTION_KEY must be 64 hex characters")

// EncryptedSecret is a secret stored by the API: base64 nonce and ciphertext (GCM tag appended),
// and the id of the key that sealed it.
type EncryptedSecret struct {
	KeyID      string
	Nonce      string
	Ciphertext string
}

// SecretsCipher decrypts secrets the API encrypted with SECRETS_ENCRYPTION_KEY.
type SecretsCipher struct {
	aead  cipher.AEAD
	keyID string
}

// NewSecretsCipher builds the cipher from the 64-hex-character key.
func NewSecretsCipher(keyHex string) (*SecretsCipher, error) {
	key, err := hex.DecodeString(keyHex)
	if err != nil || len(key) != 32 {
		return nil, ErrSecretsKeyInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// The first 8 bytes of the key's SHA-256 name it without revealing it, as the API does.
	sum := sha256.Sum256(key)
	return &SecretsCipher{aead: aead, keyID: hex.EncodeToString(sum[:8])}, nil
}

// LoadSecretsCipher builds the cipher from SECRETS_ENCRYPTION_KEY.
func LoadSecretsCipher() (*SecretsCipher, error) {
	keyHex := strings.TrimSpace(os.Getenv("SECRETS_ENCRYPTION_KEY"))
	if keyHex == "" {
		return nil, ErrSecretsKeyMissing
	}
	return NewSecretsCipher(keyHex)
}

// Decrypt opens a value sealed for the given context, such as its row.
func (c *SecretsCipher) Decrypt(value EncryptedSecret, context string) (string, error) {
	if value.KeyID != c.keyID {
		return "", fmt.Errorf("%w: %s", ErrSecretKeyMismatch, value.KeyID)
	}
	nonce, err := base64.StdEncoding.DecodeString(value.Nonce)
	if err != nil || len(nonce) != c.aead.NonceSize() {
		return "", ErrSecretDecryptionFailed
	}
	body, err := base64.StdEncoding.DecodeString(value.Ciphertext)
	if err != nil {
		return "", ErrSecretDecryptionFailed
	}
	plain, err := c.aead.Open(nil, nonce, body, []byte(context))
	if err != nil {
		return "", ErrSecretDecryptionFailed
	}
	return string(plain), nil
}
