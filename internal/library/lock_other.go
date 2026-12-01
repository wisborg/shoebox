//go:build !unix || solaris || aix

package library

import (
	"errors"
	"os"
)

// lockFile is not had here (Windows; Solaris and AIX, whose syscall package
// has no flock): nothing is swept (Library.sweep).
func lockFile(*os.File, bool, bool) error { return errors.ErrUnsupported }
