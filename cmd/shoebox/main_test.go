package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wisborg/shoebox/internal/importer"
	"github.com/wisborg/shoebox/internal/store"
)

func shoebox(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errs bytes.Buffer
	err := run(t.Context(), args, &out, &errs)
	return out.String(), errs.String(), err
}

// suggested are the commands an import's report suggests, each as the
// arguments a shell gives shoebox when it is run as printed; ok is false
// where there is no POSIX shell to run them, or they are PowerShell's
// (Windows).
func suggested(t *testing.T, out string) (cmds [][]string, ok bool) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return nil, false
	}
	if _, err := exec.LookPath("sh"); err != nil {
		return nil, false
	}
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
	return cmds, true
}

// writePhoto writes a small JPEG at path.
func writePhoto(t *testing.T, path string) {
	t.Helper()
	var b bytes.Buffer
	jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)), nil)
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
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
		!strings.Contains(out, "1 added to the album "+quoter(runtime.GOOS)("Bob's $HOME")+", which holds 1.\n") ||
		!strings.Contains(out, "Its title is its folder's name") {
		t.Fatalf("import said: %q", out)
	}
	// Its owner's alone (where the system says so: Windows has no modes).
	if info, err := os.Stat(data); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("data directory: %v, %v", info, err)
	}
	// The photo's files where the plan says: data/media/ab/cd/<id>/.
	if dirs, _ := filepath.Glob(filepath.Join(data, "media", "[a-z2-7][a-z2-7]", "[a-z2-7][a-z2-7]", "*")); len(dirs) != 1 {
		t.Errorf("photo directories in media/: %v", dirs)
	}
	// The commands it suggests, run as printed, do what they say: with the
	// title and the data directory as they are.
	m := regexp.MustCompile(`-publish ([a-z2-7]{26})\n`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no -publish command in %q", out)
	}
	id := m[1]
	if cmds, ok := suggested(t, out); ok {
		if len(cmds) != 2 {
			t.Fatalf("suggested %q", cmds)
		}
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
	} else if _, _, err := shoebox(t, "album", "-data", data, "-publish", id); err != nil {
		t.Fatal(err)
	}

	if out, _, err = shoebox(t, "album", "-data", data, "-title", "Holiday", "-unpublish", id); err != nil {
		t.Fatal(err)
	}
	if want := id + "  1 photos  unpublished  Holiday\n"; out != want {
		t.Errorf("album: %q, want %q", out, want)
	}
	// Again, retitled: not said to be its folder's name.
	out, _, err = shoebox(t, "import", "-data", data, folder)
	if err != nil || strings.Contains(out, "folder's name") || strings.Contains(out, "-title") || !strings.Contains(out, "The album is unpublished; published, it shows its photos' titles and captions too.") {
		t.Errorf("again: %q, %v", out, err)
	}
	if out, _, err = shoebox(t, "album", "-data", data, "-publish", id); err != nil {
		t.Fatal(err)
	}
	out, _, err = shoebox(t, "albums", "-data", data)
	if err != nil || !regexp.MustCompile(id+` +1 +published +Holiday\n`).MatchString(out) {
		t.Errorf("albums: %q, %v", out, err)
	}
	// Again, published, with a photo more: nothing to do, but the photo
	// is shown to anyone now, and that is said.
	b.Reset()
	jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 9, 9)), nil)
	os.WriteFile(filepath.Join(folder, "q.jpg"), b.Bytes(), 0o600)
	out, _, err = shoebox(t, "import", "-data", data, folder)
	if err != nil || strings.Contains(out, "unpublished") || strings.Contains(out, "shoebox album") ||
		!strings.Contains(out, "1 added to the published album 'Holiday', which holds 2: shown to anyone now.") {
		t.Errorf("again, published: %q, %v", out, err)
	}
	if out, _, err = shoebox(t, "import", "-data", data, folder); err != nil || !strings.HasSuffix(out, "0 added to the published album 'Holiday', which holds 2.\n") {
		t.Errorf("again, published, nothing new: %q, %v", out, err)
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
	cmds, ok := suggested(t, out)
	if !ok {
		t.Skip("no POSIX shell to run the commands suggested")
	}
	if len(cmds) == 0 {
		t.Errorf("no commands suggested: %q", out)
	}
	for _, cmd := range cmds {
		if slices.Contains(cmd, "-data") {
			t.Errorf("suggested %q", cmd)
		}
	}
}

