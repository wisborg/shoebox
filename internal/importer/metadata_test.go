package importer

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wisborg/shoebox/internal/caption"
	"github.com/wisborg/shoebox/internal/metadata"
	"github.com/wisborg/shoebox/internal/store"
)

func hashOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// withSegment is the JPEG b with a segment after its SOI.
func withSegment(b []byte, marker byte, data string) []byte {
	seg := binary.BigEndian.AppendUint16([]byte{0xff, marker}, uint16(len(data)+2))
	return slices.Concat(b[:2], seg, []byte(data), b[2:])
}

// sidecar is an XMP file of the title title.
func sidecar(title string) []byte {
	return []byte(`<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">` +
		`<rdf:Description xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/" photoshop:Headline="` + title + `"/></rdf:RDF></x:xmpmeta>`)
}

// exifBlock is what is kept of a JPEG of tiff alone.
var exifBlock = []store.Block{{Kind: "jpeg:app1", N: 0, Data: []byte("Exif\x00\x00" + tiff)}}

const tiff = "II*\x00\x08\x00\x00\x00\x00\x00\x00\x00\x00\x00"

func TestFolderKeepsMetadata(t *testing.T) {
	st, lib, _ := setUp(t)
	ctx := t.Context()
	dir := t.TempDir()
	a := withSegment(photo(t, 1), 0xe1, "Exif\x00\x00"+tiff)
	b, c := photo(t, 2), photo(t, 3)
	// Two IPTC resources that differ: neither is read, and it is said.
	for _, n := range []string{"1", "2"} {
		c = withSegment(withSegment(c, 0xed, "Photoshop 3.0\x008BIM\x04\x04\x00\x00\x00\x00\x00\x06\x1c\x02\x78\x00\x01"+n), 0xe0, "JFIF\x00")
	}
	write(t, filepath.Join(dir, "a.jpg"), a)
	write(t, filepath.Join(dir, "a.XMP"), sidecar("one"))
	write(t, filepath.Join(dir, "b.jpg"), b)
	write(t, filepath.Join(dir, "b.jpg.xmp"), sidecar("b's own"))
	write(t, filepath.Join(dir, "b.xmp"), sidecar("of any b"))
	write(t, filepath.Join(dir, "c.jpg"), c)
	write(t, filepath.Join(dir, "c.xmp"), []byte("not XMP"))
	write(t, filepath.Join(dir, "d.mov"), []byte("a video"))
	write(t, filepath.Join(dir, "d.xmp"), sidecar("a video's"))

	run := func() (Summary, []Step) {
		t.Helper()
		var steps []Step
		sum, err := Folder(ctx, st, lib, dir, func(s Step) { steps = append(steps, s) })
		if err != nil {
			t.Fatal(err)
		}
		return sum, steps
	}
	kept := func(file []byte, want store.Metadata) {
		t.Helper()
		got, err := st.Metadata(ctx, hashOf(file))
		got.File = ""
		for i := range got.Sidecars {
			got.Sidecars[i].Place = ""
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("kept %+v, %v; want %+v", got, err, want)
		}
	}

	sum, steps := run()
	want := []struct {
		name string
		o    Outcome
	}{{"a.jpg", New}, {"b.jpg", New}, {"c.jpg", New}, {"d.mov", NotPhoto},
		{"a.XMP", Sidecar}, {"b.jpg.xmp", Sidecar}, {"b.xmp", Sidecar}, {"c.xmp", Failed}, {"d.xmp", NotPhoto}}
	if len(steps) != len(want) {
		t.Fatalf("%d steps, want %d: %+v", len(steps), len(want), steps)
	}
	for i, s := range steps {
		if s.Name != want[i].name || s.Outcome != want[i].o || s.Done != i+1 || s.Total != len(want) || s.Left != max(0, 3-i) ||
			(s.Err != nil) != (s.Outcome == Failed || s.Outcome == NotPhoto) || (s.Metadata != nil) != (s.Name == "c.jpg") {
			t.Errorf("step %d: %+v, want %+v", i, s, want[i])
		}
	}
	if !errors.Is(steps[8].Err, errNoPhoto) {
		t.Errorf("d.xmp: %v", steps[8].Err)
	}
	if sum.Counts != [outcomes]int{New: 3, NotPhoto: 2, Sidecar: 3, Failed: 1} || sum.Described != 0 || sum.Album.Photos != 3 {
		t.Errorf("%+v", sum)
	}
	v := metadata.Version
	kept(a, store.Metadata{Version: v, Blocks: exifBlock, Sidecars: []store.Sidecar{{Data: sidecar("one")}}})
	kept(b, store.Metadata{Version: v, Sidecars: []store.Sidecar{{Data: sidecar("of any b")}, {Data: sidecar("b's own")}}})
	// What could not be read is kept: it may be yet.
	if m, err := st.Metadata(ctx, hashOf(c)); err != nil || m.Version != v || len(m.Blocks) != 2 || m.Blocks[0].Kind != "jpeg:app13" || m.Blocks[1].N != 3 {
		t.Errorf("c: %+v, %v", m, err)
	}

	// Nothing changed: nothing read anew.
	if sum, _ := run(); sum.Described != 0 || sum.Counts[Known] != 3 || sum.Counts[Sidecar] != 3 {
		t.Errorf("again: %+v", sum)
	}

	// A sidecar changed is kept in place of the old; one broken, or gone,
	// leaves what was kept.
	write(t, filepath.Join(dir, "a.XMP"), sidecar("two"))
	write(t, filepath.Join(dir, "b.jpg.xmp"), []byte("broken"))
	if sum, _ := run(); sum.Described != 1 {
		t.Errorf("a changed sidecar: %+v", sum)
	}
	kept(a, store.Metadata{Version: v, Blocks: exifBlock, Sidecars: []store.Sidecar{{Data: sidecar("two")}}})
	kept(b, store.Metadata{Version: v, Sidecars: []store.Sidecar{{Data: sidecar("of any b")}, {Data: sidecar("b's own")}}})
	if err := os.Remove(filepath.Join(dir, "a.XMP")); err != nil {
		t.Fatal(err)
	}
	if sum, _ := run(); sum.Described != 0 {
		t.Errorf("a sidecar gone: %+v", sum)
	}
	kept(a, store.Metadata{Version: v, Blocks: exifBlock, Sidecars: []store.Sidecar{{Data: sidecar("two")}}})
}

