package library

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wisborg/shoebox/internal/fsync"
	"github.com/wisborg/shoebox/internal/media"
)

func TestNewID(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := NewID()
		if err := checkID(id); err != nil {
			t.Fatal(err)
		}
		if seen[id] {
			t.Fatalf("%s twice", id)
		}
		seen[id] = true
	}
}

func TestCheckID(t *testing.T) {
	for _, bad := range []string{"", "abc", strings.Repeat("a", 25), strings.Repeat("a", 27), strings.Repeat("A", 26),
		strings.Repeat("a", 25) + "1", strings.Repeat("a", 25) + "8", strings.Repeat("a", 24) + "/a", "../" + strings.Repeat("a", 23)} {
		if checkID(bad) == nil {
			t.Errorf("%q taken", bad)
		}
	}
}

func TestName(t *testing.T) {
	for _, c := range []struct {
		w, h int
		want string
	}{{320, 240, "320.jpg"}, {240, 320, "320.jpg"}, {1024, 1024, "1024.jpg"}} {
		if got := Name(c.w, c.h); got != c.want {
			t.Errorf("Name(%d, %d) = %s, want %s", c.w, c.h, got, c.want)
		}
	}
}

func open(t *testing.T) (*Library, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "media")
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, dir
}

func TestPutOpenRemove(t *testing.T) {
	l, dir := open(t)
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("media: %v, %v", info, err)
	}
	id := NewID()
	rs := []media.Rendition{{Width: 320, Height: 240, JPEG: []byte("small")}, {Width: 480, Height: 640, JPEG: []byte("large")}}
	if err := l.Put(id, rs); err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		f, err := l.Open(id, r.Width, r.Height)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(f)
		f.Close()
		if string(b) != string(r.JPEG) {
			t.Errorf("%dx%d: %q", r.Width, r.Height, b)
		}
	}
	// Where the plan says: media/ab/cd/<id>/, each file its owner's alone,
	// and nothing left beside it.
	p := filepath.Join(dir, id[:2], id[2:4], id, "640.jpg")
	if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%s: %v, %v", p, info, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, id[:2], id[2:4])); len(entries) != 1 || entries[0].Name() != id {
		t.Errorf("beside the photo: %v", entries)
	}
	if _, err := l.Open(id, 1, 1); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a size not made: %v", err)
	}
	if _, err := l.Open("../"+id[3:], 320, 240); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an id not made by NewID: %v", err)
	}

	if err := l.Remove(id); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Open(id, 320, 240); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after Remove: %v", err)
	}
}

// A photo whose renditions cannot all be written leaves nothing behind,
// and no directory of its own.
func TestPutFails(t *testing.T) {
	l, dir := open(t)
	id := NewID()
	// Two of one size: the second's file is there already.
	rs := []media.Rendition{{Width: 320, Height: 240, JPEG: []byte("a")}, {Width: 240, Height: 320, JPEG: []byte("b")}}
	if err := l.Put(id, rs); err == nil {
		t.Fatal("two renditions of one name were taken")
	}
	entries, err := os.ReadDir(filepath.Join(dir, id[:2], id[2:4]))
	if err != nil || len(entries) != 0 {
		t.Errorf("left: %v, %v", entries, err)
	}
	if err := l.Put("bad", rs); err == nil {
		t.Error("an id not made by NewID was taken")
	}
	if err := l.Remove("../.."); err == nil {
		t.Error("Remove took an id not made by NewID")
	}
}

// A sync that fails, before the rename or after it, leaves nothing of the
// photo behind.
func TestPutFailsToSync(t *testing.T) {
	defer func(f func(*os.Root, string) error) { syncDir = f }(syncDir)
	for _, failing := range []func(id string) string{
		func(id string) string { return path.Join(tmp, id) },
		func(id string) string { return path.Join(id[:2], id[2:4]) },
		func(id string) string { return id[:2] },
		func(string) string { return tmp },
		func(string) string { return "." },
	} {
		l, dir := open(t)
		id := NewID()
		syncDir = func(root *os.Root, name string) error {
			if name == failing(id) {
				return errors.New("no")
			}
			return nil
		}
		if err := l.Put(id, []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}); err == nil {
			t.Errorf("%s: a failed sync was not said", failing(id))
		}
		if entries, _ := os.ReadDir(filepath.Join(dir, id[:2], id[2:4])); len(entries) != 0 {
			t.Errorf("%s: left %v", failing(id), entries)
		}
		if entries, _ := os.ReadDir(filepath.Join(dir, tmp)); len(entries) != 0 {
			t.Errorf("%s: left in %s: %v", failing(id), tmp, entries)
		}
	}
}

// left is a directory in media/.tmp/, as a Put stopped part-way leaves
// one, made age ago.
func left(t *testing.T, dir string, age time.Duration) string {
	t.Helper()
	d := filepath.Join(dir, tmp, NewID())
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, "320.jpg"), []byte("x"), 0o600)
	when := time.Now().Add(-age)
	os.Chtimes(d, when, when)
	return d
}

