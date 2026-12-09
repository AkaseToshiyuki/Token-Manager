// Package apikey owns inference API Key generation, verification, lifecycle,
// and permission snapshots. It is independent from administrator sessions.
package apikey

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
)

const (
	keyPrefix       = "tm_live_"
	publicIDBytes   = 12
	publicIDLength  = 16
	secretBytes     = 32
	secretLength    = 43
	rawKeyLength    = len(keyPrefix) + publicIDLength + 1 + secretLength
	masterKeyLength = 32

	pepperDomain = "tokenmanager/api-key-pepper/v1"
	digestDomain = "tokenmanager/api-key-digest/v1"
)

var (
	ErrInvalidInput  = errors.New("invalid API Key input")
	ErrInvalidAPIKey = errors.New("invalid API Key")
	// ErrKeyPaused 仅在凭据本身有效但 Key 处于暂停态时返回，与
	// ErrInvalidAPIKey（未知/过期/撤销，一律 401）区分，便于推理面
	// 给出明确的 403 提示；不向无效凭据泄露 Key 存在性。
	ErrKeyPaused  = errors.New("API Key is paused")
	ErrEnvelope   = errors.New("invalid API Key envelope")
	keyEncoding   = base64.RawURLEncoding.Strict()
)

// Codec derives a domain-separated API Key pepper from the database-external
// master key. The derived key never needs to be stored in SQLite.
type Codec struct {
	pepper [sha256.Size]byte
	random io.Reader
}

type Generated struct {
	PublicID string
	Raw      []byte
	Digest   [sha256.Size]byte
}

func NewCodec(masterKey []byte, randomSource io.Reader) (*Codec, error) {
	if len(masterKey) != masterKeyLength {
		return nil, fmt.Errorf("%w: master key must contain exactly %d bytes", ErrInvalidInput, masterKeyLength)
	}
	if randomSource == nil {
		randomSource = rand.Reader
	}
	mac := hmac.New(sha256.New, masterKey)
	_, _ = mac.Write([]byte(pepperDomain))
	derived := mac.Sum(nil)
	codec := &Codec{random: randomSource}
	copy(codec.pepper[:], derived)
	clear(derived)
	return codec, nil
}

// Generate returns ownership of Raw to the caller. Callers must seal it before
// persistence and clear it as soon as a response is written or a step fails.
func (codec *Codec) Generate() (Generated, error) {
	if codec == nil || codec.random == nil {
		return Generated{}, fmt.Errorf("%w: API Key codec is not initialized", ErrInvalidInput)
	}
	var publicMaterial [publicIDBytes]byte
	defer clear(publicMaterial[:])
	if _, err := io.ReadFull(codec.random, publicMaterial[:]); err != nil {
		return Generated{}, fmt.Errorf("generate API Key public id: %w", err)
	}
	publicEncoded := make([]byte, publicIDLength)
	keyEncoding.Encode(publicEncoded, publicMaterial[:])
	generated, err := codec.generateForPublicID(string(publicEncoded))
	clear(publicEncoded)
	if err != nil {
		return Generated{}, err
	}
	return generated, nil
}

// GenerateForPublicID rotates a credential while retaining the API Key's
// stable lookup id. The public id must be a canonical generated value.
func (codec *Codec) GenerateForPublicID(publicID string) (Generated, error) {
	if codec == nil || codec.random == nil {
		return Generated{}, fmt.Errorf("%w: API Key codec is not initialized", ErrInvalidInput)
	}
	if _, err := DisplayPrefix(publicID); err != nil {
		return Generated{}, fmt.Errorf("%w: invalid public id", ErrInvalidInput)
	}
	return codec.generateForPublicID(publicID)
}

func (codec *Codec) generateForPublicID(publicID string) (Generated, error) {
	var secretMaterial [secretBytes]byte
	defer clear(secretMaterial[:])
	if _, err := io.ReadFull(codec.random, secretMaterial[:]); err != nil {
		return Generated{}, fmt.Errorf("generate API Key secret: %w", err)
	}
	secretEncoded := make([]byte, secretLength)
	keyEncoding.Encode(secretEncoded, secretMaterial[:])
	raw := make([]byte, 0, rawKeyLength)
	raw = append(raw, keyPrefix...)
	raw = append(raw, publicID...)
	raw = append(raw, '.')
	raw = append(raw, secretEncoded...)
	clear(secretEncoded)
	parsedPublicID, digest, err := codec.Digest(raw)
	if err != nil {
		clear(raw)
		return Generated{}, fmt.Errorf("digest generated API Key: %w", err)
	}
	if parsedPublicID != publicID {
		clear(raw)
		clear(digest[:])
		return Generated{}, errors.New("generated API Key public id mismatch")
	}
	return Generated{PublicID: publicID, Raw: raw, Digest: digest}, nil
}

// Digest strictly parses a raw API Key and returns its lookup id and keyed
// digest. Errors are stable and never include any part of the input.
func (codec *Codec) Digest(raw []byte) (string, [sha256.Size]byte, error) {
	var result [sha256.Size]byte
	if codec == nil || len(raw) != rawKeyLength || !bytes.Equal(raw[:len(keyPrefix)], []byte(keyPrefix)) ||
		raw[len(keyPrefix)+publicIDLength] != '.' {
		return "", result, ErrInvalidAPIKey
	}
	publicPart := raw[len(keyPrefix) : len(keyPrefix)+publicIDLength]
	secretPart := raw[len(keyPrefix)+publicIDLength+1:]
	var publicDecoded [publicIDBytes]byte
	var secretDecoded [secretBytes]byte
	defer clear(publicDecoded[:])
	defer clear(secretDecoded[:])
	publicBytes, err := keyEncoding.Decode(publicDecoded[:], publicPart)
	if err != nil || publicBytes != publicIDBytes {
		return "", result, ErrInvalidAPIKey
	}
	secretBytesRead, err := keyEncoding.Decode(secretDecoded[:], secretPart)
	if err != nil || secretBytesRead != secretBytes {
		return "", result, ErrInvalidAPIKey
	}
	mac := hmac.New(sha256.New, codec.pepper[:])
	_, _ = mac.Write([]byte(digestDomain))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(publicPart)
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(secretPart)
	sum := mac.Sum(nil)
	copy(result[:], sum)
	clear(sum)
	return string(publicPart), result, nil
}

func DisplayPrefix(publicID string) (string, error) {
	if len(publicID) != publicIDLength {
		return "", ErrInvalidInput
	}
	var decoded [publicIDBytes]byte
	defer clear(decoded[:])
	read, err := keyEncoding.Decode(decoded[:], []byte(publicID))
	if err != nil || read != publicIDBytes {
		return "", ErrInvalidInput
	}
	return keyPrefix + publicID[:6] + "…", nil
}

func Clear(raw []byte) {
	clear(raw)
}
