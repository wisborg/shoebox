// Command dev builds, checks and tests Shoebox. It is the one place each of
// those jobs is spelled out.
//
//	go run ./tools/dev gates [-clack dir]    # everything a branch must pass
//	go run ./tools/dev clack <commit>        # pin Clack, built at that commit of ../clack
//	go run ./tools/dev clack -verify         # build the pinned commit again, and compare
//	go run ./tools/dev help                  # this list
//
// Every command, help and mistakes included, ends with one "dev <command>:
// ok" or "dev <command>: FAILED (exit N)" line and exits with that status.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type command struct {
	name string
	args string
	help string
	run  func(ctx context.Context, args []string) error
}

var commands []command

func init() {
	commands = []command{
		{"gates", "[-clack ../clack]", "everything a branch must pass, one status line each", cmdGates},
		{"clack", "<commit> | -verify [-from ../clack]", "build Clack at that commit and pin it in web/clack/; or check the pin builds again", cmdClack},
		{"help", "", "this list", nil},
	}
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// silent marks an error whose explanation has already been printed.
var silent = errors.New("")

// errSkipped is a gate that could not run here, and says why: reported as
// skipped, and the run as failed, so neither the summary nor the exit
// status claims what was not checked.
var errSkipped = errors.New("skipped")

func main() {
	name, err := dispatch()
	code := 0
	switch {
	case err == nil:
	case errors.Is(err, flag.ErrHelp):
		// Asked for: the flags were printed, and nothing failed.
		err = nil
	case errors.As(err, new(usageError)):
		code = 2
	default:
		code = 1
	}
	if err != nil && err.Error() != "" {
		fmt.Fprintln(os.Stderr, err)
	}
	label := "dev " + name
	if name == "" {
		label = "dev"
	}
	if code == 0 {
		fmt.Printf("%s: ok\n", label)
	} else {
		fmt.Printf("%s: FAILED (exit %d)\n", label, code)
	}
	os.Exit(code)
}

// dispatch runs the command named on the command line and returns its name
// for the status line.
func dispatch() (string, error) {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		return "", usageError{"dev: no command given"}
	}
	name := os.Args[1]
	if name == "-h" || name == "--help" {
		name = "help"
	}
	i := slices.IndexFunc(commands, func(c command) bool { return c.name == name })
	if i < 0 {
		usage(os.Stderr)
		return name, usageError{fmt.Sprintf("dev: unknown command %q", name)}
	}
	if name == "help" {
		usage(os.Stdout)
		return name, nil
	}
	// Where the command was run from, for a path given on the command
	// line, before moving to the root.
	var err error
	if callerDir, err = os.Getwd(); err != nil {
		return name, err
	}
	if err := chdirRoot(); err != nil {
		return name, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return name, commands[i].run(ctx, os.Args[2:])
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: go run ./tools/dev <command>")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-36s %s\n", strings.TrimSpace(c.name+" "+c.args), c.help)
	}
}

// callerDir is the directory the command was run from (dispatch).
var callerDir string

// fromCaller makes a path given on the command line absolute, as from the
// directory the command was run in, not the root it then moved to.
func fromCaller(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(callerDir, path)
}

// parse parses fs's flags from args, leaving at most want arguments.
func parse(fs *flag.FlagSet, args []string, want int) error {
	err := fs.Parse(args)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		return usageError{err.Error()}
	}
	if err == nil && fs.NArg() > want {
		return usageError{fmt.Sprintf("dev %s: unexpected argument %q", fs.Name(), fs.Arg(want))}
	}
	return err
}

// module is the server's module path, by which chdirRoot knows the root.
const module = "github.com/wisborg/shoebox"

var moduleLine = regexp.MustCompile(`(?m)^module\s+"?` + regexp.QuoteMeta(module) + `"?\s*(//.*)?$`)

// chdirRoot moves to the repository root -- the directory holding go.work
// and the server's go.mod -- so every command works the same from any
// directory inside it.
func chdirRoot() error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	for {
		_, work := os.Stat(filepath.Join(dir, "go.work"))
		mod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
		if work == nil && moduleLine.Match(mod) {
			return os.Chdir(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return errors.New("dev: not inside the Shoebox repository (no go.work above here)")
		}
		dir = parent
	}
}

