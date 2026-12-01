// Package fsync puts a directory's entries through to the disk: what a
// file's own sync does not promise to, so that a file or directory made in
// it, or renamed into it, is there after a power cut.
package fsync

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
// a directory: EINVAL or EBADF, or anything that says it is not supported
// (errors.ErrUnsupported: ENOTSUP, EOPNOTSUPP -- not the same number on a
// Mac -- and ENOSYS).
func Unsupported(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EBADF) || errors.Is(err, errors.ErrUnsupported)
}

// MkdirAll makes the directory path and any above it that are not there,
// as os.MkdirAll does, and syncs each it makes into the directory that
// holds it; and path into its parent even if it was there, as whatever
// made it may have been stopped before it synced it. Its parent is the
// directory that holds it, found from its absolute path with its links
// followed: not "." for ".", nor a link's directory for a link.
func MkdirAll(path string, perm os.FileMode) error {
	if path == "" {
		// As os.MkdirAll has it; filepath.Abs would take it for ".".
		return &fs.PathError{Op: "mkdir", Path: path, Err: syscall.ENOENT}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	// The levels that are not there, deepest first.
	var missing []string
	for p := path; ; p = filepath.Dir(p) {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		missing = append(missing, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	if err := os.MkdirAll(path, perm); err != nil {
		return err
	}
	if len(missing) == 0 {
		// Its links followed. Not on Windows, which syncs no directory, and
		// cannot follow every kind of link it has.
		if runtime.GOOS != "windows" {
			real, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			path = real
		}
		missing = []string{path}
	}
	for _, p := range missing {
		if err := Dir(filepath.Dir(p)); err != nil {
			return err
		}
	}
	return nil
}