func there(t *testing.T, d string) bool {
	t.Helper()
	_, err := os.Stat(d)
	return err == nil
}

// What a Put stopped part-way left is removed by the next Open once it is
// a day old; what is younger, which may be a Put under way, is kept, as is
// what a clock behind the one that dated it finds younger than now.
func TestOpenSweeps(t *testing.T) {
	first, dir := open(t)
	first.Close()
	old, recent, ahead := left(t, dir, stale+time.Minute), left(t, dir, stale-time.Minute), left(t, dir, -time.Hour)
	hours := left(t, dir, 2*time.Hour)               // far past a Put, but not a day: a clock hours out keeps it
	farAhead := left(t, dir, -stale-time.Minute)     // dated a day ahead: kept until its time has passed
	claimed := filepath.Join(dir, tmp, gone+NewID()) // a sweep's, stopped part-way
	os.MkdirAll(claimed, 0o700)
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if there(t, old) || !there(t, recent) || !there(t, ahead) || !there(t, hours) || !there(t, farAhead) || there(t, claimed) {
		t.Errorf("there: old %v, recent %v, ahead %v, hours %v, far ahead %v, claimed %v",
			there(t, old), there(t, recent), there(t, ahead), there(t, hours), there(t, farAhead), there(t, claimed))
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, tmp)); len(entries) != 4 {
		t.Errorf("left in %s: %v", tmp, entries)
	}
}

// An entry named as a photo whose directory is there -- as a rename not
// made as one step can leave it, on FAT -- is never touched while it is:
// what is in it may be the photo's.
func TestOpenSweepsNoPhotosFiles(t *testing.T) {
	first, dir := open(t)
	first.Close()
	stale1 := left(t, dir, 2*stale)
	id := filepath.Base(stale1)
	photoDir := filepath.Join(dir, id[:2], id[2:4], id)
	os.MkdirAll(photoDir, 0o700)
	os.WriteFile(filepath.Join(photoDir, "320.jpg"), []byte("photo"), 0o600)
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if !there(t, filepath.Join(stale1, "320.jpg")) || !there(t, filepath.Join(photoDir, "320.jpg")) {
		t.Error("emptied what bears a photo's name")
	}
}

// A sweep that judges a Put under way stale (clocks a day apart) makes the
// Put fail, and say why, rather than put what is left of it in place.
func TestPutSweptFromUnder(t *testing.T) {
	defer func(f func(*os.Root, string) error) { syncDir = f }(syncDir)
	l, dir := open(t)
	id := NewID()
	syncDir = func(root *os.Root, name string) error {
		if name == path.Join(tmp, id) {
			// Before the rename: another's sweep, its clock two days on.
			l.removeStale(time.Now().Add(2 * stale))
		}
		return nil
	}
	rs := []media.Rendition{{Width: 320, Height: 240, JPEG: []byte("a")}, {Width: 640, Height: 480, JPEG: []byte("b")}}
	err := l.Put(id, rs)
	if err == nil || !strings.Contains(err.Error(), "gone from media/.tmp/") {
		t.Fatalf("Put: %v", err)
	}
	if there(t, filepath.Join(dir, id[:2], id[2:4], id)) {
		t.Error("part of a photo put in place")
	}
}

// The sweep claims before it removes: a Put that renames its directory into
// place while the sweep is removing what is in it finds it gone, rather than
// putting what is left in place. (A RemoveAll of the entry itself lists,
// unlinks, then removes: the rename between would succeed.)
func TestSweepClaimsFirst(t *testing.T) {
	defer func(f func(*os.Root, string) error) { removeAll = f }(removeAll)
	l, dir := open(t)
	id := NewID()
	part := filepath.Join(dir, tmp, id)
	os.MkdirAll(part, 0o700)
	for _, n := range []string{"320.jpg", "640.jpg"} {
		os.WriteFile(filepath.Join(part, n), []byte("x"), 0o600)
	}
	final := filepath.Join(dir, id[:2], id[2:4], id)
	os.MkdirAll(filepath.Dir(final), 0o700)
	renamed, ran := false, false
	removeAll = func(root *os.Root, name string) error {
		ran = true
		// Its files first, as RemoveAll does them; the Put's rename between.
		entries, _ := fs.ReadDir(root.FS(), name)
		for _, e := range entries {
			root.Remove(path.Join(name, e.Name()))
		}
		renamed = os.Rename(part, final) == nil
		return root.RemoveAll(name)
	}
	l.removeStale(time.Now().Add(2 * stale))
	if !ran || there(t, part) {
		t.Fatalf("not swept: removeAll ran %v, part there %v", ran, there(t, part))
	}
	if renamed || there(t, final) {
		t.Errorf("the Put's rename went through: %v, its directory there: %v", renamed, there(t, final))
	}
}

