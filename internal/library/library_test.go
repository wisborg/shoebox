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
	"testing"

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
		if entries, _ := os.ReadDir(filepath.Join(dir, tmp)); len(entries) > 1 || len(entries) == 1 && entries[0].Name() != lockName {
			t.Errorf("%s: left in %s: %v", failing(id), tmp, entries)
		}
	}
}

// What a Put stopped part-way left is removed by the next Open, but only
// when no other has the library open: another's may be a Put under way.
func TestOpenSweeps(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no locks, so nothing swept")
	}
	first, dir := open(t)
	underWay := filepath.Join(dir, tmp, NewID())
	os.MkdirAll(underWay, 0o700)
	os.WriteFile(filepath.Join(underWay, "320.jpg"), []byte("x"), 0o600)
	second, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(underWay); err != nil {
		t.Fatalf("another's Put under way was swept: %v", err)
	}
	second.Close()
	first.Close()
	// Now no one has it open: what is left is no one's.
	third, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer third.Close()
	if _, err := os.Stat(underWay); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("left: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, tmp)); len(entries) != 1 || entries[0].Name() != lockName {
		t.Errorf("in %s: %v", tmp, entries)
	}
	// And the third, open, keeps a fourth from sweeping.
	again := filepath.Join(dir, tmp, NewID())
	os.MkdirAll(again, 0o700)
	fourth, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fourth.Close()
	if _, err := os.Stat(again); err != nil {
		t.Errorf("swept while open: %v", err)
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
