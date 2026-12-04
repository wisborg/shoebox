package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a ?#%20 b", "shoebox.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

// albumOf is the album of the folder source, made if it is not there:
// AddToFolder without a photo, as only a test makes one.
func albumOf(t *testing.T, s *Store, source, id, title string) (Album, bool, error) {
	t.Helper()
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	albumID, made, err := albumFor(t.Context(), tx, source, id, title)
	if err != nil {
		return Album{}, false, err
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	a, err := s.Album(t.Context(), albumID)
	return a, made, err
}

func photo(id, pixels string, sizes ...Size) Photo {
	return Photo{ID: id, Width: 40, Height: 30, PixelHash: pixels, ThumbHash: []byte{1, 2, 3}, Space: "sRGB", AsStored: true, Renditions: sizes}
}

// The path is the file's own, whatever it holds: a ? or # is not the start
// of the driver's options, nor %20 a space.
func TestOpenAtItsPath(t *testing.T) {
	_, path := open(t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() == 0 {
		t.Error("the database is empty: the schema went elsewhere")
	}
	if m := info.Mode().Perm(); m != 0o600 {
		t.Errorf("mode %v, want 0600", m)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "shoebox.db") {
			t.Errorf("%s beside the database", e.Name())
		}
	}
}

func TestOpenSetsItsPragmas(t *testing.T) {
	s, _ := open(t)
	// Every connection, not only the first: the pool makes more.
	conns := make([]*sql.Conn, 3)
	for i := range conns {
		c, err := s.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns[i] = c
	}
	for i, c := range conns {
		for pragma, want := range map[string]string{"foreign_keys": "1", "journal_mode": "wal", "busy_timeout": "10000", "synchronous": "1"} {
			var got string
			if err := c.QueryRowContext(t.Context(), "PRAGMA "+pragma).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("connection %d: %s = %s, want %s", i, pragma, got, want)
			}
		}
	}
}

