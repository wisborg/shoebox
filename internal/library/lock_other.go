//go:build !unix || solaris || aix

package library

import (
	"errors"
	"os"
)

// lockFile is not had here (Windows; Solaris and AIX, whose syscall package
// has no flock): media/.tmp/ is swept by age alone (Library.sweep).
func lockFile(*os.File, bool, bool) error { return errors.ErrUnsupported }

// busy reports whether err says another holds the lock: never, here.
func busy(error) bool { return false }

// unlockFile lets go of no lock: none is had here.
func unlockFile(*os.File) error { return nil }
