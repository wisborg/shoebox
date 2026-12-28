package importer

import (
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
		if got, err := st.Metadata(ctx, hashOf(file)); err != nil || !reflect.DeepEqual(got, want) {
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
	kept(a, store.Metadata{Version: v, Blocks: exifBlock, Sidecars: [][]byte{sidecar("one")}})
	kept(b, store.Metadata{Version: v, Sidecars: [][]byte{sidecar("of any b"), sidecar("b's own")}})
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
	kept(a, store.Metadata{Version: v, Blocks: exifBlock, Sidecars: [][]byte{sidecar("two")}})
	kept(b, store.Metadata{Version: v, Sidecars: [][]byte{sidecar("of any b"), sidecar("b's own")}})
	if err := os.Remove(filepath.Join(dir, "a.XMP")); err != nil {
		t.Fatal(err)
	}
	if sum, _ := run(); sum.Described != 0 {
		t.Errorf("a sidecar gone: %+v", sum)
	}
	kept(a, store.Metadata{Version: v, Blocks: exifBlock, Sidecars: [][]byte{sidecar("two")}})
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
	if err != nil || !reflect.DeepEqual(m.Sidecars, [][]byte{sidecar("a"), sidecar("b"), sidecar("two")}) {
		t.Errorf("%q, %v", m.Sidecars, err)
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