// The same bytes twice in a folder, and in another folder, each with a
// sidecar of its own: all are kept, and importing again changes nothing.
func TestFolderKeepsEachSidecar(t *testing.T) {
	st, lib, _ := setUp(t)
	ctx := t.Context()
	one, two := t.TempDir(), t.TempDir()
	a := photo(t, 1)
	write(t, filepath.Join(one, "a.jpg"), a)
	write(t, filepath.Join(one, "a.xmp"), sidecar("a"))
	write(t, filepath.Join(one, "b.jpg"), a)
	write(t, filepath.Join(one, "b.xmp"), sidecar("b"))
	write(t, filepath.Join(two, "a.jpg"), a)
	write(t, filepath.Join(two, "a.xmp"), sidecar("two"))
	for i, c := range []struct {
		dir       string
		described int
	}{{one, 1}, {two, 1}, {one, 0}, {two, 0}} {
		if sum, err := Folder(ctx, st, lib, c.dir, nil); err != nil || sum.Described != c.described {
			t.Errorf("import %d: %+v, %v; want %d described", i, sum, err, c.described)
		}
	}
	m, err := st.Metadata(ctx, hashOf(a))
	var got [][]byte
	for _, s := range m.Sidecars {
		got = append(got, s.Data)
	}
	if err != nil || !reflect.DeepEqual(got, [][]byte{sidecar("a"), sidecar("b"), sidecar("two")}) {
		t.Errorf("%q, %v", got, err)
	}
}

