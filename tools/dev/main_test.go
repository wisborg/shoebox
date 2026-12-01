package main

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// git runs git in dir for a test: without the developer's global config
// (hooks, signing, templates), as a fixed author.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := gitIn(t.Context(), dir, args...)
	cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// repo makes a git repository of files (name to contents) in a fresh
// directory, with one commit, and returns the directory and the commit.
func repo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string { return git(t, dir, args...) }
	git("init", "-q")
	for name, body := range files {
		must(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
	}
	git("add", "-A")
	git("-c", "commit.gpgsign=false", "commit", "-q", "-m", "c")
	return dir, git("rev-parse", "HEAD")
}

func TestExtractWritesTheCommitsTreeAsStored(t *testing.T) {
	dir, commit := repo(t, map[string]string{"a/b/c.css": "x {\n}\n", "top.txt": "top\n"})
	// What git archive would apply, of the clone's own: not applied.
	must(t, os.MkdirAll(filepath.Join(dir, ".git/info"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, ".git/info/attributes"), []byte("* text eol=crlf\n"), 0o644))
	git(t, dir, "config", "core.autocrlf", "true")
	out := t.TempDir()
	if err := extract(t.Context(), dir, commit, out); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a/b/c.css": "x {\n}\n", "top.txt": "top\n"} {
		if got, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestExtractRefusesLinks(t *testing.T) {
	dir, _ := repo(t, map[string]string{"a.txt": "a"})
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "link")))
	git(t, dir, "add", "link")
	git(t, dir, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "link")
	if err := extract(t.Context(), dir, git(t, dir, "rev-parse", "HEAD"), t.TempDir()); err == nil {
		t.Error("a link was taken")
	}
}

// A clone's replace objects would give other bytes for the same blob id:
// not followed.
func TestExtractIgnoresReplaceObjects(t *testing.T) {
	dir, commit := repo(t, map[string]string{"a.txt": "the commit's\n"})
	blob := git(t, dir, "rev-parse", "HEAD:a.txt")
	must(t, os.WriteFile(filepath.Join(dir, "other.txt"), []byte("another's\n"), 0o644))
	replacement := git(t, dir, "hash-object", "-w", "other.txt")
	git(t, dir, "replace", blob, replacement)
	out := t.TempDir()
	if err := extract(t.Context(), dir, commit, out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(out, "a.txt")); string(got) != "the commit's\n" {
		t.Errorf("a.txt = %q: the replacement was followed", got)
	}
}