func cmdGates(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gates", flag.ContinueOnError)
	clack := fs.String("clack", defaultClack, "the Clack repository to build the pin from again (by default, beside Shoebox)")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	repo := *clack
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "clack" {
			repo = fromCaller(*clack)
		}
	})
	gates := []struct {
		name string
		run  func() error
	}{
		{"gofmt", func() error { return gofmt(ctx) }},
		{"toolchain", sameToolchain},
		{"go mod tidy", func() error { return eachModule(ctx, "go", "mod", "tidy", "-diff") }},
		{"go mod verify", func() error { return eachModule(ctx, "go", "mod", "verify") }},
		{"go vet", func() error { return eachModule(ctx, "go", "vet", "./...") }},
		{"go test", func() error { return eachModule(ctx, "go", "test", "./...") }},
		// govulncheck is a tool of the tools module, run there and pointed
		// at each module in turn (-C), each in its own graph.
		{"govulncheck", func() error {
			// Both, whatever the first finds: one run shows every finding.
			// "tool": the modules of the tools the gates run, govulncheck's
			// own among them, not only the tools module's packages.
			return errors.Join(
				inModule(ctx, "tools", "go", "tool", "govulncheck", "-C", "..", "./..."),
				inModule(ctx, "tools", "go", "tool", "govulncheck", "./...", "tool"),
			)
		}},
		{"clack pin", checkPin},
		{"clack build", func() error { return verifyPin(ctx, repo, true) }},
	}
	status := make([]string, len(gates))
	failed := false
	for i, g := range gates {
		if ctx.Err() != nil {
			// Interrupted: what is left was not run, and is not called failed.
			status[i] = "not run"
			failed = true
			continue
		}
		fmt.Printf("--- %s\n", g.name)
		status[i] = "ok"
		err := g.run()
		if ctx.Err() != nil {
			// Cut off by the interrupt, not failed of itself.
			status[i] = "interrupted"
			failed = true
			continue
		}
		if errors.Is(err, errSkipped) {
			// Not checked is not passed: the run fails, saying why.
			fmt.Println(err)
			status[i] = "SKIPPED"
			failed = true
		} else if err != nil {
			if msg := err.Error(); msg != "" {
				fmt.Println(msg)
			}
			status[i] = "FAILED"
			failed = true
		}
	}
	fmt.Println()
	for i, g := range gates {
		fmt.Printf("  %-14s %s\n", g.name, status[i])
	}
	if failed {
		return silent
	}
	return nil
}

// gofmt checks the Go sources with the gofmt of the toolchain go.mod pins,
// not whichever gofmt is first on PATH: formatting can change between
// releases, and the gate must agree with the toolchain that builds.
func gofmt(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT")
	var goErr bytes.Buffer
	cmd.Stderr = &goErr
	goroot, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go env GOROOT: %w\n%s", err, goErr.String())
	}
	bin := filepath.Join(strings.TrimSpace(string(goroot)), "bin", "gofmt")
	// The Go files git keeps, not every one under the root: what is in
	// .scratch/ or a data directory is no one's to format.
	// This repository's, whatever GIT_* the caller's environment holds.
	files, err := gitOutput(ctx, ".", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "*.go")
	if err != nil {
		return err
	}
	var list []string
	for _, f := range strings.Split(string(files), "\x00") {
		// Deleted but not yet removed from the index: nothing to format.
		if _, err := os.Stat(f); f != "" && err == nil {
			list = append(list, f)
		}
	}
	if len(list) == 0 {
		return nil
	}
	cmd = exec.CommandContext(ctx, bin, append([]string{"-l", "--"}, list...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		// A file gofmt cannot parse is reported on stderr, with its reason.
		return fmt.Errorf("gofmt: %w\n%s", err, stderr.String())
	}
	if s := strings.TrimSpace(string(out)); s != "" {
		return errors.New("not gofmt-formatted:\n" + s)
	}
	return nil
}

