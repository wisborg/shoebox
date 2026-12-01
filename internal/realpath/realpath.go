// Package realpath gives a path as the system resolves it, not as its text
// reads: so that a path is one place, whichever call is given it.
package realpath

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Of is the absolute path p names, its links followed, as the system
// follows them: a relative path from the current directory as it is, not
// as it was reached ($PWD, which os.Getwd gives when it can, may hold a
// link), and each ".." the parent of what the path before it resolves to,
// not of its text. ("link/.." is not "." where link leads elsewhere, and
// filepath.Abs and filepath.Clean take it for ".".) What is not there yet
// is taken as written: no link can be in it. On Windows, filepath.Abs.
func Of(p string) (string, error) {
	if p == "" {
		return "", &fs.PathError{Op: "resolve", Path: p, Err: fs.ErrNotExist}
	}
	if runtime.GOOS == "windows" {
		return filepath.Abs(p)
	}
	sep := string(filepath.Separator)
	cur := sep
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err == nil {
			cur, err = filepath.EvalSymlinks(wd)
		}
		if err != nil {
			return "", err
		}
	}
	there := true
	for _, part := range strings.Split(p, sep) {
		switch part {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			if !there {
				// Back, perhaps, where things are, whose links are followed.
				_, err := os.Lstat(cur)
				there = err == nil
			}
			continue
		}
		next := filepath.Join(cur, part)
		if there {
			r, err := filepath.EvalSymlinks(next)
			if err == nil {
				cur = r
				continue
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			there = false
		}
		cur = next
	}
	return cur, nil
}
