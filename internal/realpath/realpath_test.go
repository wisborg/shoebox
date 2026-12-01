package realpath

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestOf(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("filepath.Abs on Windows")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// root/home/link -> root/real/sub
	os.MkdirAll(filepath.Join(root, "real", "sub"), 0o700)
	os.MkdirAll(filepath.Join(root, "home"), 0o700)
	if err := os.Symlink(filepath.Join(root, "real", "sub"), filepath.Join(root, "home", "link")); err != nil {
		t.Skip(err)
	}
	for in, want := range map[string]string{
		filepath.Join(root, "home", "link"): filepath.Join(root, "real", "sub"),
		root + "/home/link/../data":         filepath.Join(root, "real", "data"),
		root + "/home/link/../data/../x":    filepath.Join(root, "real", "x"),
		root + "/home/./link//new/deeper":   filepath.Join(root, "real", "sub", "new", "deeper"),
		root + "/home/nope/../x":            filepath.Join(root, "home", "x"),
		root + "/home/nope/../link/../data": filepath.Join(root, "real", "data"),
	} {
		if got, err := Of(in); err != nil || got != want {
			t.Errorf("Of(%s) = %s, %v; want %s", in, got, err, want)
		}
	}
	// From a current directory reached through the link.
	link := filepath.Join(root, "home", "link")
	t.Chdir(link)
	t.Setenv("PWD", link) // as a shell sets it, cd-ing through the link
	if wd, _ := os.Getwd(); wd != link {
		t.Fatalf("Getwd = %s: not the case of a current directory reached through a link", wd)
	}
	for in, want := range map[string]string{
		"../data": filepath.Join(root, "real", "data"),
		".":       filepath.Join(root, "real", "sub"),
		"x":       filepath.Join(root, "real", "sub", "x"),
	} {
		if got, err := Of(in); err != nil || got != want {
			t.Errorf("from the link, Of(%s) = %s, %v; want %s", in, got, err, want)
		}
	}
	if _, err := Of(""); err == nil {
		t.Error("an empty path resolved")
	}
}