// modules are the repository's two modules, by directory.
var modules = []string{".", "tools"}

// eachModule runs the command in each module (inModule).
func eachModule(ctx context.Context, name string, args ...string) error {
	var errs []error
	for _, dir := range modules {
		errs = append(errs, inModule(ctx, dir, name, args...))
	}
	return errors.Join(errs...)
}

// sameToolchain checks that the toolchain is pinned alike in both go.mod
// files and go.work: three lines that must not drift apart. With no
// toolchain line, the go line is the toolchain -- go removes the one when
// the other is raised to it.
func sameToolchain() error {
	toolchain := regexp.MustCompile(`(?m)^toolchain\s+(\S+)\s*(//.*)?$`)
	goLine := regexp.MustCompile(`(?m)^go\s+(\S+)\s*(//.*)?$`)
	seen := map[string]string{}
	for _, f := range []string{"go.mod", "tools/go.mod", "go.work"} {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if m := toolchain.FindSubmatch(data); m != nil {
			seen[f] = string(m[1])
		} else if m := goLine.FindSubmatch(data); m != nil {
			seen[f] = "go" + string(m[1])
		} else {
			return fmt.Errorf("%s pins no toolchain, and has no go line", f)
		}
	}
	if seen["go.mod"] != seen["tools/go.mod"] || seen["go.mod"] != seen["go.work"] {
		return fmt.Errorf("the toolchain is pinned unalike: %v", seen)
	}
	return nil
}

// inModule runs the command in the module in dir, in that module's own
// graph (GOWORK=off): the versions the server is checked with are those
// a release of it links, not ones chosen together with the tools'.
func inModule(ctx context.Context, dir, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s (in %s): %w", strings.Join(append([]string{name}, args...), " "), dir, err)
	}
	return nil
}

// ---- Clack, pinned --------------------------------------------------------

// pinDir holds the Clack Shoebox serves, and pinFile says what it is: the
// commit it was built from and the SHA-256 of each file. Until Clack has
// releases, a pin is a build of a named commit; updating it is a commit of
// its own, and the gate checks the files still are what the pin says.
const (
	pinDir  = "web/clack"
	pinFile = "PIN"
)

var clackModule = regexp.MustCompile(`(?m)^module\s+"?github\.com/wisborg/clack"?\s*(//.*)?$`)

// defaultClack is where Clack's repository is, from the root: beside Shoebox.
const defaultClack = "../clack"

// pinned are the files of Clack's build that Shoebox serves.
var pinned = []string{"clack.min.js", "clack.min.js.map"}

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

func cmdClack(ctx context.Context, args []string) error {
	rev, repo, verify, err := clackArgs(args)
	if err != nil {
		return err
	}
	if verify {
		if err := checkPin(); err != nil {
			return err
		}
		return verifyPin(ctx, repo, false)
	}
	commit, built, err := buildClack(ctx, repo, rev)
	if err != nil {
		return err
	}
	if err := writePin(commit, built); err != nil {
		return err
	}
	fmt.Printf("pinned Clack %s in %s/\n", commit[:12], pinDir)
	return checkPin()
}

// clackArgs reads dev clack's arguments: the commit, before the flags or
// after them, unless -verify; and the repository, a path given being from
// where the command was run, the default from the root, beside which
// Clack is checked out.
func clackArgs(args []string) (rev, repo string, verify bool, err error) {
	fs := flag.NewFlagSet("clack", flag.ContinueOnError)
	from := fs.String("from", defaultClack, "the Clack repository to build from (by default, beside Shoebox)")
	fs.BoolVar(&verify, "verify", false, "build the pinned commit again and compare it with the pin, changing nothing")
	want := 1
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		rev, args, want = args[0], args[1:], 0
	}
	if err := parse(fs, args, want); err != nil {
		return "", "", false, err
	}
	if rev == "" {
		rev = fs.Arg(0)
	}
	repo = *from
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "from" {
			repo = fromCaller(*from)
		}
	})
	switch {
	case verify && rev != "":
		return "", "", false, usageError{"dev clack: -verify builds the pinned commit; name none"}
	case !verify && rev == "":
		return "", "", false, usageError{"dev clack: which commit? (go run ./tools/dev clack <commit>)"}
	}
	return rev, repo, verify, nil
}

