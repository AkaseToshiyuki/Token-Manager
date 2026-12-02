//go:build !linux && !darwin

package app

import (
	"errors"
	"os"
)

func acquireServingLock(path string) (*os.File, error) {
	if path == ":memory:" {
		return nil, nil
	}
	return nil, errors.New("serving file databases requires supported single-instance locking (Linux/macOS)")
}