// A folder that is not there, not a folder, or that cannot be listed,
// makes no Shoebox.
func TestImportOfNoFolder(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	file := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(file, nil, 0o600)
	folders := []string{filepath.Join(t.TempDir(), "nope"), file}
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		shut := filepath.Join(t.TempDir(), "shut")
		os.Mkdir(shut, 0o300)
		t.Cleanup(func() { os.Chmod(shut, 0o700) })
		folders = append(folders, shut)
	}
	for _, folder := range folders {
		if _, _, err := shoebox(t, "import", "-data", data, folder); err == nil {
			t.Errorf("%s imported", folder)
		}
		if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the data directory was made: %v", folder, err)
		}
	}
}

// A file's name is shown as it is unless a terminal would act on it.
func TestProgressIsPrintable(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	folder := t.TempDir()
	name := "x\x1b]0;owned\x07\r\u202eDONE.txt"
	joins := "\U0001F469\u200d\U0001F469 \u0645\u06cc\u200c\u062e.txt"
	if err := os.WriteFile(filepath.Join(folder, name), []byte("notes"), 0o600); err != nil {
		t.Skip(err)
	}
	os.WriteFile(filepath.Join(folder, "Caf\u00e9.txt"), []byte("notes"), 0o600)
	os.WriteFile(filepath.Join(folder, joins), []byte("notes"), 0o600)
	screenshot := "Screenshot 2026-11-30 at 10.00.00\u202fAM.txt"
	os.WriteFile(filepath.Join(folder, screenshot), []byte("notes"), 0o600)
	_, progress, err := shoebox(t, "import", "-data", data, folder)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(progress, "\x1b\x07\r\u202e") || !strings.Contains(progress, `x\x1b]0;owned\a\r\u202eDONE.txt`) || !strings.Contains(progress, "Caf\u00e9.txt") || !strings.Contains(progress, "\U0001F469\\u200d\U0001F469") ||
		!regexp.MustCompile(`(?m)^\d+/\d+  `+regexp.QuoteMeta(screenshot)+`  `).MatchString(progress) {
		t.Errorf("progress: %q", progress)
	}
}

func TestQuoter(t *testing.T) {
	for _, c := range []struct{ goos, in, want string }{
		{"darwin", "Bob's $HOME", `'Bob'\''s $HOME'`},
		{"linux", "a", "'a'"},
		{"windows", "Bob's $HOME", "'Bob''s $HOME'"},
		{"windows", "Bob\u2019s \u2018x\u201a\u201b", "'Bob\u2019\u2019s \u2018\u2018x\u201a\u201a\u201b\u201b'"},
	} {
		if got := quoter(c.goos)(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.goos, got, c.want)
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
	// Not said by the flag package: by exit, once (TestUsageSaysWhy).
	out, errs, err := shoebox(t, "import", "-nope", "x")
	if !errors.Is(err, errUsage) || out != "" || errs != "" {
		t.Errorf("an unknown flag: %v, %q, %q", err, out, errs)
	}
	if _, _, err := shoebox(t, "albums", "-h"); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: %v", err)
	}
	if out, _, err := shoebox(t, "help"); err != nil || !strings.HasPrefix(out, "usage:") {
		t.Errorf("help: %q, %v", out, err)
	}
}

