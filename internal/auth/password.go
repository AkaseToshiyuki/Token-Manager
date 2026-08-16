package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	minimumPasswordRunes = 12
	maximumPasswordBytes = 1024
	argonMemoryKiB       = 64 * 1024
	argonIterations      = 3
	argonParallelism     = 2
	argonSaltBytes       = 16
	argonKeyBytes        = 32
)

var errInvalidPasswordHash = errors.New("invalid Argon2id password hash")

// ErrAuthenticationBusy tells the HTTP boundary to shed login verification
// work instead of queuing an unbounded number of memory-hard Argon2 jobs.
var ErrAuthenticationBusy = errors.New("authentication verifier is busy")

// Argon2 is intentionally memory-hard. Bound process-wide concurrency so a
// burst of login attempts cannot multiply its memory cost without limit.
var argonWork = make(chan struct{}, 2)

func validatePassword(password string) error {
	if !utf8.ValidString(password) {
		return errors.New("password must be valid UTF-8")
	}
	if utf8.RuneCountInString(password) < minimumPasswordRunes {
		return fmt.Errorf("password must contain at least %d characters", minimumPasswordRunes)
	}
	if len(password) > maximumPasswordBytes {
		return fmt.Errorf("password must not exceed %d bytes", maximumPasswordBytes)
	}
	return nil
}

func hashPassword(password string) (string, error) {
	if err := validatePassword(password); err != nil {
		return "", err
	}
	salt := make([]byte, argonSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}
	argonWork <- struct{}{}
	defer func() { <-argonWork }()
	key := argon2.IDKey([]byte(password), salt, argonIterations, argonMemoryKiB, argonParallelism, argonKeyBytes)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argonMemoryKiB,
		argonIterations,
		argonParallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

func verifyPassword(ctx context.Context, encoded, password string) (bool, error) {
	parameters, salt, expected, err := parsePasswordHash(encoded)
	if err != nil {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	select {
	case argonWork <- struct{}{}:
		defer func() { <-argonWork }()
	case <-ctx.Done():
		return false, ctx.Err()
	default:
		return false, ErrAuthenticationBusy
	}
	actual := argon2.IDKey([]byte(password), salt, parameters.iterations, parameters.memory, parameters.parallelism, uint32(len(expected)))
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1, nil
}

type argonParameters struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
}

func parsePasswordHash(encoded string) (argonParameters, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return argonParameters{}, nil, nil, errInvalidPasswordHash
	}
	var parameters argonParameters
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &parameters.memory, &parameters.iterations, &parameters.parallelism); err != nil {
		return argonParameters{}, nil, nil, errInvalidPasswordHash
	}
	// Bound parameters before allocating memory so a corrupted database cannot
	// turn password verification into an unbounded allocation.
	if parameters.memory < 8*1024 || parameters.memory > 256*1024 || parameters.iterations == 0 || parameters.iterations > 10 || parameters.parallelism == 0 || parameters.parallelism > 8 {
		return argonParameters{}, nil, nil, errInvalidPasswordHash
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return argonParameters{}, nil, nil, errInvalidPasswordHash
	}
	key, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(key) < 16 || len(key) > 64 {
		return argonParameters{}, nil, nil, errInvalidPasswordHash
	}
	return parameters, salt, key, nil
}
