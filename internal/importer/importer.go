// Package importer imports a folder of photos as an album: each photo made
// into its renditions (package media), their files kept (package library)
// and the photo recorded (package store).
//
// The first version's (docs/plan.md, phase 2): one folder, one album,
// unpublished until its title has been looked at; the folder's own photos,
// not those of folders inside it (albums within albums come later); one
// photo at a time. A photo is known again by its file's bytes, without
// being decoded, or once decoded by its pixels, so importing a folder
// again -- after an interruption, or with photos added -- makes only what
// it has not made before.
package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/media"
	"github.com/wisborg/shoebox/internal/realpath"
	"github.com/wisborg/shoebox/internal/store"
)

// Outcome is what became of one file.
type Outcome int

const (
	// New is a photo made and recorded now.
	New Outcome = iota
	// Known is a photo Shoebox had already, by its file's bytes or its
	// pixels: put in the album, if it was not in it, and nothing made.
	Known
	// Failed is a photo that could not be imported.
	Failed
	// NotPhoto is a file that is not a photo Shoebox takes, by its
	// contents: a Live Photo's video, a sidecar. It is set aside.
	NotPhoto
)

func (o Outcome) String() string {
	switch o {
	case New:
		return "new"
	case Known:
		return "already here"
	case Failed:
		return "failed"
	case NotPhoto:
		return "not a photo"
	}
	return fmt.Sprintf("Outcome(%d)", int(o))
}

// Step is one file looked at, for showing progress: the Done'th of Total,
// named Name (its name in the folder).
type Step struct {
	Done, Total int
	Name        string
	Outcome     Outcome
	// Err is why it failed, or why it is not a photo.
	Err error
}

// Summary is what an import did.
type Summary struct {
	// Album is the folder's album, as it is after the import, or none (ID
	// "") if it has none: no album is made of a folder until a photo is
	// found in it. Unless Unread.
	Album store.Album
	// Unread is an album that could not be read as the import ended (the
	// error says why): Album has only its ID, if this import put a photo in
	// it, or nothing, if whether the folder has one is not known.
	Unread bool
	// Made is whether the album was made now, not found from an import of
	// the folder before.
	Made bool
	// Proposed is the title proposed for the album (Title): its title if
	// it was made now, and since unless it has been given another.
	Proposed string
	// Counts of each Outcome, by Outcome.
	Counts [4]int
	// Added is how many photos were put in the album now, new or known.
	Added int
	// Folders is how many folders inside the folder were passed over.
	Folders int
}

// Folder imports the photos in the folder dir as an album, reporting each
// file to progress as it is done with. Files are taken in the order of
// their names, and put in the album in that order after those it holds
// already. A file whose name begins with a dot is passed over, unreported:
// macOS's own (.DS_Store, a ._ file's resource fork) are not the user's.
//
// An error is returned only for what stops the import: the folder cannot
// be read, or the database or library cannot be written, or ctx is done.
// A photo that cannot be imported is reported, and the import goes on.
// The summary is of what was done, whether or not the import finished.
//
// The folder is known again by its path, made the same however it was
// named: its links followed, and each of its names as its directory has
// it (canonical). A Mac's file system takes ~/pictures/rome for
// ~/Pictures/Rome, and a name typed for one in another Unicode form.
func Folder(ctx context.Context, st *store.Store, lib *library.Library, dir string, progress func(Step)) (sum Summary, err error) {
	// As the system resolves it, links followed (realpath): "link/.." is
	// the parent of where the link leads, not ".".
	abs, err := realpath.Of(dir)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return sum, err
	}
	abs = canonical(abs)
	entries, err := readDir(abs)
	if err != nil {
		return sum, err
	}
	var files []string
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.Name(), "."):
		case e.IsDir():
			sum.Folders++
		case e.Type()&fs.ModeSymlink != 0 && isDir(filepath.Join(abs, e.Name())):
			sum.Folders++
		default:
			files = append(files, e.Name())
		}
	}
	sum.Proposed = Title(filepath.Base(abs))
	// However the import ends, the folder's album as it is now: one stopped
	// part-way has photos it had not, and it may have been published or
	// retitled meanwhile. If no photo was put in it now, it is found by its
	// folder, if an import before made it. Read even if ctx is done, so that
	// an import stopped says what album it added to, or would have.
	defer func() {
		ctx := context.WithoutCancel(ctx)
		var a store.Album
		var aerr error
		if sum.Album.ID != "" {
			a, aerr = st.Album(ctx, sum.Album.ID)
		} else if a, aerr = st.AlbumOf(ctx, abs); errors.Is(aerr, store.ErrNotFound) {
			return // none made
		}
		if aerr != nil {
			// Unknown: not said to be none, nor as it was.
			sum.Album, sum.Unread = store.Album{ID: sum.Album.ID}, true
			err = errors.Join(err, fmt.Errorf("the album: %w", aerr))
			return
		}
		sum.Album = a
	}()
	for i, name := range files {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		o, id, perr, err := file(ctx, st, lib, filepath.Join(abs, name))
		if err == nil && id != "" {
			var added bool
			if added, err = sum.put(ctx, st, abs, id); added {
				sum.Added++
			}
		}
		if err != nil {
			return sum, fmt.Errorf("%s: %w", name, err)
		}
		sum.Counts[o]++
		if progress != nil {
			progress(Step{Done: i + 1, Total: len(files), Name: name, Outcome: o, Err: perr})
		}
	}
	return sum, nil
}

