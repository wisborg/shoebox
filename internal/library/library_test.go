package library

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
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
	os.WriteFile(filepath.Join(claimed, "320.jpg"), []byte("x"), 0o600)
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

// Claimed before its sync: the Put says it was taken; so too an ESTALE, as
// NFS says another client's removal. An error that is not of its
// directory's being gone, or one of media/.tmp/'s own being gone, is said as
// it is.
func TestPutTakenOrNot(t *testing.T) {
	defer func(f func(*os.Root, string) error) { syncDir = f }(syncDir)
	l, dir := open(t)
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
	// On NFS, another client's removing it is ESTALE.
	id = NewID()
	syncDir = func(root *os.Root, name string) error {
		if name == path.Join(tmp, id) {
			root.RemoveAll(name) // as the other client's sweep did
			return &fs.PathError{Op: "open", Path: name, Err: syscall.ESTALE}
		}
		return nil
	}
	if err := l.Put(id, []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}); err == nil || !strings.Contains(err.Error(), "gone from media/.tmp/") {
		t.Errorf("ESTALE: %v", err)
	}
	// ESTALE, with the client's cache still saying it is there: taken too.
	id = NewID()
	syncDir = func(root *os.Root, name string) error {
		if name == path.Join(tmp, id) {
			return &fs.PathError{Op: "open", Path: name, Err: syscall.ESTALE}
		}
		return nil
	}
	if err := l.Put(id, []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}); err == nil || !strings.Contains(err.Error(), "gone from media/.tmp/") {
		t.Errorf("ESTALE, cached: %v", err)
	}
	// media/.tmp/ removed, and made again by another's Open: not a sweep's.
	id = NewID()
	syncDir = func(root *os.Root, name string) error {
		if name == path.Join(tmp, id) {
			root.RemoveAll(tmp)
			root.Mkdir(tmp, 0o700)
			return fsync.DirIn(root, name)
		}
		return nil
	}
	if err := l.Put(id, []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}); err == nil || strings.Contains(err.Error(), "gone from") {
		t.Errorf("media/.tmp/ made again, said as if taken: %v", err)
	}
	// The photo's directory's parent gone, its own there: not a sweep's
	// doing either.
	id = NewID()
	syncDir = func(root *os.Root, name string) error {
		if name == path.Join(tmp, id) {
			root.RemoveAll(path.Join(id[:2], id[2:4]))
		}
		return nil
	}
	if err := l.Put(id, []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}); err == nil || strings.Contains(err.Error(), "gone from") {
		t.Errorf("the destination gone, said as if taken: %v", err)
	}
	// media/.tmp/ itself gone: not a sweep's doing.
	id = NewID()
	syncDir = func(root *os.Root, name string) error {
		if name == path.Join(tmp, id) {
			root.RemoveAll(tmp)
			return fsync.DirIn(root, name)
		}
		return nil
	}
	if err := l.Put(id, []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}); err == nil || strings.Contains(err.Error(), "gone from") {
		t.Errorf("media/.tmp/ gone, said as if taken: %v", err)
	}
	os.MkdirAll(filepath.Join(dir, tmp), 0o700)
	syncDir = fsync.DirIn
	// Two renditions of one name: the second's file is there already.
	rs := []media.Rendition{{Width: 320, Height: 240, JPEG: []byte("a")}, {Width: 240, Height: 320, JPEG: []byte("b")}}
	if err := l.Put(NewID(), rs); err == nil || strings.Contains(err.Error(), "gone from") {
		t.Errorf("another error, said as if taken: %v", err)
	}
}

