// Package library holds the photos' files: each photo's renditions, in a
// directory of its own under the data directory's media/, named by an
// opaque random id -- never by the file it came from, whose name can say
// when or where it was taken (docs/plan.md, "Media: the filesystem").
//
// Every file is reached through an os.Root, so that no id, however made,
// reaches outside media/.
package library

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/wisborg/shoebox/internal/fsync"
	"github.com/wisborg/shoebox/internal/media"
)

// Library is the media directory, open.
type Library struct {
	root *os.Root
	// lock is media/.tmp/.lock, on which an open library holds a shared
	// lock while it is open (sweep); nil where it cannot be had.
	lock *os.File
}

// tmp is the directory, in media/, that a photo's renditions are written
// into before they are put in place (Put). A dot begins it, as no id does.
const tmp = ".tmp"

// lockName is the file in tmp each open library locks (sweep).
const lockName = ".lock"

// Open opens the media directory dir, making it if it is not there:
// readable by its owner alone, as the photos in it are not all published,
// and synced into the directory it is in, as the photos' own directories
// are into it (Put). If no other Shoebox has it open, what a Put stopped
// part-way left in media/.tmp/ -- renditions of a photo no row names -- is
// removed (sweep).
func Open(dir string) (*Library, error) {
	if err := fsync.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	l := &Library{root: root}
	if err := root.MkdirAll(tmp, 0o700); err != nil {
		root.Close()
		return nil, err
	}
	l.sweep()
	return l, nil
}

// sweep removes what is in media/.tmp/ if no other Shoebox has the library
// open, and leaves this one holding a shared lock on media/.tmp/.lock for
// as long as it is open, so that no other's sweep removes what its Puts
// are writing. Whether another has it open is known by the lock alone --
// one that can be had exclusively is held by no one -- not by how old
// what is there is: a clock can be wrong, or jump, and a network file
// system's times are its server's. Rejected: sweeping only what is an hour
// old, which a clock an hour wrong would sweep from under a Put.
//
// Best effort: where a lock cannot be had (Windows; a file system without
// locks), nothing is swept; what cannot be removed is left. Neither stops
// the library being used: what is left in media/.tmp/ is never served.
func (l *Library) sweep() {
	f, err := l.root.OpenFile(path.Join(tmp, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	if lockFile(f, true, true) == nil {
		if entries, err := fs.ReadDir(l.root.FS(), tmp); err == nil {
			for _, e := range entries {
				if e.Name() != lockName {
					l.root.RemoveAll(path.Join(tmp, e.Name()))
				}
			}
		}
	}
	// Shared, from exclusive or from nothing: it waits only on another's
	// sweep.
	if lockFile(f, false, false) != nil {
		f.Close()
		return
	}
	l.lock = f
}

// Close closes the directory, and lets go of its lock.
func (l *Library) Close() error {
	var err error
	if l.lock != nil {
		err = l.lock.Close()
	}
	return errors.Join(err, l.root.Close())
}

// NewID is a new photo's or album's id: 128 random bits, in lower-case
// base32, 26 characters.
func NewID() string { return strings.ToLower(rand.Text()) }

// checkID refuses what NewID would not make.
func checkID(id string) error {
	if len(id) != 26 {
		return fmt.Errorf("id %q: not 26 characters", id)
	}
	for _, c := range id {
		if !('a' <= c && c <= 'z' || '2' <= c && c <= '7') {
			return fmt.Errorf("id %q: not lower-case base32", id)
		}
	}
	return nil
}

// dir is the directory of the photo id, relative to media/: under two
// levels of its first characters, so that neither holds more than 1,024
// directories, and the photos' own are shared out a million ways.
func dir(id string) string { return path.Join(id[:2], id[2:4], id) }

// Name is the file name of a rendition of w by h: its longer side, which
// is the side of the square it was fitted to (media.Ladder), or the
// photo's own longer side for one at its own size.
func Name(w, h int) string { return fmt.Sprintf("%d.jpg", max(w, h)) }

// Put writes the renditions of the photo id. They are written into a
// directory of their own in media/.tmp/, and that renamed into place:
// a photo's directory, if there, holds every rendition of it, whole. Each
// file, the directory it is in, and the rename, are put through to the
// disk before Put returns, so that a photo recorded after it (store) has
// its files even if the power is lost then: a file system need not write
// a directory's entries when the files in it are synced, nor a rename when
// the next file is. (One that cannot sync a directory is let be: fsync.)
func (l *Library) Put(id string, rs []media.Rendition) (err error) {
	if err := checkID(id); err != nil {
		return err
	}
	final := dir(id)
	if err := l.root.MkdirAll(path.Dir(final), 0o700); err != nil {
		return err
	}
	part := path.Join(tmp, id)
	if err := l.root.Mkdir(part, 0o700); err != nil {
		return err
	}
	// Whatever fails, nothing of the photo is left: not its renditions
	// written, nor, if a sync after the rename fails, its directory.
	renamed := false
	defer func() {
		if err != nil && renamed {
			l.root.RemoveAll(final)
		} else if err != nil {
			l.root.RemoveAll(part)
		}
	}()
	for _, r := range rs {
		if err := l.write(path.Join(part, Name(r.Width, r.Height)), r.JPEG); err != nil {
			return err
		}
	}
	if err := syncDir(l.root, part); err != nil {
		return err
	}
	if err := l.root.Rename(part, final); err != nil {
		return err
	}
	renamed = true
	// The rename takes the directory out of media/.tmp/ as well as putting
	// it in place: else, after a power cut, a file system that does not
	// write a rename as one could still list it there, for the next sweep
	// to remove.
	if err := syncDir(l.root, tmp); err != nil {
		return err
	}
	// And the directories above, up to media/, as either may have been made
	// for this photo.
	for d := path.Dir(final); ; d = path.Dir(d) {
		if err := syncDir(l.root, d); err != nil || d == "." {
			return err
		}
	}
}

// syncDir is fsync.DirIn, but in tests of what follows its failing.
var syncDir = fsync.DirIn

// write writes data to a new file at name, through to the disk.
func (l *Library) write(name string, data []byte) error {
	f, err := l.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Remove removes the photo id's files.
func (l *Library) Remove(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	return l.root.RemoveAll(dir(id))
}

// Open opens the rendition of w by h of the photo id.
func (l *Library) Open(id string, w, h int) (*os.File, error) {
	if err := checkID(id); err != nil {
		return nil, fs.ErrNotExist
	}
	return l.root.Open(path.Join(dir(id), Name(w, h)))
}