// readDir is os.ReadDir of a folder, opened without waiting: a named pipe
// put where the folder was would wait for a writer.
func readDir(dir string) ([]fs.DirEntry, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%s: not a folder", dir)
	}
	entries, err := f.ReadDir(-1)
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

// put puts the photo id in the album of the folder source, making the
// album with it if this is its first photo: in one transaction, so that no
// album is made with no photo in it.
func (sum *Summary) put(ctx context.Context, st *store.Store, source, id string) (bool, error) {
	albumID, made, added, err := st.AddToFolder(ctx, source, library.NewID(), sum.Proposed, id)
	if err != nil {
		return false, err
	}
	sum.Album.ID, sum.Made = albumID, sum.Made || made
	return added, nil
}

// isDir reports whether path is a directory, through a link.
func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// canonical is the absolute path abs, with no links in it, each of its
// names as the directory it is in has it. Each name is the one its
// directory lists, if it lists it; otherwise the name it lists of the same
// directory, found by its identity (os.SameFile), not by comparing names:
// which names a file system takes for one another -- letter case, Unicode
// forms -- is its own business. A name not found either way, in a directory
// that cannot be listed, say, is kept as it is.
func canonical(abs string) string {
	vol := filepath.VolumeName(abs)
	out := vol + string(filepath.Separator)
	for _, name := range strings.Split(abs[len(vol):], string(filepath.Separator)) {
		if name != "" {
			out = filepath.Join(out, listed(out, name))
		}
	}
	return out
}

// listed is the name the directory dir lists for its entry name (canonical).
func listed(dir, name string) string {
	entries, err := readDir(dir)
	if err != nil {
		return name
	}
	for _, e := range entries {
		if e.Name() == name {
			return name
		}
	}
	want, err := os.Stat(filepath.Join(dir, name))
	if err != nil {
		return name
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, e.Name())); err == nil && os.SameFile(want, info) {
			return e.Name()
		}
	}
	return name
}

// file imports the file at path, returning the photo's id. perr is why it
// was not imported (Failed, NotPhoto); err is what stops the import.
func file(ctx context.Context, st *store.Store, lib *library.Library, path string) (o Outcome, id string, perr, err error) {
	b, perr := media.Read(path)
	switch {
	case errors.Is(perr, media.ErrNotPhoto):
		return NotPhoto, "", perr, nil
	case perr != nil:
		return Failed, "", perr, nil
	}
	sum := sha256.Sum256(b)
	fileHash := hex.EncodeToString(sum[:])
	id, err = st.PhotoOfFile(ctx, fileHash)
	switch {
	case err == nil:
		return Known, id, nil, nil
	case !errors.Is(err, store.ErrNotFound):
		return 0, "", nil, err
	}
	r, perr := media.ProcessBytes(ctx, b)
	b = nil
	switch {
	case ctx.Err() != nil:
		return 0, "", nil, ctx.Err()
	case errors.Is(perr, media.ErrNotPhoto):
		return NotPhoto, "", perr, nil
	case perr != nil:
		return Failed, "", perr, nil
	}
	id, o, err = keep(ctx, st, lib, r, fileHash)
	return o, id, nil, err
}

