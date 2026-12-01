package fsync

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	if err := Dir(filepath.Join(dir, "nope")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a directory not there: %v", err)
	}
	if err := DirIn(root, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a directory not there: %v", err)
	}
}

func TestUnsupported(t *testing.T) {
	for _, err := range []error{syscall.EINVAL, syscall.ENOTSUP, syscall.EBADF, &fs.PathError{Op: "sync", Path: "x", Err: syscall.EINVAL}} {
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
