package main

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tarOf(t *testing.T, entries map[string]string) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for name, body := range entries {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	w.Close()
	return &b
}

func TestUntarWritesTheTree(t *testing.T) {
	dir := t.TempDir()
	if err := untar(tarOf(t, map[string]string{"a/b/c.txt": "hello"}), dir); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "a/b/c.txt")); err != nil || string(got) != "hello" {
		t.Errorf("a/b/c.txt = %q, %v", got, err)
	}
}

func TestUntarRefusesNamesOutsideItsDirectory(t *testing.T) {
	outer := t.TempDir()
	dir := filepath.Join(outer, "in")
	os.Mkdir(dir, 0o755)
	for _, name := range []string{"../escaped.txt", "/abs.txt", "a/../../escaped.txt"} {
		if err := untar(tarOf(t, map[string]string{name: "x"}), dir); err == nil {
			t.Errorf("%s: unpacked", name)
		}
	}
	if _, err := os.Stat(filepath.Join(outer, "escaped.txt")); err == nil {
		t.Error("a file was written outside the directory")
	}
}

func TestUntarRefusesLinks(t *testing.T) {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	w.WriteHeader(&tar.Header{Name: "link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
	w.Close()
	if err := untar(&b, t.TempDir()); err == nil {
		t.Error("a symbolic link was taken")
	}
}

// inPin runs fn in a fresh directory holding a pin of two files.
func inPin(t *testing.T, fn func()) {
	t.Helper()
	was, _ := os.Getwd()
	dir := t.TempDir()
	os.Chdir(dir)
	defer os.Chdir(was)
	os.MkdirAll(pinDir, 0o755)
	os.WriteFile(filepath.Join(pinDir, "clack.min.js"), []byte("js"), 0o644)
	os.WriteFile(filepath.Join(pinDir, "clack.min.js.map"), []byte("map"), 0o644)
	os.WriteFile(filepath.Join(pinDir, pinFile), []byte(`# a comment
commit 0123456789abcdef0123456789abcdef01234567
sha256 cba1a83dc5d8d2c6dd56a0d1a8d02dfc4bbd1b4e75a86cd1b9a2a7be35ed4c13 clack.min.js
sha256 ff3ce1eff04f5d6eda0c3e5e1d9d1a0bd08fa4c8b7ba1d9fe8bb0dbda3d4ff6b clack.min.js.map
`), 0o644)
	fn()
}

func TestCheckPin(t *testing.T) {
	// The hashes above are of "js" and "map"; worked out here so that a
	// typo in them fails as such rather than as a pin.
	inPin(t, func() {
		pin := filepath.Join(pinDir, pinFile)
		data, _ := os.ReadFile(pin)
		fixed := strings.NewReplacer(
			"cba1a83dc5d8d2c6dd56a0d1a8d02dfc4bbd1b4e75a86cd1b9a2a7be35ed4c13", sum("js"),
			"ff3ce1eff04f5d6eda0c3e5e1d9d1a0bd08fa4c8b7ba1d9fe8bb0dbda3d4ff6b", sum("map"),
		).Replace(string(data))
		os.WriteFile(pin, []byte(fixed), 0o644)
		if err := checkPin(); err != nil {
			t.Fatalf("a good pin: %v", err)
		}
		// A file changed.
		os.WriteFile(filepath.Join(pinDir, "clack.min.js"), []byte("js!"), 0o644)
		if err := checkPin(); err == nil || !strings.Contains(err.Error(), "not the pinned build") {
			t.Errorf("a changed file: %v", err)
		}
		os.WriteFile(filepath.Join(pinDir, "clack.min.js"), []byte("js"), 0o644)
		// A file added.
		os.WriteFile(filepath.Join(pinDir, "extra.js"), []byte("x"), 0o644)
		if err := checkPin(); err == nil || !strings.Contains(err.Error(), "extra.js") {
			t.Errorf("a file added: %v", err)
		}
		os.Remove(filepath.Join(pinDir, "extra.js"))
		// A hash line missing, or one doubled, or a line of nothing a pin holds.
		for _, edit := range []func(string) string{
			func(s string) string { return strings.Replace(s, "sha256 "+sum("map")+" clack.min.js.map\n", "", 1) },
			func(s string) string { return s + "sha256 " + sum("js") + " clack.min.js\n" },
			func(s string) string { return s + "source ../clack\n" },
			func(s string) string { return strings.Replace(s, "commit ", "commit x", 1) },
		} {
			os.WriteFile(pin, []byte(edit(fixed)), 0o644)
			if err := checkPin(); err == nil {
				t.Errorf("a pin edited to:\n%s\nwas taken", edit(fixed))
			}
		}
	})
}

func sum(s string) string {
	return sha256hex([]byte(s))
}
