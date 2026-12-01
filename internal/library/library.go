// Package library holds the photos' files: each photo's renditions, in a
// directory of its own under the data directory's media/, named by an
// opaque random id -- never by the file it came from, whose name can say
// when or where it was taken (docs/plan.md, "Media: the filesystem").
//
// Every file is reached through an os.Root, so that no id, however made,
// reaches outside media/.
package library

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wisborg/shoebox/internal/fsync"
	"github.com/wisborg/shoebox/internal/media"
)

// Library is the media directory, open.
type Library struct {
	root *os.Root
	// lock is media/.tmp/.lock, held as long as the library is open
	// (sweep).
	lock *held
}

// tmp is the directory, in media/, that a photo's renditions are written
// into before they are put in place (Put). A dot begins it, as no id does.
const tmp = ".tmp"

// lockName is the file in tmp each open library locks (sweep).
const lockName = ".lock"

// stale is how old what is left in media/.tmp/ must be, as well, before a
// sweep removes it: far longer than any Put takes.
const stale = time.Hour

// Open opens the media directory dir, making it if it is not there:
// readable by its owner alone, as the photos in it are not all published,
// and synced into the directory it is in, as the photos' own directories
// are into it (Put). What a Put stopped part-way left in media/.tmp/ --
// renditions of a photo no row names -- is removed if it is no other
// Shoebox's (sweep). ctx stops it waiting for another's sweep.
func Open(ctx context.Context, dir string) (*Library, error) {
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
	if l.lock, err = l.sweep(ctx); err != nil {
		root.Close()
		return nil, err
	}
	return l, nil
}

// held is a lock on media/.tmp/.lock this process holds, for as many of
// its libraries as have that directory open: one open file, closed when the
// last of them closes. Not one each: on a network file system a lock can be
// the process's rather than the open file's (Linux NFS emulates flock with
// fcntl's), so a second's taking it exclusively would succeed beside the
// first's, and its closing would let go of the first's.
type held struct {
	f      *os.File
	info   fs.FileInfo
	opened int
}

// holding are the locks this process holds.
var holding struct {
	sync.Mutex
	locks []*held
}

// sweep removes what is in media/.tmp/ that is no other Shoebox's, and
// returns the lock this library holds while it is open, so that no other's
// sweep removes what its Puts are writing.
//
// An entry is removed only if it is more than an hour old (stale) and, where
// locks can be had, no other Shoebox has the library open: this one can
// have media/.tmp/.lock exclusively, which every open library holds shared.
// Both, as neither is enough alone: a clock can be wrong, or jump, and a
// network file system's times are its server's, so age alone could sweep a
// Put under way; and not every Shoebox can take a lock another sees (one on
// Windows; on a mount that keeps its locks to one machine), so the lock
// alone could too. Where no lock can be had at all, age alone decides, so
// that what is left there is not left for good. Not when this process has
// the library open already: its Puts are under way.
//
// Best effort: what cannot be removed is left, and is never served.
func (l *Library) sweep(ctx context.Context) (*held, error) {
	f, err := l.root.OpenFile(path.Join(tmp, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	holding.Lock()
	defer holding.Unlock()
	for _, h := range holding.locks {
		if os.SameFile(h.info, info) {
			f.Close()
			h.opened++
			return h, nil
		}
	}
	h := &held{f: f, info: info, opened: 1}
	err = locking(f, true, true)
	switch {
	case err == nil || noLocks(err):
		l.removeStale(time.Now().Add(-stale))
	default:
		// Another has it open, or is sweeping: wait for a shared lock, which
		// waits only on another's sweep.
		for err != nil && !noLocks(err) {
			select {
			case <-ctx.Done():
				f.Close()
				return nil, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
			err = locking(f, false, true)
		}
	}
	// Shared, from exclusive; or none, where there are none.
	if err := locking(f, false, true); err != nil && !noLocks(err) {
		f.Close()
		return nil, err
	}
	holding.locks = append(holding.locks, h)
	return h, nil
}

// locking is lockFile, but in tests of a file system without locks.
var locking = lockFile

// removeStale removes what is in media/.tmp/ from before cutoff.
func (l *Library) removeStale(cutoff time.Time) {
	entries, err := fs.ReadDir(l.root.FS(), tmp)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == lockName {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			l.root.RemoveAll(path.Join(tmp, e.Name()))
		}
	}
}

// Close closes the directory, and lets go of its lock if it is the last of
// this process's libraries of it.
func (l *Library) Close() error {
	var err error
	if l.lock != nil {
		holding.Lock()
		if l.lock.opened--; l.lock.opened == 0 {
			holding.locks = slices.DeleteFunc(holding.locks, func(h *held) bool { return h == l.lock })
			err = l.lock.f.Close()
		}
		holding.Unlock()
		l.lock = nil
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
