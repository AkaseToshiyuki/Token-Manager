// Package apikey owns inference API Key generation, verification, lifecycle,
// and permission snapshots. It is independent from administrator sessions.
package apikey

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
)

const (
	legacyPrefix     = "tm_live_"
	defaultPrefix    = "xulabtokenplan"
	wireIDLength     = 20
	wireSecretLength = 52
	wireSuffix       = 1 + wireIDLength + 1 + wireSecretLength
	maxPrefix        = 32
	publicIDBytes    = 12
	publicIDLength   = 16
	secretBytes      = 32
	secretLength     = 43
	legacyLength     = len(legacyPrefix) + publicIDLength + 1 + secretLength
	masterKeyLength  = 32

	pepperDomain = "tokenmanager/api-key-pepper/v1"
	digestDomain = "tokenmanager/api-key-digest/v1"
)

var (
	ErrInvalidInput  = errors.New("invalid API Key input")
	ErrInvalidAPIKey = errors.New("invalid API Key")
	// ErrKeyPaused 仅在凭据本身有效但 Key 处于暂停态时返回，与
	// ErrInvalidAPIKey（未知/过期/撤销，一律 401）区分，便于推理面
	// 给出明确的 403 提示；不向无效凭据泄露 Key 存在性。
	ErrKeyPaused = errors.New("API Key is paused")
	ErrEnvelope  = errors.New("invalid API Key envelope")
	wireEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)
	keyEncoding  = base64.RawURLEncoding.Strict()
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
func (codec *Codec) Generate(prefix string) (Generated, error) {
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
	generated, err := codec.GenerateForPublicID(string(publicEncoded), prefix)
	clear(publicEncoded)
	if err != nil {
		return Generated{}, err
	}
	return generated, nil
}

// GenerateForPublicID rotates a credential while retaining the API Key's
// stable lookup id. The public id must be a canonical generated value.
func (codec *Codec) GenerateForPublicID(publicID, prefix string) (Generated, error) {
	if codec == nil || codec.random == nil {
		return Generated{}, fmt.Errorf("%w: API Key codec is not initialized", ErrInvalidInput)
	}
	if _, err := wireID(publicID); err != nil || !validPrefix(prefix) {
		return Generated{}, ErrInvalidInput
	}
	var secretMaterial [secretBytes]byte
	defer clear(secretMaterial[:])
	if _, err := io.ReadFull(codec.random, secretMaterial[:]); err != nil {
		return Generated{}, fmt.Errorf("generate API Key secret: %w", err)
	}
	var encoded [wireSecretLength]byte
	defer clear(encoded[:])
	wireEncoding.Encode(encoded[:], secretMaterial[:])
	raw, err := formatKey(prefix, publicID, encoded[:])
	if err != nil {
		return Generated{}, err
	}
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
	if codec == nil {
		return "", result, ErrInvalidAPIKey
	}
	id, prefix, ok := parseKey(raw)
	if !ok {
		return "", result, ErrInvalidAPIKey
	}
	mac := hmac.New(sha256.New, codec.pepper[:])
	if prefix == "" {
		_, _ = mac.Write([]byte(digestDomain))
		_, _ = mac.Write([]byte{0})
		_, _ = mac.Write([]byte(id))
		_, _ = mac.Write([]byte{0})
		_, _ = mac.Write(raw[legacyLength-secretLength:])
	} else {
		_, _ = mac.Write([]byte("tokenmanager/api-key-digest/v2\x00"))
		_, _ = mac.Write(raw)
	}
	mac.Sum(result[:0])
	return id, result, nil
}

func validPrefix(prefix string) bool {
	if len(prefix) < 1 || len(prefix) > maxPrefix {
		return false
	}
	for _, c := range prefix {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func wireID(id string) (string, error) {
	if len(id) != publicIDLength {
		return "", ErrInvalidInput
	}
	var decoded [publicIDBytes]byte
	if n, err := keyEncoding.Decode(decoded[:], []byte(id)); err != nil || n != len(decoded) {
		return "", ErrInvalidInput
	}
	return wireEncoding.EncodeToString(decoded[:]), nil
}

func formatKey(prefix, id string, secret []byte) ([]byte, error) {
	public, err := wireID(id)
	if err != nil || !validPrefix(prefix) || len(secret) != wireSecretLength {
		return nil, ErrInvalidInput
	}
	raw := make([]byte, 0, len(prefix)+wireSuffix)
	raw = append(raw, prefix...)
	raw = append(raw, '_')
	raw = append(raw, public...)
	raw = append(raw, '_')
	return append(raw, secret...), nil
}

// Parsing from the right allows underscores in a custom prefix. A strict
// round trip rejects ignored newlines and noncanonical trailing bits.
func parseKey(raw []byte) (id, prefix string, ok bool) {
	var public [publicIDBytes]byte
	var secret [secretBytes]byte
	defer clear(secret[:])
	if len(raw) == legacyLength && bytes.HasPrefix(raw, []byte(legacyPrefix)) && raw[legacyLength-secretLength-1] == '.' {
		part := raw[len(legacyPrefix) : legacyLength-secretLength-1]
		n, err := keyEncoding.Decode(public[:], part)
		if err != nil || n != publicIDBytes {
			return "", "", false
		}
		n, err = keyEncoding.Decode(secret[:], raw[legacyLength-secretLength:])
		if err != nil || n != secretBytes {
			return "", "", false
		}
		return string(part), "", true
	}
	cut := len(raw) - wireSuffix
	if cut < 1 || cut > maxPrefix || raw[cut] != '_' || raw[cut+1+wireIDLength] != '_' || !validPrefix(string(raw[:cut])) {
		return "", "", false
	}
	if !decodeCanonical(public[:], raw[cut+1:cut+1+wireIDLength]) || !decodeCanonical(secret[:], raw[len(raw)-wireSecretLength:]) {
		return "", "", false
	}
	return keyEncoding.EncodeToString(public[:]), string(raw[:cut]), true
}

func decodeCanonical(dst, src []byte) bool {
	var check [wireSecretLength]byte
	defer clear(check[:])
	n, err := wireEncoding.Decode(dst, src)
	if err != nil || n != len(dst) {
		return false
	}
	wireEncoding.Encode(check[:len(src)], dst)
	return bytes.Equal(src, check[:len(src)])
}

func DisplayPrefix(publicID, prefix string) (string, error) {
	id, err := wireID(publicID)
	if err != nil {
		return "", err
	}
	if prefix == "" {
		return legacyPrefix + publicID[:6] + "…", nil
	}
	if !validPrefix(prefix) {
		return "", ErrInvalidInput
	}
	return prefix + "_" + id[:6] + "…", nil
}

func Clear(raw []byte) { clear(raw) }
