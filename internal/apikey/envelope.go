package apikey

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	encryptionDomain  = "tokenmanager/api-key-encryption/v1"
	envelopeAADDomain = "tokenmanager/api-key-envelope/v1"
	envelopeVersion   = 1
	envelopeAlgorithm = "aes-256-gcm"
	envelopeNonceSize = 12
	envelopeSize      = rawKeyLength + 16
)

// Envelope is the database representation of a retrievable API Key. It never
// contains plaintext and all fields are authenticated by key selection or GCM.
type Envelope struct {
	KeyID      string
	Version    int
	Algorithm  string
	Nonce      []byte
	Ciphertext []byte
}

// EnvelopeCipher uses a distinct domain-derived key from the HMAC pepper.
// The database-external master key and derived key are never persisted.
type EnvelopeCipher struct {
	key    [sha256.Size]byte
	keyID  string
	random io.Reader
}

func NewEnvelopeCipher(masterKey []byte, randomSource io.Reader) (*EnvelopeCipher, error) {
	if len(masterKey) != masterKeyLength {
		return nil, fmt.Errorf("%w: master key must contain exactly %d bytes", ErrInvalidInput, masterKeyLength)
	}
	if randomSource == nil {
		randomSource = rand.Reader
	}
	mac := hmac.New(sha256.New, masterKey)
	_, _ = mac.Write([]byte(encryptionDomain))
	derived := mac.Sum(nil)
	result := &EnvelopeCipher{random: randomSource}
	copy(result.key[:], derived)
	identifier := sha256.Sum256(derived)
	result.keyID = hex.EncodeToString(identifier[:16])
	clear(derived)
	return result, nil
}

// Seal binds a canonical raw key to its resource, credential, and public id.
// The returned nonce and ciphertext are owned by the caller.
func (encrypter *EnvelopeCipher) Seal(apiKeyID, credentialID, publicID string, raw []byte) (Envelope, error) {
	if err := validateEnvelopeSubject(apiKeyID, credentialID, publicID); err != nil {
		return Envelope{}, err
	}
	if encrypter == nil || encrypter.random == nil || !rawMatchesPublicID(raw, publicID) {
		return Envelope{}, ErrInvalidInput
	}
	aead, err := encrypter.aead()
	if err != nil {
		return Envelope{}, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(encrypter.random, nonce); err != nil {
		clear(nonce)
		return Envelope{}, fmt.Errorf("generate API Key envelope nonce: %w", err)
	}
	ciphertext := aead.Seal(nil, nonce, raw, envelopeAAD(apiKeyID, credentialID, publicID))
	return Envelope{
		KeyID:      encrypter.keyID,
		Version:    envelopeVersion,
		Algorithm:  envelopeAlgorithm,
		Nonce:      nonce,
		Ciphertext: ciphertext,
	}, nil
}

// Open authenticates the complete envelope and returns an owned plaintext
// buffer. The caller must Clear it immediately after the reveal response.
func (encrypter *EnvelopeCipher) Open(apiKeyID, credentialID, publicID string, envelope Envelope) ([]byte, error) {
	if err := validateEnvelopeSubject(apiKeyID, credentialID, publicID); err != nil {
		return nil, ErrEnvelope
	}
	if encrypter == nil || envelope.KeyID != encrypter.keyID || envelope.Version != envelopeVersion ||
		envelope.Algorithm != envelopeAlgorithm || len(envelope.Nonce) != envelopeNonceSize ||
		len(envelope.Ciphertext) != envelopeSize {
		return nil, ErrEnvelope
	}
	aead, err := encrypter.aead()
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, envelope.Nonce, envelope.Ciphertext, envelopeAAD(apiKeyID, credentialID, publicID))
	if err != nil {
		return nil, errors.Join(ErrEnvelope, err)
	}
	if !rawMatchesPublicID(plaintext, publicID) {
		Clear(plaintext)
		return nil, ErrEnvelope
	}
	return plaintext, nil
}

func (encrypter *EnvelopeCipher) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(encrypter.key[:])
	if err != nil {
		return nil, fmt.Errorf("initialize API Key cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("initialize API Key envelope: %w", err)
	}
	return aead, nil
}

func validateEnvelopeSubject(apiKeyID, credentialID, publicID string) error {
	if apiKeyID == "" || credentialID == "" || len(apiKeyID) > 1024 || len(credentialID) > 1024 {
		return ErrInvalidInput
	}
	if _, err := DisplayPrefix(publicID); err != nil {
		return ErrInvalidInput
	}
	return nil
}

func rawMatchesPublicID(raw []byte, publicID string) bool {
	if len(raw) != rawKeyLength || len(publicID) != publicIDLength ||
		!bytes.Equal(raw[:len(keyPrefix)], []byte(keyPrefix)) ||
		raw[len(keyPrefix)+publicIDLength] != '.' ||
		!bytes.Equal(raw[len(keyPrefix):len(keyPrefix)+publicIDLength], []byte(publicID)) {
		return false
	}
	var publicDecoded [publicIDBytes]byte
	var secretDecoded [secretBytes]byte
	defer clear(publicDecoded[:])
	defer clear(secretDecoded[:])
	publicRead, publicErr := keyEncoding.Decode(publicDecoded[:], raw[len(keyPrefix):len(keyPrefix)+publicIDLength])
	secretRead, secretErr := keyEncoding.Decode(secretDecoded[:], raw[len(keyPrefix)+publicIDLength+1:])
	return publicErr == nil && secretErr == nil && publicRead == publicIDBytes && secretRead == secretBytes
}

func envelopeAAD(apiKeyID, credentialID, publicID string) []byte {
	result := make([]byte, 0, len(envelopeAADDomain)+len(apiKeyID)+len(credentialID)+len(publicID)+16)
	result = appendLengthPrefixed(result, envelopeAADDomain)
	result = appendLengthPrefixed(result, apiKeyID)
	result = appendLengthPrefixed(result, credentialID)
	result = appendLengthPrefixed(result, publicID)
	return result
}

func appendLengthPrefixed(destination []byte, value string) []byte {
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(value)))
	destination = append(destination, length[:]...)
	return append(destination, value...)
}
