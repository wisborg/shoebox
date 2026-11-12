// Command dev builds, checks and tests Shoebox. It is the one place each of
// those jobs is spelled out.
//
//	go run ./tools/dev gates                 # everything a branch must pass
//	go run ./tools/dev clack <commit>        # pin Clack, built at that commit of ../clack
//	go run ./tools/dev clack -verify         # build the pinned commit again, and compare
//	go run ./tools/dev help                  # this list
//
// Every command, help and mistakes included, ends with one "dev <command>:
// ok" or "dev <command>: FAILED (exit N)" line and exits with that status.
package main

import (
	"archive/tar"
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
		{"gates", "", "everything a branch must pass, one status line each", cmdGates},
		{"clack", "<commit> | -verify [-from ../clack]", "build Clack at that commit and pin it in web/clack/; or check the pin builds again", cmdClack},
		{"help", "", "this list", nil},
	}
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// silent marks an error whose explanation has already been printed.
var silent = errors.New("")

// errSkipped is a gate that could not run here, and says why: reported as
// skipped, not passed, so the summary does not claim what was not checked.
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
	if err := parse(flag.NewFlagSet("gates", flag.ContinueOnError), args, 0); err != nil {
		return err
	}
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
			if err := inModule(ctx, "tools", "go", "tool", "govulncheck", "-C", "..", "./..."); err != nil {
				return err
			}
			return inModule(ctx, "tools", "go", "tool", "govulncheck", "./...")
		}},
		{"clack pin", checkPin},
		{"clack build", func() error { return verifyPin(ctx, defaultClack, true) }},
	}
	status := make([]string, len(gates))
	failed := false
	for i, g := range gates {
		fmt.Printf("--- %s\n", g.name)
		status[i] = "ok"
		if err := g.run(); errors.Is(err, errSkipped) {
			fmt.Println(err)
			status[i] = "skipped"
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
	goroot, err := exec.CommandContext(ctx, "go", "env", "GOROOT").Output()
	if err != nil {
		return fmt.Errorf("go env GOROOT: %w", err)
	}
	bin := filepath.Join(strings.TrimSpace(string(goroot)), "bin", "gofmt")
	// The Go files git keeps, not every one under the root: what is in
	// .scratch/ or a data directory is no one's to format.
	files, err := exec.CommandContext(ctx, "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "*.go").Output()
	if err != nil {
		return fmt.Errorf("git ls-files: %w", err)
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
	cmd := exec.CommandContext(ctx, bin, append([]string{"-l"}, list...)...)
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
// files and go.work: three lines that must not drift apart.
func sameToolchain() error {
	line := regexp.MustCompile(`(?m)^toolchain\s+(\S+)\s*$`)
	seen := map[string]string{}
	for _, f := range []string{"go.mod", "tools/go.mod", "go.work"} {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		m := line.FindSubmatch(data)
		if m == nil {
			return fmt.Errorf("%s pins no toolchain", f)
		}
		seen[f] = string(m[1])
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

// defaultClack is where Clack's repository is, from the root: beside Shoebox.
const defaultClack = "../clack"

// pinned are the files of Clack's build that Shoebox serves.
var pinned = []string{"clack.min.js", "clack.min.js.map"}

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

func cmdClack(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("clack", flag.ContinueOnError)
	from := fs.String("from", defaultClack, "the Clack repository to build from (by default, beside Shoebox)")
	verify := fs.Bool("verify", false, "build the pinned commit again and compare it with the pin, changing nothing")
	// The commit may come before the flags or after them.
	var rev string
	want := 1
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		rev, args, want = args[0], args[1:], 0
	}
	if err := parse(fs, args, want); err != nil {
		return err
	}
	if rev == "" {
		rev = fs.Arg(0)
	}
	// A path given is from where the command was run; the default, from
	// the root, beside which Clack is checked out.
	repo := *from
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "from" {
			repo = fromCaller(*from)
		}
	})
	if *verify {
		if rev != "" {
			return usageError{"dev clack: -verify builds the pinned commit; name none"}
		}
		return verifyPin(ctx, repo, false)
	}
	if rev == "" {
		return usageError{"dev clack: which commit? (go run ./tools/dev clack <commit>)"}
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

// buildClack builds Clack at rev in the repository at repo, and returns
// the full commit and the pinned files of its build.
func buildClack(ctx context.Context, repo, rev string) (string, map[string][]byte, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", nil, fmt.Errorf("dev clack: %q in %s: %w\n%s", rev, repo, err, strings.TrimSpace(stderr.String()))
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
	fmt.Printf("building Clack %s\n", commit[:12])
	build := exec.CommandContext(ctx, "go", "run", "./tools/dev", "build")
	build.Dir = tmp
	build.Env = append(os.Environ(), "GOWORK=off")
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
			return fmt.Errorf("dev clack: %w; %s now hold a new %s with the rest as they were: pin again", err, pinDir, strings.Join(names[:i], ", "))
		}
	}
	return nil
}

// verifyPin builds the pinned commit again from the Clack repository at
// repo and checks it is byte for byte what is pinned: that the pin is a
// build of the commit it names, not files with matching hashes beside
// them. With optional, a missing repository is said and passed over.
func verifyPin(ctx context.Context, repo string, optional bool) error {
	// The files are the pin's; then, the pin is the commit's build.
	if err := checkPin(); err != nil {
		return err
	}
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

// extract writes the tree of commit in the repository at repo into dir.
func extract(ctx context.Context, repo, commit, dir string) error {
	// Without the line-ending conversions a user's git config would make,
	// so the tree built is the commit's, on any machine.
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "-c", "core.autocrlf=false", "-c", "core.eol=lf", "archive", "--format=tar", commit)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	r, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := untar(r, dir); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return fmt.Errorf("dev clack: unpacking %s: %w", commit[:12], err)
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("dev clack: git archive: %w\n%s", err, stderr.String())
	}
	return nil
}

// untar writes the regular files and directories of a tar stream into dir,
// refusing any name that would land outside it.
func untar(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(h.Name, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if d := filepath.Dir(h.Name); d != "." {
				if err := root.MkdirAll(d, 0o755); err != nil {
					return err
				}
			}
			f, err := root.OpenFile(h.Name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o755|0o644)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		case tar.TypeXGlobalHeader:
			// git archive's note of the commit: nothing to write.
		default:
			return fmt.Errorf("%s: a tar entry of type %q, which a Clack commit should not hold", h.Name, h.Typeflag)
		}
	}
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