// An entry named as a photo whose directory is there -- as a rename not
// made as one step can leave it, on FAT -- is left alone; so is one whose
// photo's directory cannot be looked at. One whose photo's directory cannot
// be there (a file where its parent would be), or not named as a photo at
// all, is swept.
func TestOpenSweepsNoPhotosName(t *testing.T) {
	first, dir := open(t)
	first.Close()
	named := left(t, dir, 2*stale)
	id := filepath.Base(named)
	photoDir := filepath.Join(dir, id[:2], id[2:4], id)
	os.MkdirAll(photoDir, 0o700)
	os.WriteFile(filepath.Join(photoDir, "320.jpg"), []byte("photo"), 0o600)
	noDir := left(t, dir, 2*stale)
	for noDir[len(noDir)-26:][:2] == id[:2] {
		os.RemoveAll(noDir)
		noDir = left(t, dir, 2*stale)
	}
	os.WriteFile(filepath.Join(dir, filepath.Base(noDir)[:2]), nil, 0o600) // a file, not a directory
	leafFile := left(t, dir, 2*stale)
	for b := filepath.Base(leafFile)[:2]; b == id[:2] || b == filepath.Base(noDir)[:2]; b = filepath.Base(leafFile)[:2] {
		os.RemoveAll(leafFile)
		leafFile = left(t, dir, 2*stale)
	}
	lf := filepath.Base(leafFile)
	os.MkdirAll(filepath.Join(dir, lf[:2], lf[2:4]), 0o700)
	os.WriteFile(filepath.Join(dir, lf[:2], lf[2:4], lf), nil, 0o600) // a file where the photo's directory would be
	other := filepath.Join(dir, tmp, "x")
	os.WriteFile(other, nil, 0o600)
	when := time.Now().Add(-2 * stale)
	os.Chtimes(other, when, when)
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if !there(t, filepath.Join(named, "320.jpg")) || !there(t, filepath.Join(photoDir, "320.jpg")) {
		t.Error("swept what bears a photo's name")
	}
	if there(t, noDir) || there(t, other) || there(t, leafFile) {
		t.Errorf("not swept: no photo's directory can be there %v, not a photo's name %v, a file where it would be %v", there(t, noDir), there(t, other), there(t, leafFile))
	}

	t.Run("cannot be looked at", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows's modes do not keep a directory from being looked in")
		}
		unseen := left(t, dir, 2*stale)
		for b := filepath.Base(unseen)[:2]; b == id[:2] || b == filepath.Base(noDir)[:2] || b == lf[:2]; b = filepath.Base(unseen)[:2] {
			os.RemoveAll(unseen)
			unseen = left(t, dir, 2*stale)
		}
		u := filepath.Base(unseen)
		shut := filepath.Join(dir, u[:2])
		if err := os.MkdirAll(filepath.Join(shut, u[2:4]), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(shut, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(shut, 0o700) })
		if _, err := os.Stat(filepath.Join(shut, u[2:4])); err == nil {
			t.Skip("a directory of mode 0 can be looked in here: root, a capability, or a file system that keeps no modes")
		}
		l, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		l.Close()
		if !there(t, filepath.Join(unseen, "320.jpg")) {
			t.Error("swept what might be a photo's")
		}
	})
}

// A rename answered ENOENT that the server made all the same (NFS, its
// reply lost and the request made again) is taken for done: the photo in
// place, not left there with no row to name it.
func TestPutRenameAnsweredAsNotMade(t *testing.T) {
	defer func(f func(*os.Root, string, string) error) { renaming = f }(renaming)
	l, dir := open(t)
	rs := []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}
	// Made, and answered ENOENT (a lost reply), or EIO (a soft mount's
	// timeout): done.
	for _, answer := range []error{syscall.ENOENT, syscall.EIO} {
		renaming = func(root *os.Root, from, to string) error {
			if err := root.Rename(from, to); err != nil {
				return err
			}
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: answer}
		}
		id := NewID()
		if err := l.Put(id, rs); err != nil {
			t.Fatalf("%v: Put: %v", answer, err)
		}
		if !there(t, filepath.Join(dir, id[:2], id[2:4], id, "4.jpg")) {
			t.Errorf("%v: the photo is not in place", answer)
		}
	}
	// Not made, though a directory of the id is there already: not taken
	// for done, and that directory is not the Put's to remove.
	renaming = func(root *os.Root, from, to string) error {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.ENOENT}
	}
	id := NewID()
	other := filepath.Join(dir, id[:2], id[2:4], id)
	os.MkdirAll(other, 0o700)
	os.WriteFile(filepath.Join(other, "4.jpg"), []byte("other"), 0o600)
	if err := l.Put(id, rs); err == nil {
		t.Error("a rename not made taken for done")
	}
	if b, _ := os.ReadFile(filepath.Join(other, "4.jpg")); string(b) != "other" {
		t.Error("another directory of the id was touched")
	}
	// Not made, its source still there: not done.
	id = NewID()
	if err := l.Put(id, rs); err == nil {
		t.Error("a rename not made, its source there, taken for done")
	}
}
