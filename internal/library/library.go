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
// first's, and the closing of any file of it -- even one opened only to
// look -- would let go of the first's.
type held struct {
	f    *os.File
	info fs.FileInfo
	// opened is how many of this process's libraries have it.
	opened int
	// ready is closed when the first of them is done locking and sweeping:
	// the others wait for it.
	ready chan struct{}
	// failed is a first that gave up (its ctx done) and closed the file,
	// which no longer stands in the registry: the others waiting try again.
	failed bool
	// unlocked is a lock file whose lock was gone on without
	// (lockAndSweep): a later library of it tries again (retry).
	unlocked bool
}

// holding are the locks this process holds. Its mutex is held to look one
// up, and if there is none to open the lock file and register it: calls to
// the file system, which on a mount that has stopped answering hold up
// the process's other Opens and Closes; but a file opened outside it could
// be opened beside one this process holds, and closing it let go of that
// one's lock. Never while waiting for a lock, or sweeping.
var holding struct {
	sync.Mutex
	locks []*held
}

// lockWait is how long a library waits for another's lock before going on
// without one (sweep). A variable for tests.
var lockWait = 10 * time.Second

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
// alone could too. Where no lock can be had at all, or taking one fails
// otherwise than because another holds it, age alone decides, so that what
// is left there is not left for good. Not when this process has the library
// open already: its Puts are under way.
//
// So the lock guards only against a clock an hour out: a Put under way is
// young, and no sweep removes what is young. Another's lock is waited for a
// while (lockWait), then gone on without, rather than for as long as
// another holds it or a file system says it is held (some answer EACCES
// for other failures too).
//
// Best effort: a lock file that cannot be opened means no lock and no sweep,
// and what cannot be removed is left; neither stops the library being used,
// as nothing in media/.tmp/ is served. Only ctx's ending is an error.
func (l *Library) sweep(ctx context.Context) (*held, error) {
	name := path.Join(tmp, lockName)
	for {
		holding.Lock()
		// Looked for before it is opened: this process may hold its lock,
		// which opening and closing it again could let go of. If it cannot
		// be looked at, it is not opened either: no lock, no sweep.
		info, err := l.root.Stat(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			holding.Unlock()
			return nil, nil
		}
		var found *held
		for _, h := range holding.locks {
			if err == nil && os.SameFile(h.info, info) {
				found = h
				break
			}
		}
		if found != nil {
			found.opened++
			holding.Unlock()
			select {
			case <-found.ready:
				if found.failed {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					continue // its first gave up: try again
				}
				found.retry()
				return found, nil
			case <-ctx.Done():
				release(found)
				return nil, ctx.Err()
			}
		}
		// No library of this process has it, so it holds no lock on it.
		f, err := l.root.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600)
		if err == nil {
			if info, err = f.Stat(); err != nil {
				f.Close()
			}
		}
		if err != nil {
			holding.Unlock()
			return nil, nil
		}
		h := &held{f: f, info: info, opened: 1, ready: make(chan struct{})}
		holding.locks = append(holding.locks, h)
		holding.Unlock()
		return l.first(ctx, h)
	}
}

// first is sweep for the first library of the directory in this process:
// it locks, and sweeps if it may. However it returns -- a panic too -- those
// waiting on h are let go; if it does not return h, they are told to try
// again, and h leaves the registry, its file closed.
func (l *Library) first(ctx context.Context, h *held) (_ *held, err error) {
	done := false
	defer func() {
		if !done {
			holding.Lock()
			holding.locks = slices.DeleteFunc(holding.locks, func(o *held) bool { return o == h })
			h.failed = true
			h.f.Close()
			holding.Unlock()
		}
		close(h.ready)
	}()
	locked, err := l.lockAndSweep(ctx, h.f)
	if err != nil {
		return nil, err
	}
	holding.Lock()
	h.unlocked = !locked
	holding.Unlock()
	done = true
	return h, nil
}

// retry is a later library's try for the shared lock its first went on
// without (lockAndSweep), once, without waiting: a process that opened
// while another swept is not left without one for good.
func (h *held) retry() {
	holding.Lock()
	defer holding.Unlock()
	if h.unlocked && locking(h.f, false, true) == nil {
		h.unlocked = false
	}
}

// lockAndSweep takes a shared lock on f, the lock file, sweeping first if it
// can be had exclusively (sweep); locked says whether it was had. It fails
// only if ctx ends while it waits. Gone on without -- the wait over, or
// failing otherwise -- it sweeps by age alone, as where there are no locks,
// so that what is left is not left for good.
func (l *Library) lockAndSweep(ctx context.Context, f *os.File) (locked bool, err error) {
	err = locking(f, true, true)
	switch {
	case err == nil:
		l.removeStale(time.Now().Add(-stale))
		// Shared, from exclusive. Not done as one: flock lets go of the one
		// before it takes the other, so another may take it exclusively in
		// between, and then it is waited for, as below. Failing otherwise,
		// what may be left of the exclusive lock is let go of, so that no
		// other waits on it.
		if err = locking(f, false, true); err == nil {
			return true, nil
		} else if !busying(err) {
			unlocking(f)
			return false, nil
		}
	case busying(err):
	default:
		// No locks here, or they fail: by age alone, and none held.
		l.removeStale(time.Now().Add(-stale))
		return false, nil
	}
	// Another has it open, or is sweeping: wait for a shared lock, a while.
	deadline := time.Now().Add(lockWait)
	for busying(err) && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
		err = locking(f, false, true)
	}
	if err != nil {
		l.removeStale(time.Now().Add(-stale))
		return false, nil
	}
	return true, nil
}

// release is a library's letting go of h, and h's closing with the last.
// One whose first gave up is no longer the registry's, nor its file open.
func release(h *held) error {
	holding.Lock()
	defer holding.Unlock()
	if h.failed {
		return nil
	}
	if h.opened--; h.opened == 0 {
		holding.locks = slices.DeleteFunc(holding.locks, func(o *held) bool { return o == h })
		return h.f.Close()
	}
	return nil
}

// locking, unlocking and busying are lockFile, unlockFile and busy, but in
// tests of a file system whose locks fail.
var (
	locking   = lockFile
	unlocking = unlockFile
	busying   = busy
)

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
		err = release(l.lock)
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
