// Package caption makes a photo's title and caption, as they are shown, of
// what its files and their sidecars say of it (package metadata).
//
// What says what (decided with the user, 2026-12-28 and 29): those set by
// hand, always (Set). Else what the folders it was imported from say: each
// import of a folder takes the place of what that folder said before, so
// that text taken out there is gone; and of several folders, the one whose
// text changed last is taken, title and caption both. In a folder, a sidecar
// speaks for its photo's file, even one that says nothing, as a caption
// deleted in Photos is still in the file. A folder that says nothing and has
// no sidecar to say so is passed over, so that a copy without a caption does
// not cost one.
//
// It is not told from the files alone which text is the right one, and no
// more is tried: a rule that weighed every file and sidecar there had been
// had a deleted caption come back, or one be lost, in a new way each time
// it was mended. What this one gets wrong is set by hand.
package caption

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/metadata"
	"github.com/wisborg/shoebox/internal/store"
	"github.com/wisborg/shoebox/internal/text"
	"github.com/wisborg/shoebox/internal/xmp"
)

// Version numbers the way texts are made of what is stored: it is raised
// when that is changed, or what reads metadata is, so that every photo's are
// made again.
const Version = 1

// The most characters of each: a file may hold megabytes of either.
const (
	MaxTitle   = 200
	MaxCaption = 5000
)

// Sidecar is a sidecar found beside a photo's file, and when it was written.
type Sidecar struct {
	Place string
	Data  []byte
	When  time.Time
}

// Found is what one file of a photo says, as it is found in a folder.
type Found struct {
	store.Reading
	when time.Time
	// gone are the places a sidecar of its files in the folder may be at, and
	// where none that can be read is.
	gone []string
}

// Of is what a photo's file, whose stored metadata is m and which was
// written at when, says where it is found in folder with sidecars beside it;
// unread is the place of one more that could not be read, "" for none.
// beside are the places a sidecar of it may be at: of each name one may
// have, those of its spellings, any of which takes the place of the others.
func Of(m store.Metadata, folder string, when time.Time, sidecars []Sidecar, beside [][]string, unread string) Found {
	own := parse(m)
	f := Found{Reading: store.Reading{Folder: folder, Kind: store.FromFile, File: m.File, Texts: choose(own, own.Exif)}, when: when}
	if unread != "" {
		f.Kind, f.Place, f.Texts = store.Unread, unread, store.Texts{}
	}
	beside = slices.Clone(beside)
	for _, s := range sidecars {
		x, err := metadata.ParseSidecar(s.Data)
		if err != nil {
			continue
		}
		f = Later(f, Found{Reading: store.Reading{Folder: folder, Kind: store.FromSidecar, File: m.File, Place: s.Place, Texts: choose(metadata.Parsed{XMP: x}, own.Exif)}, when: s.When})
		beside = slices.DeleteFunc(beside, func(spellings []string) bool { return slices.Contains(spellings, s.Place) })
	}
	f.gone = slices.Concat(beside...)
	return f
}

// Later is which of two found in one folder, of one photo, speaks for the
// folder: a sidecar, before a file whose sidecar could not be read, before a
// file; of two sidecars or files, the one that says something, as an
// editor's sidecar may hold only its edits; and then the one written last,
// or b.
func Later(a, b Found) Found {
	rank := func(f Found) int {
		r := 2 * standing(f.Kind)
		if says(f.Texts) {
			r++
		}
		return r
	}
	gone := slices.Concat(a.gone, b.gone)
	if ra, rb := rank(a), rank(b); ra > rb || ra == rb && a.when.After(b.when) {
		b = a
	}
	b.gone = gone
	return b
}

// standing orders the kinds of reading by which stands in a folder.
func standing(kind string) int {
	return slices.Index([]string{store.FromFile, store.Unread, store.FromSidecar}, kind)
}

func says(t store.Texts) bool { return t != store.Texts{} }

