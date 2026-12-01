package fsync

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func TestDir(t *testing.T) {
	dir := t.TempDir()
	if err := Dir(dir); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	os.Mkdir(filepath.Join(dir, "a"), 0o700)
	if err := DirIn(root, "a"); err != nil {
		t.Fatal(err)
	}
	// Windows syncs no directory, so does not look for one.
	if runtime.GOOS != "windows" {
		if err := Dir(filepath.Join(dir, "nope")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a directory not there: %v", err)
		}
		if err := DirIn(root, "nope"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a directory not there: %v", err)
		}
	}
}

func TestUnsupported(t *testing.T) {
	for _, err := range []error{syscall.EINVAL, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOSYS, syscall.EBADF, &fs.PathError{Op: "sync", Path: "x", Err: syscall.EINVAL}} {
		if !Unsupported(err) {
			t.Errorf("%v: not taken for unsupported", err)
		}
	}
	for _, err := range []error{nil, syscall.EIO, syscall.ENOSPC, fmt.Errorf("x")} {
		if Unsupported(err) {
			t.Errorf("%v: taken for unsupported", err)
		}
		if got := tolerated(err); got != err {
			t.Errorf("tolerated(%v) = %v", err, got)
		}
	}
	if err := tolerated(&fs.PathError{Op: "sync", Path: "x", Err: syscall.ENOTSUP}); err != nil {
		t.Errorf("tolerated: %v", err)
	}
}

func TestMkdirAll(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a", "b", "c") + string(filepath.Separator)
	if err := MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("%v, %v", info, err)
	}
	// There already: still taken.
	if err := MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := MkdirAll("", 0o700); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an empty path: %v", err)
	}
	file := filepath.Join(root, "f")
	os.WriteFile(file, nil, 0o600)
	if err := MkdirAll(filepath.Join(file, "x"), 0o700); err == nil {
		t.Error("a directory made in a file")
	}
}