func TestOpenAgainKeepsWhatIsThere(t *testing.T) {
	s, path := open(t)
	ctx := t.Context()
	if _, _, err := albumOf(t, s, "/f", "a1", "F"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	albums, err := s.Albums(ctx)
	if err != nil || len(albums) != 1 {
		t.Fatalf("albums %v, %v", albums, err)
	}
	var rows, version int
	if err := s.db.QueryRow(`SELECT COUNT(*), MAX(version) FROM schema_version`).Scan(&rows, &version); err != nil {
		t.Fatal(err)
	}
	all, _ := steps(migrations)
	if rows != 1 || version != len(all) {
		t.Errorf("schema_version: %d rows, at %d; want 1 at %d", rows, version, len(all))
	}
}

// Opened by several at once, as the server and an import may be: each
// migration runs once.
// Twenty times over: without wal's retries, about one in ten fails.
func TestOpenTogether(t *testing.T) {
	for range 20 {
		path := filepath.Join(t.TempDir(), "shoebox.db")
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Go(func() {
				s, err := Open(context.Background(), path)
				if err == nil {
					err = s.Close()
				}
				errs[i] = err
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenRefusesANewerSchema(t *testing.T) {
	s, path := open(t)
	if _, err := s.db.Exec(`UPDATE schema_version SET version = version + 1`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err := Open(t.Context(), path); err == nil || !strings.Contains(err.Error(), "newer than this Shoebox knows") {
		if err == nil {
			s.Close()
		}
		t.Fatalf("err = %v", err)
	}
}

func TestOpenRefusesTwoVersions(t *testing.T) {
	s, path := open(t)
	if _, err := s.db.Exec(`INSERT INTO schema_version (version) VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err := Open(t.Context(), path); err == nil || !strings.Contains(err.Error(), "2 rows") {
		if err == nil {
			s.Close()
		}
		t.Fatalf("err = %v", err)
	}
}

func TestCheckTitle(t *testing.T) {
	for _, ok := range []string{"Italy 2019", "👩\u200d👩\u200d👧", " x ", "Æblegrød", "日本", "מסע", strings.Repeat("é", MaxTitle)} {
		if err := CheckTitle(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", " \t", "   ", "\u200b", "\u2060 \ufeff", "\u3164", "\u115f\u1160", "\uffa0", "\u2800", "\u034f", "\ufe0f", "\u180b", "a\u2028b", "a\u2029b", "a\nb", "a\x00b", "a\u202eb", "a\u2066b", "a\u200fb", "\xff", strings.Repeat("é", MaxTitle+1)} {
		if err := CheckTitle(bad); err == nil {
			t.Errorf("%q: taken", bad)
		}
	}
}

func TestAlbumOfAFolder(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	a, made, err := albumOf(t, s, "/photos/Italy", "a1", "Italy")
	if err != nil || !made || a != (Album{ID: "a1", Title: "Italy"}) {
		t.Fatalf("%+v, %v, %v", a, made, err)
	}
	if err := s.SetTitle(ctx, "a1", "Italy, 2019"); err != nil {
		t.Fatal(err)
	}
	// The same folder again: the same album, its title as given since.
	a, made, err = albumOf(t, s, "/photos/Italy", "a2", "Italy")
	if err != nil || made || a != (Album{ID: "a1", Title: "Italy, 2019"}) {
		t.Fatalf("%+v, %v, %v", a, made, err)
	}
	b, made, err := albumOf(t, s, "/photos/France", "a2", "France")
	if err != nil || !made || b.ID != "a2" {
		t.Fatalf("%+v, %v, %v", b, made, err)
	}
	if _, _, err := albumOf(t, s, "/photos/x", "a3", "a\nb"); err == nil {
		t.Error("a title of two lines was taken")
	}
	if _, _, err := albumOf(t, s, "/photos/y", "a1", "Y"); err == nil {
		t.Error("an id taken twice")
	}
}

func TestSetTitleAndPublished(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	if _, _, err := albumOf(t, s, "/f", "a1", "F"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPublished(ctx, "a1", true); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Album(ctx, "a1"); !a.Published {
		t.Error("not published")
	}
	if err := s.SetPublished(ctx, "a1", false); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Album(ctx, "a1"); a.Published {
		t.Error("still published")
	}
	if err := s.SetTitle(ctx, "a1", ""); err == nil {
		t.Error("an empty title was taken")
	}
	if a, _ := s.Album(ctx, "a1"); a.Title != "F" {
		t.Errorf("title %q", a.Title)
	}
	for _, err := range []error{s.SetTitle(ctx, "nope", "T"), s.SetPublished(ctx, "nope", true), func() error { _, err := s.Album(ctx, "nope"); return err }()} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
	}
}

func TestAddPhoto(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	p := photo("p1", "pix1", Size{40, 30}, Size{20, 15})
	p.Profile = []byte("profile")
	id, added, err := s.AddPhoto(ctx, p, "file1")
	if err != nil || !added || id != "p1" {
		t.Fatalf("%s, %v, %v", id, added, err)
	}
	got, err := s.Photo(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	p.Renditions = []Size{{20, 15}, {40, 30}}
	if !equal(got, p) {
		t.Errorf("got %+v, want %+v", got, p)
	}
	if id, err := s.PhotoOfFile(ctx, "file1"); err != nil || id != "p1" {
		t.Errorf("PhotoOfFile: %s, %v", id, err)
	}
	if _, err := s.PhotoOfFile(ctx, "file2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("PhotoOfFile of another: %v", err)
	}

	// The same pixels from another file: the photo there already, and the
	// file now known as it.
	id, added, err = s.AddPhoto(ctx, photo("p2", "pix1", Size{1, 1}), "file2")
	if err != nil || added || id != "p1" {
		t.Fatalf("%s, %v, %v", id, added, err)
	}
	if id, err := s.PhotoOfFile(ctx, "file2"); err != nil || id != "p1" {
		t.Errorf("PhotoOfFile: %s, %v", id, err)
	}
	if _, err := s.Photo(ctx, "p2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("p2 was recorded: %v", err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM renditions`).Scan(&n)
	if n != 2 {
		t.Errorf("%d renditions, want 2", n)
	}

	if _, _, err := s.AddPhoto(ctx, photo("p3", "pix3"), "file3"); err == nil {
		t.Error("a photo with no renditions was taken")
	}
}

func equal(a, b Photo) bool {
	return a.ID == b.ID && a.Width == b.Width && a.Height == b.Height && a.PixelHash == b.PixelHash &&
		slices.Equal(a.ThumbHash, b.ThumbHash) && a.Space == b.Space && slices.Equal(a.Profile, b.Profile) &&
		a.AsStored == b.AsStored && slices.Equal(a.Renditions, b.Renditions)
}

// No profile is NULL, not an empty one: sRGB.
func TestAddPhotoWithNoProfile(t *testing.T) {
	s, _ := open(t)
	if _, _, err := s.AddPhoto(t.Context(), photo("p1", "pix1", Size{4, 3}), "f"); err != nil {
		t.Fatal(err)
	}
	var null bool
	s.db.QueryRow(`SELECT profile IS NULL FROM photos`).Scan(&null)
	if !null {
		t.Error("profile is not NULL")
	}
	p, _ := s.Photo(t.Context(), "p1")
	if p.Profile != nil {
		t.Errorf("profile %v", p.Profile)
	}
}

func TestAddToAlbum(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for _, a := range []string{"a1", "a2"} {
		if _, _, err := albumOf(t, s, "/"+a, a, a); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"p1", "p2", "p3"} {
		if _, _, err := s.AddPhoto(ctx, photo(p, "pix"+p, Size{4, 3}), "f"+p); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		album, photo string
		added        bool
	}{{"a1", "p2", true}, {"a1", "p1", true}, {"a1", "p2", false}, {"a2", "p2", true}, {"a1", "p3", true}} {
		added, err := s.AddToAlbum(ctx, step.album, step.photo)
		if err != nil || added != step.added {
			t.Errorf("%s in %s: %v, %v; want %v", step.photo, step.album, added, err, step.added)
		}
	}
	if got, err := s.AlbumPhotos(ctx, "a1"); err != nil || !slices.Equal(got, []string{"p2", "p1", "p3"}) {
		t.Errorf("a1: %v, %v", got, err)
	}
	if got, err := s.AlbumPhotos(ctx, "a2"); err != nil || !slices.Equal(got, []string{"p2"}) {
		t.Errorf("a2: %v, %v", got, err)
	}
	if _, err := s.AlbumPhotos(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("AlbumPhotos of none: %v", err)
	}
	albums, err := s.Albums(ctx)
	if err != nil || !slices.Equal(albums, []Album{{ID: "a1", Title: "a1", Photos: 3}, {ID: "a2", Title: "a2", Photos: 1}}) {
		t.Errorf("albums %+v, %v", albums, err)
	}
	// The keys hold: no photo or album that is not there.
	if _, err := s.AddToAlbum(ctx, "a1", "nope"); err == nil {
		t.Error("a photo that is not there was put in an album")
	}
	if _, err := s.AddToAlbum(ctx, "nope", "p1"); err == nil {
		t.Error("a photo was put in an album that is not there")
	}
}

func TestAlbumsByTitle(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for i, title := range []string{"b", "a", "c"} {
		id := string(rune('x' + i))
		if _, _, err := albumOf(t, s, "/"+id, id, title); err != nil {
			t.Fatal(err)
		}
	}
	albums, _ := s.Albums(ctx)
	var titles []string
	for _, a := range albums {
		titles = append(titles, a.Title)
	}
	if !slices.Equal(titles, []string{"a", "b", "c"}) {
		t.Errorf("titles %v", titles)
	}
}

func TestURI(t *testing.T) {
	q := url.Values{"_fk": {"1"}}
	for abs, want := range map[string]string{
		"/a/b c/d?#%.db": "file:///a/b%20c/d%3F%23%25.db?_fk=1",
		// Windows: the drive is part of the path, not the host.
		"C:/Users/x/shoebox.db": "file:///C:/Users/x/shoebox.db?_fk=1",
	} {
		if got := uri(abs, q); got != want {
			t.Errorf("uri(%q) = %s, want %s", abs, got, want)
		}
	}
}

func TestSteps(t *testing.T) {
	fsys := func(names ...string) fstest.MapFS {
		m := fstest.MapFS{}
		for _, n := range names {
			m["migrations/sqlite/"+n] = &fstest.MapFile{}
		}
		return m
	}
	if got, err := steps(fsys("0002.sql", "0001.sql", "0003.sql")); err != nil || !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("%v, %v", got, err)
	}
	for _, bad := range [][]string{{"0001.sql", "0003.sql"}, {"0002.sql"}, {"0001.sql", "1.sql"}, {"0001.sql", "000a.sql"}, {"0000.sql"}} {
		if got, err := steps(fsys(bad...)); err == nil {
			t.Errorf("%v: %v", bad, got)
		}
	}
}

// A database another is writing as Open switches it to WAL: SQLite answers
// the switch with SQLITE_BUSY at once, not waiting, so Open tries again
// until the writer is done.
func TestOpenWaitsToSwitchToWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shoebox.db")
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Exec(`CREATE TABLE t (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	// Writing, so holding the lock a writer holds: SQLite, to switch,
	// reads, then wants the database to itself, and as a reader wanting
	// more of one that another is writing would wait on a writer that may be
	// waiting on it, is answered SQLITE_BUSY at once.
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO t VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		tx.Commit()
	}()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestAddToFolder(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for _, p := range []string{"p1", "p2"} {
		if _, _, err := s.AddPhoto(ctx, photo(p, "pix"+p, Size{4, 3}), "f"+p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AlbumOf(ctx, "/f"); !errors.Is(err, ErrNotFound) {
		t.Errorf("before: %v", err)
	}
	a, made, added, err := s.AddToFolder(ctx, "/f", "a1", "F", "p1")
	if err != nil || !made || !added || a != "a1" {
		t.Fatalf("%+v, %v, %v, %v", a, made, added, err)
	}
	a, made, added, err = s.AddToFolder(ctx, "/f", "a2", "G", "p2")
	if err != nil || made || !added || a != "a1" {
		t.Fatalf("%+v, %v, %v, %v", a, made, added, err)
	}
	a, made, added, err = s.AddToFolder(ctx, "/f", "a3", "H", "p2")
	if err != nil || made || added || a != "a1" {
		t.Fatalf("again: %+v, %v, %v, %v", a, made, added, err)
	}
	if got, err := s.Album(ctx, "a1"); err != nil || got != (Album{ID: "a1", Title: "F", Photos: 2}) {
		t.Errorf("%+v, %v", got, err)
	}
	if a, err := s.AlbumOf(ctx, "/f"); err != nil || a.ID != "a1" {
		t.Errorf("AlbumOf: %+v, %v", a, err)
	}
	// A photo that is not there: no album made.
	if _, _, _, err := s.AddToFolder(ctx, "/g", "a3", "G", "nope"); err == nil {
		t.Error("a photo that is not there was put in an album")
	}
	if _, err := s.AlbumOf(ctx, "/g"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an album was made of /g: %v", err)
	}
	if _, _, _, err := s.AddToFolder(ctx, "/h", "a4", "", "p1"); err == nil {
		t.Error("an empty title was taken")
	}
}

func TestPublishedAlbums(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for _, p := range []string{"p1", "p2"} {
		if _, _, err := s.AddPhoto(ctx, photo(p, "pix"+p, Size{4, 3}, Size{40, 30}), "f"+p); err != nil {
			t.Fatal(err)
		}
	}
	// b: published, two photos, p2 first; z: published, empty; c: not. Their
	// ids not in their titles' order, so that their covers must follow them
	// as they are put in order.
	for _, a := range []struct{ id, title string }{{"b", "Beta"}, {"z", "Alpha"}, {"c", "Gamma"}} {
		if _, _, err := albumOf(t, s, "/"+a.id, a.id, a.title); err != nil {
			t.Fatal(err)
		}
	}
	ok(t)(s.AddToAlbum(ctx, "b", "p2"))
	ok(t)(s.AddToAlbum(ctx, "b", "p1"))
	ok(t)(s.AddToAlbum(ctx, "c", "p1"))
	noErr(t, s.SetPublished(ctx, "z", true))
	noErr(t, s.SetPublished(ctx, "b", true))
	got, err := s.PublishedAlbums(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "z" || got[0].Cover != nil || got[1].ID != "b" || got[1].Photos != 2 ||
		got[1].Cover == nil || got[1].Cover.ID != "p2" || len(got[1].Cover.Renditions) != 2 {
		t.Errorf("%+v", got)
	}
}

func TestPhotoPublished(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	_, _, err := s.AddPhoto(ctx, photo("p1", "pix1", Size{4, 3}), "f1")
	noErr(t, err)
	_, _, err = s.AddPhoto(ctx, photo("p2", "pix2", Size{4, 3}), "f2")
	noErr(t, err)
	_, _, err = albumOf(t, s, "/a", "a", "A")
	noErr(t, err)
	_, _, err = albumOf(t, s, "/b", "b", "B")
	noErr(t, err)
	ok(t)(s.AddToAlbum(ctx, "a", "p1"))
	ok(t)(s.AddToAlbum(ctx, "b", "p1"))
	ok(t)(s.AddToAlbum(ctx, "b", "p2"))
	noErr(t, s.SetPublished(ctx, "a", true))
	for id, want := range map[string]bool{"p1": true, "p2": false, "nope": false} {
		if got, err := s.PhotoPublished(ctx, id); err != nil || got != want {
			t.Errorf("%s: %v, %v; want %v", id, got, err, want)
		}
	}
}

// titles is the titles of albums, in order.
func titles[T any](xs []T, title func(T) string) []string {
	var out []string
	for _, x := range xs {
		out = append(out, title(x))
	}
	return out
}

// sorted makes and publishes an album of each title, by ids in that order,
// and returns both lists of them, as Albums and PublishedAlbums give them.
func sorted(t *testing.T, ts []string) (all, published []string) {
	t.Helper()
	s, _ := open(t)
	ctx := t.Context()
	for i, title := range ts {
		id := fmt.Sprintf("a%02d", i)
		if _, _, err := albumOf(t, s, "/"+id, id, title); err != nil {
			t.Fatal(err)
		}
		noErr(t, s.SetPublished(ctx, id, true))
	}
	albums, err := s.Albums(ctx)
	noErr(t, err)
	pub, err := s.PublishedAlbums(ctx)
	noErr(t, err)
	return titles(albums, func(a Album) string { return a.Title + " " + a.ID }),
		titles(pub, func(p Published) string { return p.Title + " " + p.ID })
}

// By title, in Unicode's default collation: letters before their accents
// and case, so that \u00c5 is sorted with A, \u00c6 as "ae", \u00d8 with O,
// and lower case before upper; numbers by their value; emoji, old and new,
// as one symbol, before digits and letters; then as written, then by id.
// In both lists.
func TestAlbumsByTitleCollated(t *testing.T) {
	in := []string{"Zanzibar", "anniversary", "\u00c5rhus", "\u00e5rhus", "Anniversary", "beach",
		"\u00c6r\u00f8", "Adam", "\u00d8resund", "Odense", "Oz", "Af", "Day 10", "Day 2", "Day 1",
		"\U0001F384 Christmas", "\U0001F998 Kangaroos", "2019", "2020", "2019"}
	want := []string{"\U0001F384 Christmas a15", "\U0001F998 Kangaroos a16", "2019 a17", "2019 a19", "2020 a18",
		"Adam a07", "\u00c6r\u00f8 a06", "Af a11", "anniversary a01", "Anniversary a04", "\u00e5rhus a03", "\u00c5rhus a02",
		"beach a05", "Day 1 a14", "Day 2 a13", "Day 10 a12", "Odense a09", "\u00d8resund a08", "Oz a10", "Zanzibar a00"}
	all, pub := sorted(t, in)
	if !slices.Equal(all, want) {
		t.Errorf("Albums:\n%q\nwant\n%q", all, want)
	}
	if !slices.Equal(pub, want) {
		t.Errorf("PublishedAlbums:\n%q\nwant\n%q", pub, want)
	}
}

// Two titles the collation takes for one -- the same text, an accent apart
// and composed -- are ordered as written, not by id (here the two orders
// differ: the composed has the smaller id, the decomposed the smaller
// bytes); two the same, by id, whatever order they were made in. Where only
// byTitle orders them: neither list is ordered by SQL, and these were made
// against their ids' order.
func TestAlbumsByTitleAsWritten(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for _, a := range [][2]string{{"b9", "Trip"}, {"b8", "Cafe\u0301"}, {"b7", "Caf\u00e9"}, {"b1", "Trip"}} {
		if _, _, err := albumOf(t, s, "/"+a[0], a[0], a[1]); err != nil {
			t.Fatal(err)
		}
		noErr(t, s.SetPublished(ctx, a[0], true))
	}
	albums, err := s.Albums(ctx)
	noErr(t, err)
	pub, err := s.PublishedAlbums(ctx)
	noErr(t, err)
	all := titles(albums, func(a Album) string { return a.Title + " " + a.ID })
	pubs := titles(pub, func(p Published) string { return p.Title + " " + p.ID })
	want := []string{"Cafe\u0301 b8", "Caf\u00e9 b7", "Trip b1", "Trip b9"}
	if !slices.Equal(all, want) || !slices.Equal(pubs, want) {
		t.Errorf("%q, %q; want %q", all, pubs, want)
	}
}

// Emoji, wherever they are, are compared as one symbol, before digits and
// letters, as the collation's tables know some and not others; what else
// begins a title -- a character not drawn, a number of another form, a
// letter in a circle -- is left to the collation, which sorts it with what
// it is or ignores it.
func TestAlbumsByTitleEmojiAndOthers(t *testing.T) {
	in := []string{"\U0001F384 Christmas", "\U0001F998 Kangaroos", "2019", "Adam", "Zanzibar", "\ufeffZanzibar",
		"\u00bd Marathon", "\u2460 Day One", "\u24b6 Team", "Christmas \U0001F384", "Christmas \U0001F998",
		"Christmas 2019", "Christmas Eve", "\u200bAdam"}
	want := []string{"\U0001F384 Christmas a00", "\U0001F998 Kangaroos a01", "\u2460 Day One a07", "\u00bd Marathon a06",
		"2019 a02", "\u24b6 Team a08", "Adam a03", "\u200bAdam a13", "Christmas \U0001F384 a09", "Christmas \U0001F998 a10",
		"Christmas 2019 a11", "Christmas Eve a12", "Zanzibar a04", "\ufeffZanzibar a05"}
	all, pub := sorted(t, in)
	if !slices.Equal(all, want) || !slices.Equal(pub, want) {
		t.Errorf("Albums:\n%q\nPublishedAlbums:\n%q\nwant\n%q", all, pub, want)
	}
}

// ok fails the test if a step of setting up that says whether it did
// something (AddToAlbum) fails.
func ok(t *testing.T) func(bool, error) {
	t.Helper()
	return func(_ bool, err error) {
		t.Helper()
		noErr(t, err)
	}
}

// noErr fails the test on err, for a step of setting up.
func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAlbumShownAndPhotoIn(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for _, p := range []string{"p1", "p2", "p3"} {
		_, _, err := s.AddPhoto(ctx, photo(p, "pix"+p, Size{4, 3}, Size{40, 30}), "f"+p)
		noErr(t, err)
	}
	_, _, err := albumOf(t, s, "/a", "a", "A")
	noErr(t, err)
	for _, p := range []string{"p2", "p3", "p1"} {
		ok(t)(s.AddToAlbum(ctx, "a", p))
	}
	shown, err := s.AlbumShown(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if len(shown) != 3 || shown[0].ID != "p2" || shown[2].ID != "p1" || len(shown[1].Renditions) != 2 ||
		shown[0].Width != 40 || !slices.Equal(shown[0].ThumbHash, []byte{1, 2, 3}) {
		t.Errorf("%+v", shown)
	}
	for _, c := range []struct {
		id         string
		pos        int
		prev, next string
	}{{"p2", 1, "", "p3"}, {"p3", 2, "p2", "p1"}, {"p1", 3, "p3", ""}} {
		pl, err := s.PhotoIn(ctx, "a", c.id)
		if err != nil || pl.Photo.ID != c.id || pl.Position != c.pos || pl.Total != 3 || pl.Previous != c.prev || pl.Next != c.next ||
			len(pl.Photo.Renditions) != 2 {
			t.Errorf("%s: %+v, %v", c.id, pl, err)
		}
	}
	if _, err := s.PhotoIn(ctx, "a", "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("not in it: %v", err)
	}
	if _, err := s.PhotoIn(ctx, "nope", "p1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no album: %v", err)
	}
	if _, err := s.AlbumShown(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no album: %v", err)
	}
}

// Emoji of the old block (U+2764, which the tables have) and of the newest
// (U+1FA90, which they have not) alike are one symbol: ordered by what
// follows them, then as written.
func TestAlbumsByTitleEmojiBlocks(t *testing.T) {
	in := []string{"\U0001F998 A", "\u2764 B", "\U0001FA90 C", "2019", "Adam", "\u2764 A"}
	want := []string{"\u2764 A a05", "\U0001F998 A a00", "\u2764 B a01", "\U0001FA90 C a02", "2019 a03", "Adam a04"}
	all, pub := sorted(t, in)
	if !slices.Equal(all, want) || !slices.Equal(pub, want) {
		t.Errorf("Albums:\n%q\nPublishedAlbums:\n%q\nwant\n%q", all, pub, want)
	}
}

// An emoji is what Unicode's data says it is, a sequence drawn as one as
// one: a skin tone, a flag, a family, a keycap, and emoji outside the
// blocks of most (\u23f8, \u231a, \u25b6, \u2b50) are each one symbol,
// ordered by what follows; enclosed digits and letters (\u2776, \U0001F130)
// are not emoji, and sort with what they enclose.
func TestAlbumsByTitleEmojiSequences(t *testing.T) {
	in := []string{"\U0001F384 Zoo", "\U0001F44D\U0001F3FD Apple", "\U0001F1E9\U0001F1F0 Denmark", "\u23f8 Paused",
		"\u231a Watches", "\u25b6 Videos", "\u2b50 Favourites", "\u2776 Day One", "\U0001F130 Team", "Adam", "Zoo",
		"Christmas \u23f8", "Christmas Eve", "\U0001F468\u200d\U0001F469\u200d\U0001F467 Family", "Christmas 2019",
		"1\ufe0f\u20e3 One", "1 One"}
	want := []string{"\U0001F44D\U0001F3FD Apple a01", "\U0001F1E9\U0001F1F0 Denmark a02",
		"\U0001F468\u200d\U0001F469\u200d\U0001F467 Family a13", "\u2b50 Favourites a06", "1\ufe0f\u20e3 One a15",
		"\u23f8 Paused a03", "\u25b6 Videos a05", "\u231a Watches a04", "\U0001F384 Zoo a00", "\u2776 Day One a07",
		"1 One a16", "\U0001F130 Team a08", "Adam a09", "Christmas \u23f8 a11", "Christmas 2019 a14",
		"Christmas Eve a12", "Zoo a10"}
	all, pub := sorted(t, in)
	if !slices.Equal(all, want) || !slices.Equal(pub, want) {
		t.Errorf("Albums:\n%q\nPublishedAlbums:\n%q\nwant\n%q", all, pub, want)
	}
}

// Pictographs shown as text and drawn as Latin letters stay with their
// letters; others are emoji: those shown as emoji by default (\U0001F195, \U0001F18E,
// \U0001F22F), those drawn as ideographs (\u3297), symbols to the tables or unknown to
// them, and one asked for as an emoji by its selector.
func TestAlbumsByTitleLetterlike(t *testing.T) {
	in := []string{"\u2139 Info", "Info", "\u24c2 Metro", "\u24c3 North", "Metro", "\U0001F384 Zoo", "\u2122 Brand",
		"\U0001F170 Team", "\u3297 Celebrate", "\u00a9 2019", "\u203c Wow", "\u23f8 Paused", "Adam", "\u24c2\ufe0f Metro",
		"\U0001F195 Photos", "New York", "\U0001F22F Reserved", "\U0001F18E Blood"}
	want := []string{"\u00a9 2019 a09", "\U0001F18E Blood a17", "\u3297 Celebrate a08", "\u24c2\ufe0f Metro a13",
		"\u23f8 Paused a11", "\U0001F195 Photos a14", "\U0001F22F Reserved a16", "\u203c Wow a10", "\U0001F384 Zoo a05",
		"\U0001F170 Team a07", "Adam a12", "\u2139 Info a00", "Info a01", "\u24c2 Metro a02", "Metro a04", "\u24c3 North a03",
		"New York a15", "\u2122 Brand a06"}
	all, pub := sorted(t, in)
	if !slices.Equal(all, want) || !slices.Equal(pub, want) {
		t.Errorf("Albums:\n%q\nPublishedAlbums:\n%q\nwant\n%q", all, pub, want)
	}
}

// afterLatin is after every Latin letter the tables have, and before every
// other script, the ideographs, and what the tables lack; and letterlike is
// the pictographs drawn as Latin letters and shown as text, and no others.
func TestLetterlike(t *testing.T) {
	c := collate.New(language.Und)
	for _, latin := range []string{"z", "Z", "\u00fe", "\u0292", "\u02af", "\u1e9e", "\u1eff", "\u2c7f", "\ua7ff", "\uff5a"} {
		if c.CompareString(latin, afterLatin) >= 0 {
			t.Errorf("%+q not before afterLatin", latin)
		}
	}
	for _, other := range []string{"\u03b1", "\u0391", "\u0430", "\u05d0", "\u0e01", "\u30b5", "\u795d", "\u0378", "\u23f8", "\U0001F998"} {
		if c.CompareString(other, afterLatin) < 0 {
			t.Errorf("%+q not after afterLatin", other)
		}
	}
	var got []rune
	for r := range letterlike() {
		got = append(got, r)
	}
	slices.Sort(got)
	if want := []rune{'\u2122', '\u2139', '\u24c2', '\U0001F170', '\U0001F171', '\U0001F17E', '\U0001F17F'}; !slices.Equal(got, want) {
		t.Errorf("letterlike %q, want %q", got, want)
	}
}
