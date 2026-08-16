package catalog

import (
	"bytes"
	"errors"
	"testing"
)

func TestCredentialCipherRoundTripUsesRandomNonce(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, masterKeyBytes)
	ciphertext, err := newCredentialCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("stage-two-secret")
	first, err := ciphertext.encrypt("backend-a", CredentialBearer, secret)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ciphertext.encrypt("backend-a", CredentialBearer, secret)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first.Nonce, second.Nonce) {
		t.Fatal("two envelopes reused the same nonce")
	}
	if bytes.Equal(first.Ciphertext, second.Ciphertext) {
		t.Fatal("two envelopes produced the same ciphertext")
	}
	if bytes.Contains(first.Ciphertext, secret) || bytes.Contains(second.Ciphertext, secret) {
		t.Fatal("credential ciphertext contains plaintext")
	}
	plaintext, err := ciphertext.decrypt("backend-a", first)
	if err != nil {
		t.Fatal(err)
	}
	defer clearBytes(plaintext)
	if !bytes.Equal(plaintext, secret) {
		t.Fatalf("decrypted credential = %q, want original bytes", plaintext)
	}
}

func TestCredentialCipherBindsAADAndRejectsTampering(t *testing.T) {
	key := bytes.Repeat([]byte{0x13}, masterKeyBytes)
	ciphertext, err := newCredentialCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := ciphertext.encrypt("backend-a", CredentialBearer, []byte("bound-secret"))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		backendID string
		mutate    func(credentialEnvelope) credentialEnvelope
		cipher    credentialCipher
	}{
		{
			name:      "backend id AAD",
			backendID: "backend-b",
			mutate:    func(value credentialEnvelope) credentialEnvelope { return value },
			cipher:    ciphertext,
		},
		{
			name:      "credential type AAD",
			backendID: "backend-a",
			mutate: func(value credentialEnvelope) credentialEnvelope {
				value.Type = CredentialNone
				return value
			},
			cipher: ciphertext,
		},
		{
			name:      "envelope version",
			backendID: "backend-a",
			mutate: func(value credentialEnvelope) credentialEnvelope {
				value.EnvelopeVersion++
				return value
			},
			cipher: ciphertext,
		},
		{
			name:      "nonce",
			backendID: "backend-a",
			mutate: func(value credentialEnvelope) credentialEnvelope {
				value.Nonce = append([]byte(nil), value.Nonce...)
				value.Nonce[0] ^= 0xff
				return value
			},
			cipher: ciphertext,
		},
		{
			name:      "ciphertext",
			backendID: "backend-a",
			mutate: func(value credentialEnvelope) credentialEnvelope {
				value.Ciphertext = append([]byte(nil), value.Ciphertext...)
				value.Ciphertext[0] ^= 0xff
				return value
			},
			cipher: ciphertext,
		},
	}
	wrongKey, err := newCredentialCipher(bytes.Repeat([]byte{0x14}, masterKeyBytes))
	if err != nil {
		t.Fatal(err)
	}
	tests = append(tests, struct {
		name      string
		backendID string
		mutate    func(credentialEnvelope) credentialEnvelope
		cipher    credentialCipher
	}{
		name:      "wrong key",
		backendID: "backend-a",
		mutate:    func(value credentialEnvelope) credentialEnvelope { return value },
		cipher:    wrongKey,
	})

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plaintext, err := test.cipher.decrypt(test.backendID, test.mutate(envelope))
			clearBytes(plaintext)
			if !errors.Is(err, ErrCredentialEnvelope) {
				t.Fatalf("decrypt error = %v, want credential envelope rejection", err)
			}
		})
	}
}

func TestCredentialCipherRequiresThirtyTwoByteKey(t *testing.T) {
	for _, size := range []int{0, masterKeyBytes - 1, masterKeyBytes + 1} {
		if _, err := newCredentialCipher(make([]byte, size)); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("key size %d error = %v, want invalid input", size, err)
		}
	}
}
