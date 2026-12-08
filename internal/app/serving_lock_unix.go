//go:build linux || darwin

package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// servingLockDirectory 集中存放按 (dev,ino) 键控的旁路锁文件。使用全局目录
// 而非数据库同目录：硬链接别名可位于任意目录，只有键控到同一 inode 才能被
// 识别为同一实例。目录按 UID 隔离并收敛为 0700。
func servingLockDirectory() (string, error) {
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("tokenmanager-serving-locks-%d", os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create serving lock directory: %w", err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return "", fmt.Errorf("serving lock directory %s has unexpected state", dir)
	}
	return dir, nil
}

// acquireServingLock 锁定数据库 inode 的旁路锁文件，而非数据库本体：XNU
// (macOS) 将 flock 与 POSIX 建议锁并入同一锁表，对数据库本体 flock 会与
// sqlite 驱动的文件锁互斥，导致服务在 macOS 上无法启动（Linux 上两者独立，
// 因此 CI 未能暴露）。按 inode 键控使软链接与硬链接别名仍收敛到同一把锁。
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
	database, err := os.OpenFile(absolute, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open serving database: %w", err)
	}
	info, err := database.Stat()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("stat serving database: %w", err), database.Close())
	}
	if !info.Mode().IsRegular() {
		return nil, errors.Join(errors.New("serving database must be a regular file"), database.Close())
	}
	stat := info.Sys().(*syscall.Stat_t)
	if err := database.Close(); err != nil {
		return nil, fmt.Errorf("close serving database handle: %w", err)
	}
	locks, err := servingLockDirectory()
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(locks, fmt.Sprintf("%d-%d", stat.Dev, stat.Ino)), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open serving lock: %w", err)
	}
	closeOnError := func(err error) (*os.File, error) { return nil, errors.Join(err, file.Close()) }
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return closeOnError(ErrServingInstanceActive)
		}
		return closeOnError(fmt.Errorf("acquire serving lock: %w", err))
	}
	return file, nil
}
