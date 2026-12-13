package boilerplates

import (
	"errors"
	"strings"
	"testing"
)

// Made-up 32-byte key, built at run time so the secret scan does not mistake it for a real one.
var hexA = strings.Repeat("00112233445566778899aabbccddeeff", 2)

// A sealed value with the context and plaintext it was sealed for.
type secretVector struct {
	value     EncryptedSecret
	context   string
	plaintext string
}

// Sealed by Go's crypto/cipher; the API's secrets module test decrypts the same vector.
var sharedVector = secretVector{
	value: EncryptedSecret{
		KeyID:      "4773d12e2371bb93",
		Nonce:      "AAECAwQFBgcICQoL",
		Ciphertext: "ZXOYVy494MKsSBvRR7AHWwFHM/M3Vc/HRQTfJqbH+wwh7w==",
	},
	context:   "ai_scan_endpoint.key:42",
	plaintext: "sk-ant-test-vector",
}

// Sealed by the API's secrets module encrypt, so Go opens what the API stores.
var apiSealedVector = secretVector{
	value: EncryptedSecret{
		KeyID:      "4773d12e2371bb93",
		Nonce:      "b9ps8XIfN9ngBSmb",
		Ciphertext: "29d0V/Kj0x/jBHf+UjPOTBlMZXeNYtkHiuMpNB11fCWc",
	},
	context:   "ai_scan_endpoint.key:7",
	plaintext: "sk-ant-api-sealed",
}

func TestSecretsCipherDecryptsTheSharedAndAPISealedVectors(t *testing.T) {
	cipher, err := NewSecretsCipher(hexA)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []secretVector{sharedVector, apiSealedVector} {
		got, err := cipher.Decrypt(v.value, v.context)
		if err != nil || got != v.plaintext {
			t.Errorf("%s: got %q, %v", v.context, got, err)
		}
	}
}

func TestSecretsCipherRefusesAValueSealedUnderAnotherKey(t *testing.T) {
	cipher, err := NewSecretsCipher(hexA)
	if err != nil {
		t.Fatal(err)
	}
	other := sharedVector.value
	other.KeyID = "ffffffffffffffff"
	if _, err := cipher.Decrypt(other, sharedVector.context); !errors.Is(err, ErrSecretKeyMismatch) {
		t.Fatalf("got %v, want ErrSecretKeyMismatch", err)
	}
}

func TestSecretsCipherRefusesAValueCopiedToAnotherContext(t *testing.T) {
	cipher, err := NewSecretsCipher(hexA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cipher.Decrypt(sharedVector.value, "ai_scan_endpoint.key:43"); !errors.Is(err, ErrSecretDecryptionFailed) {
		t.Fatalf("got %v, want ErrSecretDecryptionFailed", err)
	}
}

func TestSecretsCipherRefusesAKeyThatIsNot32Bytes(t *testing.T) {
	for _, key := range []string{"", "00112233", strings.Repeat("00112233445566778899aabbccddeeff", 1), strings.Repeat("zz", 32)} {
		if _, err := NewSecretsCipher(key); !errors.Is(err, ErrSecretsKeyInvalid) {
			t.Errorf("key %q: got %v, want ErrSecretsKeyInvalid", key, err)
		}
	}
}

func TestSecretsCipherRefusesAMalformedValueWithoutPanicking(t *testing.T) {
	cipher, err := NewSecretsCipher(hexA)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []EncryptedSecret{
		{KeyID: sharedVector.value.KeyID, Nonce: "AAEC", Ciphertext: sharedVector.value.Ciphertext},
		{KeyID: sharedVector.value.KeyID, Nonce: "not base64!", Ciphertext: sharedVector.value.Ciphertext},
		{KeyID: sharedVector.value.KeyID, Nonce: sharedVector.value.Nonce, Ciphertext: "not base64!"},
	} {
		if _, err := cipher.Decrypt(value, sharedVector.context); !errors.Is(err, ErrSecretDecryptionFailed) {
			t.Errorf("%+v: got %v, want ErrSecretDecryptionFailed", value, err)
		}
	}
}

func TestLoadSecretsCipherReadsTheKeyFromTheEnvironment(t *testing.T) {
	t.Setenv("SECRETS_ENCRYPTION_KEY", hexA)
	cipher, err := LoadSecretsCipher()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := cipher.Decrypt(sharedVector.value, sharedVector.context); err != nil || got != sharedVector.plaintext {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestLoadSecretsCipherFailsWithoutAKey(t *testing.T) {
	t.Setenv("SECRETS_ENCRYPTION_KEY", "")
	if _, err := LoadSecretsCipher(); !errors.Is(err, ErrSecretsKeyMissing) {
		t.Fatalf("got %v, want ErrSecretsKeyMissing", err)
	}
}
