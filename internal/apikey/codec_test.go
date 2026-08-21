package apikey

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestCodecGeneratesStrictOneTimeKeyAndStableDigest(t *testing.T) {
	material := make([]byte, publicIDBytes+secretBytes)
	for index := range material {
		material[index] = byte(index + 1)
	}
	codec, err := NewCodec(bytes.Repeat([]byte{0x41}, masterKeyLength), bytes.NewReader(material))
	if err != nil {
		t.Fatal(err)
	}
	generated, err := codec.Generate()
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(generated.Raw)
	wantPublic := base64.RawURLEncoding.EncodeToString(material[:publicIDBytes])
	wantSecret := base64.RawURLEncoding.EncodeToString(material[publicIDBytes:])
	wantRaw := keyPrefix + wantPublic + "." + wantSecret
	if generated.PublicID != wantPublic || string(generated.Raw) != wantRaw || len(generated.Raw) != rawKeyLength {
		t.Fatalf("generated key public/raw = %q/%q", generated.PublicID, generated.Raw)
	}
	publicID, digest, err := codec.Digest(generated.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if publicID != generated.PublicID || subtle.ConstantTimeCompare(digest[:], generated.Digest[:]) != 1 {
		t.Fatal("generated API Key did not reproduce its digest")
	}
	prefix, err := DisplayPrefix(generated.PublicID)
	if err != nil || prefix != keyPrefix+generated.PublicID[:6]+"…" || strings.Contains(prefix, wantSecret) {
		t.Fatalf("display prefix = %q / %v", prefix, err)
	}

	otherCodec, err := NewCodec(bytes.Repeat([]byte{0x42}, masterKeyLength), bytes.NewReader(material))
	if err != nil {
		t.Fatal(err)
	}
	_, otherDigest, err := otherCodec.Digest(generated.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if subtle.ConstantTimeCompare(digest[:], otherDigest[:]) == 1 {
		t.Fatal("different database-external master keys produced the same API Key digest")
	}
}

func TestCodecRejectsNonCanonicalOrMalformedKeysWithoutEchoingInput(t *testing.T) {
	codec, err := NewCodec(bytes.Repeat([]byte{0x51}, masterKeyLength), nil)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := codec.Generate()
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(generated.Raw)
	cases := map[string][]byte{
		"empty":       nil,
		"short":       generated.Raw[:len(generated.Raw)-1],
		"long":        append(append([]byte(nil), generated.Raw...), 'A'),
		"prefix":      append([]byte("xx_live_"), generated.Raw[len(keyPrefix):]...),
		"separator":   append([]byte(nil), generated.Raw...),
		"public char": append([]byte(nil), generated.Raw...),
		"secret char": append([]byte(nil), generated.Raw...),
	}
	cases["separator"][len(keyPrefix)+publicIDLength] = '_'
	cases["public char"][len(keyPrefix)] = '+'
	cases["secret char"][len(cases["secret char"])-1] = '/'
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := codec.Digest(raw)
			if !errors.Is(err, ErrInvalidAPIKey) {
				t.Fatalf("Digest error = %v", err)
			}
			if err != nil && strings.Contains(err.Error(), string(raw)) && len(raw) != 0 {
				t.Fatal("invalid API Key error echoed its input")
			}
		})
	}
	if _, err := DisplayPrefix("not-a-public-id"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("DisplayPrefix error = %v", err)
	}
}

func TestCodecGenerationFailureReturnsNoPartialCredential(t *testing.T) {
	source := io.LimitReader(bytes.NewReader(bytes.Repeat([]byte{0x61}, 64)), publicIDBytes+5)
	codec, err := NewCodec(bytes.Repeat([]byte{0x52}, masterKeyLength), source)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := codec.Generate()
	if err == nil {
		t.Fatal("Generate succeeded with truncated entropy")
	}
	if generated.PublicID != "" || generated.Raw != nil || generated.Digest != [32]byte{} {
		t.Fatalf("entropy failure returned partial credential: %+v", generated)
	}
	if strings.Contains(err.Error(), keyPrefix) {
		t.Fatal("entropy error contained an API Key prefix")
	}
	if _, err := NewCodec([]byte("short"), nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("short master key error = %v", err)
	}
}

func TestCodecRotatesSecretWithoutChangingPublicID(t *testing.T) {
	firstEntropy := bytes.Repeat([]byte{0x21}, publicIDBytes+secretBytes)
	codec, err := NewCodec(bytes.Repeat([]byte{0x54}, masterKeyLength), bytes.NewReader(firstEntropy))
	if err != nil {
		t.Fatal(err)
	}
	first, err := codec.Generate()
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(first.Raw)

	rotatingCodec, err := NewCodec(
		bytes.Repeat([]byte{0x54}, masterKeyLength),
		bytes.NewReader(bytes.Repeat([]byte{0x22}, secretBytes)),
	)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := rotatingCodec.GenerateForPublicID(first.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	defer Clear(rotated.Raw)
	if rotated.PublicID != first.PublicID {
		t.Fatalf("rotated public id = %q, want %q", rotated.PublicID, first.PublicID)
	}
	if bytes.Equal(rotated.Raw, first.Raw) || subtle.ConstantTimeCompare(rotated.Digest[:], first.Digest[:]) == 1 {
		t.Fatal("rotation reused the prior secret")
	}
	if _, err := rotatingCodec.GenerateForPublicID("invalid-public-id"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid rotation public id error = %v", err)
	}
}

func TestCodecGeneratesUniqueKeys(t *testing.T) {
	codec, err := NewCodec(bytes.Repeat([]byte{0x53}, masterKeyLength), nil)
	if err != nil {
		t.Fatal(err)
	}
	publicIDs := make(map[string]struct{}, 10_000)
	digests := make(map[[32]byte]struct{}, 10_000)
	for range 10_000 {
		generated, err := codec.Generate()
		if err != nil {
			t.Fatal(err)
		}
		if _, duplicate := publicIDs[generated.PublicID]; duplicate {
			t.Fatal("duplicate generated API Key public id")
		}
		if _, duplicate := digests[generated.Digest]; duplicate {
			t.Fatal("duplicate generated API Key digest")
		}
		publicIDs[generated.PublicID] = struct{}{}
		digests[generated.Digest] = struct{}{}
		Clear(generated.Raw)
	}
}

func TestClearErasesRawKeyBuffer(t *testing.T) {
	raw := []byte("sensitive-api-key")
	Clear(raw)
	if !bytes.Equal(raw, make([]byte, len(raw))) {
		t.Fatal("Clear retained API Key bytes")
	}
}