// buildClack builds Clack at rev in the repository at repo, and returns
// the full commit and the pinned files of its build.
func buildClack(ctx context.Context, repo, rev string) (string, map[string][]byte, error) {
	if err := isRepository(ctx, repo); err != nil {
		return "", nil, err
	}
	out, err := gitOutput(ctx, repo, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", nil, fmt.Errorf("dev clack: %q in %s (if it is Clack's, fetched there?): %w", rev, repo, err)
	}
	commit := strings.TrimSpace(string(out))
	if !commitHash.MatchString(commit) {
		return "", nil, fmt.Errorf("dev clack: git gave %q for %s", commit, rev)
	}
	// The commit as it is, not the working tree: whatever is uncommitted
	// there is not what the pin says.
	tmp, err := os.MkdirTemp("", "shoebox-clack-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(tmp)
	if err := extract(ctx, repo, commit, tmp); err != nil {
		return "", nil, err
	}
	// Clack's, as the pin will say it is: not whatever repository -from
	// named with a build of its own.
	mod, err := os.ReadFile(filepath.Join(tmp, "go.mod"))
	if err != nil || !clackModule.Match(mod) {
		return "", nil, fmt.Errorf("dev clack: %s at %s is not github.com/wisborg/clack (its go.mod says otherwise)", repo, commit[:12])
	}
	fmt.Printf("building Clack %s\n", commit[:12])
	build := exec.CommandContext(ctx, "go", "run", "./tools/dev", "build")
	build.Dir = tmp
	build.Env = append(withoutGit(os.Environ()), "GOWORK=off")
	// Its own output, status line and all, only if it failed, and set
	// apart: this command's status line is the one that counts.
	if out, err := build.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("dev clack: building Clack %s: %w\n  | %s", commit[:12], err, strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "\n  | "))
	}
	built := map[string][]byte{}
	for _, name := range pinned {
		data, err := os.ReadFile(filepath.Join(tmp, "dist", name))
		if err != nil {
			return "", nil, fmt.Errorf("dev clack: Clack's build made no %s: %w", name, err)
		}
		built[name] = data
	}
	return commit, built, nil
}

// writePin writes the built files and then the pin. All of each is
// written to a file beside it first, and only once every one is written
// are they renamed into place, the pin last: a failure in writing leaves
// the old pin whole, and its temporary files are taken away. (Renaming
// three files is not one step; a failure between renames is said.)
func writePin(commit string, built map[string][]byte) error {
	if err := os.MkdirAll(pinDir, 0o755); err != nil {
		return err
	}
	var pin strings.Builder
	pin.WriteString("# Clack, as Shoebox serves it: built from this commit of\n")
	pin.WriteString("# github.com/wisborg/clack by `go run ./tools/dev clack <commit>`.\n")
	pin.WriteString("# Not edited by hand: pinned again instead. The gates check each file's hash,\n")
	pin.WriteString("# and that the commit builds to them.\n")
	fmt.Fprintf(&pin, "commit %s\n", commit)
	for _, name := range pinned {
		fmt.Fprintf(&pin, "sha256 %s %s\n", sha256hex(built[name]), name)
	}
	names := append(slices.Clone(pinned), pinFile)
	data := func(name string) []byte {
		if name == pinFile {
			return []byte(pin.String())
		}
		return built[name]
	}
	staged := func(name string) string { return filepath.Join(pinDir, name+".new") }
	for _, name := range names {
		if err := os.WriteFile(staged(name), data(name), 0o644); err != nil {
			for _, n := range names {
				os.Remove(staged(n))
			}
			return err
		}
	}
	for i, name := range names {
		if err := os.Rename(staged(name), filepath.Join(pinDir, name)); err != nil {
			for _, n := range names[i:] {
				os.Remove(staged(n))
			}
			if i == 0 {
				return fmt.Errorf("dev clack: %w; the pin is as it was", err)
			}
			return fmt.Errorf("dev clack: %w; %s holds a new %s, the rest as they were: pin again", err, pinDir, strings.Join(names[:i], " and "))
		}
	}
	return nil
}

