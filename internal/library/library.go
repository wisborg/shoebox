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
	"syscall"
	"time"

	"github.com/wisborg/shoebox/internal/fsync"
	"github.com/wisborg/shoebox/internal/media"
)

// Library is the media directory, open.
type Library struct {
	root *os.Root
}

// tmp is the directory, in media/, that a photo's renditions are written
// into before they are put in place (Put). A dot begins it, as no id does.
const tmp = ".tmp"

// stale is how old what is left in media/.tmp/ is before Open removes it.
const stale = 24 * time.Hour

// gone begins the name an entry of media/.tmp/ is given as a sweep claims
// it (removeStale).
const gone = ".gone-"

// Open opens the media directory dir, making it if it is not there:
// readable by its owner alone, as the photos in it are not all published,
// and synced into the directory it is in, as the photos' own directories
// are into it (Put). What a Put stopped part-way left in media/.tmp/ a day
// ago or more -- renditions of a photo no row names -- is removed.
//
// By its age; but what a sweep claimed whatever its age, and what bears the
// name of a photo whose directory is there, or cannot be looked at, not at
// all (removeStale). A Put is short -- the renditions are made, in memory,
// before it begins, and it writes and syncs them, a matter of seconds at
// most, on a card or a share -- so one under way is young, unless the clock
// that judges it is a day ahead of the one that dated it: a share's client
// of its server, or a Pi's clock, restored at boot from when it last shut
// down, put right by the network during the Put. Should that happen, the
// sweep claims what it removes by renaming it first, so the Put fails, and
// says why, rather than putting part of a photo in place. What is dated
// ahead of now (a clock once set wrong) is kept until its time has passed
// by a day, which may be years: sweeping it too would put a Put at risk
// from clocks a day apart either way, for a directory nothing serves.
//
// The library takes a rename to be made as one step, as POSIX promises and
// the file systems it is kept on make it (APFS, ext4, NTFS...): after a
// power cut, a directory renamed has its old name or its new, not both. On
// one that does not (FAT, on a card or a stick), a power cut during a
// rename -- the sweep's, or Put's own -- can leave one directory under two
// names, an inconsistency for fsck to mend, which nothing Shoebox does can
// keep from happening there. The sweep keeps only from making it worse
// where it cheaply can: it leaves alone what bears the name of a photo
// whose directory is there, or cannot be looked at, so that a directory
// under two names is not emptied through the one in media/.tmp/ -- not a
// guarantee, as once the photo's directory is gone it cannot tell. Rejected,
// after trying it: syncing each claim before removing it, to guard further
// against such a file system. Each guard left a gap the next had
// to close -- a sync whose failure a later one does not report, another
// Shoebox's claim between a sync and a listing -- and still the same power
// cut could leave Put's own rename half made.
//
// Rejected, after trying it: a lock each open library holds, swept only by
// one that can have it alone. Locks are not shared by every Shoebox that
// may open a library (Windows takes none; some mounts keep theirs to one
// machine), and on Linux NFS a lock is the process's, let go of by closing
// any file of it: making them safe took a registry of the process's locks,
// waits that must end, and a retry for each way a wait could end, each
// bringing a way to fail of its own -- all to guard against clocks a day
// apart.
func Open(dir string) (l *Library, err error) {
	if err := fsync.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	// Closed however Open ends but well: a panic too.
	done := false
	defer func() {
		if !done {
			root.Close()
		}
	}()
	if err := root.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	l = &Library{root: root}
	l.removeStale(time.Now())
	done = true
	return l, nil
}