// keep writes r's renditions and records the photo, unless a photo of the
// same pixels is there already: then what was written is removed, and that
// photo's id returned. The files are written first, so that a photo
// recorded has its files; an import stopped in between leaves a directory
// no photo names, which is never served.
func keep(ctx context.Context, st *store.Store, lib *library.Library, r *media.Result, fileHash string) (string, Outcome, error) {
	p := store.Photo{
		ID: library.NewID(), Width: r.Width, Height: r.Height, PixelHash: r.PixelHash,
		ThumbHash: r.ThumbHash, Space: r.Space, Profile: r.Profile, AsStored: r.AsStored,
	}
	for _, rd := range r.Renditions {
		p.Renditions = append(p.Renditions, store.Size{Width: rd.Width, Height: rd.Height})
	}
	if err := lib.Put(p.ID, r.Renditions); err != nil {
		return "", 0, err
	}
	id, added, err := st.AddPhoto(ctx, p, fileHash)
	if err != nil || !added {
		if rerr := lib.Remove(p.ID); rerr != nil {
			err = errors.Join(err, rerr)
		}
	}
	if err != nil {
		return "", 0, err
	}
	if !added {
		return id, Known, nil
	}
	return id, New, nil
}

// Title is the title proposed for an album imported from a folder named
// name: the name, as text a title may be (store.CheckTitle) -- each run of
// spaces (line and paragraph separators among them), control characters
// and direction marks one space, and no more than a
// title may hold, cut where a character ends (cut) -- or "Untitled" if
// nothing is left of it to see. It is only proposed: the album is
// unpublished until its title has been looked at, since a folder's name can
// say more than its owner meant to show.
func Title(name string) string {
	name = strings.ToValidUTF8(name, "\uFFFD")
	var rs []rune
	space := false
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			space = true
			continue
		}
		if space && len(rs) > 0 {
			rs = append(rs, ' ')
		}
		space = false
		rs = append(rs, r)
	}
	t := strings.TrimRightFunc(string(cut(rs, store.MaxTitle)), unicode.IsSpace)
	if t == "." || t == string(filepath.Separator) || store.CheckTitle(t) != nil {
		return "Untitled"
	}
	return t
}

// zwj is the zero-width joiner, which joins emoji into one.
const zwj = '\u200d'

// cut is rs cut to at most n runes, and short of that where a cut would
// split what is seen as one character: never before a combining mark, a
// joiner, a variation selector, an emoji's skin tone or tag, or a Hangul
// syllable's vowel or final (as a Mac's file names hold them, decomposed);
// never after a joiner; never between the two halves of a flag. Not the
// whole of Unicode's rules for where characters end (UAX #29), which the
// standard library has not, but each way a folder's name is likely to be
// cut badly.
func cut(rs []rune, n int) []rune {
	if len(rs) <= n {
		return rs
	}
	i := n
	for i > 0 && !boundary(rs[:i], rs[i]) {
		i--
	}
	return rs[:i]
}

// boundary reports whether a character ends between before and next.
func boundary(before []rune, next rune) bool {
	last := before[len(before)-1]
	switch {
	case unicode.In(next, unicode.Mn, unicode.Me, unicode.Mc), next == zwj, last == zwj,
		'\U0001F3FB' <= next && next <= '\U0001F3FF', // skin tones
		'\U000E0020' <= next && next <= '\U000E007F', // tags
		'\u1160' <= next && next <= '\u11FF',         // Hangul vowels and finals
		'\uD7B0' <= next && next <= '\uD7FF':
		return false
	case regional(last) && regional(next):
		// Flags are pairs: next is the second half of one if an odd number
		// of halves run up to it.
		k := 0
		for j := len(before) - 1; j >= 0 && regional(before[j]); j-- {
			k++
		}
		return k%2 == 0
	}
	return true
}

// regional reports whether r is a regional indicator, half of a flag.
func regional(r rune) bool { return '\U0001F1E6' <= r && r <= '\U0001F1FF' }
