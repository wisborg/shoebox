package main

import (
	"bytes"
	"errors"
	"flag"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func shoebox(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errs bytes.Buffer
	err := run(t.Context(), args, &out, &errs)
	return out.String(), errs.String(), err
}

// suggested are the commands an import's report suggests, each as the
// arguments a shell gives shoebox when it is run as printed.
func suggested(t *testing.T, out string) [][]string {
	t.Helper()
	var cmds [][]string
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "shoebox ") {
			continue
		}
		args, err := exec.Command("sh", "-c", `shoebox() { printf '%s\0' "$@"; }; `+line).Output()
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		cmds = append(cmds, strings.Split(strings.TrimSuffix(string(args), "\x00"), "\x00"))
	}
	return cmds
}

func TestImportThenPublish(t *testing.T) {
	data := filepath.Join(t.TempDir(), "my data's $HOME")
	folder := filepath.Join(t.TempDir(), "Bob's $HOME")
	os.Mkdir(folder, 0o700)
	var b bytes.Buffer
	jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)), nil)
	os.WriteFile(filepath.Join(folder, "p.jpg"), b.Bytes(), 0o600)

	// Not yet a Shoebox: refused, and none made.
	if _, _, err := shoebox(t, "albums", "-data", data); err == nil || !strings.Contains(err.Error(), "no Shoebox in") {
		t.Fatalf("albums before any import: %v", err)
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("data directory made: %v", err)
	}

	out, progress, err := shoebox(t, "import", "-data", data, folder)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(progress, "1/1  p.jpg  new") {
		t.Errorf("progress: %q", progress)
	}
	if !strings.Contains(out, "1 new, 0 already here, 0 failed, 0 not photos set aside.\n") ||
		!strings.Contains(out, "1 added to the album 'Bob'\\''s $HOME', which holds 1.\n") ||
		!strings.Contains(out, "Its title is its folder's name") {
		t.Fatalf("import said: %q", out)
	}
	if info, err := os.Stat(data); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("data directory: %v, %v", info, err)
	}
	// The commands it suggests, run as printed, do what they say: with the
	// title and the data directory as they are.
	cmds := suggested(t, out)
	if len(cmds) != 2 {
		t.Fatalf("suggested %q", cmds)
	}
	id := cmds[1][len(cmds[1])-1]
	if want := []string{"album", "-data", data, "-title", "Bob's $HOME", id}; !slices.Equal(cmds[0], want) {
		t.Errorf("suggested %q, want %q", cmds[0], want)
	}
	if want := []string{"album", "-data", data, "-publish", id}; !slices.Equal(cmds[1], want) {
		t.Errorf("suggested %q, want %q", cmds[1], want)
	}
	for _, cmd := range cmds {
		if _, _, err := shoebox(t, cmd...); err != nil {
			t.Fatalf("%q: %v", cmd, err)
		}
	}

	if out, _, err = shoebox(t, "album", "-data", data, "-title", "Holiday", "-unpublish", id); err != nil {
		t.Fatal(err)
	}
	if want := id + "  1 photos  unpublished  Holiday\n"; out != want {
		t.Errorf("album: %q, want %q", out, want)
	}
	// Again, retitled: not said to be its folder's name.
	out, _, err = shoebox(t, "import", "-data", data, folder)
	if err != nil || strings.Contains(out, "folder's name") || strings.Contains(out, "-title") || !strings.Contains(out, "The album is unpublished.") {
		t.Errorf("again: %q, %v", out, err)
	}
	if out, _, err = shoebox(t, "album", "-data", data, "-publish", id); err != nil {
		t.Fatal(err)
	}
	out, _, err = shoebox(t, "albums", "-data", data)
	if err != nil || !regexp.MustCompile(id+` +1 +published +Holiday\n`).MatchString(out) {
		t.Errorf("albums: %q, %v", out, err)
	}
	// Again, published: nothing more to do.
	out, _, err = shoebox(t, "import", "-data", data, folder)
	if err != nil || strings.Contains(out, "unpublished") || strings.Contains(out, "shoebox album") {
		t.Errorf("again, published: %q, %v", out, err)
	}
	// -title "" is a title given, and refused, not no title.
	if _, _, err = shoebox(t, "album", "-data", data, "-title", "", id); err == nil {
		t.Error("an empty title was taken")
	}
	if _, _, err = shoebox(t, "album", "-data", data, "-publish", "-unpublish", id); err == nil {
		t.Error("-publish -unpublish taken")
	}
	if _, _, err = shoebox(t, "album", "-data", data, "-publish", strings.Repeat("a", 26)); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("an album that is not there: %v", err)
	}
}

// Into ./data: the commands suggested need no -data.
func TestImportIntoTheDefault(t *testing.T) {
	t.Chdir(t.TempDir())
	folder := filepath.Join(t.TempDir(), "f")
	os.Mkdir(folder, 0o700)
	var b bytes.Buffer
	jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)), nil)
	os.WriteFile(filepath.Join(folder, "p.jpg"), b.Bytes(), 0o600)
	out, _, err := shoebox(t, "import", folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range suggested(t, out) {
		if slices.Contains(cmd, "-data") {
			t.Errorf("suggested %q", cmd)
		}
	}
}

func TestImportOfNoPhotos(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	folder := t.TempDir()
	os.WriteFile(filepath.Join(folder, "notes.txt"), []byte("notes"), 0o600)
	out, _, err := shoebox(t, "import", "-data", data, folder)
	if err != nil || out != "0 new, 0 already here, 0 failed, 1 not photos set aside.\nNo photo was imported, so no album was made.\n" {
		t.Errorf("%q, %v", out, err)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"import"}, {"import", "a", "b"}, {"albums", "x"}, {"album"}} {
		if _, _, err := shoebox(t, args...); !errors.Is(err, errUsage) {
			t.Errorf("%q: %v, want errUsage", args, err)
		}
	}
	// Said once, by the flag package, with the usage.
	out, errs, err := shoebox(t, "import", "-nope", "x")
	if !errors.Is(err, errFlags) || out != "" || strings.Count(errs, "-nope") != 1 || !strings.Contains(errs, "usage:") {
		t.Errorf("an unknown flag: %v, %q, %q", err, out, errs)
	}
	if _, _, err := shoebox(t, "albums", "-h"); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: %v", err)
	}
	if out, _, err := shoebox(t, "help"); err != nil || !strings.HasPrefix(out, "usage:") {
		t.Errorf("help: %q, %v", out, err)
	}
}
