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
//
// What a photo's file says of it, and what the XMP file beside it does
// (its sidecar), is kept too (package metadata), and the photo's title and
// caption chosen from it (package caption). A
// sidecar is looked at each time, whether its photo is known or not: it is
// where Photos and Lightroom write a caption given to a photo since.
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
	"time"
	"unicode"

	"github.com/wisborg/shoebox/internal/caption"
	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/media"
	"github.com/wisborg/shoebox/internal/metadata"
	"github.com/wisborg/shoebox/internal/realpath"
	"github.com/wisborg/shoebox/internal/store"
	"github.com/wisborg/shoebox/internal/text"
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
	// contents: a Live Photo's video, a sidecar of no photo here. It is set
	// aside.
	NotPhoto
	// Sidecar is an XMP file read with the photo, or photos, it is of.
	Sidecar
	outcomes // how many there are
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
	case Sidecar:
		return "read with its photo"
	}
	return fmt.Sprintf("Outcome(%d)", int(o))
}

// Step is one file looked at, for showing progress: the Done'th of Total,
// named Name (its name in the folder).
type Step struct {
	Done, Total int
	// Left is how many of those to come may be photos, for telling how long
	// is left: not the XMP files, which are last and take no time.
	Left    int
	Name    string
	Outcome Outcome
	// Err is why it failed, or why it is not a photo.
	Err error
	// Metadata is why some of what a photo's file says of it could not be
	// got at, if any could not: the photo is imported all the same.
	Metadata error
}

// Photo is a photo found in the folder, and the name of its first file there.
type Photo struct{ ID, Name string }

// Summary is what an import did.
type Summary struct {
	// Album is the folder's album, as it is after the import, or none (ID
	// "") if it has none: no album is made of a folder until a photo is
	// put in it (Waiting). Unless Unread.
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
	Counts [outcomes]int
	// Described is how many photos Shoebox had already whose metadata was
	// read now, for the first time or anew, or whose sidecar was new or
	// changed.
	Described int
	// Public are the photos here already that are in a published album, and
	// whose title or caption anyone sees now and did not before.
	Public []Photo
	// Added is how many photos were put in the album now, new or known.
	Added int
	// Waiting is how many are still to be put there, though imported, as the
	// import was stopped before: the next puts them there.
	Waiting int
	// Folders is how many folders inside the folder were passed over.
	Folders int
}

// Folder imports the photos in the folder dir as an album, reporting each
// file to progress as it is done with. Files are taken in the order of
// their names, but for XMP files, which are last, as what became of one is
// known once the photos have been; and photos are put in the album in that
// order after those it holds already. A file whose name begins with a dot is passed over, unreported:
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
	var files, xmps []string
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.Name(), "."):
		case e.IsDir():
			sum.Folders++
		case e.Type()&fs.ModeSymlink != 0 && isDir(filepath.Join(abs, e.Name())):
			sum.Folders++
		case isXMP(abs, e.Name()):
			xmps = append(xmps, e.Name())
		default:
			files = append(files, e.Name())
		}
	}
	sum.Proposed = Title(filepath.Base(abs))
	of := map[string]*said{}        // by photo
	unreadable := map[string]bool{} // caption.Record's
	waiting := false                // to put photos in the album: said.waits
	in := map[string]bool{}         // the photos in the album before
	var ids []string                // the photos found, in order
	// However it ends, after what follows: whose text is public now and was
	// not. Not that of a photo new to Shoebox, which is shown with its text
	// as a whole.
	defer func() {
		for _, id := range ids {
			p := of[id]
			if p.waits && !in[id] {
				sum.Waiting++
			}
			if !p.isNew && (p.public || p.added && p.says && sum.Album.Published) {
				sum.Public = append(sum.Public, Photo{ID: id, Name: p.name})
			}
		}
	}()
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
	done := func(s Step) {
		sum.Counts[s.Outcome]++
		s.Done, s.Total = s.Done+1, len(files)+len(xmps)
		if progress != nil {
			progress(s)
		}
	}
	// The sidecars of the photos imported, and why each could not be read,
	// if it could not.
	read := map[string]error{}
	// The photos in the folder's album as the import began.
	if a, err := st.AlbumOf(ctx, abs); err == nil {
		photos, err := st.AlbumPhotos(ctx, a.ID)
		if err != nil {
			return sum, err
		}
		for _, id := range photos {
			in[id] = true
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return sum, err
	}
	folder := store.HashPath(abs)
	for i, name := range files {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		path := filepath.Join(abs, name)
		f, perr, err := file(ctx, st, lib, path)
		if f.id == "" {
			unreadable[store.HashPath(path)] = true
		}
		if err == nil && f.id != "" {
			var sidecars []caption.Sidecar
			unread := ""
			for _, sidecar := range sidecarsOf(name, xmps) {
				if err != nil {
					break
				}
				var s caption.Sidecar
				var changed bool
				s, changed, read[sidecar], err = keepSidecar(ctx, st, f.hash, filepath.Join(abs, sidecar))
				if read[sidecar] != nil {
					unread = store.HashPath(filepath.Join(abs, sidecar))
				} else {
					sidecars = append(sidecars, s)
				}
				f.described = f.described || changed
			}
			var m store.Metadata
			if err == nil {
				m, err = st.Metadata(ctx, f.hash)
			}
			if err != nil {
				return sum, fmt.Errorf("%s: %w", name, err)
			}
			found := caption.Of(m, folder, written(path), sidecars, beside(abs, name), unread)
			found.Path = store.HashPath(path)
			p := of[f.id]
			if p == nil {
				p = &said{Found: found, name: name}
				of[f.id] = p
				ids = append(ids, f.id)
				if !waiting {
					waiting, err = taken(ctx, st, f.id, in)
				}
				p.waits = waiting
				if err == nil && !waiting {
					err = p.put(ctx, st, &sum, abs, f.id)
				}
			} else {
				p.Found = caption.Later(p.Found, found)
			}
			p.isNew = p.isNew || f.outcome == New
		}
		if err != nil {
			return sum, fmt.Errorf("%s: %w", name, err)
		}
		if f.outcome == Known && f.described {
			sum.Described++
		}
		done(Step{Done: i, Left: len(files) - i - 1, Name: name, Outcome: f.outcome, Err: perr, Metadata: f.metadata})
	}
	// What the folder says of each photo, once all of it is found: several
	// files may be of one. A photo of an import stopped before has no text
	// until the next, not one that a sidecar not come to takes back.
	for _, id := range ids {
		p := of[id]
		d, err := caption.Record(ctx, st, id, p.Found, unreadable)
		if err != nil {
			return sum, fmt.Errorf("%s: %w", p.name, err)
		}
		p.public, p.says = d.Changed && d.Published, d.Texts != store.Texts{}
		if p.waits {
			if err := p.put(ctx, st, &sum, abs, id); err != nil {
				return sum, fmt.Errorf("%s: %w", p.name, err)
			}
			p.waits = false
		}
	}
	for i, name := range xmps {
		s := Step{Done: len(files) + i, Name: name, Outcome: Sidecar}
		if err, ok := read[name]; !ok {
			s.Outcome, s.Err = NotPhoto, errNoPhoto
		} else if err != nil {
			s.Outcome, s.Err = Failed, err
		}
		done(s)
	}
	return sum, nil
}