// Record keeps what a folder says of the photo id, found as it was
// imported, in place of what it said before. unread has the hashed
// paths of the files there that were read as no photo, whatever they are.
func Record(ctx context.Context, st *store.Store, id string, found Found, unread map[string]bool) (store.Described, error) {
	return st.Describe(ctx, id, Version, func(said *store.Said, files func() ([]store.Metadata, error)) (store.Texts, error) {
		if err := remake(said, files); err != nil {
			return store.Texts{}, err
		}
		r := found.Reading
		r.Changed = 1
		for _, o := range said.Readings {
			r.Changed = max(r.Changed, o.Changed+1)
		}
		i := slices.IndexFunc(said.Readings, func(o store.Reading) bool { return o.Folder == r.Folder })
		if i < 0 {
			said.Readings = append(said.Readings, r)
			return shown(said), nil
		}
		o := said.Readings[i]
		// What a sidecar gone, or no longer to be read, last said stands: a
		// caption is not to be lost with the file it came in, and the photo's
		// file may say what it took back. But another sidecar that says
		// something takes its place.
		if slices.Contains(found.gone, o.Place) && (standing(r.Kind) < standing(o.Kind) || r.Kind == o.Kind && !says(r.Texts)) {
			return shown(said), nil
		}
		// Where only a copy of the photo is found, with no sidecar to be read,
		// and the file that had one is there but cannot be read as a photo, all is left as it was until it can
		// be, or is gone: the copy may say what was taken back. What the
		// sidecar says by now is not looked at, as it may be another photo's.
		if r.Kind != store.FromSidecar && o.Kind != store.FromFile && unread[o.Path] {
			return shown(said), nil
		}
		// New only if it says other than it did: not when an editor writes
		// its edits in the same file.
		if r.Texts.Same(o.Texts) && (says(r.Texts) || r.Kind == o.Kind) {
			r.Changed = o.Changed
		}
		said.Readings[i] = r
		return shown(said), nil
	})
}

// Remake makes the texts of the photo id again, if they were not made as
// Version has it.
func Remake(ctx context.Context, st *store.Store, id string) (store.Described, error) {
	return st.Describe(ctx, id, Version, func(said *store.Said, files func() ([]store.Metadata, error)) (store.Texts, error) {
		if err := remake(said, files); err != nil {
			return store.Texts{}, err
		}
		return shown(said), nil
	})
}

// Set sets the title and the caption of the photo id by hand, each nil to
// leave it as it is and "" to have none; or, if reset, has both be what its
// folders say again, before it does.
func Set(ctx context.Context, st *store.Store, id string, title, caption *string, reset bool) (store.Described, error) {
	for _, t := range []struct {
		what  string
		text  **string
		clean func(string) string
		most  int
	}{{"title", &title, text.Line, MaxTitle}, {"caption", &caption, text.Clean, MaxCaption}} {
		if *t.text == nil {
			continue
		}
		if !utf8.ValidString(**t.text) {
			return store.Described{}, errors.New("a " + t.what + " must be UTF-8")
		}
		s := t.clean(**t.text)
		if n := utf8.RuneCountInString(s); n > t.most {
			return store.Described{}, fmt.Errorf("a %s has at most %d characters, not %d", t.what, t.most, n)
		}
		*t.text = &s
	}
	return st.Describe(ctx, id, Version, func(said *store.Said, files func() ([]store.Metadata, error)) (store.Texts, error) {
		if err := remake(said, files); err != nil {
			return store.Texts{}, err
		}
		if reset {
			said.Title, said.Caption = nil, nil
		}
		if title != nil {
			said.Title = title
		}
		if caption != nil {
			said.Caption = caption
		}
		return shown(said), nil
	})
}

// shown is what is shown of all that is said.
func shown(said *store.Said) store.Texts {
	var t store.Texts
	newest := -1
	for _, r := range said.Readings {
		if (says(r.Texts) || r.Kind == store.FromSidecar) && r.Changed > newest {
			t, newest = r.Texts, r.Changed
		}
	}
	if said.Title != nil {
		t.Title = *said.Title
	}
	if said.Caption != nil {
		t.Caption = *said.Caption
	}
	return t
}

// remake makes the texts of each reading again of what is stored, if they
// were not made as Version has it. One whose sidecar is no longer stored,
// or no longer read, keeps what it has.
func remake(said *store.Said, files func() ([]store.Metadata, error)) error {
	if said.Version >= Version || len(said.Readings) == 0 {
		return nil
	}
	ms, err := files()
	if err != nil {
		return err
	}
	for i := range said.Readings {
		r := &said.Readings[i]
		k := slices.IndexFunc(ms, func(m store.Metadata) bool { return m.File == r.File })
		if k < 0 {
			continue
		}
		own := parse(ms[k])
		switch r.Kind {
		case store.FromFile:
			r.Texts = choose(own, own.Exif)
		case store.FromSidecar:
			for _, s := range ms[k].Sidecars {
				if x, err := metadata.ParseSidecar(s.Data); err == nil && s.Place == r.Place {
					r.Texts = choose(metadata.Parsed{XMP: x}, own.Exif)
				}
			}
		}
	}
	return nil
}

// parse reads a file's own metadata: what of it cannot be read, an import
// said.
func parse(m store.Metadata) metadata.Parsed {
	blocks := make([]metadata.Block, len(m.Blocks))
	for i, b := range m.Blocks {
		blocks[i] = metadata.Block(b)
	}
	own, _ := metadata.Parse(blocks)
	return own
}