func TestExit(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		said   string
	}{
		{nil, 0, ""},
		{flag.ErrHelp, 0, usage},
		{errUsage, 2, usage},
		// What is wrong, said before the usage.
		{usageError{`album takes an album, not 2: "a" "b"`}, 2, "shoebox: album takes an album, not 2: \"a\" \"b\"\n" + usage},
		// A file's name in an error is printed as the progress prints it.
		{fmt.Errorf("x\x1b]0;owned\x07\r\u202e.jpg: %w", context.Canceled), 1, "shoebox: \"x\\x1b]0;owned\\a\\r\\u202e.jpg: context canceled\"\n"},
		// Several errors, joined: a line each.
		{errors.Join(errors.New("a.jpg: context canceled"), errors.New("the album: closed")), 1, "shoebox: a.jpg: context canceled\nshoebox: the album: closed\n"},
		// A newline in a name is no new line, joined or not.
		{errors.Join(errors.New("a.jpg\nshoebox: fake: context canceled"), errors.New("the album: closed")), 1, "shoebox: \"a.jpg\\nshoebox: fake: context canceled\"\nshoebox: the album: closed\n"},
		// A join wrapped, as the importer wraps one with the file's name.
		{fmt.Errorf("%s: %w", "a.jpg", errors.Join(errors.New("disk I/O error"), errors.New("remove x: denied"))), 1, "shoebox: a.jpg: disk I/O error\nshoebox: remove x: denied\n"},
		// Wrapped, one error: one line.
		{fmt.Errorf("%s: %w", "a.jpg", context.Canceled), 1, "shoebox: a.jpg: context canceled\n"},
		// Two %w are one error, as written.
		{fmt.Errorf("one\ntwo: %w, %w", errors.New("a"), errors.New("b")), 1, "shoebox: \"one\\ntwo: a, b\"\n"},
		{errors.New(""), 1, "shoebox: \n"},
	} {
		var b bytes.Buffer
		if got := exit(&b, c.err); got != c.status || b.String() != c.said {
			t.Errorf("%v: %d, %q; want %d, %q", c.err, got, b.String(), c.status, c.said)
		}
	}
}

// On Windows, the commands are PowerShell's, and said to be.
func TestReportOnWindows(t *testing.T) {
	sum := importer.Summary{Album: store.Album{ID: "abc", Title: "Bob's", Photos: 1}, Proposed: "Bob's", Added: 1}
	var b bytes.Buffer
	report(&b, sum, `C:\Users\x\data`, "windows")
	want := "0 new, 0 already here, 0 failed, 0 not photos set aside.\n" +
		"1 added to the album 'Bob''s', which holds 1.\n" +
		"The album is unpublished; published, it shows its photos' titles and captions too. Its title is its folder's name: look at it before publishing it. In PowerShell:\n" +
		"  shoebox album -data 'C:\\Users\\x\\data' -title 'Bob''s' abc\n" +
		"  shoebox album -data 'C:\\Users\\x\\data' -publish abc\n"
	if b.String() != want {
		t.Errorf("%q\nwant %q", b.String(), want)
	}
	b.Reset()
	sum.Album.Title = "Holiday"
	report(&b, sum, "data", "windows")
	if !strings.Contains(b.String(), "The album is unpublished; published, it shows its photos' titles and captions too. In PowerShell:\n  shoebox album -publish abc\n") {
		t.Errorf("%q", b.String())
	}
	// What is public that was not is said, before the album.
	sum.Public = []importer.Photo{{ID: "p1", Name: "a.jpg"}, {ID: "p2", Name: "b\n.jpg"}}
	b.Reset()
	report(&b, sum, "data", "darwin")
	if !strings.Contains(b.String(), "Photos in published albums whose title or caption is not what it was there: 2. Anyone sees it now.\n  p1  a.jpg\n  p2  \"b\\n.jpg\"\n1 added") {
		t.Errorf("%q", b.String())
	}
	sum.Public = nil
	// Of one stopped, what is still to be put in an album, if there is none.
	b.Reset()
	report(&b, importer.Summary{Waiting: 3}, "data", "darwin")
	if !strings.HasSuffix(b.String(), "set aside.\n3 imported, but not in the album yet: import the folder again to put them there.\n") {
		t.Errorf("%q", b.String())
	}
	// Elsewhere, a POSIX shell's, and nothing said of it.
	b.Reset()
	report(&b, sum, "data", "darwin")
	if !strings.Contains(b.String(), "The album is unpublished; published, it shows its photos' titles and captions too.\n  shoebox album -publish abc\n") {
		t.Errorf("%q", b.String())
	}
}