// errNoPhoto is an XMP file that is no imported photo's sidecar.
var errNoPhoto = errors.New("the sidecar of no photo imported from this folder")

// isXMP reports whether the file name in the folder dir is an XMP file, by
// its name, and is not a photo misnamed, by its contents: of a file that is
// none, media.Read reads only its first bytes.
func isXMP(dir, name string) bool {
	if !strings.EqualFold(filepath.Ext(name), ".xmp") {
		return false
	}
	_, err := media.Read(filepath.Join(dir, name))
	return err != nil
}

// sidecarsOf are which of a folder's XMP files are sidecars of the photo
// name, by their names: that of its name without its extension, as Photos
// and Lightroom name one (a.xmp), then that of its whole name, as darktable
// does (a.jpg.xmp), which is last, as the one kept latest (store.Metadata),
// for being of this photo alone. Both, as each may say what the other does
// not (caption.Later). The first is of each photo of that name (a.heic and a.jpg), as
// nothing says which it is of, and they are of one shot.
func sidecarsOf(name string, xmps []string) []string {
	var short, whole []string
	for _, x := range xmps {
		switch strings.TrimSuffix(x, filepath.Ext(x)) {
		case name:
			whole = append(whole, x)
		case strings.TrimSuffix(name, filepath.Ext(name)):
			short = append(short, x)
		}
	}
	return append(short, whole...)
}

// said is what a folder says of a photo.
type said struct {
	caption.Found
	name   string // of the first file of it found
	isNew  bool   // to Shoebox
	added  bool   // to the folder's album now
	waits  bool   // to be put there, until what the folder says is recorded (taken)
	says   bool   // it has a title or caption, as shown
	public bool   // they changed, and are in a published album
}

// taken reports whether the photo id has a title or caption that the folder
// may take back, and is not in its album, the photos of which are in. It
// waits to be put there, as the album may be published, until all the folder
// says of it is recorded; and so do the photos found after it, so that all
// are put there in their order.
func taken(ctx context.Context, st *store.Store, id string, in map[string]bool) (bool, error) {
	if in[id] {
		return false, nil
	}
	s, err := st.SaidOf(ctx, id)
	return s.Shown != store.Texts{}, err
}

// put puts the photo id in the album of the folder source.
func (p *said) put(ctx context.Context, st *store.Store, sum *Summary, source, id string) (err error) {
	if p.added, err = sum.put(ctx, st, source, id); p.added {
		sum.Added++
	}
	return err
}

