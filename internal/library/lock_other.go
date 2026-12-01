//go:build !unix || solaris || aix

package library

import (
	"errors"
	"os"
)

// lockFile is not had here (Windows; Solaris and AIX, whose syscall package
// has no flock): media/.tmp/ is swept by age alone (Library.sweep).
func lockFile(*os.File, bool, bool) error { return errors.ErrUnsupported }

// noLocks reports whether err says no lock can be had: here, always.
func noLocks(err error) bool { return errors.Is(err, errors.ErrUnsupported) }
