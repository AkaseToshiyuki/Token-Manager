package catalog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

func TestWithCredentialBorrowsThenClearsPlaintext(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	secret := []byte("borrowed-callback-secret")
	backend := createTestBackend(t, repository, "callback", "http://localhost:8000", BearerCredential(secret))

	var borrowed []byte
	var copied []byte
	err := repository.WithCredentialAtRevision(context.Background(), backend.ID, backend.Revision, func(credentialType CredentialType, plaintext []byte) error {
		if credentialType != CredentialBearer {
			t.Fatalf("credential type = %q, want bearer", credentialType)
		}
		borrowed = plaintext
		copied = append([]byte(nil), plaintext...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(copied, secret) {
		t.Fatalf("callback plaintext = %q, want original", copied)
	}
	if !bytes.Equal(borrowed, make([]byte, len(borrowed))) {
		t.Fatalf("borrowed plaintext was not cleared after callback: %q", borrowed)
	}
}

func TestWithCredentialNoneAndSanitizedCallbackFailure(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	without := createTestBackend(t, repository, "none-callback", "http://localhost:8000", NoCredential())
	called := false
	if err := repository.WithCredentialAtRevision(context.Background(), without.ID, without.Revision, func(credentialType CredentialType, plaintext []byte) error {
		called = true
		if credentialType != CredentialNone || plaintext != nil {
			t.Fatalf("none callback = %q/%v", credentialType, plaintext)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("none credential callback was not invoked")
	}

	secret := []byte("callback-error-secret")
	withSecret := createTestBackend(t, repository, "error-callback", "http://localhost:8001", BearerCredential(secret))
	err := repository.WithCredentialAtRevision(context.Background(), withSecret.ID, withSecret.Revision, func(_ CredentialType, plaintext []byte) error {
		return fmt.Errorf("do not expose %s", plaintext)
	})
	if !errors.Is(err, ErrCredentialCallback) {
		t.Fatalf("callback error = %v, want stable sentinel", err)
	}
	if bytes.Contains([]byte(err.Error()), secret) {
		t.Fatalf("callback error exposed secret: %v", err)
	}
}

func TestWithCredentialRejectsTamperedEnvelopeAndArchivedBackend(t *testing.T) {
	repository, database, _, _ := newTestRepository(t)
	backend := createTestBackend(t, repository, "tampered-callback", "http://localhost:8000", BearerCredential([]byte("tampered-secret")))
	disabled, err := repository.Disable(context.Background(), backend.ID, backend.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB().Exec(`
UPDATE backend_credentials SET ciphertext = zeroblob(length(ciphertext)) WHERE backend_id = ?`, backend.ID); err != nil {
		t.Fatal(err)
	}
	err = repository.WithCredentialAtRevision(context.Background(), backend.ID, disabled.Revision, func(CredentialType, []byte) error {
		t.Fatal("callback invoked for tampered envelope")
		return nil
	})
	if !errors.Is(err, ErrCredentialEnvelope) {
		t.Fatalf("tampered envelope error = %v, want envelope rejection", err)
	}
	if err := repository.Archive(context.Background(), backend.ID, disabled.Revision); err != nil {
		t.Fatal(err)
	}
	err = repository.WithCredentialAtRevision(context.Background(), backend.ID, disabled.Revision+1, func(CredentialType, []byte) error { return nil })
	if !errors.Is(err, ErrBackendNotFound) {
		t.Fatalf("archived credential error = %v, want not found", err)
	}
}
