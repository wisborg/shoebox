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
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/media"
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
	Album store.Album
	// Made is whether the album was made now, not found from an import of
	// the folder before.
	Made bool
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
func Folder(ctx context.Context, st *store.Store, lib *library.Library, dir string, progress func(Step)) (Summary, error) {
	var sum Summary
	abs, err := filepath.Abs(dir)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return sum, err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return sum, err
	}
	var files []string
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.Name(), "."):
		case e.IsDir():
			sum.Folders++
		default:
			files = append(files, e.Name())
		}
	}
	if sum.Album, sum.Made, err = st.AlbumFor(ctx, abs, library.NewID(), Title(filepath.Base(abs))); err != nil {
		return sum, err
	}
	for i, name := range files {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		o, added, perr, err := file(ctx, st, lib, sum.Album.ID, filepath.Join(abs, name))
		if err != nil {
			return sum, fmt.Errorf("%s: %w", name, err)
		}
		sum.Counts[o]++
		if added {
			sum.Added++
		}
		if progress != nil {
			progress(Step{Done: i + 1, Total: len(files), Name: name, Outcome: o, Err: perr})
		}
	}
	sum.Album, err = st.Album(ctx, sum.Album.ID)
	return sum, err
}

// file imports the file at path into the album albumID. perr is why the
// photo was not imported (Failed, NotPhoto); err is what stops the import.
func file(ctx context.Context, st *store.Store, lib *library.Library, albumID, path string) (o Outcome, added bool, perr, err error) {
	b, perr := media.Read(path)
	switch {
	case errors.Is(perr, media.ErrNotPhoto):
		return NotPhoto, false, perr, nil
	case perr != nil:
		return Failed, false, perr, nil
	}
	sum := sha256.Sum256(b)
	fileHash := hex.EncodeToString(sum[:])
	id, err := st.PhotoOfFile(ctx, fileHash)
	switch {
	case err == nil:
		o = Known
	case !errors.Is(err, store.ErrNotFound):
		return 0, false, nil, err
	default:
		r, perr := media.ProcessBytes(ctx, b)
		b = nil
		switch {
		case ctx.Err() != nil:
			return 0, false, nil, ctx.Err()
		case errors.Is(perr, media.ErrNotPhoto):
			return NotPhoto, false, perr, nil
		case perr != nil:
			return Failed, false, perr, nil
		}
		if id, o, err = keep(ctx, st, lib, r, fileHash); err != nil {
			return 0, false, nil, err
		}
	}
	added, err = st.AddToAlbum(ctx, albumID, id)
	return o, added, nil, err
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
// spaces and control characters one space, and no more than a title may
// hold -- or "Untitled" if nothing is left of it. It is only proposed: the
// album is unpublished until its title has been looked at, since a folder's
// name can say more than its owner meant to show.
func Title(name string) string {
	name = strings.ToValidUTF8(name, "�")
	var b strings.Builder
	space := false
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	t := b.String()
	if utf8.RuneCountInString(t) > store.MaxTitle {
		t = string([]rune(t)[:store.MaxTitle])
		t = strings.TrimRightFunc(t, unicode.IsSpace)
	}
	if t == "" || t == "." || t == string(filepath.Separator) {
		return "Untitled"
	}
	return t
}
