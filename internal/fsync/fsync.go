// Package fsync puts a directory's entries through to the disk: what a
// file's own sync does not promise to, so that a file or directory made in
// it, or renamed into it, is there after a power cut.
package fsync

import (
	"errors"
	"os"
	"runtime"
	"syscall"
)

// Dir syncs the directory at path.
func Dir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return done(f)
}

// DirIn syncs the directory name in root.
func DirIn(root *os.Root, name string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	return done(f)
}

// done syncs and closes the directory f. A file system that cannot sync a
// directory -- some network and FUSE ones say EINVAL, ENOTSUP or EBADF --
// is let be, as PostgreSQL lets it be: what it promises of a rename is all
// there is, and refusing it would leave such a data directory of no use.
// Windows syncs no directory at all (and its NTFS logs its entries).
func done(f *os.File) error {
	return errors.Join(tolerated(f.Sync()), f.Close())
}

// tolerated is err, a directory's sync's, unless it says only that the
// file system cannot (Unsupported).
func tolerated(err error) error {
	if Unsupported(err) {
		return nil
	}
	return err
}

// Unsupported reports whether err is a file system's saying it cannot sync
// a directory.
func Unsupported(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EBADF)
}