// A photo recorded with none of its metadata read, as by the first version
// or an import stopped just after, has it read when it is imported again.
func TestFolderReadsMetadataOfPhotosKnown(t *testing.T) {
	st, lib, _ := setUp(t)
	ctx := t.Context()
	dir := t.TempDir()
	a := withSegment(photo(t, 1), 0xe1, "Exif\x00\x00"+tiff)
	write(t, filepath.Join(dir, "a.jpg"), a)
	if _, _, err := st.AddPhoto(ctx, store.Photo{ID: "p", Width: 1, Height: 1, PixelHash: "x", ThumbHash: []byte{1}, Space: "sRGB",
		Renditions: []store.Size{{Width: 1, Height: 1}}}, hashOf(a)); err != nil {
		t.Fatal(err)
	}
	for _, described := range []int{1, 0} {
		sum, err := Folder(ctx, st, lib, dir, nil)
		if err != nil || sum.Counts != [outcomes]int{Known: 1} || sum.Described != described {
			t.Errorf("%+v, %v; want %d described", sum, err, described)
		}
	}
	if m, err := st.Metadata(ctx, hashOf(a)); err != nil || m.Version != metadata.Version || !reflect.DeepEqual(m.Blocks, exifBlock) {
		t.Errorf("%+v, %v", m, err)
	}
}

