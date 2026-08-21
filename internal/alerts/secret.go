package alerts

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	secretKeyBytes        = 32
	secretEnvelopeVersion = 1
	secretAlgorithm       = "aes-256-gcm"
	secretAADPrefix       = "tokenmanager/smtp-password/v1"
)

type secretCipher struct {
	key   [secretKeyBytes]byte
	keyID string
}

type secretEnvelope struct {
	KeyID           string
	EnvelopeVersion int
	Algorithm       string
	Nonce           []byte
	Ciphertext      []byte
}

func newSecretCipher(masterKey []byte) (secretCipher, error) {
	if len(masterKey) != secretKeyBytes {
		return secretCipher{}, ErrInvalidInput
	}
	var result secretCipher
	copy(result.key[:], masterKey)
	digest := sha256.Sum256(masterKey)
	result.keyID = hex.EncodeToString(digest[:16])
	return result, nil
}

func (secret secretCipher) seal(versionID string, plaintext []byte, random io.Reader) (secretEnvelope, error) {
	if !validID(versionID) || len(plaintext) < 1 || len(plaintext) > 4096 || random == nil {
		return secretEnvelope{}, ErrInvalidInput
	}
	aead, err := secret.aead()
	if err != nil {
		return secretEnvelope{}, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(random, nonce); err != nil {
		return secretEnvelope{}, fmt.Errorf("generate SMTP password nonce: %w", err)
	}
	return secretEnvelope{
		KeyID: secret.keyID, EnvelopeVersion: secretEnvelopeVersion, Algorithm: secretAlgorithm,
		Nonce: nonce, Ciphertext: aead.Seal(nil, nonce, plaintext, secretAAD(versionID)),
	}, nil
}

func (secret secretCipher) open(versionID string, envelope secretEnvelope) ([]byte, error) {
	if !validID(versionID) || envelope.KeyID != secret.keyID || envelope.EnvelopeVersion != secretEnvelopeVersion || envelope.Algorithm != secretAlgorithm {
		return nil, ErrSecretUnavailable
	}
	aead, err := secret.aead()
	if err != nil {
		return nil, err
	}
	if len(envelope.Nonce) != aead.NonceSize() || len(envelope.Ciphertext) < aead.Overhead() {
		return nil, ErrSecretUnavailable
	}
	plaintext, err := aead.Open(nil, envelope.Nonce, envelope.Ciphertext, secretAAD(versionID))
	if err != nil {
		return nil, errors.Join(ErrSecretUnavailable, err)
	}
	return plaintext, nil
}

func (secret secretCipher) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(secret.key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func secretAAD(versionID string) []byte {
	result := make([]byte, 0, len(secretAADPrefix)+len(versionID)+1)
	result = append(result, secretAADPrefix...)
	result = append(result, 0)
	return append(result, versionID...)
}
