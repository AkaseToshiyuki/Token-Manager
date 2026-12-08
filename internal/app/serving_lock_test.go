//go:build linux || darwin

package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestServingLockRejectsSameDatabaseAcrossPortsAndAliases(t *testing.T) {
	cfg := testConfig(t)
	first, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	symlink := filepath.Join(filepath.Dir(cfg.Database.Path), "symlink.db")
	hardlink := filepath.Join(filepath.Dir(cfg.Database.Path), "hardlink.db")
	if err := os.Symlink(cfg.Database.Path, symlink); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(cfg.Database.Path, hardlink); err != nil {
		t.Fatal(err)
	}
	// 跨目录硬链接：旁路锁必须按 inode 而非路径收敛。
	otherDir := filepath.Join(filepath.Dir(filepath.Dir(cfg.Database.Path)), "serving-lock-alias")
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(otherDir) })
	remoteHardlink := filepath.Join(otherDir, "alias.db")
	if err := os.Link(cfg.Database.Path, remoteHardlink); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{cfg.Database.Path, symlink, hardlink, remoteHardlink} {
		other := cfg
		other.Database.Path = path
		other.Listeners.Admin.Address = "127.0.0.1:19123"
		other.Listeners.OpenAI.Address = "127.0.0.1:19124"
		other.Listeners.Anthropic.Address = "127.0.0.1:19125"
		second, err := New(context.Background(), other, discardLogger())
		if second != nil {
			_ = second.Close()
			t.Fatal("second service initialized")
		}
		if !errors.Is(err, ErrServingInstanceActive) {
			t.Fatalf("alias lock failed: %v", err)
		}
		if path != cfg.Database.Path {
			if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("second instance touched alias WAL: %v", err)
			}
		}
	}
	command := exec.Command(os.Args[0], "-test.run=^TestServingLockIndependentProcessHelper$")
	command.Env = append(os.Environ(), "TOKENMANAGER_TEST_LOCK_DATABASE="+cfg.Database.Path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("independent process lock: %v %s", err, output)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("lock remained after close: %v", err)
	}
	defer next.Close()
}

func TestServingLockIndependentProcessHelper(t *testing.T) {
	path := os.Getenv("TOKENMANAGER_TEST_LOCK_DATABASE")
	if path == "" {
		return
	}
	lock, err := acquireServingLock(path)
	if lock != nil {
		lock.Close()
		t.Fatal("independent process acquired owned database")
	}
	if !errors.Is(err, ErrServingInstanceActive) {
		t.Fatalf("wrong lock error: %v", err)
	}
}

func TestFailedServingInitializationReleasesLock(t *testing.T) {
	cfg := testConfig(t)
	cfg.Security.MasterKeyPath = cfg.Database.Path
	if application, err := New(context.Background(), cfg, discardLogger()); err == nil {
		application.Close()
		t.Fatal("accepted master/database collision")
	}
	cfg.Security.MasterKeyPath = ""
	application, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("constructor leaked lock: %v", err)
	}
	defer application.Close()
}