func TestPrintable(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		// As they are.
		{"Caf\u00e9.jpg", "Caf\u00e9.jpg"},
		{"\u0645\u06cc\u062e \u0dc1\u0dca \U0001F600.jpg", "\u0645\u06cc\u062e \u0dc1\u0dca \U0001F600.jpg"},
		{"a\ufffdb", "a\ufffdb"},                           // the character itself, which is shown
		{`C:\Users\x\a\xffb.jpg`, `C:\Users\x\a\xffb.jpg`}, // backslashes, as they are
		// Quoted, with what draws nothing by itself escaped, wherever it is:
		// even where it draws something with what is beside it.
		{"\U0001F469\u200d\U0001F469.jpg", "\"\U0001F469\\u200d\U0001F469.jpg\""},
		{"\u0645\u06cc\u200c\u062e.jpg", "\"\u0645\u06cc\\u200c\u062e.jpg\""},
		{"\u0dc1\u0dca\u200d\u0dbb\u0dd3.jpg", "\"\u0dc1\u0dca\\u200d\u0dbb\u0dd3.jpg\""},
		{"\u2764\ufe0f.jpg", "\"\u2764\\ufe0f.jpg\""},
		{"1\ufe0f\u20e3.jpg", "\"1\\ufe0f\u20e3.jpg\""},
		{"\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F", "\"\U0001F3F4\\U000e0067\\U000e0062\\U000e0065\\U000e006e\\U000e0067\\U000e007f\""},
		{"a\xffb.jpg", `"a\xffb.jpg"`},
		{"IMG_\u200b1.jpg", `"IMG_\u200b1.jpg"`},
		{"IMG_0001\ufe0f.JPG", `"IMG_0001\ufe0f.JPG"`},
		{"\u2605\ufe00.jpg", "\"\u2605\\ufe00.jpg\""},
		{"a\u00adb", `"a\u00adb"`},
		{"a\u2028b", `"a\u2028b"`},
		{"IMG_\u31641.jpg", `"IMG_\u31641.jpg"`},
		{"\u2800.jpg", `"\u2800.jpg"`},
		{"a\u00a0b.jpg", "a\u00a0b.jpg"}, // the no-break spaces, shown as they are
		{"Screenshot 2026-11-30 at 10.00.00\u202fAM.png", "Screenshot 2026-11-30 at 10.00.00\u202fAM.png"},
		{"a\u2009b.jpg", `"a\u2009b.jpg"`},                  // other spaces that are not U+0020
		{"a\u2007b.jpg", `"a\u2007b.jpg"`},                  // a no-break space, but not one of the two
		{"x\u200b\u202fAM.png", "\"x\\u200b\u202fAM.png\""}, // quoted for another: still as it is
		{"a\u3000b.jpg", `"a\u3000b.jpg"`},
		{"a b.jpg", "a b.jpg"},
		{"a\x1b[2Jb\r", `"a\x1b[2Jb\r"`},
		{"\u0600\u0628", "\"\\u0600\u0628\""},
		// A name that holds what an escape looks like, and the character it
		// stands for: told apart.
		{"a\xff \\xff", `"a\xff \\xff"`},
		// A quote mark is quoted, so that one shown as it is holds none.
		{`say "hi".jpg`, `"say \"hi\".jpg"`},
	} {
		if got := printable(c.in); got != c.want {
			t.Errorf("printable(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// -data "" is no directory, not the current one.
func TestNoDataDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	folder := t.TempDir()
	for _, args := range [][]string{{"import", "-data", "", folder}, {"albums", "-data", ""}} {
		if _, _, err := shoebox(t, args...); err == nil || !strings.Contains(err.Error(), "-data names no directory") {
			t.Errorf("%q: %v", args, err)
		}
	}
	if entries, _ := os.ReadDir("."); len(entries) != 0 {
		t.Errorf("made here: %v", entries)
	}
}

// The commands that read and change albums make nothing in media/.
func TestAlbumsLeaveTheLibraryBe(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	folder := t.TempDir()
	var b bytes.Buffer
	jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)), nil)
	os.WriteFile(filepath.Join(folder, "p.jpg"), b.Bytes(), 0o600)
	if _, _, err := shoebox(t, "import", "-data", data, folder); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(data, "media"))
	if _, _, err := shoebox(t, "albums", "-data", data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "media")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("media/: %v", err)
	}
}

