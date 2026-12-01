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

// busy reports whether err says another holds the lock: what is waited out,
// where any other failure is taken for no lock to be had.
func busy(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES)
}

// unlockFile lets go of f's lock.
func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
