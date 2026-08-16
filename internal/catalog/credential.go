package catalog

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	credentialEnvelopeVersion = 1
	credentialAlgorithm       = "aes-256-gcm"
	credentialAADPrefix       = "tokenmanager/backend-credential/v1"
	masterKeyBytes            = 32
	maximumBearerBytes        = 4096
)

type credentialEnvelope struct {
	Type            CredentialType
	KeyID           string
	EnvelopeVersion int
	Algorithm       string
	Nonce           []byte
	Ciphertext      []byte
}

type credentialCipher struct {
	key   [masterKeyBytes]byte
	keyID string
}

func newCredentialCipher(masterKey []byte) (credentialCipher, error) {
	if len(masterKey) != masterKeyBytes {
		return credentialCipher{}, fmt.Errorf("%w: master key must be exactly %d bytes", ErrInvalidInput, masterKeyBytes)
	}
	var result credentialCipher
	copy(result.key[:], masterKey)
	digest := sha256.Sum256(masterKey)
	result.keyID = hex.EncodeToString(digest[:16])
	return result, nil
}

func (ciphertext credentialCipher) encrypt(backendID string, credentialType CredentialType, plaintext []byte) (credentialEnvelope, error) {
	if backendID == "" || credentialType != CredentialBearer {
		return credentialEnvelope{}, fmt.Errorf("%w: unsupported credential envelope subject", ErrInvalidInput)
	}
	block, err := aes.NewCipher(ciphertext.key[:])
	if err != nil {
		return credentialEnvelope{}, fmt.Errorf("initialize credential cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return credentialEnvelope{}, fmt.Errorf("initialize credential envelope: %w", err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return credentialEnvelope{}, fmt.Errorf("generate credential nonce: %w", err)
	}
	sealed := aead.Seal(nil, nonce, plaintext, credentialAAD(backendID, credentialType))
	return credentialEnvelope{
		Type:            credentialType,
		KeyID:           ciphertext.keyID,
		EnvelopeVersion: credentialEnvelopeVersion,
		Algorithm:       credentialAlgorithm,
		Nonce:           nonce,
		Ciphertext:      sealed,
	}, nil
}

func (ciphertext credentialCipher) decrypt(backendID string, envelope credentialEnvelope) ([]byte, error) {
	if backendID == "" || envelope.Type != CredentialBearer || envelope.KeyID != ciphertext.keyID ||
		envelope.EnvelopeVersion != credentialEnvelopeVersion || envelope.Algorithm != credentialAlgorithm {
		return nil, ErrCredentialEnvelope
	}
	block, err := aes.NewCipher(ciphertext.key[:])
	if err != nil {
		return nil, fmt.Errorf("initialize credential cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("initialize credential envelope: %w", err)
	}
	if len(envelope.Nonce) != aead.NonceSize() || len(envelope.Ciphertext) < aead.Overhead() {
		return nil, ErrCredentialEnvelope
	}
	plaintext, err := aead.Open(nil, envelope.Nonce, envelope.Ciphertext, credentialAAD(backendID, envelope.Type))
	if err != nil {
		return nil, errors.Join(ErrCredentialEnvelope, err)
	}
	return plaintext, nil
}

func credentialAAD(backendID string, credentialType CredentialType) []byte {
	aad := make([]byte, 0, len(credentialAADPrefix)+len(backendID)+len(credentialType)+2)
	aad = append(aad, credentialAADPrefix...)
	aad = append(aad, 0)
	aad = append(aad, backendID...)
	aad = append(aad, 0)
	aad = append(aad, credentialType...)
	return aad
}

func validateCredential(input CredentialInput) error {
	switch input.Type {
	case "", CredentialNone:
		if len(input.Secret) != 0 {
			return fmt.Errorf("%w: none credential must not contain a secret", ErrInvalidInput)
		}
		return nil
	case CredentialBearer:
		if len(input.Secret) == 0 || len(input.Secret) > maximumBearerBytes {
			return fmt.Errorf("%w: bearer secret must contain 1-%d bytes", ErrInvalidInput, maximumBearerBytes)
		}
		for _, value := range input.Secret {
			if value <= 0x20 || value == 0x7f {
				return fmt.Errorf("%w: bearer secret must not contain ASCII whitespace or control bytes", ErrInvalidInput)
			}
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported credential type", ErrInvalidInput)
	}
}

func clearBytes(value []byte) {
	for index := range value {
		value[index] = 0
	}
}