func TestReportUnread(t *testing.T) {
	for _, c := range []struct {
		sum  importer.Summary
		want string
	}{
		{importer.Summary{Unread: true}, "Whether the folder has an album could not be read.\n"},
		{importer.Summary{Unread: true, Album: store.Album{ID: "abc"}, Added: 2, Counts: [5]int{importer.New: 2}}, "2 added to the album abc, which could not be read since.\n"},
	} {
		var b bytes.Buffer
		report(&b, c.sum, "data", "darwin")
		if !strings.HasSuffix(b.String(), c.want) || strings.Contains(b.String(), "no album was made") {
			t.Errorf("%q, want ...%q", b.String(), c.want)
		}
	}
}

// An import says what it read of sidecars and of photos already here, and
// what of a photo's metadata it could not.
func TestImportSaysWhatItReadOfMetadata(t *testing.T) {
	data, folder := filepath.Join(t.TempDir(), "data"), t.TempDir()
	path := filepath.Join(folder, "p.jpg")
	writePhoto(t, path)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Two IPTC resources that differ, apart: which is meant is not plain.
	for _, n := range []string{"1", "2"} {
		iptc := "Photoshop 3.0\x008BIM\x04\x04\x00\x00\x00\x00\x00\x06\x1c\x02\x78\x00\x01" + n
		seg := append([]byte{0xff, 0xed, 0, byte(len(iptc) + 2)}, iptc...)
		b = slices.Concat(b[:2], []byte{0xff, 0xe0, 0, 3, 'x'}, seg, b[2:])
	}
	os.WriteFile(path, b, 0o600)
	const rdf = `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"/>`
	for _, c := range []struct {
		sidecar          string
		out, notOut, err string
	}{
		{rdf, "1 new, 0 already here, 0 failed, 0 not photos set aside.\n1 sidecars (.xmp) read with their photos.\n", "read now", "  some of its metadata could not be read: IPTC: "},
		{rdf + " ", "The metadata of 1 already here was read now, or has changed.\n", "", "p.xmp  read with its photo\n"},
	} {
		os.WriteFile(filepath.Join(folder, "p.xmp"), []byte(c.sidecar), 0o600)
		out, stderr, err := shoebox(t, "import", "-data", data, folder)
		if err != nil || !strings.Contains(out, c.out) || c.notOut != "" && strings.Contains(out, c.notOut) || !strings.Contains(stderr, c.err) {
			t.Errorf("%q, %q, %v; want %q, %q", out, stderr, err, c.out, c.err)
		}
	}
}

// syncBuffer is a bytes.Buffer safe to write from one goroutine and read
// from another.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// imported is a data directory with an album of one photo, published.
func imported(t *testing.T) string {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	folder := t.TempDir()
	writePhoto(t, filepath.Join(folder, "p.jpg"))
	out, _, err := shoebox(t, "import", "-data", data, folder)
	if err != nil {
		t.Fatal(err)
	}
	id := regexp.MustCompile(`-publish ([a-z2-7]{26})`).FindStringSubmatch(out)[1]
	if _, _, err := shoebox(t, "album", "-data", data, "-publish", id); err != nil {
		t.Fatal(err)
	}
	return data
}

// serve serves on loopback alone, until it is stopped.
func TestServe(t *testing.T) {
	data := imported(t)
	ctx, cancel := context.WithCancel(t.Context())
	var out, errs syncBuffer
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"serve", "-data", data, "-addr", "127.0.0.1:0"}, &out, &errs) }()
	var url string
	for deadline := time.Now().Add(10 * time.Second); url == ""; time.Sleep(10 * time.Millisecond) {
		if m := regexp.MustCompile(`http://127\.0\.0\.1:\d+/`).FindString(out.String()); m != "" {
			url = m
		}
		if time.Now().After(deadline) {
			t.Fatalf("not serving: %q %q", out.String(), errs.String())
		}
	}
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "1 photo") {
		t.Errorf("%d:\n%s", resp.StatusCode, body)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("stopped: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop")
	}
}

