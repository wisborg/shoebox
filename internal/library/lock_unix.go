//go:build unix && !solaris && !aix

package library

import (
	"errors"
	"os"
	"syscall"
)

// lockFile takes a lock on f: exclusive or shared; failing at once if it
// cannot be had, or waiting for it. Whole-file locks (flock), let go of
// when f is closed, or when the process ends however it ends.
func lockFile(f *os.File, exclusive, nowait bool) error {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if nowait {
		how |= syscall.LOCK_NB
	}
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if err != syscall.EINTR {
			return err
		}
	}
}

// noLocks reports whether err says the file system takes no locks at all,
// rather than that another holds one.
func noLocks(err error) bool {
	return errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.ENOLCK)
}
