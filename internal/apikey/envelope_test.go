package apikey

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestEnvelopeRoundTripUsesDerivedKeyAndRandomNonce(t *testing.T) {
	masterKey := bytes.Repeat([]byte{0x71}, masterKeyLength)
	codec, err := NewCodec(masterKey, bytes.NewReader(bytes.Repeat([]byte{0x31}, publicIDBytes+secretBytes)))
	if err != nil {
		t.Fatal(err)
	}
	generated, err := codec.Generate(defaultPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(generated.Raw)

	nonceMaterial := append(bytes.Repeat([]byte{0x41}, envelopeNonceSize), bytes.Repeat([]byte{0x42}, envelopeNonceSize)...)
	ciphertext, err := NewEnvelopeCipher(masterKey, bytes.NewReader(nonceMaterial))
	if err != nil {
		t.Fatal(err)
	}
	first, err := ciphertext.Seal("key-a", "credential-a", generated.PublicID, generated.Raw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ciphertext.Seal("key-a", "credential-a", generated.PublicID, generated.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if first.KeyID == "" || len(first.KeyID) != 32 || first.Version != envelopeVersion ||
		first.Algorithm != envelopeAlgorithm || len(first.Nonce) != envelopeNonceSize ||
		len(first.Ciphertext) != envelopeSize {
		t.Fatalf("invalid API Key envelope metadata: %+v", first)
	}
	if bytes.Equal(first.Nonce, second.Nonce) || bytes.Equal(first.Ciphertext, second.Ciphertext) {
		t.Fatal("two API Key envelopes reused a nonce or ciphertext")
	}
	if bytes.Contains(first.Ciphertext, generated.Raw) || bytes.Contains(second.Ciphertext, generated.Raw) {
		t.Fatal("API Key envelope contains plaintext")
	}
	plaintext, err := ciphertext.Open("key-a", "credential-a", generated.PublicID, first)
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(plaintext)
	if !bytes.Equal(plaintext, generated.Raw) {
		t.Fatal("decrypted API Key does not match original")
	}
}

func TestEnvelopeRejectsMetadataAADAndCiphertextTampering(t *testing.T) {
	masterKey := bytes.Repeat([]byte{0x72}, masterKeyLength)
	codec, err := NewCodec(masterKey, bytes.NewReader(bytes.Repeat([]byte{0x32}, publicIDBytes+secretBytes)))
	if err != nil {
		t.Fatal(err)
	}
	generated, err := codec.Generate(defaultPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(generated.Raw)
	ciphertext, err := NewEnvelopeCipher(masterKey, bytes.NewReader(bytes.Repeat([]byte{0x43}, envelopeNonceSize)))
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := ciphertext.Seal("key-a", "credential-a", generated.PublicID, generated.Raw)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name         string
		apiKeyID     string
		credentialID string
		publicID     string
		mutate       func(Envelope) Envelope
		cipher       *EnvelopeCipher
	}{
		{name: "API Key AAD", apiKeyID: "key-b", credentialID: "credential-a", publicID: generated.PublicID},
		{name: "credential AAD", apiKeyID: "key-a", credentialID: "credential-b", publicID: generated.PublicID},
		{name: "key id", apiKeyID: "key-a", credentialID: "credential-a", publicID: generated.PublicID, mutate: func(value Envelope) Envelope { value.KeyID = "ffffffffffffffffffffffffffffffff"; return value }},
		{name: "version", apiKeyID: "key-a", credentialID: "credential-a", publicID: generated.PublicID, mutate: func(value Envelope) Envelope { value.Version++; return value }},
		{name: "algorithm", apiKeyID: "key-a", credentialID: "credential-a", publicID: generated.PublicID, mutate: func(value Envelope) Envelope { value.Algorithm = "other"; return value }},
		{name: "nonce", apiKeyID: "key-a", credentialID: "credential-a", publicID: generated.PublicID, mutate: func(value Envelope) Envelope {
			value.Nonce = append([]byte(nil), value.Nonce...)
			value.Nonce[0] ^= 0xff
			return value
		}},
		{name: "ciphertext", apiKeyID: "key-a", credentialID: "credential-a", publicID: generated.PublicID, mutate: func(value Envelope) Envelope {
			value.Ciphertext = append([]byte(nil), value.Ciphertext...)
			value.Ciphertext[0] ^= 0xff
			return value
		}},
	}
	wrongCipher, err := NewEnvelopeCipher(bytes.Repeat([]byte{0x73}, masterKeyLength), nil)
	if err != nil {
		t.Fatal(err)
	}
	tests = append(tests, struct {
		name         string
		apiKeyID     string
		credentialID string
		publicID     string
		mutate       func(Envelope) Envelope
		cipher       *EnvelopeCipher
	}{name: "wrong master key", apiKeyID: "key-a", credentialID: "credential-a", publicID: generated.PublicID, cipher: wrongCipher})

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			candidate := envelope
			if test.mutate != nil {
				candidate = test.mutate(candidate)
			}
			opener := ciphertext
			if test.cipher != nil {
				opener = test.cipher
			}
			plaintext, err := opener.Open(test.apiKeyID, test.credentialID, test.publicID, candidate)
			Clear(plaintext)
			if !errors.Is(err, ErrEnvelope) {
				t.Fatalf("Open error = %v, want envelope rejection", err)
			}
		})
	}
}

func TestEnvelopeRejectsInvalidInputsAndNonceFailure(t *testing.T) {
	masterKey := bytes.Repeat([]byte{0x74}, masterKeyLength)
	if _, err := NewEnvelopeCipher([]byte("short"), nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("short master key error = %v", err)
	}
	ciphertext, err := NewEnvelopeCipher(masterKey, io.LimitReader(bytes.NewReader([]byte{1}), 1))
	if err != nil {
		t.Fatal(err)
	}
	codec, err := NewCodec(masterKey, bytes.NewReader(bytes.Repeat([]byte{0x33}, publicIDBytes+secretBytes)))
	if err != nil {
		t.Fatal(err)
	}
	generated, err := codec.Generate(defaultPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(generated.Raw)
	if _, err := ciphertext.Seal("key-a", "credential-a", generated.PublicID, generated.Raw); err == nil {
		t.Fatal("Seal succeeded with a truncated nonce source")
	}
	validCipher, err := NewEnvelopeCipher(masterKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range [][3]string{{"", "credential-a", generated.PublicID}, {"key-a", "", generated.PublicID}, {"key-a", "credential-a", "invalid"}} {
		if _, err := validCipher.Seal(subject[0], subject[1], subject[2], generated.Raw); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid subject error = %v", err)
		}
	}
	wrongRaw := append([]byte(nil), generated.Raw...)
	wrongRaw[len(defaultPrefix)+1] = '-'
	if _, err := validCipher.Seal("key-a", "credential-a", generated.PublicID, wrongRaw); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("mismatched raw key error = %v", err)
	}
}