// choose takes the title and the caption of one source, each from the first
// place that has one: XMP, which editors write last, then IPTC, then EXIF,
// where cameras write too. camera is the EXIF of the photo's file. A
// UserComment is not looked at: phones write their settings there. A caption
// that is the title again is not shown; the XPComment may be, as Windows
// writes a photo's title in each place there is for either, but its comments
// in that one. No other: one that differs is from before the last edit.
func choose(m metadata.Parsed, camera *exif.Metadata) store.Texts {
	var titles, captions []string
	var comment string
	if x := m.XMP; x != nil {
		titles = append(titles, inDefault(x.Title))
		captions = append(captions, inDefault(x.Description))
	}
	if i := m.IPTC; i != nil {
		titles = append(titles, i.ObjectName)
		captions = append(captions, i.Caption)
	}
	if e := m.Exif; e != nil {
		titles = append(titles, e.XPTitle)
		captions = append(captions, e.ImageDescription, e.XPComment)
		comment = e.XPComment
	}
	// A headline is a title of a sort: of a photo with none.
	if m.XMP != nil {
		titles = append(titles, m.XMP.Headline)
	}
	if m.IPTC != nil {
		titles = append(titles, m.IPTC.Headline)
	}
	var s store.Texts
	for _, t := range titles {
		if t = text.Line(t); t != "" && !cameras(t, camera) {
			s.Title = text.Shorten(t, MaxTitle)
			break
		}
	}
	for _, c := range captions {
		if c = text.Clean(c); c == "" || cameras(c, camera) || names(c, camera) {
			continue
		}
		if text.Same(text.Line(c), s.Title) {
			c = text.Clean(comment)
			if text.Same(text.Line(c), s.Title) || cameras(c, camera) || names(c, camera) {
				break
			}
		}
		s.Caption = text.Shorten(c, MaxCaption)
		break
	}
	return s
}

// inDefault is the text of a list of one text in several languages that is
// for anyone: the one said to be the default, or of no language, or the
// first.
func inDefault(l []xmp.LangText) string {
	for _, lang := range []string{"x-default", ""} {
		for _, t := range l {
			if strings.EqualFold(t.Lang, lang) {
				return t.Text
			}
		}
	}
	if len(l) > 0 {
		return l[0].Text
	}
	return ""
}

// byCameras are what cameras and phones write as a photo's description,
// each of every photo they take: no one's caption, and what a photo was
// taken with, which is hidden.
var byCameras = []string{
	"casio digital camera", "dcf 1.0", "dcim", "digital camera", "digital image", "exif_jpeg_420", "exif_jpeg_picture",
	"kodak digital still camera", "konica digital camera", "konica minolta digital camera", "minolta digital camera",
	"nikon digital camera", "olympus digital camera", "ricoh digital camera", "samsung digital camera", "sony digital camera", "sony dsc",
}

// words are others, that a person may write too: a camera's only as they
// are here, in small letters, and in the ImageDescription.
var words = []string{"btf", "cof", "dav", "default", "edf", "fbt", "hdr", "jpeg", "mde", "oznor", "ptr", "qrf", "rbt", "rhdr", "sdr"}

// cameras reports whether c is a camera's text, not a person's: one of
// byCameras, or where the camera keeps the photo, as drones and action
// cameras write, in a folder that names them (DCIM\100GOPRO\...); or, where
// it is the ImageDescription of the photo's file, the one place cameras
// write, or a copy of that, one of words, or the camera's name (names). Of
// titles too: cameras write none, but programs copy the ImageDescription
// there.
func cameras(c string, camera *exif.Metadata) bool {
	t := folded(c)
	if slices.Contains(byCameras, t) || strings.HasPrefix(t, `dcim\`) || strings.HasPrefix(t, "dcim/") {
		return true
	}
	if camera == nil || t != folded(text.Clean(camera.ImageDescription)) {
		return false
	}
	return slices.Contains(words, strings.TrimSpace(c)) || names(c, camera)
}

// names reports whether c is no more than the name of the camera, its model
// with or without its make: as a caption, what the photo was taken with,
// which is hidden, whoever wrote it. Not its make alone: that is a caption
// too ("Apple").
func names(c string, camera *exif.Metadata) bool {
	t := folded(c)
	return camera != nil && t != "" && (t == folded(camera.Model) || t == folded(camera.Make, camera.Model))
}

// folded is the words of s, in small letters, a space between each.
func folded(s ...string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.Join(s, " ")), " "))
}
