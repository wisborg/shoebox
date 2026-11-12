package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// git runs git in dir for a test: without the developer's global config
// (hooks, signing, templates), as a fixed author.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := gitIn(t.Context(), dir, args...)
	cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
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

func TestReadBlobTakesOnlyWhatWasAskedFor(t *testing.T) {
	ok := "0123 blob 5\nhello\n"
	if data, err := readBlob(bufio.NewReader(strings.NewReader(ok)), "0123"); err != nil || string(data) != "hello" {
		t.Errorf("%q, %v", data, err)
	}
	for _, bad := range []string{"0124 blob 5\nhello\n", "0123 tree 5\nhello\n", "0123 blob 5\nhello!", "0123 blob -1\n", "0123 missing\n"} {
		if _, err := readBlob(bufio.NewReader(strings.NewReader(bad)), "0123"); err == nil {
			t.Errorf("%q taken", bad)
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
	// A directory inside a repository is not one of its own.
	must(t, os.Mkdir(filepath.Join(clack, "sub"), 0o755))
	if err := isRepository(t.Context(), filepath.Join(clack, "sub")); err == nil {
		t.Error("a directory inside a repository was taken for one")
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
	got, built, err := buildClack(t.Context(), clack, commit)
	if err != nil {
		t.Fatal(err)
	}
	if got != commit || string(built["clack.min.js"]) != "built js" || string(built["clack.min.js.map"]) != "built map" {
		t.Fatalf("built %s: %q", got, built)
	}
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