// written is when the file at path was last written, for telling which of
// two was later; the zero time if that is not known.
func written(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// keepSidecar reads the XMP file at path, and keeps it as the sidecar of
// the file whose bytes' hash is fileHash; changed reports whether it is
// another than was kept. perr is why it could not be read; err is what
// stops the import. What was kept of one no longer there is kept still, as
// a caption is not to be lost with the file it came in. It is kept by its
// path, hashed.
func keepSidecar(ctx context.Context, st *store.Store, fileHash, path string) (s caption.Sidecar, changed bool, perr, err error) {
	b, perr := metadata.Sidecar(path)
	if perr != nil {
		return s, false, perr, nil
	}
	s = caption.Sidecar{Place: store.HashPath(path), Data: b, When: written(path)}
	changed, err = st.SetSidecar(ctx, fileHash, s.Place, b)
	return s, changed, nil, err
}

// beside are the places a sidecar of the photo name in the folder dir may be
// at (sidecarsOf, caption.Of): each spelling of its extension that isXMP
// takes, as a.xmp may be written anew where a.XMP was.
func beside(dir, name string) [][]string {
	var out [][]string
	for _, base := range []string{strings.TrimSuffix(name, filepath.Ext(name)), name} {
		var spellings []string
		for _, ext := range []string{".xmp", ".XMP", ".Xmp", ".xMP", ".XMp", ".xmP", ".XmP", ".xMp"} {
			spellings = append(spellings, store.HashPath(filepath.Join(dir, base+ext)))
		}
		out = append(out, spellings)
	}
	return out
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

// imported is what became of a file.
type imported struct {
	outcome Outcome
	id      string // its photo's; "" if it was not imported
	hash    string // its bytes' SHA-256, if it was
	// described is whether its own metadata was read now, and metadata why
	// some of it could not be got at.
	described bool
	metadata  error
}

// file imports the file at path. perr is why it was not imported (Failed,
// NotPhoto); err is what stops the import.
func file(ctx context.Context, st *store.Store, lib *library.Library, path string) (f imported, perr, err error) {
	b, perr := media.Read(path)
	switch {
	case errors.Is(perr, media.ErrNotPhoto):
		return imported{outcome: NotPhoto}, perr, nil
	case perr != nil:
		return imported{outcome: Failed}, perr, nil
	}
	sum := sha256.Sum256(b)
	f.hash = hex.EncodeToString(sum[:])
	f.id, err = st.PhotoOfFile(ctx, f.hash)
	switch {
	case err == nil:
		f.outcome = Known
		// Its own metadata is read if it was not when it was imported: by a
		// Shoebox that read none, or less, or one stopped before it was kept.
		at, err := st.MetadataVersion(ctx, f.hash)
		if err != nil || at >= metadata.Version {
			return f, nil, err
		}
		own, merr := gather(b)
		return f, nil, f.describe(ctx, st, own, merr)
	case !errors.Is(err, store.ErrNotFound):
		return imported{}, nil, err
	}
	r, perr := media.ProcessBytes(ctx, b)
	switch {
	case ctx.Err() != nil:
		return imported{}, nil, ctx.Err()
	case errors.Is(perr, media.ErrNotPhoto):
		return imported{outcome: NotPhoto}, perr, nil
	case perr != nil:
		return imported{outcome: Failed}, perr, nil
	}
	own, merr := gather(b)
	b = nil
	if f.id, f.outcome, err = keep(ctx, st, lib, r, f.hash); err != nil {
		return imported{}, nil, err
	}
	return f, nil, f.describe(ctx, st, own, merr)
}

// gather is the own metadata of the photo whose file's bytes are b, to be
// kept, and why some of it cannot be got at, now or in what is kept.
func gather(b []byte) (store.Metadata, error) {
	blocks, err := metadata.Of(b)
	_, rerr := metadata.Parse(blocks)
	m := store.Metadata{Version: metadata.Version}
	for _, b := range blocks {
		m.Blocks = append(m.Blocks, store.Block(b))
	}
	return m, errors.Join(err, rerr)
}

// describe keeps f's own metadata, and merr, why some of it could not be
// got at. After the photo is recorded, not with it: an import stopped in
// between leaves a file known to have had none read, which the next reads.
func (f *imported) describe(ctx context.Context, st *store.Store, own store.Metadata, merr error) error {
	f.described, f.metadata = true, merr
	return st.SetMetadata(ctx, f.hash, own)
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
// title may hold, cut where a character ends (text.Cut) -- or "Untitled" if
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
	t := strings.TrimRightFunc(string(text.Cut(rs, store.MaxTitle)), unicode.IsSpace)
	if t == "." || t == string(filepath.Separator) || store.CheckTitle(t) != nil {
		return "Untitled"
	}
	return t
}
