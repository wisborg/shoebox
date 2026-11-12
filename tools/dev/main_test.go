package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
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

// goodPin is a pin of the files inPin writes.
func goodPin() string {
	return fmt.Sprintf("# a comment\ncommit 0123456789abcdef0123456789abcdef01234567\nsha256 %s clack.min.js\nsha256 %s clack.min.js.map\n", sum("js"), sum("map"))
}

// inPin runs the test in a fresh directory holding a good pin of two files.
func inPin(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	must(t, os.MkdirAll(pinDir, 0o755))
	must(t, os.WriteFile(filepath.Join(pinDir, "clack.min.js"), []byte("js"), 0o644))
	must(t, os.WriteFile(filepath.Join(pinDir, "clack.min.js.map"), []byte("map"), 0o644))
	must(t, os.WriteFile(filepath.Join(pinDir, pinFile), []byte(goodPin()), 0o644))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCheckPin(t *testing.T) {
	inPin(t)
	pin := filepath.Join(pinDir, pinFile)
	if err := checkPin(); err != nil {
		t.Fatalf("a good pin: %v", err)
	}
	// Finder's file: no one's. Any other hidden file is someone's.
	must(t, os.WriteFile(filepath.Join(pinDir, ".DS_Store"), []byte("x"), 0o644))
	if err := checkPin(); err != nil {
		t.Errorf(".DS_Store: %v", err)
	}
	must(t, os.WriteFile(filepath.Join(pinDir, ".override.js"), []byte("x"), 0o644))
	if err := checkPin(); err == nil {
		t.Error("a hidden file of someone's was taken")
	}
	must(t, os.Remove(filepath.Join(pinDir, ".override.js")))
	// A file changed.
	must(t, os.WriteFile(filepath.Join(pinDir, "clack.min.js"), []byte("js!"), 0o644))
	if err := checkPin(); err == nil || !strings.Contains(err.Error(), "not the pinned build") {
		t.Errorf("a changed file: %v", err)
	}
	must(t, os.WriteFile(filepath.Join(pinDir, "clack.min.js"), []byte("js"), 0o644))
	// A file added.
	must(t, os.WriteFile(filepath.Join(pinDir, "extra.js"), []byte("x"), 0o644))
	if err := checkPin(); err == nil || !strings.Contains(err.Error(), "extra.js") {
		t.Errorf("a file added: %v", err)
	}
	must(t, os.Remove(filepath.Join(pinDir, "extra.js")))
	// A hash line missing, or one doubled, or a line of nothing a pin holds.
	for _, edit := range []func(string) string{
		func(s string) string { return strings.Replace(s, "sha256 "+sum("map")+" clack.min.js.map\n", "", 1) },
		func(s string) string { return s + "sha256 " + sum("js") + " clack.min.js\n" },
		func(s string) string { return s + "source ../clack\n" },
		func(s string) string { return strings.Replace(s, "commit ", "commit x", 1) },
	} {
		must(t, os.WriteFile(pin, []byte(edit(goodPin())), 0o644))
		if err := checkPin(); err == nil {
			t.Errorf("a pin edited to:\n%s\nwas taken", edit(goodPin()))
		}
	}
}

func TestWritePinWritesTheFilesThenThePin(t *testing.T) {
	t.Chdir(t.TempDir())
	built := map[string][]byte{"clack.min.js": []byte("js"), "clack.min.js.map": []byte("map")}
	must(t, writePin("0123456789abcdef0123456789abcdef01234567", built))
	if err := checkPin(); err != nil {
		t.Fatal(err)
	}
	// Again, over the first: replaced whole.
	built["clack.min.js"] = []byte("js2")
	must(t, writePin("0123456789abcdef0123456789abcdef01234567", built))
	if err := checkPin(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(pinDir)
	if len(entries) != 3 {
		t.Errorf("%d files, want the two and the pin: no temporary file left", len(entries))
	}
}

func sum(s string) string {
	return sha256hex([]byte(s))
}

func TestSameToolchain(t *testing.T) {
	t.Chdir(t.TempDir())
	must(t, os.Mkdir("tools", 0o755))
	write := func(mod, tools, work string) {
		must(t, os.WriteFile("go.mod", []byte("module m\n\ntoolchain "+mod+"\n"), 0o644))
		must(t, os.WriteFile("tools/go.mod", []byte("module m/tools\n\ntoolchain "+tools+"\n"), 0o644))
		must(t, os.WriteFile("go.work", []byte("go 1.26.0\n\ntoolchain "+work+"\n"), 0o644))
	}
	write("go1.27.4", "go1.27.4", "go1.27.4")
	if err := sameToolchain(); err != nil {
		t.Errorf("alike: %v", err)
	}
	write("go1.27.4", "go1.27.3", "go1.27.4")
	if err := sameToolchain(); err == nil {
		t.Error("unalike, and taken")
	}
}

func TestTheRootIsKnownByItsModule(t *testing.T) {
	for line, want := range map[string]bool{
		"module github.com/wisborg/shoebox\n":           true,
		"module \"github.com/wisborg/shoebox\"\n":       true,
		"module github.com/wisborg/shoebox // server\n": true,
		"module github.com/wisborg/shoebox/tools\n":     false,
		"module github.com/wisborg/shoeboxes\n":         false,
	} {
		if got := moduleLine.MatchString(line); got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
}

// Without Clack's repository the pin's build cannot be checked: the gate
// says it was skipped, not that it passed.
func TestVerifyPinWithoutClackIsSkipped(t *testing.T) {
	inPin(t)
	err := verifyPin(t.Context(), filepath.Join(t.TempDir(), "no-clack"), true)
	if !errors.Is(err, errSkipped) {
		t.Errorf("err = %v, want skipped", err)
	}
	// Asked for by name (dev clack -verify), it is a failure.
	if err := verifyPin(t.Context(), filepath.Join(t.TempDir(), "no-clack"), false); err == nil || errors.Is(err, errSkipped) {
		t.Errorf("err = %v, want a failure", err)
	}
}