// What cannot be removed is left, and the library opens all the same.
func TestOpenSweepsWhatItCan(t *testing.T) {
	if os.Getuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("root removes anything; Windows's modes do not keep a file in a directory")
	}
	first, dir := open(t)
	first.Close()
	stuck := left(t, dir, 2*stale)
	os.Chmod(stuck, 0o500) // its file cannot be removed from it
	t.Cleanup(func() {
		matches, _ := filepath.Glob(filepath.Join(dir, tmp, "*"))
		for _, m := range matches {
			os.Chmod(m, 0o700)
		}
	})
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	// Claimed, and what is in it left, under its claimed name.
	kept, _ := filepath.Glob(filepath.Join(dir, tmp, gone+"*", "320.jpg"))
	if there(t, stuck) || len(kept) != 1 {
		t.Errorf("stuck there: %v, left claimed: %v", there(t, stuck), kept)
	}
}

// media/, made, is there whatever is in it: Open makes it, and makes what it
// is in.
func TestOpenMakes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data", "media")
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("%v, %v", info, err)
	}
	// Again, there already.
	if l, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	l.Close()
}

// Whether a photo's directory of that name is there cannot be told: the
// entry bearing its name is left, as it might be the photo's.
func TestOpenSweepsNotWhatItCannotTell(t *testing.T) {
	if os.Getuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("root looks anywhere; Windows's modes do not keep it out")
	}
	first, dir := open(t)
	first.Close()
	entry := left(t, dir, 2*stale)
	id := filepath.Base(entry)
	shut := filepath.Join(dir, id[:2])
	os.MkdirAll(shut, 0o700)
	os.Chmod(shut, 0)
	t.Cleanup(func() { os.Chmod(shut, 0o700) })
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if !there(t, filepath.Join(entry, "320.jpg")) {
		t.Error("removed what might be a photo's")
	}
}

// A claim is removed only once it is on the disk: synced first, and left,
// for the next sweep, if that fails. And a sweep before syncs the claims
// of one before it, or removes nothing.
func TestSweepSyncsItsClaims(t *testing.T) {
	defer func(f func(*os.Root, string) error, a func(*os.Root, string) error) { syncDir, removeAll = f, a }(syncDir, removeAll)
	l, dir := open(t)
	var did []string
	failing := 0 // the how-manyeth sync of media/.tmp/ fails; 0: none
	syncDir = func(root *os.Root, name string) error {
		did = append(did, "sync "+name)
		if name == tmp && countOf(did, "sync "+tmp) == failing {
			return errors.New("no")
		}
		return nil
	}
	removeAll = func(root *os.Root, name string) error {
		did = append(did, "remove "+path.Dir(name))
		return root.RemoveAll(name)
	}
	entry := left(t, dir, 2*stale)
	l.removeStale(time.Now())
	want := []string{"sync .tmp", "sync .tmp", "remove .tmp"}
	if !slices.Equal(did, want) || there(t, entry) {
		t.Errorf("did %q, want %q; entry there: %v", did, want, there(t, entry))
	}
	// The first sync failing, of the claims before: nothing removed.
	did, failing = nil, 1
	entry = left(t, dir, 2*stale)
	l.removeStale(time.Now())
	if len(did) != 1 || !there(t, entry) {
		t.Errorf("did %q; entry there: %v", did, there(t, entry))
	}
	// The sync of its own claim failing: claimed, not removed, and removed
	// by the next sweep.
	did, failing = nil, 2
	l.removeStale(time.Now())
	claims, _ := filepath.Glob(filepath.Join(dir, tmp, gone+"*", "320.jpg"))
	if slices.Contains(did, "remove .tmp") || len(claims) != 1 {
		t.Errorf("did %q; claims %v", did, claims)
	}
	did, failing = nil, 0
	l.removeStale(time.Now())
	if claims, _ := filepath.Glob(filepath.Join(dir, tmp, gone+"*")); len(claims) != 0 {
		t.Errorf("claims left: %v", claims)
	}
}

func countOf(ss []string, s string) int {
	n := 0
	for _, x := range ss {
		if x == s {
			n++
		}
	}
	return n
}

// Claimed before its sync: the Put says it was taken. An error that is not
// of its directory's being gone is said as it is.
func TestPutTakenOrNot(t *testing.T) {
	defer func(f func(*os.Root, string) error) { syncDir = f }(syncDir)
	l, _ := open(t)
	id := NewID()
	syncDir = func(root *os.Root, name string) error {
		if name == path.Join(tmp, id) {
			l.removeStale(time.Now().Add(2 * stale))
			return fsync.DirIn(root, name)
		}
		return nil
	}
	err := l.Put(id, []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}})
	if err == nil || !strings.Contains(err.Error(), "gone from media/.tmp/") {
		t.Errorf("claimed before its sync: %v", err)
	}
	syncDir = fsync.DirIn
	// Two renditions of one name: the second's file is there already.
	rs := []media.Rendition{{Width: 320, Height: 240, JPEG: []byte("a")}, {Width: 240, Height: 320, JPEG: []byte("b")}}
	if err := l.Put(NewID(), rs); err == nil || strings.Contains(err.Error(), "gone from") {
		t.Errorf("another error, said as if taken: %v", err)
	}
}