func TestWriteFileKeepsInsideItsRoot(t *testing.T) {
	outer := t.TempDir()
	dir := filepath.Join(outer, "in")
	must(t, os.Mkdir(dir, 0o755))
	root, err := os.OpenRoot(dir)
	must(t, err)
	defer root.Close()
	must(t, root.MkdirAll("a/b", 0o755))
	must(t, writeFile(root, "a/b/c.txt", []byte("hello"), false))
	if got, err := os.ReadFile(filepath.Join(dir, "a/b/c.txt")); err != nil || string(got) != "hello" {
		t.Errorf("a/b/c.txt = %q, %v", got, err)
	}
	for _, name := range []string{"../escaped.txt", "/abs.txt", "a/../../escaped.txt"} {
		if err := writeFile(root, name, []byte("x"), false); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	if _, err := os.Stat(filepath.Join(outer, "escaped.txt")); err == nil {
		t.Error("a file was written outside the root")
	}
}

func TestReadObjectTakesOnlyWhatWasAskedFor(t *testing.T) {
	ok := "0123 blob 5\nhello\n"
	if data, err := readObject(bufio.NewReader(strings.NewReader(ok)), "0123", "blob"); err != nil || string(data) != "hello" {
		t.Errorf("%q, %v", data, err)
	}
	for _, bad := range []string{"0124 blob 5\nhello\n", "0123 tree 5\nhello\n", "0123 blob 5\nhello!", "0123 blob -1\n", "0123 blob 5x\nhello\n", "0123 missing\n"} {
		if _, err := readObject(bufio.NewReader(strings.NewReader(bad)), "0123", "blob"); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}

// A clone whose object has other bytes than its id says -- tampered, or
// from an alternate store -- is found out, whatever way git had to give
// them: every object is hashed as git hashes it.
func TestExtractRefusesAnObjectThatIsNotItsId(t *testing.T) {
	dir, commit := repo(t, map[string]string{"a.txt": "the commit's\n"})
	blob := git(t, dir, "rev-parse", "HEAD:a.txt")
	var forged bytes.Buffer
	z := zlib.NewWriter(&forged)
	z.Write([]byte("blob 7\x00forged\n"))
	z.Close()
	loose := filepath.Join(dir, ".git/objects", blob[:2], blob[2:])
	must(t, os.Chmod(loose, 0o644))
	must(t, os.WriteFile(loose, forged.Bytes(), 0o644))
	err := extract(t.Context(), dir, commit, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "hashes to") {
		t.Errorf("a forged object: %v", err)
	}
}

// Two names a case-insensitive disk takes for one are refused there, not
// one written over the other; where the disk tells them apart, both are
// written.
func TestExtractNeverWritesOneNameOverAnother(t *testing.T) {
	// Committed through the index, with no files of their own: a disk
	// that folds case could not hold both.
	dir, _ := repo(t, map[string]string{"keep.txt": "k\n"})
	for name, body := range map[string]string{"Theme.ts": "upper\n", "theme.ts": "lower\n"} {
		must(t, os.WriteFile(filepath.Join(dir, "body"), []byte(body), 0o644))
		id := git(t, dir, "hash-object", "-w", "body")
		git(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+id+","+name)
	}
	git(t, dir, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "both")
	commit := git(t, dir, "rev-parse", "HEAD")
	out := t.TempDir()
	probe := filepath.Join(out, "Probe")
	must(t, os.WriteFile(probe, nil, 0o644))
	_, folds := os.Stat(filepath.Join(out, "probe"))
	must(t, os.Remove(probe))
	err := extract(t.Context(), dir, commit, out)
	if folds == nil {
		if err == nil {
			t.Error("two names the disk takes for one were both written")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"Theme.ts": "upper\n", "theme.ts": "lower\n"} {
		if got, _ := os.ReadFile(filepath.Join(out, name)); string(got) != want {
			t.Errorf("%s = %q", name, got)
		}
	}
}

func TestGitIsAimedAtTheRepositoryNamed(t *testing.T) {
	clack, commit := repo(t, map[string]string{"a.txt": "a"})
	other, _ := repo(t, map[string]string{"b.txt": "b"})
	// A hook's GIT_DIR, of another repository: not followed.
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	out, err := gitOutput(t.Context(), clack, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(out)) != commit {
		t.Errorf("rev-parse HEAD = %q, %v; want %s", out, err, commit)
	}
	// A directory inside a repository is not one of its own, nor is .git,
	// nor a bare repository.
	must(t, os.Mkdir(filepath.Join(clack, "sub"), 0o755))
	bare := filepath.Join(t.TempDir(), "bare.git")
	git(t, clack, "clone", "-q", "--bare", clack, bare)
	for _, not := range []string{filepath.Join(clack, "sub"), filepath.Join(clack, ".git"), filepath.Join(clack, ".git/objects"), bare} {
		if err := isRepository(t.Context(), not); err == nil {
			t.Errorf("%s was taken for a repository of its own", not)
		}
	}
	if err := isRepository(t.Context(), clack); err != nil {
		t.Error(err)
	}
	// Named relatively, as the default ../clack is.
	t.Chdir(filepath.Join(clack, "sub"))
	if err := isRepository(t.Context(), ".."); err != nil {
		t.Errorf("relative: %v", err)
	}
}

func TestClackArgs(t *testing.T) {
	was := callerDir
	t.Cleanup(func() { callerDir = was })
	callerDir = "/somewhere/shoebox/web"
	for _, c := range []struct {
		args       []string
		rev, repo  string
		verify, ok bool
	}{
		{[]string{"abc"}, "abc", defaultClack, false, true},
		{[]string{"abc", "-from", "../../clack"}, "abc", "/somewhere/clack", false, true},
		{[]string{"-from", "/abs/clack", "abc"}, "abc", "/abs/clack", false, true},
		{[]string{"-verify"}, "", defaultClack, true, true},
		{[]string{"abc", "extra"}, "", "", false, false},
		{[]string{"-verify", "abc"}, "", "", false, false},
		{[]string{"abc", "-verify"}, "", "", false, false},
		{nil, "", "", false, false},
	} {
		rev, repo, verify, err := clackArgs(c.args)
		if (err == nil) != c.ok || (c.ok && (rev != c.rev || repo != c.repo || verify != c.verify)) {
			t.Errorf("%q: %q %q %v %v", c.args, rev, repo, verify, err)
		}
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

func TestWritePinLeavesNothingOfAFailedWrite(t *testing.T) {
	inPin(t)
	before, _ := os.ReadFile(filepath.Join(pinDir, pinFile))
	// The pin's own staging file cannot be written: a directory is there.
	must(t, os.Mkdir(filepath.Join(pinDir, pinFile+".new"), 0o755))
	built := map[string][]byte{"clack.min.js": []byte("js2"), "clack.min.js.map": []byte("map2")}
	if err := writePin("0123456789abcdef0123456789abcdef01234567", built); err == nil {
		t.Fatal("written, though it could not be")
	}
	// What was staged is gone (the empty directory in the way too).
	entries, _ := os.ReadDir(pinDir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".new") {
			t.Errorf("%s left behind", e.Name())
		}
	}
	if err := checkPin(); err != nil {
		t.Errorf("the old pin is not whole: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(pinDir, pinFile))
	if string(after) != string(before) {
		t.Error("the pin changed")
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
		"module github.com/wisborg/shoebox\r\n":         true,
		"module github.com/wisborg/shoebox // a\r\n":    true,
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

// fakeClack is a repository standing in for Clack: its go.mod names
// Clack's module, and its tools/dev build writes the pinned files.
func fakeClack(t *testing.T, module string) (string, string) {
	t.Helper()
	return repo(t, map[string]string{
		"go.mod": "module " + module + "\n\ngo 1.26.0\n",
		"tools/dev/main.go": `package main

import "os"

func main() {
	os.MkdirAll("dist", 0o755)
	os.WriteFile("dist/clack.min.js", []byte("built js"), 0o644)
	os.WriteFile("dist/clack.min.js.map", []byte("built map"), 0o644)
}
`,
	})
}

func TestVerifyPinBuildsThePinnedCommitAndCompares(t *testing.T) {
	clack, commit := fakeClack(t, "github.com/wisborg/clack")
	t.Chdir(t.TempDir())
	// Built: the full commit, and what its build wrote.
	got, built, err := buildClack(t.Context(), clack, commit[:10])
	if err != nil {
		t.Fatal(err)
	}
	if got != commit || string(built["clack.min.js"]) != "built js" || string(built["clack.min.js.map"]) != "built map" {
		t.Fatalf("built %s: %q", got, built)
	}
	// Pinned, then built again and compared.
	must(t, writePin(commit, built))
	if err := verifyPin(t.Context(), clack, false); err != nil {
		t.Errorf("the commit's own build: %v", err)
	}
	// A pin whose hash is not the commit's build: found out.
	pin, _ := os.ReadFile(filepath.Join(pinDir, pinFile))
	forged := strings.Replace(string(pin), sha256hex([]byte("built js")), sha256hex([]byte("patched js")), 1)
	must(t, os.WriteFile(filepath.Join(pinDir, pinFile), []byte(forged), 0o644))
	if err := verifyPin(t.Context(), clack, false); err == nil || !strings.Contains(err.Error(), "not that commit's build") {
		t.Errorf("a forged pin: %v", err)
	}
}

func TestBuildClackRefusesAnotherModule(t *testing.T) {
	other, commit := fakeClack(t, "example.com/notclack")
	t.Chdir(t.TempDir())
	if _, _, err := buildClack(t.Context(), other, commit); err == nil || !strings.Contains(err.Error(), "not github.com/wisborg/clack") {
		t.Errorf("another module: %v", err)
	}
}

// TestMain runs the tests with a home of their own, so that neither the
// developer's git config (replace refs off, hooks, signing) nor anything
// else of theirs decides what the code under test does.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "dev-test-home-")
	if err != nil {
		panic(err)
	}
	// Go's own caches stay where they are: found from the home first.
	for _, v := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"} {
		out, err := exec.Command("go", "env", v).Output()
		if err != nil {
			panic(err)
		}
		os.Setenv(v, strings.TrimSpace(string(out)))
	}
	os.Setenv("HOME", home)
	// The system's git config too: the code under test runs git without
	// the GIT_* variables a test could set, so it is given this one.
	gitEnv = []string{"GIT_CONFIG_NOSYSTEM=1"}
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

// treeEntry is a tree entry: its mode, name and object id.
type treeEntry struct{ mode, name, id string }

// commitTree makes a commit, in dir, of a tree of the given entries, as
// git writes them, and returns its id.
func commitTree(t *testing.T, dir string, entries ...treeEntry) string {
	t.Helper()
	var tree bytes.Buffer
	for _, e := range entries {
		mode, name, id := e.mode, e.name, e.id
		raw, err := hex.DecodeString(id)
		must(t, err)
		tree.WriteString(mode + " " + name + "\x00")
		tree.Write(raw)
	}
	must(t, os.WriteFile(filepath.Join(dir, "tree"), tree.Bytes(), 0o644))
	treeID := git(t, dir, "hash-object", "-w", "-t", "tree", "--literally", "tree")
	return git(t, dir, "commit-tree", "-m", "made", treeID)
}

func TestExtractRefusesWhatGitWouldNotCheckOut(t *testing.T) {
	dir, _ := repo(t, map[string]string{"config": "[core]\n"})
	subTree := git(t, dir, "rev-parse", "HEAD^{tree}")
	for _, name := range []string{".git", ".GIT", ".Git", ".", ".."} {
		commit := commitTree(t, dir, treeEntry{"40000", name, subTree})
		err := extract(t.Context(), dir, commit, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "is not written") {
			t.Errorf("%q: %v, want it refused by its name", name, err)
		}
	}
	// What a real tree holds: written.
	for _, name := range []string{".gitignore", ".github", "git", ".gitattributes", "a:b", "c\\d", "12:00"} {
		commit := commitTree(t, dir, treeEntry{"40000", name, subTree})
		if err := extract(t.Context(), dir, commit, t.TempDir()); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// An entry that names an object of another type than it says -- a blob
// as a directory -- is refused at once, the rest of what git was writing
// unread, not waited for.
func TestExtractRefusesAnObjectOfTheWrongTypePromptly(t *testing.T) {
	dir, _ := repo(t, map[string]string{"big": strings.Repeat("x", 4<<20)})
	blob := git(t, dir, "rev-parse", "HEAD:big")
	commit := commitTree(t, dir, treeEntry{"40000", "notadir", blob})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := extract(ctx, dir, commit, t.TempDir())
	if err == nil || ctx.Err() != nil {
		t.Errorf("err = %v, deadline %v: want a refusal before the deadline", err, ctx.Err())
	}
}

// The ThumbHash copy is compared with Clack's at the pinned commit: but
// for its package comment, its licence notice too, and its fixture byte
// for byte; a change in any is found, and no Clack at the default place
// is a skip.
func TestSameThumbHash(t *testing.T) {
	notice := "// Copyright (c) 2023 Evan Wallace\n\n"
	code := "package thumbhash\n\nfunc Encode() {}\n"
	clack, commit := repo(t, map[string]string{
		"go.mod":                                "module github.com/wisborg/clack\n",
		"tools/internal/thumbhash/thumbhash.go": notice + "// Package thumbhash is Clack's.\n" + code,
		"test/fixtures/thumbhash.json":          "[1]\n",
	})
	t.Chdir(t.TempDir())
	must(t, writePin(commit, map[string][]byte{"clack.min.js": []byte("js"), "clack.min.js.map": []byte("map")}))
	must(t, os.MkdirAll("internal/thumbhash/testdata", 0o755))
	must(t, os.WriteFile("internal/thumbhash/thumbhash.go", []byte(notice+"// Package thumbhash is Shoebox's copy.\n//\n// Of Clack's.\n"+code), 0o644))
	must(t, os.WriteFile("internal/thumbhash/testdata/thumbhash.json", []byte("[1]\n"), 0o644))
	if err := sameThumbHash(t.Context(), clack, false); err != nil {
		t.Errorf("the same, but for its comment: %v", err)
	}
	must(t, os.WriteFile("internal/thumbhash/testdata/thumbhash.json", []byte("[2]\n"), 0o644))
	if err := sameThumbHash(t.Context(), clack, false); err == nil || !strings.Contains(err.Error(), "thumbhash.json") {
		t.Errorf("another fixture: %v", err)
	}
	must(t, os.WriteFile("internal/thumbhash/testdata/thumbhash.json", []byte("[1]\n"), 0o644))
	must(t, os.WriteFile("internal/thumbhash/thumbhash.go", []byte(notice+"package thumbhash\n\nfunc Encode() { _ = 1 }\n"), 0o644))
	if err := sameThumbHash(t.Context(), clack, false); err == nil || !strings.Contains(err.Error(), "thumbhash.go") {
		t.Errorf("other code: %v", err)
	}
	must(t, os.WriteFile("internal/thumbhash/thumbhash.go", []byte("// Package thumbhash is Shoebox's copy.\n"+code), 0o644))
	if err := sameThumbHash(t.Context(), clack, false); err == nil || !strings.Contains(err.Error(), "thumbhash.go") {
		t.Errorf("the licence notice gone: %v", err)
	}
	if err := sameThumbHash(t.Context(), filepath.Join(t.TempDir(), "no-clack"), true); !errors.Is(err, errSkipped) {
		t.Errorf("no Clack, by default: %v", err)
	}
}

func TestCheckNotices(t *testing.T) {
	linked := map[string]string{"example.org/a": "v1.2.0", "example.org/b": "v0.1.0"}
	notice := "Shoebox\n\nThumbHash (https://x)\n\n===\nexample.org/a v1.2.0: the a\n===\nlicence\n===\nexample.org/b v0.1.0: the b\n"
	deps := "# Dependencies\n\n## The server (`go.mod`)\n\n| `example.org/a` | x |\n| `example.org/b` | y |\n\n## The tools\n\n| `example.org/c` |\n"
	if got := checkNotices(linked, notice, deps); len(got) != 0 {
		t.Fatalf("as it should be: %q", got)
	}
	for _, c := range []struct {
		name         string
		linked       map[string]string
		notice, deps string
		want         string
	}{
		{"a version moved", map[string]string{"example.org/a": "v1.3.0", "example.org/b": "v0.1.0"}, notice, deps, "NOTICE: no licences of example.org/a v1.3.0"},
		{"a module added", map[string]string{"example.org/a": "v1.2.0", "example.org/b": "v0.1.0", "example.org/c": "v1.0.0"}, notice, deps, "NOTICE: no licences of example.org/c v1.0.0"},
		{"in the tools' table alone", map[string]string{"example.org/a": "v1.2.0", "example.org/b": "v0.1.0", "example.org/c": "v1.0.0"}, notice + "example.org/c v1.0.0: c\n", deps, "DEPENDENCIES.md: example.org/c"},
		{"a module gone", map[string]string{"example.org/a": "v1.2.0"}, notice, deps, "NOTICE: licences of example.org/b v0.1.0, which shoebox does not link"},
		{"named without its version", linked, strings.Replace(notice, "example.org/b v0.1.0: ", "example.org/b: ", 1), deps, "NOTICE: no licences of example.org/b v0.1.0"},
	} {
		got := strings.Join(checkNotices(c.linked, c.notice, c.deps), "\n")
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
