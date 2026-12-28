package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/media"
	"github.com/wisborg/shoebox/internal/store"
)

// photo is a small JPEG of a gradient, seeded by seed.
func photo(t *testing.T, seed int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 48, 32))
	for y := range 32 {
		for x := range 48 {
			img.Set(x, y, color.RGBA{byte(x*5 + seed*40), byte(y*7 + seed*13), byte(seed * 60), 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// withComment is the JPEG b with a comment after its SOI: other bytes, the
// same pixels.
func withComment(b []byte) []byte {
	com := []byte{0xff, 0xfe, 0, 7, 'h', 'e', 'l', 'l', 'o'}
	return slices.Concat(b[:2], com, b[2:])
}

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// sparse is a file of size bytes beginning with head, the rest a hole.
func sparse(t *testing.T, path string, head []byte, size int64) {
	t.Helper()
	write(t, path, head)
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

func setUp(t *testing.T) (*store.Store, *library.Library, string) {
	t.Helper()
	data := t.TempDir()
	st, err := store.Open(t.Context(), filepath.Join(data, "shoebox.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	lib, err := library.Open(filepath.Join(data, "media"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	return st, lib, filepath.Join(data, "media")
}

// photoDirs are the photos' directories in the media directory, and
// anything else in it at the depth they are.
func photoDirs(t *testing.T, media string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(media, "*", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range dirs {
		out = append(out, filepath.Base(d))
	}
	return out
}

func TestFolder(t *testing.T) {
	st, lib, mediaDir := setUp(t)
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "Trip  to\tRome")
	if err := os.MkdirAll(filepath.Join(dir, "Day 1"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, b := photo(t, 1), photo(t, 2)
	write(t, filepath.Join(dir, "a.jpg"), a)
	write(t, filepath.Join(dir, "b.jpg"), b)
	write(t, filepath.Join(dir, "c.jpg"), a)              // a's bytes again
	write(t, filepath.Join(dir, "d.jpg"), withComment(a)) // a's pixels again
	write(t, filepath.Join(dir, "e.jpg"), []byte{0xff, 0xd8, 0xff, 0xe0, 0, 2, 0xff})
	write(t, filepath.Join(dir, "f.txt"), []byte("notes"))
	sparse(t, filepath.Join(dir, "g.mov"), []byte{0, 0, 0, 0x14, 'f', 't', 'y', 'p', 'q', 't', ' ', ' '}, media.MaxBytes+1)
	sparse(t, filepath.Join(dir, "h.jpg"), a[:100], media.MaxBytes+1)
	write(t, filepath.Join(dir, ".DS_Store"), []byte("finder"))
	write(t, filepath.Join(dir, "Day 1", "x.jpg"), photo(t, 3))

	var steps []Step
	sum, err := Folder(ctx, st, lib, dir, func(s Step) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}

	want := []struct {
		name string
		o    Outcome
	}{{"a.jpg", New}, {"b.jpg", New}, {"c.jpg", Known}, {"d.jpg", Known}, {"e.jpg", Failed}, {"f.txt", NotPhoto}, {"g.mov", NotPhoto}, {"h.jpg", Failed}}
	if len(steps) != len(want) {
		t.Fatalf("%d steps, want %d: %+v", len(steps), len(want), steps)
	}
	for i, s := range steps {
		w := want[i]
		if s.Name != w.name || s.Outcome != w.o || s.Done != i+1 || s.Total != len(want) || (s.Err != nil) != (w.o == Failed || w.o == NotPhoto) {
			t.Errorf("step %d: %+v, want %s %s", i, s, w.name, w.o)
		}
	}
	if !errors.Is(steps[5].Err, media.ErrNotPhoto) || !errors.Is(steps[6].Err, media.ErrNotPhoto) {
		t.Errorf("not photos: %v, %v", steps[5].Err, steps[6].Err)
	}
	if !strings.Contains(steps[7].Err.Error(), "more than") {
		t.Errorf("too large: %v", steps[7].Err)
	}

	if sum.Album.Title != "Trip to Rome" || sum.Proposed != "Trip to Rome" || sum.Album.Published || !sum.Made || sum.Added != 2 || sum.Folders != 1 || sum.Album.Photos != 2 ||
		sum.Counts != [outcomes]int{New: 2, Known: 2, Failed: 2, NotPhoto: 2} {
		t.Errorf("summary %+v", sum)
	}

	ids, err := st.AlbumPhotos(ctx, sum.Album.ID)
	if err != nil || len(ids) != 2 {
		t.Fatalf("album: %v, %v", ids, err)
	}
	// Each recorded photo's files are there, as recorded; and no others.
	dirs := photoDirs(t, mediaDir)
	slices.Sort(dirs)
	sorted := slices.Sorted(slices.Values(ids))
	if !slices.Equal(dirs, sorted) {
		t.Errorf("photo directories %v, want %v", dirs, sorted)
	}
	for _, id := range ids {
		p, err := st.Photo(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if p.Width != 48 || p.Height != 32 || len(p.Renditions) != 1 || len(p.ThumbHash) == 0 || p.Space != "sRGB" {
			t.Errorf("photo %+v", p)
		}
		f, err := lib.Open(id, p.Renditions[0].Width, p.Renditions[0].Height)
		if err != nil {
			t.Fatal(err)
		}
		rb, _ := io.ReadAll(f)
		f.Close()
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(rb)); err != nil || cfg.Width != 48 || cfg.Height != 32 {
			t.Errorf("rendition: %+v, %v", cfg, err)
		}
	}
	// In the folder's order: a, then b.
	for i, file := range [][]byte{a, b} {
		h := sha256.Sum256(file)
		id, err := st.PhotoOfFile(ctx, hex.EncodeToString(h[:]))
		if err != nil || id != ids[i] {
			t.Errorf("photo %d: %s, %v; want %s", i, id, err, ids[i])
		}
	}
	// d, of a's pixels, is now known by its bytes too.
	h := sha256.Sum256(withComment(a))
	if id, err := st.PhotoOfFile(ctx, hex.EncodeToString(h[:])); err != nil || id != ids[0] {
		t.Errorf("d: %s, %v", id, err)
	}

	// Again, with one more photo: the same album, the new photo last, and
	// nothing else made again.
	write(t, filepath.Join(dir, "0.jpg"), photo(t, 4))
	steps = nil
	again, err := Folder(ctx, st, lib, dir, func(s Step) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	if again.Album.ID != sum.Album.ID || again.Made || again.Added != 1 || again.Album.Photos != 3 ||
		again.Counts != [outcomes]int{New: 1, Known: 4, Failed: 2, NotPhoto: 2} {
		t.Errorf("again: %+v", again)
	}
	ids2, _ := st.AlbumPhotos(ctx, sum.Album.ID)
	if len(ids2) != 3 || !slices.Equal(ids2[:2], ids) {
		t.Errorf("album again: %v", ids2)
	}
	if n := len(photoDirs(t, mediaDir)); n != 3 {
		t.Errorf("%d photo directories, want 3", n)
	}
}

// A link to a folder is a folder, passed over; a link to a photo, the photo.
func TestFolderWithLinks(t *testing.T) {
	st, lib, _ := setUp(t)
	dir, elsewhere := t.TempDir(), t.TempDir()
	write(t, filepath.Join(elsewhere, "y.jpg"), photo(t, 7))
	if err := os.Symlink(elsewhere, filepath.Join(dir, "Day 2")); err != nil {
		t.Skip("links cannot be made here:", err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "y.jpg"), filepath.Join(dir, "i.jpg")); err != nil {
		t.Fatal(err)
	}
	sum, err := Folder(t.Context(), st, lib, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Folders != 1 || sum.Counts != [outcomes]int{New: 1} || sum.Album.Photos != 1 {
		t.Errorf("summary %+v", sum)
	}
}

// "link/../photos" is the photos beside where the link leads, as the
// system takes it, not ./photos.
func TestFolderThroughLinkDotDot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("realpath is filepath.Abs on Windows")
	}
	st, lib, _ := setUp(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "real", "sub"), 0o700)
	os.MkdirAll(filepath.Join(root, "real", "photos"), 0o700)
	os.MkdirAll(filepath.Join(root, "photos"), 0o700)
	write(t, filepath.Join(root, "real", "photos", "p.jpg"), photo(t, 22))
	if err := os.Symlink(filepath.Join(root, "real", "sub"), filepath.Join(root, "link")); err != nil {
		t.Skip("links cannot be made here:", err)
	}
	t.Chdir(root)
	// Written out: filepath.Join would clean it to "photos" itself.
	sum, err := Folder(t.Context(), st, lib, "link"+string(filepath.Separator)+".."+string(filepath.Separator)+"photos", nil)
	if err != nil || sum.Counts[New] != 1 {
		t.Errorf("%+v, %v", sum, err)
	}
}

// The album cannot be looked at as the import ends: said, not taken for
// none.
func TestFolderCannotSayItsAlbum(t *testing.T) {
	st, lib, _ := setUp(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "notes.txt"), []byte("notes"))
	sum, err := Folder(t.Context(), st, lib, dir, func(Step) { st.Close() })
	if err == nil || !strings.Contains(err.Error(), "the album") || sum.Album.ID != "" || !sum.Unread {
		t.Errorf("%+v, %v", sum, err)
	}
}

// The album made, and then not to be looked at: not said as it was, but
// by its id, which is all that is known.
func TestFolderCannotSayItsAlbumMade(t *testing.T) {
	st, lib, _ := setUp(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "p.jpg"), photo(t, 21))
	sum, err := Folder(t.Context(), st, lib, dir, func(Step) { st.Close() })
	if err == nil || !strings.Contains(err.Error(), "the album") || sum.Album.ID == "" || sum.Album.Title != "" || !sum.Unread || !sum.Made {
		t.Errorf("%+v, %v", sum, err)
	}
}

// The same photo in two folders: one photo, in two albums.
func TestFolderSharesPhotos(t *testing.T) {
	st, lib, mediaDir := setUp(t)
	ctx := t.Context()
	root := t.TempDir()
	var albums []string
	for _, name := range []string{"one", "two"} {
		dir := filepath.Join(root, name)
		os.Mkdir(dir, 0o700)
		write(t, filepath.Join(dir, "p.jpg"), photo(t, 5))
		sum, err := Folder(ctx, st, lib, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		albums = append(albums, sum.Album.ID)
	}
	if albums[0] == albums[1] {
		t.Fatal("one album for two folders")
	}
	one, _ := st.AlbumPhotos(ctx, albums[0])
	two, _ := st.AlbumPhotos(ctx, albums[1])
	if len(one) != 1 || !slices.Equal(one, two) {
		t.Errorf("%v, %v", one, two)
	}
	if n := len(photoDirs(t, mediaDir)); n != 1 {
		t.Errorf("%d photo directories, want 1", n)
	}
}

// A folder reached through a link is the folder it links to: the same
// album, however it is named.
func TestFolderThroughALink(t *testing.T) {
	st, lib, _ := setUp(t)
	root := t.TempDir()
	dir := filepath.Join(root, "real")
	os.Mkdir(dir, 0o700)
	write(t, filepath.Join(dir, "p.jpg"), photo(t, 6))
	if err := os.Symlink(dir, filepath.Join(root, "link")); err != nil {
		t.Skip(err)
	}
	first, err := Folder(t.Context(), st, lib, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Folder(t.Context(), st, lib, filepath.Join(root, "link"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Album.ID != first.Album.ID || second.Made || second.Album.Title != "real" {
		t.Errorf("%+v, then %+v", first.Album, second.Album)
	}
}

func TestFolderStopsWhenCancelled(t *testing.T) {
	st, lib, _ := setUp(t)
	dir := t.TempDir()
	for i := range 3 {
		write(t, filepath.Join(dir, string(rune('a'+i))+".jpg"), photo(t, 10+i))
	}
	ctx, cancel := context.WithCancel(t.Context())
	n := 0
	sum, err := Folder(ctx, st, lib, dir, func(Step) {
		n++
		cancel()
	})
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Errorf("err %v after %d steps", err, n)
	}
	// What was done is said, the album as it is now.
	if sum.Album.Photos != 1 || sum.Added != 1 || sum.Counts[New] != 1 {
		t.Errorf("summary %+v", sum)
	}
}

// A folder of no photos makes no album.
func TestFolderOfNoPhotos(t *testing.T) {
	st, lib, _ := setUp(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "notes.txt"), []byte("notes"))
	write(t, filepath.Join(dir, "broken.jpg"), []byte{0xff, 0xd8, 0xff})
	sum, err := Folder(t.Context(), st, lib, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Album.ID != "" || sum.Made || sum.Counts != [outcomes]int{Failed: 1, NotPhoto: 1} {
		t.Errorf("summary %+v", sum)
	}
	if albums, _ := st.Albums(t.Context()); len(albums) != 0 {
		t.Errorf("albums %v", albums)
	}
	// Once it has an album, the album is said, though no photo was put in
	// it now.
	write(t, filepath.Join(dir, "p.jpg"), photo(t, 9))
	first, err := Folder(t.Context(), st, lib, dir, nil)
	if err != nil || first.Album.Photos != 1 {
		t.Fatalf("%+v, %v", first, err)
	}
	os.Remove(filepath.Join(dir, "p.jpg"))
	again, err := Folder(t.Context(), st, lib, dir, nil)
	if err != nil || again.Album != first.Album || again.Made || again.Added != 0 {
		t.Errorf("%+v, %v", again, err)
	}
}

// The same folder, named in another letter case, on a file system that
// takes the one for the other: the same album, its title as the folder's
// name is, not as it was typed.
func TestFolderInAnotherCase(t *testing.T) {
	st, lib, _ := setUp(t)
	root := t.TempDir()
	dir := filepath.Join(root, "Rome")
	os.Mkdir(dir, 0o700)
	write(t, filepath.Join(dir, "p.jpg"), photo(t, 8))
	if _, err := os.Stat(filepath.Join(root, "rOME")); err != nil {
		t.Skip("a file system that tells letter cases apart:", err)
	}
	first, err := Folder(t.Context(), st, lib, filepath.Join(root, "rOME"), nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Folder(t.Context(), st, lib, filepath.Join(strings.ToUpper(root), "ROME"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Album.Title != "Rome" || second.Album.ID != first.Album.ID || second.Made {
		t.Errorf("%+v, then %+v", first.Album, second.Album)
	}
}

func TestCanonical(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "Caf\u00e9", "Rome")
	os.MkdirAll(dir, 0o700)
	if got := canonical(dir); got != dir {
		t.Errorf("canonical(%s) = %s", dir, got)
	}
	// A name the directory does not list, nor any it lists, is kept.
	gone := filepath.Join(root, "Caf\u00e9", "gone", "x")
	if got := canonical(gone); got != gone {
		t.Errorf("canonical(%s) = %s", gone, got)
	}
	if _, err := os.Stat(filepath.Join(root, "CAF\u00c9")); err != nil {
		t.Skip("a file system that tells letter cases apart:", err)
	}
	for _, typed := range []string{filepath.Join(root, "CAF\u00c9", "rome"), filepath.Join(root, "Cafe\u0301", "ROME")} {
		if got := canonical(typed); got != dir {
			t.Errorf("canonical(%q) = %q, want %q", typed, got, dir)
		}
	}
}

// Stopped before its first photo: the album an import before made is said.
func TestFolderStoppedAtOnce(t *testing.T) {
	st, lib, _ := setUp(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "p.jpg"), photo(t, 20))
	first, err := Folder(t.Context(), st, lib, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	sum, err := Folder(ctx, st, lib, dir, nil)
	if !errors.Is(err, context.Canceled) || sum.Album != first.Album {
		t.Errorf("%+v, %v; want %+v", sum.Album, err, first.Album)
	}
}

func TestFolderThatIsNot(t *testing.T) {
	st, lib, _ := setUp(t)
	if _, err := Folder(t.Context(), st, lib, filepath.Join(t.TempDir(), "nope"), nil); err == nil {
		t.Error("a folder that is not there was imported")
	}
	albums, _ := st.Albums(t.Context())
	if len(albums) != 0 {
		t.Errorf("albums %v", albums)
	}
}

func TestTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Italy 2019":                       "Italy 2019",
		"  Trip \t to\n\nRome  ":           "Trip to Rome",
		"a\x00b":                           "a b",
		"a\u202eb":                         "a b",
		"a\u2028b":                         "a b",
		"\u200b":                           "Untitled",
		"\u3164":                           "Untitled",
		"\u2060\ufeff":                     "Untitled",
		"\xffx":                            "�x",
		"":                                 "Untitled",
		" \t":                              "Untitled",
		".":                                "Untitled",
		"/":                                "Untitled",
		strings.Repeat("é", 250):           strings.Repeat("é", store.MaxTitle),
		strings.Repeat("a", 199) + " bcde": strings.Repeat("a", 199),
	} {
		got := Title(in)
		if got != want {
			t.Errorf("Title(%q) = %q, want %q", in, got, want)
		}
		if err := store.CheckTitle(got); err != nil {
			t.Errorf("Title(%q) = %q: %v", in, got, err)
		}
	}
}

// A name too long is cut where what is seen as one character ends.
func TestTitleCutsBetweenCharacters(t *testing.T) {
	pad := strings.Repeat("a", store.MaxTitle-1)
	flag := "\U0001F1E9\U0001F1F0" // the Danish flag: two regional indicators
	for name, want := range map[string]string{
		pad + "bc":                             pad + "b",
		pad + "e\u0301x":                       pad,            // e and its accent
		pad + flag:                             pad,            // the flag's first half alone
		pad[1:] + flag:                         pad[1:] + flag, // the flag whole
		pad[2:] + flag + flag:                  pad[2:] + flag, // the second flag's first half alone
		pad + "\U0001F44D\U0001F3FD":           pad,            // a thumb and its skin tone
		pad[1:] + "\U0001F469\u200d\U0001F469": pad[1:],        // two joined
		pad + "\u1100\u1161":                   pad,            // a Hangul syllable, decomposed
		pad + "\u263a\ufe0f":                   pad,            // a symbol and its variation selector
		pad + " x":                             pad,
	} {
		if got := Title(name); got != want {
			t.Errorf("Title(%q) = %q, want %q", name[len(pad)-3:], got[min(len(got), len(pad)-3):], want[len(pad)-3:])
		}
	}
}

// Whatever a folder is named, its proposed title is one a title may be:
// else a folder could fail to import for its name alone.
func FuzzTitle(f *testing.F) {
	for _, s := range []string{"Rome", "a\u202eb", "\u200b", "\u3164", "e\u0301", "\U0001F1E9\U0001F1F0", "\xff", strings.Repeat("\U0001F469\u200d", 150)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		got := Title(name)
		if err := store.CheckTitle(got); err != nil {
			t.Fatalf("Title(%q) = %q: %v", name, got, err)
		}
	})
}
