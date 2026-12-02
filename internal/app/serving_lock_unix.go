//go:build linux || darwin

package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Lock the actual database inode, rather than a pathname-derived sidecar, so
// symlink and hardlink aliases cannot bypass process-local quota ownership.
func acquireServingLock(path string) (*os.File, error) {
	if path == ":memory:" {
		return nil, nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
		return nil, fmt.Errorf("create serving lock directory: %w", err)
	}
	file, err := os.OpenFile(absolute, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open serving lock: %w", err)
	}
	closeOnError := func(err error) (*os.File, error) { return nil, errors.Join(err, file.Close()) }
	info, err := file.Stat()
	if err != nil {
		return closeOnError(err)
	}
	if !info.Mode().IsRegular() {
		return closeOnError(errors.New("serving database must be a regular file"))
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return closeOnError(ErrServingInstanceActive)
		}
		return closeOnError(fmt.Errorf("acquire serving lock: %w", err))
	}
	return file, nil
}