// A photo is one by its contents, though it is named as a sidecar is.
func TestFolderOfAPhotoNamedXMP(t *testing.T) {
	st, lib, _ := setUp(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.xmp"), photo(t, 1))
	write(t, filepath.Join(dir, "a.jpg"), photo(t, 2))
	sum, err := Folder(t.Context(), st, lib, dir, nil)
	if err != nil || sum.Counts != [outcomes]int{New: 2} || sum.Album.Photos != 2 {
		t.Errorf("%+v, %v", sum, err)
	}
}

// xap begins the APP1 segment of an XMP packet.
const xap = "http://ns.adobe.com/xap/1.0/\x00"

// A photo's title is chosen as it is imported, and again as it changes: of
// its sidecar, and one taken out of that does not come back.
func TestFolderChoosesCaptions(t *testing.T) {
	st, lib, _ := setUp(t)
	ctx := t.Context()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.jpg"), withSegment(photo(t, 1), 0xe1, xap+string(sidecar("in the file"))))
	for i, c := range []struct{ sidecar, want string }{{"", "in the file"}, {"beside it", "beside it"}, {"changed", "changed"}, {" ", ""}} {
		if c.sidecar != "" {
			write(t, filepath.Join(dir, "a.xmp"), sidecar(c.sidecar))
		}
		sum, err := Folder(ctx, st, lib, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		shown, err := st.AlbumShown(ctx, sum.Album.ID)
		if err != nil || len(shown) != 1 || shown[0].Title != c.want {
			t.Errorf("import %d: %+v, %v; want %q", i, shown, err, c.want)
		}
	}
	// A copy in another folder that says something: it is the last to.
	other := t.TempDir()
	write(t, filepath.Join(other, "c.jpg"), withSegment(photo(t, 1), 0xe1, xap+string(sidecar("a copy's"))))
	sum, err := Folder(ctx, st, lib, other, nil)
	if err != nil {
		t.Fatal(err)
	}
	if shown, err := st.AlbumShown(ctx, sum.Album.ID); err != nil || len(shown) != 1 || shown[0].Title != "a copy's" {
		t.Errorf("of a copy: %+v, %v", shown, err)
	}
}

// What an import makes anyone see that they did not, of photos that were
// here, is said, each photo once.
func TestFolderSaysWhatIsPublic(t *testing.T) {
	st, lib, _ := setUp(t)
	ctx := t.Context()
	private, public := t.TempDir(), t.TempDir()
	of := func(seed int, title string) []byte {
		return withSegment(photo(t, seed), 0xe1, xap+string(sidecar(title)))
	}
	names := func(photos []Photo) (names []string) {
		for _, p := range photos {
			if _, err := st.SaidOf(ctx, p.ID); err != nil {
				t.Errorf("%+v: %v", p, err)
			}
			names = append(names, p.Name)
		}
		return names
	}
	run := func(dir string, want ...string) string {
		t.Helper()
		sum, err := Folder(ctx, st, lib, dir, nil)
		if err != nil || !slices.Equal(names(sum.Public), want) {
			t.Errorf("public %q, %v; want %q", sum.Public, err, want)
		}
		return sum.Album.ID
	}
	write(t, filepath.Join(public, "a.jpg"), of(1, "a"))
	id := run(public)
	if err := st.SetPublished(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	run(public)
	// New to Shoebox: public with its title, as a whole.
	write(t, filepath.Join(public, "b.jpg"), of(2, "b"))
	run(public)
	// Another folder's, unpublished, twice of a photo that is public.
	write(t, filepath.Join(private, "a.jpg"), of(1, "private"))
	write(t, filepath.Join(private, "a2.jpg"), of(1, "private too"))
	write(t, filepath.Join(private, "c.jpg"), of(3, "a note"))
	write(t, filepath.Join(private, "d.jpg"), of(4, " "))
	run(private, "a.jpg")
	run(private)
	// Photos of that folder in the public one, with what it says of them.
	write(t, filepath.Join(public, "c.jpg"), photo(t, 3))
	write(t, filepath.Join(public, "d.jpg"), photo(t, 4))
	run(public, "c.jpg")
	run(public)
	// A folder no one sees changes nothing by holding what they do.
	third := t.TempDir()
	write(t, filepath.Join(third, "a.jpg"), photo(t, 1))
	run(third)
	// One stopped has put none there that has text of another's.
	write(t, filepath.Join(private, "g.jpg"), of(7, "a note"))
	run(private)
	write(t, filepath.Join(public, "g.jpg"), photo(t, 7))
	stopped, stop := context.WithCancel(ctx)
	sum, err := Folder(stopped, st, lib, public, func(s Step) {
		if s.Name == "g.jpg" {
			stop()
		}
	})
	if !errors.Is(err, context.Canceled) || len(sum.Public) != 0 || sum.Added != 0 {
		t.Errorf("stopped: %+v, %v", sum, err)
	}
	run(public, "g.jpg")
	run(public)
	// And one whose title is taken away.
	write(t, filepath.Join(private, "c.jpg"), of(3, " "))
	run(private, "c.jpg")
	// Not what no one sees; nor a photo new now, though it is there twice.
	write(t, filepath.Join(private, "e.jpg"), of(5, "e"))
	run(private)
	write(t, filepath.Join(private, "e.jpg"), of(5, "e again"))
	run(private)
	write(t, filepath.Join(public, "f.jpg"), of(6, "f"))
	write(t, filepath.Join(public, "f2.jpg"), of(6, "f too"))
	run(public)
}

// What a folder takes back is not shown in its album while the rest of it is
// imported, nor if that is stopped.
func TestFolderTakesBackBeforeItShows(t *testing.T) {
	st, lib, _ := setUp(t)
	ctx := t.Context()
	private, public := t.TempDir(), t.TempDir()
	write(t, filepath.Join(public, "0.jpg"), photo(t, 1))
	sum, err := Folder(ctx, st, lib, public, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPublished(ctx, sum.Album.ID, true); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(private, "a.jpg"), photo(t, 2))
	write(t, filepath.Join(private, "a.xmp"), sidecar("a note"))
	if _, err := Folder(ctx, st, lib, private, nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(public, "a.jpg"), photo(t, 2))
	write(t, filepath.Join(public, "a.xmp"), sidecar(" "))
	write(t, filepath.Join(public, "b.jpg"), photo(t, 3))
	stopped, stop := context.WithCancel(ctx)
	sum, err = Folder(stopped, st, lib, public, func(s Step) {
		if s.Name == "a.jpg" {
			stop()
		}
	})
	if !errors.Is(err, context.Canceled) || len(sum.Public) != 0 || sum.Added != 0 || sum.Waiting != 1 {
		t.Errorf("%+v, %v", sum, err)
	}
	// So too if it was stopped between recording what the folder said, then
	// nothing, and putting it there.
	id, err := st.PhotoOfFile(ctx, hashOf(photo(t, 2)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := caption.Record(ctx, st, id, caption.Of(store.Metadata{}, store.HashPath(canonical(public)), time.Time{}, nil, nil, ""), nil); err != nil {
		t.Fatal(err)
	}
	stopped, stop = context.WithCancel(ctx)
	if sum, err = Folder(stopped, st, lib, public, func(s Step) {
		if s.Name == "a.jpg" {
			stop()
		}
	}); !errors.Is(err, context.Canceled) || sum.Added != 0 {
		t.Errorf("%+v, %v", sum, err)
	}
	shown, err := st.AlbumShown(ctx, sum.Album.ID)
	if err != nil || len(shown) != 1 {
		t.Errorf("%+v, %v", shown, err)
	}
	// Once it is not, all are there in their order, with what it says.
	if sum, err = Folder(ctx, st, lib, public, nil); err != nil || sum.Added != 2 || sum.Waiting != 0 || len(sum.Public) != 0 {
		t.Errorf("%+v, %v", sum, err)
	}
	ids, err := st.AlbumPhotos(ctx, sum.Album.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, seed := range []int{1, 2, 3} {
		if id, err := st.PhotoOfFile(ctx, hashOf(photo(t, seed))); err != nil || len(ids) != 3 || ids[i] != id {
			t.Errorf("%d: %s, %v; album %q", i, id, err, ids)
		}
	}
	if said, err := st.SaidOf(ctx, ids[1]); err != nil || said.Shown != (store.Texts{}) {
		t.Errorf("%+v, %v", said, err)
	}
	// Nor is what one file says shown, of a photo that had no text, before
	// another's sidecar can take it back.
	write(t, filepath.Join(private, "c.jpg"), photo(t, 4))
	if _, err := Folder(ctx, st, lib, private, nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(public, "c.jpg"), withSegment(photo(t, 4), 0xe1, xap+string(sidecar("taken back"))))
	write(t, filepath.Join(public, "d.jpg"), withSegment(photo(t, 4), 0xe1, xap+string(sidecar(" "))))
	write(t, filepath.Join(public, "d.xmp"), sidecar(" "))
	stopped, stop = context.WithCancel(ctx)
	sum, err = Folder(stopped, st, lib, public, func(s Step) {
		if s.Name == "c.jpg" {
			stop()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if shown, err := st.AlbumShown(ctx, sum.Album.ID); err != nil || len(shown) != 4 || shown[3].Title != "" {
		t.Errorf("%+v, %v", shown, err)
	}
	// A photo public already, whose text the first file of another folder
	// changes, is said to be changed.
	if _, err := Folder(ctx, st, lib, public, nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(public, "a.xmp"), sidecar("a"))
	if _, err := Folder(ctx, st, lib, public, nil); err != nil {
		t.Fatal(err)
	}
	// One that has text of this folder has nothing to wait for, nor what is
	// after it.
	write(t, filepath.Join(public, "e.jpg"), photo(t, 5))
	stopped, stop = context.WithCancel(ctx)
	sum, err = Folder(stopped, st, lib, public, func(s Step) {
		if s.Name == "e.jpg" {
			stop()
		}
	})
	if !errors.Is(err, context.Canceled) || sum.Added != 1 {
		t.Errorf("%+v, %v", sum, err)
	}
	other := t.TempDir()
	write(t, filepath.Join(other, "a.jpg"), photo(t, 2))
	write(t, filepath.Join(other, "a.xmp"), sidecar("b"))
	if sum, err := Folder(ctx, st, lib, other, nil); err != nil || len(sum.Public) != 1 || sum.Public[0].Name != "a.jpg" {
		t.Errorf("%+v, %v", sum, err)
	}
	// Those in the album already are not said to wait, though they are after
	// one that does.
	write(t, filepath.Join(private, "f.jpg"), photo(t, 6))
	write(t, filepath.Join(private, "f.xmp"), sidecar("f"))
	if _, err := Folder(ctx, st, lib, private, nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(public, "00.jpg"), photo(t, 6))
	stopped, stop = context.WithCancel(ctx)
	if sum, err := Folder(stopped, st, lib, public, func(s Step) {
		if s.Name == "a.jpg" {
			stop()
		}
	}); !errors.Is(err, context.Canceled) || sum.Waiting != 1 {
		t.Errorf("%+v, %v", sum, err)
	}
}

// What a photo's files say, as they are replaced, copied, and found with
// sidecars that cannot be read or say nothing.
func TestFolderChoosesTheFilesText(t *testing.T) {
	st, lib, _ := setUp(t)
	ctx := t.Context()
	a, b := t.TempDir(), t.TempDir()
	of := func(seed int, title string) []byte {
		return withSegment(photo(t, seed), 0xe1, xap+string(sidecar(title)))
	}
	title := func(dir, name, want string) {
		t.Helper()
		if _, err := Folder(ctx, st, lib, dir, nil); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		id, err := st.PhotoOfFile(ctx, hashOf(b))
		if err != nil {
			t.Fatal(err)
		}
		albums, err := st.Albums(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, al := range albums {
			if pl, err := st.PhotoIn(ctx, al.ID, id); err == nil {
				if pl.Photo.Title != want {
					t.Errorf("title %q, want %q", pl.Photo.Title, want)
				}
				return
			}
		}
		t.Error("in no album")
	}
	// A copy with none elsewhere costs nothing; one in its place does.
	write(t, filepath.Join(a, "a.jpg"), of(1, "one"))
	title(a, "a.jpg", "one")
	write(t, filepath.Join(b, "a.jpg"), of(1, " "))
	title(b, "a.jpg", "one")
	write(t, filepath.Join(a, "a.jpg"), of(1, " "))
	title(a, "a.jpg", "")
	write(t, filepath.Join(a, "a.jpg"), of(1, "one"))
	title(a, "a.jpg", "one")

	// Nor does it stay when its number is another photo's, and it is found
	// without at the next.
	write(t, filepath.Join(a, "a.jpg"), of(2, "two"))
	write(t, filepath.Join(a, "c.jpg"), of(1, " "))
	title(a, "c.jpg", "")

	// A sidecar that cannot be read: nothing, until one can be.
	write(t, filepath.Join(a, "d.jpg"), of(3, "taken back"))
	write(t, filepath.Join(a, "d.xmp"), []byte("<cut short"))
	title(a, "d.jpg", "")
	if err := os.Remove(filepath.Join(a, "d.xmp")); err != nil {
		t.Fatal(err)
	}
	title(a, "d.jpg", "")
	write(t, filepath.Join(a, "d.xmp"), sidecar("three"))
	title(a, "d.jpg", "three")
	write(t, filepath.Join(a, "d.xmp"), []byte("<cut short"))
	title(a, "d.jpg", "three")

	// Two together, the one of its whole name with nothing to say, however
	// often it is written again.
	write(t, filepath.Join(a, "e.jpg"), photo(t, 4))
	write(t, filepath.Join(a, "e.xmp"), sidecar("four"))
	write(t, filepath.Join(a, "e.jpg.xmp"), sidecar(" "))
	title(a, "e.jpg", "four")
	write(t, filepath.Join(a, "e.jpg.xmp"), sidecar("  "))
	title(a, "e.jpg", "four")
	// One gone is kept, though the other is written once more.
	if err := os.Remove(filepath.Join(a, "e.xmp")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a, "e.jpg.xmp"), sidecar("   "))
	title(a, "e.jpg", "four")
	// As is one cut short.
	write(t, filepath.Join(a, "e.xmp"), []byte("<cut short"))
	title(a, "e.jpg", "four")

	// One taken out of the sidecar goes, though the photo has another name
	// and sidecar now, and none is where they were.
	write(t, filepath.Join(a, "h3.jpg"), photo(t, 6))
	write(t, filepath.Join(a, "h3.xmp"), sidecar("six"))
	title(a, "h3.jpg", "six")
	for _, n := range []string{"h3.jpg", "h3.xmp"} {
		if err := os.Remove(filepath.Join(a, n)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(a, "h2.jpg"), photo(t, 6))
	write(t, filepath.Join(a, "h2.xmp"), sidecar(" "))
	title(a, "h2.jpg", "")
	// Nor does it stay where the new name has none beside it.
	write(t, filepath.Join(a, "h2.xmp"), sidecar("six again"))
	title(a, "h2.jpg", "six again")
	for _, n := range []string{"h2.jpg", "h2.xmp"} {
		if err := os.Remove(filepath.Join(a, n)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(a, "h1.jpg"), photo(t, 6))
	title(a, "h1.jpg", "")
	// One gone is kept, however its extension was written.
	write(t, filepath.Join(a, "k.jpg"), photo(t, 7))
	write(t, filepath.Join(a, "k.xMp"), sidecar("k"))
	write(t, filepath.Join(a, "k.jpg.xmp"), sidecar(" "))
	title(a, "k.jpg", "k")
	if err := os.Remove(filepath.Join(a, "k.xMp")); err != nil {
		t.Fatal(err)
	}
	title(a, "k.jpg", "k")
	// One replaced by another sidecar's is not kept, once that says nothing.
	write(t, filepath.Join(a, "k.jpg.xmp"), sidecar("k2"))
	title(a, "k.jpg", "k2")
	write(t, filepath.Join(a, "k.jpg.xmp"), sidecar(" "))
	title(a, "k.jpg", "")
	// Nor one written anew with its extension in other letters.
	write(t, filepath.Join(a, "m.jpg"), photo(t, 8))
	write(t, filepath.Join(a, "m.XMP"), sidecar("m"))
	title(a, "m.jpg", "m")
	if err := os.Remove(filepath.Join(a, "m.XMP")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a, "m.xmp"), sidecar(" "))
	title(a, "m.jpg", "")
	// One gone is kept where the photo's file is other bytes now too.
	write(t, filepath.Join(a, "n.jpg"), of(9, " "))
	write(t, filepath.Join(a, "n.xmp"), sidecar("n"))
	title(a, "n.jpg", "n")
	if err := os.Remove(filepath.Join(a, "n.xmp")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a, "n.jpg"), of(9, "taken back"))
	write(t, filepath.Join(a, "n.jpg.xmp"), sidecar(" "))
	title(a, "n.jpg", "n")
	// One beside a file not to be read now stands, over a copy's own.
	write(t, filepath.Join(a, "o.jpg"), of(10, " "))
	write(t, filepath.Join(a, "o.xmp"), sidecar(" "))
	write(t, filepath.Join(a, "p.jpg"), of(10, "taken back"))
	title(a, "p.jpg", "")
	write(t, filepath.Join(a, "o.jpg"), of(10, " ")[:200])
	title(a, "p.jpg", "")
	write(t, filepath.Join(a, "o.jpg"), nil)
	title(a, "p.jpg", "")
	// Though it is read, beside another photo of that name.
	write(t, filepath.Join(a, "o.jpeg"), photo(t, 14))
	title(a, "p.jpg", "")
	// All is left as it was, whatever the sidecar says by now, until the file
	// can be read, or is gone.
	write(t, filepath.Join(a, "s.jpg"), photo(t, 15))
	write(t, filepath.Join(a, "s.xmp"), sidecar("s"))
	title(a, "s.jpg", "s")
	write(t, filepath.Join(a, "s2.jpg"), photo(t, 15))
	write(t, filepath.Join(a, "s.jpg"), nil)
	title(a, "s2.jpg", "s")
	write(t, filepath.Join(a, "s.xmp"), sidecar(" "))
	title(a, "s2.jpg", "s")
	write(t, filepath.Join(a, "s.jpg"), photo(t, 15))
	title(a, "s2.jpg", "")
	write(t, filepath.Join(a, "s.xmp"), sidecar("s"))
	title(a, "s2.jpg", "s")
	// One cut to its first bytes is not to be read as well.
	write(t, filepath.Join(a, "s.jpg"), photo(t, 15)[:2])
	write(t, filepath.Join(a, "s.xmp"), sidecar(" "))
	title(a, "s2.jpg", "s")
	// An empty film is none that had the photo.
	write(t, filepath.Join(a, "s.mov"), nil)
	if err := os.Remove(filepath.Join(a, "s.jpg")); err != nil {
		t.Fatal(err)
	}
	title(a, "s2.jpg", "")
	// Nor is any other of its name that cannot be read, as a HEIC off a Mac.
	write(t, filepath.Join(a, "u.jpg"), photo(t, 16))
	write(t, filepath.Join(a, "u.xmp"), sidecar("u"))
	write(t, filepath.Join(a, "u.png"), of(12, " ")[:200])
	title(a, "u.jpg", "u")
	if err := os.Rename(filepath.Join(a, "u.jpg"), filepath.Join(a, "u2.jpg")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(a, "u.xmp"), sidecar(" "))
	title(a, "u2.jpg", "")
	// But the photo's own is, however it is named.
	write(t, filepath.Join(a, "v.jfif"), photo(t, 17))
	write(t, filepath.Join(a, "v.xmp"), sidecar("v"))
	title(a, "v.jfif", "v")
	write(t, filepath.Join(a, "v2.jpg"), photo(t, 17))
	write(t, filepath.Join(a, "v.jfif"), nil)
	title(a, "v2.jpg", "v")
	// Nor once another photo has its name, which is read.
	write(t, filepath.Join(a, "v.jfif"), photo(t, 18))
	title(a, "v2.jpg", "")
	// One of a Live Photo is as any: its film, which is no photo, is not a
	// file that could not be read. Nor is one read for another photo of its
	// name, beside a file that could not.
	write(t, filepath.Join(a, "q.jpg"), photo(t, 11))
	write(t, filepath.Join(a, "q.mov"), []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  "))
	write(t, filepath.Join(a, "q.xmp"), sidecar("q"))
	title(a, "q.jpg", "q")
	write(t, filepath.Join(a, "q.xmp"), sidecar(" "))
	title(a, "q.jpg", "")
	write(t, filepath.Join(a, "q.xmp"), sidecar("q"))
	title(a, "q.jpg", "q")
	write(t, filepath.Join(a, "q.jpeg"), of(12, " ")[:200])
	write(t, filepath.Join(a, "q.xmp"), sidecar(" "))
	title(a, "q.jpg", "")
	// Nor does a film left of the photo's old name keep what its sidecar said.
	write(t, filepath.Join(a, "r1.jpg"), photo(t, 13))
	write(t, filepath.Join(a, "r1.xmp"), sidecar("r"))
	write(t, filepath.Join(a, "r1.mov"), []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  "))
	title(a, "r1.jpg", "r")
	for _, n := range []string{"r1.jpg", "r1.xmp"} {
		if err := os.Remove(filepath.Join(a, n)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(a, "r2.jpg"), photo(t, 13))
	write(t, filepath.Join(a, "r2.xmp"), sidecar(" "))
	title(a, "r2.jpg", "")
	// Not one of which the title is given and cannot be read.
	write(t, filepath.Join(a, "h2.jpg"), photo(t, 6))
	write(t, filepath.Join(a, "h2.xmp"), sidecar("seven"))
	title(a, "h2.jpg", "seven")
	write(t, filepath.Join(a, "h2.xmp"), sidecar("S\xf8"))
	title(a, "h2.jpg", "seven")

	// A photo's sidecar speaks for a copy of it in the folder too.
	write(t, filepath.Join(a, "f.jpg"), of(5, "in the file"))
	write(t, filepath.Join(a, "f.xmp"), sidecar("five"))
	write(t, filepath.Join(a, "g.jpg"), of(5, "in the copy"))
	title(a, "g.jpg", "five")
}

func TestSidecarsOf(t *testing.T) {
	xmps := []string{"a.jpg.xmp", "a.XMP", "b.xmp", "c.d.xmp"}
	for name, want := range map[string]string{
		"a.jpg": "a.XMP a.jpg.xmp", "a.heic": "a.XMP", "b.jpg": "b.xmp", "b.heic": "b.xmp", "b": "b.xmp",
		"c.jpg": "", "c.d.jpg": "c.d.xmp", "B.jpg": "", "b (1).jpg": "",
	} {
		if got := strings.Join(sidecarsOf(name, xmps), " "); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}