// Photos whose captions an older Shoebox chose have them chosen again, by an
// import, though it is of other photos, and before any page is served.
func TestCaptionsChosenAgain(t *testing.T) {
	data := imported(t)
	open := func(use func(*store.Store)) {
		t.Helper()
		st, err := store.Open(t.Context(), filepath.Join(data, "shoebox.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		use(st)
	}
	var id string
	open(func(st *store.Store) {
		albums, err := st.Albums(t.Context())
		if err != nil || len(albums) != 1 {
			t.Fatal(albums, err)
		}
		ids, err := st.AlbumPhotos(t.Context(), albums[0].ID)
		if err != nil || len(ids) == 0 {
			t.Fatal(ids, err)
		}
		id = ids[0]
		if err := st.SetPublished(t.Context(), albums[0].ID, true); err != nil {
			t.Fatal(err)
		}
	})
	for _, how := range []string{"import", "serve"} {
		open(func(st *store.Store) {
			if _, err := st.Describe(t.Context(), id, 0, func(s *store.Said, _ func() ([]store.Metadata, error)) (store.Texts, error) {
				if len(s.Readings) != 1 {
					t.Errorf("readings: %+v", s.Readings)
				}
				return store.Texts{Title: "old"}, nil
			}); err != nil {
				t.Fatal(err)
			}
		})
		var errs syncBuffer
		if how == "import" {
			var out bytes.Buffer
			run(t.Context(), []string{"import", "-data", data, t.TempDir()}, &out, &errs)
		} else {
			ctx, cancel := context.WithCancel(t.Context())
			var out syncBuffer
			done := make(chan error, 1)
			go func() { done <- run(ctx, []string{"serve", "-data", data, "-addr", "127.0.0.1:0"}, &out, &errs) }()
			for deadline := time.Now().Add(10 * time.Second); !strings.Contains(out.String(), "Serving") && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if !strings.Contains(errs.String(), "Choosing the captions of the photos already here (1).\nPhotos in published albums whose title or caption is not what it was there: 1. Anyone sees it now.\n") {
			t.Errorf("%s said %q", how, errs.String())
		}
		open(func(st *store.Store) {
			if ids, err := st.Undescribed(t.Context(), 1); err != nil || len(ids) != 0 {
				t.Errorf("%s left %q, %v", how, ids, err)
			}
		})
	}
}

// A photo's title and caption are set by hand, by its id or its address,
// said, and set back.
func TestPhoto(t *testing.T) {
	data := imported(t)
	st, err := store.Open(t.Context(), filepath.Join(data, "shoebox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	albums, _ := st.Albums(t.Context())
	ids, _ := st.AlbumPhotos(t.Context(), albums[0].ID)
	id := ids[0]
	if err := st.SetPublished(t.Context(), albums[0].ID, false); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		args []string
		want string
	}{
		{[]string{id}, "No title.\nNo caption.\n"},
		{[]string{"-title", "T", id, "-caption", "a\nb\x1b"}, "Its title (set by hand):\n  T\nIts caption (set by hand):\n  a\n  b\n"},
		{[]string{"http://127.0.0.1:8080/albums/x/photos/" + id, "-title", ""}, "No title (set by hand).\nIts caption (set by hand):\n  a\n  b\n"},
		{[]string{id, "-reset"}, "No title.\nNo caption.\n"},
		{[]string{id, "-title", "P"}, "Its title (set by hand):\n  P\nNo caption.\nIt is in a published album: anyone sees this now.\n"},
	} {
		if i == 4 {
			if err := st.SetPublished(t.Context(), albums[0].ID, true); err != nil {
				t.Fatal(err)
			}
		}
		if out, _, err := shoebox(t, append([]string{"photo", "-data", data}, c.args...)...); err != nil || out != c.want {
			t.Errorf("%q: %q, %v; want %q", c.args, out, err, c.want)
		}
	}
	// The album says it all, before it is published too.
	if err := st.SetPublished(t.Context(), albums[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if out, _, err := shoebox(t, "album", "-data", data, "-photos", albums[0].ID); err != nil || !strings.HasSuffix(out, "    title:\n      P\n") {
		t.Errorf("%q, %v; want its title alone", out, err)
	}
	if _, _, err := shoebox(t, "photo", "-data", data, "-caption", "a\nb\u202e", id); err != nil {
		t.Fatal(err)
	}
	out, _, err := shoebox(t, "album", "-data", data, "-photos", albums[0].ID)
	if want := "\n1  " + id + "\n    title:\n      P\n    caption:\n      a\n      \"b\\u202e\"\n"; err != nil || !strings.HasSuffix(out, want) {
		t.Errorf("%q, %v; want at its end %q", out, err, want)
	}
	if out, _, err := shoebox(t, "album", "-data", data, albums[0].ID); err != nil || strings.Contains(out, id) {
		t.Errorf("%q, %v", out, err)
	}
	if _, _, err := shoebox(t, "photo", "-data", data, "none"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("no photo: %v", err)
	}
}

func TestServeOnLoopbackAlone(t *testing.T) {
	data := imported(t)
	for _, addr := range []string{"0.0.0.0:0", ":0"} {
		// With a deadline: a serve that wrongly starts fails the test when
		// it stops, rather than holding it until go test's own timeout.
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		var out, errs bytes.Buffer
		err := run(ctx, []string{"serve", "-data", data, "-addr", addr}, &out, &errs)
		cancel()
		if err == nil || !strings.Contains(err.Error(), "not a loopback address") {
			t.Errorf("%s: %v", addr, err)
		}
	}
	// Refused, it changed nothing: not media/, which it would have made,
	// nor the database. With a deadline, as above.
	if err := os.RemoveAll(filepath.Join(data, "media")); err != nil {
		t.Fatal(err)
	}
	refused, cancelRefused := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelRefused()
	var rout, rerrs bytes.Buffer
	if err := run(refused, []string{"serve", "-data", data, "-addr", "0.0.0.0:0"}, &rout, &rerrs); err == nil || !strings.Contains(err.Error(), "not a loopback address") {
		t.Fatalf("refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "media")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("media/ made: %v", err)
	}
	// Its port taken by another: nothing changed either.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	if err := run(refused, []string{"serve", "-data", data, "-addr", taken.Addr().String()}, &rout, &rerrs); err == nil || runtime.GOOS != "windows" && !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("on a port taken: %v", err) // Windows's is WSAEADDRINUSE
	}
	if _, err := os.Stat(filepath.Join(data, "media")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("port taken: media/ made: %v", err)
	}
	// A data directory of no Shoebox, and a port taken: the first said.
	if err := run(refused, []string{"serve", "-data", filepath.Join(t.TempDir(), "typo"), "-addr", taken.Addr().String()}, &rout, &rerrs); err == nil || !strings.Contains(err.Error(), "no Shoebox in") {
		t.Errorf("no Shoebox, port taken: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var out, errs bytes.Buffer
	err = run(ctx, []string{"serve", "-data", filepath.Join(t.TempDir(), "none"), "-addr", "127.0.0.1:0"}, &out, &errs)
	if err == nil || !strings.Contains(err.Error(), "no Shoebox in") {
		t.Errorf("no data: %v", err)
	}
}

// Options go before, after or among a command's arguments, by the flag
// package's rules: one that takes a value takes the next argument, unless
// written -name=value; "-" alone is an argument; "--" ends the options.
func TestParseOptionsAnywhere(t *testing.T) {
	for _, c := range []struct {
		args    []string
		rest    []string
		title   string
		publish bool
	}{
		{[]string{"id", "-publish"}, []string{"id"}, "", true},
		{[]string{"-publish", "id"}, []string{"id"}, "", true},
		{[]string{"-title", "T", "id"}, []string{"id"}, "T", false},
		{[]string{"id", "-title", "T", "-publish"}, []string{"id"}, "T", true},
		{[]string{"id", "--title", "T"}, []string{"id"}, "T", false},
		{[]string{"id", "-title=T"}, []string{"id"}, "T", false},
		{[]string{"-title", "-publish", "id"}, []string{"id"}, "-publish", false},
		{[]string{"-title", "id", "x"}, []string{"x"}, "id", false},
		{[]string{"id", "-publish=false"}, []string{"id"}, "", false},
		{[]string{"-publish", "--", "-title", "id"}, []string{"-title", "id"}, "", true},
		{[]string{"-", "-publish"}, []string{"-"}, "", true},
		{[]string{"a", "-publish", "b"}, []string{"a", "b"}, "", true},
	} {
		fs := flag.NewFlagSet("shoebox album", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		title := fs.String("title", "", "")
		publish := fs.Bool("publish", false, "")
		rest, err := parse(fs, c.args, len(c.rest), "an album")
		if err != nil || !slices.Equal(rest, c.rest) || *title != c.title || *publish != c.publish {
			t.Errorf("%q: %q, %q, %v, %v; want %q, %q, %v", c.args, rest, *title, *publish, err, c.rest, c.title, c.publish)
		}
	}
	for _, c := range []struct {
		args []string
		want error
	}{
		{[]string{"id", "-title"}, usageError{`album: "-title" needs a value`}},
		{[]string{"id", "-nope"}, usageError{`album has no option "-nope"`}},
		{[]string{"id", "-publish=maybe"}, usageError{`album: "-publish=maybe" takes true or false`}},
		{[]string{"id", "-publish="}, usageError{`album: "-publish=" takes true or false`}},
		{[]string{"id", "-h"}, flag.ErrHelp},
		{[]string{"id", "--help"}, flag.ErrHelp},
	} {
		fs := flag.NewFlagSet("shoebox album", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.String("title", "", "")
		fs.Bool("publish", false, "")
		if _, err := parse(fs, c.args, 1, "an album"); err != c.want {
			t.Errorf("%q: %v, want %v", c.args, err, c.want)
		}
	}
}

// A command line not as usage says is said to be, and why, before the
// usage: what was typed quoted, in ASCII.
func TestUsageSaysWhy(t *testing.T) {
	for _, c := range []struct {
		args []string
		why  string
	}{
		{nil, "no command"},
		{[]string{"nope\u202e"}, `no command "nope\u202e"`},
		{[]string{"import"}, "import needs a folder"},
		{[]string{"import", "a", "b"}, `import takes a folder, not 2: "a" "b"`},
		{[]string{"album", "a", "-publish", "b"}, `album takes an album, not 2: "a" "b"`},
		{[]string{"albums", "x\x1b"}, `albums takes no arguments: "x\x1b"`},
		{[]string{"serve", "x"}, `serve takes no arguments: "x"`},
		{[]string{"albums", "x", "-\x1b]0;owned\a"}, `albums has no option "-\x1b]0;owned\a"`}, // not echoed raw
		{[]string{"album", "id", "-title"}, `album: "-title" needs a value`},
		{[]string{"album", "id", "-publish=\u202eyes"}, `album: "-publish=\u202eyes" takes true or false`},
		{[]string{"album", "id", "-publish", "-unpublish"}, "album takes -publish or -unpublish, not both"},
		{[]string{"-data", "d", "albums"}, `an option goes after its command: "-data"`},
		{[]string{"--title=x", "album"}, `an option goes after its command: "--title=x"`},
		{[]string{"--version"}, `no command "--version"`},
		{[]string{"--"}, `no command "--"`},
		{[]string{"data"}, `no command "data"`},
		{[]string{"serve", "Cafe\u0301"}, `serve takes no arguments: "Cafe\u0301"`}, // a mark, not left to sit on the quote
	} {
		_, _, err := shoebox(t, c.args...)
		var b bytes.Buffer
		if status := exit(&b, err); status != 2 || b.String() != "shoebox: "+c.why+"\n"+usage {
			t.Errorf("%q: %d, %q; want %q", c.args, status, b.String(), c.why)
		}
	}
}

// The album command takes its options after the album too, as it was
// first tried by hand: "album <id> -publish".
func TestAlbumOptionsAfter(t *testing.T) {
	data := t.TempDir()
	folder := filepath.Join(t.TempDir(), "Trip")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	writePhoto(t, filepath.Join(folder, "p.jpg"))
	if _, _, err := shoebox(t, "import", folder, "-data", data); err != nil {
		t.Fatal(err)
	}
	out, _, err := shoebox(t, "albums", "-data", data)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	id := strings.Fields(lines[len(lines)-1])[0]
	if _, _, err := shoebox(t, "album", id, "-title", "Summer", "-publish", "-data", data); err != nil {
		t.Fatal(err)
	}
	out, _, err = shoebox(t, "albums", "-data", data)
	if err != nil || !strings.Contains(out, "published") || strings.Contains(out, "unpublished") || !strings.Contains(out, "Summer") {
		t.Errorf("%q, %v", out, err)
	}
}
