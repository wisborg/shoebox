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
	"strings"
	"testing"
)

func shoebox(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errs bytes.Buffer
	err := run(t.Context(), args, &out, &errs)
	return out.String(), errs.String(), err
}

func TestImportThenPublish(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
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
	id := regexp.MustCompile(`shoebox album -publish ([a-z2-7]{26})`).FindStringSubmatch(out)
	if id == nil || !strings.Contains(out, `"Bob's $HOME": 1 new, 0 already here, 0 failed, 0 not photos set aside; 1 added`) {
		t.Fatalf("import said: %q", out)
	}
	// The title, quoted for the shell, is run as it reads.
	cmd := regexp.MustCompile(`shoebox album -title (.*) [a-z2-7]{26}\n`).FindStringSubmatch(out)
	if cmd == nil {
		t.Fatalf("no -title command in %q", out)
	}
	if echoed, err := exec.Command("sh", "-c", "printf %s "+cmd[1]).Output(); err != nil || string(echoed) != "Bob's $HOME" {
		t.Errorf("the shell reads %s as %q, %v", cmd[1], echoed, err)
	}
	if info, err := os.Stat(data); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("data directory: %v, %v", info, err)
	}

	if out, _, err = shoebox(t, "album", "-data", data, "-title", "Holiday", "-publish", id[1]); err != nil {
		t.Fatal(err)
	}
	if want := id[1] + "  1 photos  published  Holiday\n"; out != want {
		t.Errorf("album: %q, want %q", out, want)
	}
	out, _, err = shoebox(t, "albums", "-data", data)
	if err != nil || !regexp.MustCompile(id[1]+` +1 +published +Holiday\n`).MatchString(out) {
		t.Errorf("albums: %q, %v", out, err)
	}
	// -title "" is a title given, and refused, not no title.
	if _, _, err = shoebox(t, "album", "-data", data, "-title", "", id[1]); err == nil {
		t.Error("an empty title was taken")
	}
	if out, _, err = shoebox(t, "album", "-data", data, "-unpublish", id[1]); err != nil || !strings.Contains(out, "unpublished  Holiday") {
		t.Errorf("unpublish: %q, %v", out, err)
	}
	if _, _, err = shoebox(t, "album", "-data", data, "-publish", "-unpublish", id[1]); err == nil {
		t.Error("-publish -unpublish taken")
	}
	if _, _, err = shoebox(t, "album", "-data", data, "-publish", strings.Repeat("a", 26)); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("an album that is not there: %v", err)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"import"}, {"import", "a", "b"}, {"albums", "x"}, {"album"}} {
		if _, _, err := shoebox(t, args...); !errors.Is(err, errUsage) {
			t.Errorf("%q: %v, want errUsage", args, err)
		}
	}
	if _, _, err := shoebox(t, "import", "-nope", "x"); err == nil || errors.Is(err, errUsage) {
		t.Errorf("an unknown flag: %v", err)
	}
	if _, _, err := shoebox(t, "albums", "-h"); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: %v", err)
	}
	if out, _, err := shoebox(t, "help"); err != nil || !strings.HasPrefix(out, "usage:") {
		t.Errorf("help: %q, %v", out, err)
	}
}