// removeStale removes what is in media/.tmp/ from a day or more before
// now: best effort, as what is left there is never served.
//
// Each is claimed before it is removed: renamed, in media/.tmp/, to a name
// of its own (gone), and only then removed, as RemoveAll is not one step --
// it lists, unlinks, then removes -- and a Put writing into what it removes
// could rename what is left of it into place, and say it was done. Claimed,
// it is no longer where the Put writes: the Put's next write, or its
// rename, fails. One claimed and not all removed (a sweep stopped part-way,
// or a power cut) is removed by the next, whatever its age: a claim's name
// is a sweep's alone.
//
// What bears the name of a photo whose directory is there, or cannot be
// looked at, is left alone (Open: a file system whose renames are not one
// step can leave a photo's directory named there too).
func (l *Library) removeStale(now time.Time) {
	entries, err := fs.ReadDir(l.root.FS(), tmp)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		p := path.Join(tmp, name)
		if strings.HasPrefix(name, gone) {
			removeAll(l.root, p)
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < stale {
			continue
		}
		if checkID(name) == nil {
			// Not there: so too a file where one of its directories would
			// be (ENOTDIR), which none can be under, or where it would be.
			info, err := l.root.Stat(dir(name))
			if err == nil && info.IsDir() || err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				continue
			}
		}
		claimed := path.Join(tmp, gone+NewID())
		if l.root.Rename(p, claimed) != nil {
			continue // another's, or put in place meanwhile
		}
		removeAll(l.root, claimed)
	}
}

// tmpThere reports whether media/.tmp/ is there, a directory.
func (l *Library) tmpThere() bool {
	info, err := l.root.Stat(tmp)
	return err == nil && info.IsDir()
}

// renaming is os.Root.Rename, but in tests of a rename answered as not
// made.
var renaming = (*os.Root).Rename

// removeAll is os.Root.RemoveAll, but in tests of what a Put does while
// it runs.
var removeAll = (*os.Root).RemoveAll

// Close closes the directory.
func (l *Library) Close() error { return l.root.Close() }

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
	// What media/.tmp/ and part are, as Put began: by these, and not by
	// their names, what went missing as it went on is known for the Put's
	// own (taken), and a rename answered as not made for made.
	tmpInfo, err := l.root.Stat(tmp)
	if err != nil {
		return err
	}
	partInfo, err := l.root.Lstat(part)
	if err != nil {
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
	// Its directory not there as it writes, or renames it, is another's
	// sweep's claiming it (Open): said, as the bare error would not say.
	// Only when its own directory is what is gone -- or NFS says ESTALE, as
	// it does of another client's removing it, whatever its cache says --
	// and media/.tmp/ is still the one it was: else it is not a sweep's
	// doing (the photo's directory's parent removed, media/.tmp/ removed by
	// hand, and made again by another's Open), and the error is said as it
	// is.
	missing := func(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESTALE) }
	taken := func(err error) error {
		_, serr := l.root.Stat(part)
		partGone := missing(serr) || errors.Is(err, syscall.ESTALE)
		if now, terr := l.root.Stat(tmp); missing(err) && partGone && terr == nil && os.SameFile(now, tmpInfo) {
			return fmt.Errorf("its renditions were gone from media/.tmp/ as they were written, likely taken by another Shoebox clearing what is left there (are two clocks a day apart?); import it again: %w", err)
		}
		return err
	}
	for _, r := range rs {
		if err := l.write(path.Join(part, Name(r.Width, r.Height)), r.JPEG); err != nil {
			return taken(err)
		}
	}
	if err := syncDir(l.root, part); err != nil {
		return taken(err)
	}
	if err := renaming(l.root, part, final); err != nil {
		// A rename can be made and answered as not: on NFS, ENOENT when its
		// reply is lost and it is asked again, or EIO when a soft mount
		// times out. Done, whatever the error, if part is gone and what is
		// at final is the very directory part was; else nothing would
		// remove it, which no row names. Not by final's being there alone,
		// which could be another directory of the id.
		_, perr := l.root.Lstat(part)
		if now, ferr := l.root.Lstat(final); !(missing(perr) && ferr == nil && os.SameFile(now, partInfo)) {
			return taken(err)
		}
	}
	renamed = true
	// The rename takes the directory out of media/.tmp/ as well as putting
	// it in place, and media/.tmp/ is synced for that too: a rename is one
	// step (Open), but its being on the disk is not promised until the
	// directories it is in are synced.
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