// verifyPin builds the pinned commit again from the Clack repository at
// repo and checks it is byte for byte what the pin says: that the pin is
// a build of the commit it names, not hashes of any files at all. (That
// the files are the pin's is checkPin's.) With optional, a missing
// repository is a skip, said, rather than a failure.
func verifyPin(ctx context.Context, repo string, optional bool) error {
	commit, want, err := readPin()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil && optional {
		return fmt.Errorf("%w: no Clack repository at %s, so the pin's build was not checked", errSkipped, repo)
	}
	_, built, err := buildClack(ctx, repo, commit)
	if err != nil {
		return err
	}
	for _, name := range pinned {
		if got := sha256hex(built[name]); got != want[name] {
			return fmt.Errorf("Clack %s builds %s to %s, not the %s pinned: the pin is not that commit's build", commit[:12], name, got, want[name])
		}
	}
	return nil
}

// gitOutput runs git in the repository at repo (gitIn) and returns its
// output, or its own words if it failed.
func gitOutput(ctx context.Context, repo string, args ...string) ([]byte, error) {
	cmd := gitIn(ctx, repo, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// gitIn makes a git command for the repository at repo, without any of
// the GIT_* variables the caller's environment may hold: a hook's or a
// worktree's GIT_DIR would aim it at Shoebox's own repository.
// Replace objects (refs/replace) are not followed either: through them a
// clone gives other bytes for the same object id, and cat-file still
// names the id asked for.
func gitIn(ctx context.Context, repo string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-C", repo}, args...)...)
	cmd.Env = withoutGit(os.Environ())
	return cmd
}

// withoutGit is env without the variables that tell git where a
// repository is or how to read it.
func withoutGit(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(e string) bool { return strings.HasPrefix(e, "GIT_") })
}

// isRepository checks repo is the top of a git repository of its own,
// not a directory inside some other, whose commits git would find instead:
// asked of git as the path from the top to here, which is nothing at the
// top, however the path was written (in another letter case on a
// case-insensitive disk, say).
func isRepository(ctx context.Context, repo string) error {
	out, err := gitOutput(ctx, repo, "rev-parse", "--show-prefix")
	if err != nil {
		return fmt.Errorf("dev clack: %s is no git repository: %w", repo, err)
	}
	if prefix := strings.TrimSpace(string(out)); prefix != "" {
		return fmt.Errorf("dev clack: %s is %s inside a repository, not one of its own", repo, prefix)
	}
	return nil
}

// extract writes the tree of commit in the repository at repo into dir,
// blob by blob as git stores them: no line endings converted, no filter
// or attribute of the user's or the clone's applied (as git archive would
// apply them), so the tree built is the commit's on any machine.
func extract(ctx context.Context, repo, commit, dir string) error {
	list, err := gitOutput(ctx, repo, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return err
	}
	type file struct {
		name, blob string
		exec       bool
	}
	var files []file
	for _, entry := range strings.Split(string(list), "\x00") {
		if entry == "" {
			continue
		}
		meta, name, ok := strings.Cut(entry, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			return fmt.Errorf("dev clack: git ls-tree gave %q", entry)
		}
		switch {
		case f[0] == "100644" && f[1] == "blob":
			files = append(files, file{name, f[2], false})
		case f[0] == "100755" && f[1] == "blob":
			files = append(files, file{name, f[2], true})
		default:
			// A link or a submodule: nothing a Clack commit holds, and
			// nothing to follow out of the build directory.
			return fmt.Errorf("dev clack: %s is a %s (mode %s), which a Clack commit should not hold", name, f[1], f[0])
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	cat := gitIn(ctx, repo, "cat-file", "--batch")
	var ids strings.Builder
	for _, f := range files {
		ids.WriteString(f.blob + "\n")
	}
	cat.Stdin = strings.NewReader(ids.String())
	var stderr bytes.Buffer
	cat.Stderr = &stderr
	out, err := cat.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cat.Start(); err != nil {
		return err
	}
	r := bufio.NewReader(out)
	for _, f := range files {
		data, err := readBlob(r, f.blob)
		if err == nil {
			err = writeFile(root, f.name, data, f.exec)
		}
		if err != nil {
			cat.Process.Kill()
			cat.Wait()
			return fmt.Errorf("dev clack: %s of %s: %w", f.name, commit[:12], err)
		}
	}
	if err := cat.Wait(); err != nil {
		return fmt.Errorf("dev clack: git cat-file: %w\n%s", err, stderr.String())
	}
	return nil
}

// readBlob reads one object of git cat-file --batch's output, which must
// be the blob asked for: "<id> blob <size>\n", the bytes, and "\n".
func readBlob(r *bufio.Reader, id string) ([]byte, error) {
	head, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(head)
	if len(f) != 3 || f[0] != id || f[1] != "blob" {
		return nil, fmt.Errorf("git cat-file gave %q for blob %s", strings.TrimSpace(head), id)
	}
	size, err := strconv.Atoi(f[2])
	if err != nil || size < 0 {
		return nil, fmt.Errorf("git cat-file gave a size of %q", f[2])
	}
	data := make([]byte, size+1)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, err
	}
	if data[size] != '\n' {
		return nil, errors.New("git cat-file's blob was not ended by a newline")
	}
	return data[:size], nil
}

// writeFile writes data at name under root, making its directories:
// through root, so a name cannot land outside it.
func writeFile(root *os.Root, name string, data []byte, executable bool) error {
	if d := filepath.Dir(name); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	return root.WriteFile(name, data, mode)
}

// readPin reads the pin: the commit, and each pinned file's SHA-256.
func readPin() (string, map[string]string, error) {
	f, err := os.Open(filepath.Join(pinDir, pinFile))
	if err != nil {
		return "", nil, fmt.Errorf("no Clack pinned (go run ./tools/dev clack <commit>): %w", err)
	}
	defer f.Close()
	want := map[string]string{}
	commit := ""
	sc := bufio.NewScanner(f)
	for line := 1; sc.Scan(); line++ {
		text := sc.Text()
		fields := strings.Fields(text)
		switch {
		case text == "" || strings.HasPrefix(text, "#"):
		case len(fields) == 2 && fields[0] == "commit" && commitHash.MatchString(fields[1]) && commit == "":
			commit = fields[1]
		case len(fields) == 3 && fields[0] == "sha256" && len(fields[1]) == 64 && slices.Contains(pinned, fields[2]) && want[fields[2]] == "":
			want[fields[2]] = fields[1]
		default:
			return "", nil, fmt.Errorf("%s/%s:%d: not a line a pin holds: %q", pinDir, pinFile, line, text)
		}
	}
	if err := sc.Err(); err != nil {
		return "", nil, err
	}
	if commit == "" || len(want) != len(pinned) {
		return "", nil, fmt.Errorf("%s/%s: a pin names one commit and the hash of each of %s", pinDir, pinFile, strings.Join(pinned, ", "))
	}
	return commit, want, nil
}

// checkPin checks that web/clack holds exactly the files the pin names,
// each with the hash it gives. The .DS_Store Finder writes into any folder
// it opens is no one's (and .gitignore keeps it out of commits).
func checkPin() error {
	commit, want, err := readPin()
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(pinDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != pinFile && want[e.Name()] == "" && e.Name() != ".DS_Store" {
			return fmt.Errorf("%s/%s: not of the pinned build; take it out, or pin again", pinDir, e.Name())
		}
	}
	for _, name := range pinned {
		data, err := os.ReadFile(filepath.Join(pinDir, name))
		if err != nil {
			return err
		}
		if got := sha256hex(data); got != want[name] {
			return fmt.Errorf("%s/%s is not the pinned build of Clack %s: its SHA-256 is %s, the pin says %s", pinDir, name, commit[:12], got, want[name])
		}
	}
	return nil
}

func sha256hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
