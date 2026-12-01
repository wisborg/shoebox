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
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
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

// repoFlag defines a flag naming Clack's repository, and returns how to
// read it once parsed: a path given is from where the command was run;
// the default, from the root, beside which Clack is checked out. It says
// too whether one was given.
func repoFlag(fs *flag.FlagSet, name, usage string) func() (string, bool) {
	value := fs.String(name, defaultClack, usage)
	return func() (string, bool) {
		named := false
		fs.Visit(func(f *flag.Flag) { named = named || f.Name == name })
		if named {
			return fromCaller(*value), true
		}
		return *value, false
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

var moduleLine = moduleRE(module)

// moduleRE matches a go.mod's module line for path, quoted or not,
// commented or not.
func moduleRE(path string) *regexp.Regexp {
	// \r? : a go.mod checked out with CRLF line endings, as Git for
	// Windows does by default, where $ is before the \n only.
	return regexp.MustCompile(`(?m)^module[ \t]+"?` + regexp.QuoteMeta(path) + `"?[ \t]*(//[^\r\n]*)?\r?$`)
}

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
	clack := repoFlag(fs, "clack", "the Clack repository to build the pin from again (by default, beside Shoebox)")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	repo, named := clack()
	gates := []struct {
		name string
		run  func() error
	}{
		{"gofmt", func() error { return gofmt(ctx) }},
		{"toolchain", sameToolchain},
		{"go mod tidy", func() error { return eachModule(ctx, "go", "mod", "tidy", "-diff") }},
		{"go mod verify", func() error { return eachModule(ctx, "go", "mod", "verify") }},
		{"notices", func() error { return notices(ctx) }},
		{"go vet", func() error { return eachModule(ctx, "go", "vet", "./...") }},
		{"go test", func() error { return eachModule(ctx, "go", "test", "./...") }},
		// On a Mac, the media tests again as if elsewhere, where sips is
		// not: so what is refused there, and why, is tested here too.
		{"test off mac", func() error {
			if runtime.GOOS != "darwin" {
				// Not a check left undone: go test, just now, ran these
				// tests off macOS, as they are.
				return nil
			}
			return inModuleWith(ctx, ".", []string{"SHOEBOX_TEST_OFF_MAC=1"}, "go", "test", "-count=1", "./internal/media")
		}},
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
		// Not there by default is a skip; not there as named, a failure.
		{"clack build", func() error { return verifyPin(ctx, repo, !named) }},
		{"thumbhash", func() error { return sameThumbHash(ctx, repo, !named) }},
	}
	status := make([]string, len(gates))
	failed, interrupted := false, false
	for i, g := range gates {
		if ctx.Err() != nil {
			// Interrupted: what is left was not run, and is not called failed.
			status[i] = "not run"
			failed, interrupted = true, true
			continue
		}
		fmt.Printf("--- %s\n", g.name)
		status[i] = "ok"
		err := g.run()
		if ctx.Err() != nil {
			// The run fails, interrupted. A gate that failed then may have
			// been cut off, or failed of itself: said, with what it said.
			// One that finished keeps what it found.
			failed, interrupted = true, true
			if err != nil {
				fmt.Println(err)
				status[i] = "interrupted"
				continue
			}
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
	if interrupted {
		fmt.Println("\n  interrupted: the run did not finish")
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

// linkedOn are the systems the shoebox binary is checked for: what it
// links differs between them (go-isatty, on macOS and Windows alone).
var linkedOn = []string{"darwin", "linux", "windows"}

// notices checks that each module built into the shoebox binary, for each
// of linkedOn, has its licences in NOTICE at the version built, and a row
// in DEPENDENCIES.md's server table; and that NOTICE holds no module not
// built: so that a dependency added, or moved to another version, cannot
// leave either behind. NOTICE heads each module's texts with a line of
// its path, its version and a colon; the server table names it in
// backquotes.
func notices(ctx context.Context) error {
	linked := map[string]string{}
	for _, goos := range linkedOn {
		cmd := exec.CommandContext(ctx, "go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{end}}{{end}}", "./cmd/shoebox")
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOOS="+goos, "GOARCH=amd64", "CGO_ENABLED=0")
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("go list (GOOS=%s): %w", goos, err)
		}
		for line := range strings.Lines(string(out)) {
			if path, version, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
				linked[path] = version
			}
		}
	}
	notice, err := os.ReadFile("NOTICE")
	if err != nil {
		return err
	}
	deps, err := os.ReadFile("DEPENDENCIES.md")
	if err != nil {
		return err
	}
	if problems := checkNotices(linked, string(notice), string(deps)); len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

// noticeHead is the line NOTICE heads a module's licences with.
var noticeHead = regexp.MustCompile(`(?m)^(\S+) (v\S+): `)

// checkNotices is notices' check of NOTICE and DEPENDENCIES.md, given the
// modules linked, by path, at their versions.
func checkNotices(linked map[string]string, notice, deps string) []string {
	_, server, _ := strings.Cut(deps, "\n## The server")
	server, _, _ = strings.Cut(server, "\n## ")
	var problems []string
	for _, path := range slices.Sorted(maps.Keys(linked)) {
		if !strings.Contains(notice, "\n"+path+" "+linked[path]+": ") {
			problems = append(problems, fmt.Sprintf("NOTICE: no licences of %s %s, which shoebox links", path, linked[path]))
		}
		if !strings.Contains(server, "`"+path+"`") {
			problems = append(problems, fmt.Sprintf("DEPENDENCIES.md: %s, which shoebox links, is not in the server's table", path))
		}
	}
	for _, m := range noticeHead.FindAllStringSubmatch(notice, -1) {
		if v, ok := linked[m[1]]; !ok || v != m[2] {
			problems = append(problems, fmt.Sprintf("NOTICE: licences of %s %s, which shoebox does not link", m[1], m[2]))
		}
	}
	return problems
}

// inModule runs the command in the module in dir, in that module's own
// graph (GOWORK=off): the versions the server is checked with are those
// a release of it links, not ones chosen together with the tools'.
func inModule(ctx context.Context, dir, name string, args ...string) error {
	return inModuleWith(ctx, dir, nil, name, args...)
}

// inModuleWith is inModule, with env added to the command's environment.
func inModuleWith(ctx context.Context, dir string, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	// Only as each gate sets it: SHOEBOX_TEST_OFF_MAC left in the caller's
	// environment would have go test run the tests off macOS too, and the
	// sips paths go untested.
	base := slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, "SHOEBOX_TEST_OFF_MAC=") })
	cmd.Env = append(append(base, "GOWORK=off"), env...)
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

// clackPath is Clack's module path, by which a tree is known to be Clack's.
const clackPath = "github.com/wisborg/clack"

var clackModule = moduleRE(clackPath)

// defaultClack is where Clack's repository is, from the root: beside Shoebox.
const defaultClack = "../clack"

// pinned are the files of Clack's build that Shoebox serves.
var pinned = []string{"clack.min.js", "clack.min.js.map"}

// short is the first twelve characters of an id, or all of a shorter one.
func short(id string) string {
	return id[:min(12, len(id))]
}

// objectID is a SHA-1 object id as git writes it: a commit's, a tree's,
// a blob's.
var objectID = regexp.MustCompile(`^[0-9a-f]{40}$`)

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
	fmt.Printf("pinned Clack %s in %s/\n", short(commit), pinDir)
	return checkPin()
}

// clackArgs reads dev clack's arguments: the commit, before the flags or
// after them, unless -verify; and the repository, a path given being from
// where the command was run, the default from the root, beside which
// Clack is checked out.
func clackArgs(args []string) (rev, repo string, verify bool, err error) {
	fs := flag.NewFlagSet("clack", flag.ContinueOnError)
	from := repoFlag(fs, "from", "the Clack repository to build from (by default, beside Shoebox)")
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
	repo, _ = from()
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
	if !objectID.MatchString(commit) {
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
	// (Against a mistake, not a fork, which names the same module: the
	// commit id is what ties a pin to Clack.)
	mod, err := os.ReadFile(filepath.Join(tmp, "go.mod"))
	if err != nil {
		return "", nil, fmt.Errorf("dev clack: %s at %s has no go.mod, so it is not %s: %w", repo, short(commit), clackPath, err)
	}
	if !clackModule.Match(mod) {
		return "", nil, fmt.Errorf("dev clack: %s at %s is not %s: its go.mod names another module", repo, short(commit), clackPath)
	}
	fmt.Printf("building Clack %s\n", short(commit))
	build := exec.CommandContext(ctx, "go", "run", "./tools/dev", "build")
	build.Dir = tmp
	build.Env = append(append(withoutGit(os.Environ()), gitEnv...), "GOWORK=off")
	// Its own output, status line and all, only if it failed, and set
	// apart: this command's status line is the one that counts.
	if out, err := build.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("dev clack: building Clack %s: %w\n  | %s", short(commit), err, strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "\n  | "))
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
	pin.WriteString("# " + clackPath + " by `go run ./tools/dev clack <commit>`.\n")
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
			return fmt.Errorf("Clack %s builds %s to %s, not the %s pinned: the pin is not that commit's build", short(commit), name, got, want[name])
		}
	}
	return nil
}

// copied are the files Shoebox holds as copies of Clack's, by their path
// in Clack and in Shoebox (DEPENDENCIES.md, "Code that follows
// another's"); code is compared but for its package comment, which says
// whose it is -- the licence notice above it, which the copy must carry,
// is compared too.
var copied = []struct {
	clack, shoebox string
	code           bool
}{
	{"tools/internal/thumbhash/thumbhash.go", "internal/thumbhash/thumbhash.go", true},
	{"test/fixtures/thumbhash.json", "internal/thumbhash/testdata/thumbhash.json", false},
}

// sameThumbHash checks Shoebox's ThumbHash encoder and its fixture are
// Clack's at the pinned commit, as they are: so that what Shoebox makes is
// what the decoder of the Clack it serves is tested on, and a pin moved to
// a Clack whose encoder changed fails until the copy is made again. Read
// as the pin's build reads the commit (extract), object by object.
func sameThumbHash(ctx context.Context, repo string, optional bool) error {
	commit, _, err := readPin()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil && optional {
		return fmt.Errorf("%w: no Clack repository at %s, so the copy was not compared", errSkipped, repo)
	}
	if err := isRepository(ctx, repo); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "shoebox-clack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := extract(ctx, repo, commit, tmp); err != nil {
		return err
	}
	var errs []error
	for _, c := range copied {
		theirs, err := os.ReadFile(filepath.Join(tmp, filepath.FromSlash(c.clack)))
		if err != nil {
			return fmt.Errorf("Clack %s has no %s: %w", short(commit), c.clack, err)
		}
		ours, err := os.ReadFile(filepath.FromSlash(c.shoebox))
		if err != nil {
			return err
		}
		if c.code {
			theirs, ours = withoutPackageComment(theirs), withoutPackageComment(ours)
		}
		if !bytes.Equal(theirs, ours) {
			errs = append(errs, fmt.Errorf("%s is not Clack %s's %s: copy it again, fixture and all", c.shoebox, short(commit), c.clack))
		}
	}
	return errors.Join(errs...)
}

// withoutPackageComment is Go source without its package comment: the
// comment that begins "// Package" and runs to the package clause.
func withoutPackageComment(src []byte) []byte {
	i := bytes.Index(src, []byte("\n// Package "))
	j := bytes.Index(src, []byte("\npackage "))
	if i < 0 || j < i {
		return src
	}
	return append(append([]byte{}, src[:i+1]...), src[j+1:]...)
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
// The user's and the system's git config are read as usual: safe.directory,
// a global excludes file and the like are theirs to set, and what extract
// reads is checked object by object whatever any config says.
func gitIn(ctx context.Context, repo string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-C", repo}, args...)...)
	cmd.Env = append(withoutGit(os.Environ()), gitEnv...)
	return cmd
}

// gitEnv is added to the environment of every git gitIn makes, and of
// Clack's build: nothing, but for the tests, which keep the machine's own
// git config away from the code they test.
var gitEnv []string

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
	out, err := gitOutput(ctx, repo, "rev-parse", "--is-inside-work-tree", "--show-prefix")
	if err != nil {
		return fmt.Errorf("dev clack: %s is no git repository: %w", repo, err)
	}
	// A bare repository, or a directory inside .git, is in no work tree,
	// and has no path from a top either.
	inside, prefix, _ := strings.Cut(string(out), "\n")
	if inside != "true" {
		return fmt.Errorf("dev clack: %s is no work tree of a repository (a bare one, or inside .git?)", repo)
	}
	if prefix = strings.TrimSpace(prefix); prefix != "" {
		return fmt.Errorf("dev clack: %s is %s inside a repository, not one of its own", repo, prefix)
	}
	return nil
}

// extract writes the tree of commit in the repository at repo into dir,
// as git stores it, every object checked against its id: the commit,
// each tree it names and each blob they name are hashed as git hashes
// them, so no clone gives other bytes for the commit -- a replaced or
// damaged object, an alternate store -- by any way git has. (Against
// accident and a clone gone wrong: not against a hostile Clack, whose
// own tools/dev the build runs anyway.) Nothing is
// converted or filtered either (as git archive would, by the user's
// attributes and settings). Links and submodules are refused, and files
// are written through os.Root and created anew, so one cannot land
// outside dir, nor two names one disk takes for the same overwrite each
// other.
func extract(ctx context.Context, repo, commit, dir string) (err error) {
	// SHA-1 only: a pin names a commit by a SHA-1 id (objectID), and a
	// repository of SHA-256 objects has none.
	format, err := gitOutput(ctx, repo, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	if f := strings.TrimSpace(string(format)); f != "sha1" {
		return fmt.Errorf("dev clack: %s holds objects of format %q; a pin is of a SHA-1 commit (or git is too old to say)", repo, f)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	store, err := openObjects(ctx, repo)
	if err != nil {
		return err
	}
	// Stopped, not waited for, if anything went wrong: git may be part
	// way through writing an object no one will read.
	defer func() {
		if err != nil {
			err = store.abort(err, false)
		}
	}()
	body, err := store.read(commit, "commit")
	if err != nil {
		return fmt.Errorf("dev clack: commit %s: %w", short(commit), err)
	}
	line, _, _ := strings.Cut(string(body), "\n")
	tree, ok := strings.CutPrefix(line, "tree ")
	if !ok {
		return fmt.Errorf("dev clack: commit %s names no tree", short(commit))
	}
	if err := writeTree(store, root, tree, ""); err != nil {
		return fmt.Errorf("dev clack: commit %s: %w", short(commit), err)
	}
	return store.close()
}

// writeTree writes the tree with the given id under root, at path.
func writeTree(store *objects, root *os.Root, id, path string) error {
	body, err := store.read(id, "tree")
	if err != nil {
		return fmt.Errorf("tree %s: %w", where(path), err)
	}
	size := sha1.Size
	for len(body) > 0 {
		// <mode> <name>\0<id, raw>
		head, rest, ok := bytes.Cut(body, []byte{0})
		mode, name, ok2 := strings.Cut(string(head), " ")
		if !ok || !ok2 || len(rest) < size {
			return fmt.Errorf("tree %s: an entry git would not write (cut short, or without its mode)", where(path))
		}
		if !checkoutName(name) {
			return fmt.Errorf("tree %s: an entry named %q, which is not written", where(path), name)
		}
		entry := hex.EncodeToString(rest[:size])
		body = rest[size:]
		full := name
		if path != "" {
			full = path + "/" + name
		}
		switch mode {
		case "40000":
			if err := root.Mkdir(full, 0o755); err != nil {
				return oneName(full, err)
			}
			if err := writeTree(store, root, entry, full); err != nil {
				return err
			}
		case "100644", "100755":
			data, err := store.read(entry, "blob")
			if err != nil {
				return fmt.Errorf("%s: %w", where(full), err)
			}
			if err := writeFile(root, full, data, mode == "100755"); err != nil {
				return oneName(full, err)
			}
		default:
			// A link or a submodule: nothing a Clack commit holds, and
			// nothing to follow out of the build directory.
			return fmt.Errorf("%s is of mode %s, which a Clack commit should not hold", where(full), mode)
		}
	}
	return nil
}

// checkoutName reports whether a tree entry of this name may be written
// into the build: not empty, ".", "..", nor holding a slash, which no tree
// git writes holds, nor .git in any case -- a .git in the build would be
// read by any git run in it. That is all. The other spellings git refuses
// on some platform or other (NTFS's and HFS+'s, after a backslash or a
// colon) are not copied here: what is built is a tree of Clack's own,
// and a rule copied from git, platform by platform, goes wrong one way or
// the other on every one of them. os.Root keeps any name inside the
// build directory whatever it is.
func checkoutName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/") && !strings.EqualFold(name, ".git")
}

// where names a path in the tree the way every error does: from its root,
// quoted, so a name of odd characters reads plainly.
func where(path string) string {
	return strconv.Quote("/" + path)
}

// oneName says, of a file or directory that was there before it was
// written, that the tree names it twice: as it is, or by two names this
// disk takes for one (a disk that folds case).
func oneName(name string, err error) error {
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s: written twice -- the tree holds it twice, or another name this disk takes for the same one (a disk that folds case?): %w", where(name), err)
	}
	return err
}

// objects reads a repository's objects through one git cat-file --batch,
// and checks each against its id. (As strong as SHA-1 ids are: git's own
// detection of SHA-1 collisions is not done here. A pin names its commit
// by such an id anyway.)
type objects struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	stderr *bytes.Buffer
	done   bool
}

func openObjects(ctx context.Context, repo string) (*objects, error) {
	cmd := gitIn(ctx, repo, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// However it ends, not waited for long once cat-file has gone for
	// what it started (a partial clone's lazy fetch) to let go of stderr.
	// (Such a child is not stopped with it, and may finish on its own.)
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &objects{cmd: cmd, in: in, out: bufio.NewReader(out), stderr: &stderr}, nil
}

// read reads the object with the given id, which must be of the type
// asked for and must hash to its id.
func (o *objects) read(id, kind string) ([]byte, error) {
	if !objectID.MatchString(id) {
		return nil, fmt.Errorf("%q is not an object id", id)
	}
	if _, err := io.WriteString(o.in, id+"\n"); err != nil {
		return nil, o.abort(err, true)
	}
	// Refused part way, the stream is out of step: stopped here, for
	// every caller.
	data, err := readObject(o.out, id, kind)
	if err != nil {
		return nil, o.abort(err, true)
	}
	h := sha1.New()
	fmt.Fprintf(h, "%s %d\x00", kind, len(data))
	h.Write(data)
	if got := hex.EncodeToString(h.Sum(nil)); got != id {
		return nil, o.abort(fmt.Errorf("the repository's %s %s hashes to %s: it is not what the commit holds", kind, id, got), false)
	}
	return data, nil
}

// abort stops the cat-file, without waiting for it to finish writing. With
// gits, err was git's doing -- its output cut short, a pipe gone -- and is
// given back with the last of what git said, which says why; otherwise
// (a refusal of ours) as it is.
func (o *objects) abort(err error, gits bool) error {
	if o.done {
		return err
	}
	o.done = true
	o.cmd.Process.Kill()
	o.in.Close()
	o.cmd.Wait()
	said := strings.TrimSpace(o.stderr.String())
	if !gits || said == "" {
		return err
	}
	if len(said) > 2000 {
		said = "..." + said[len(said)-2000:]
	}
	return fmt.Errorf("%w\ngit cat-file said: %s", err, said)
}

// close ends the cat-file, and says if it failed.
func (o *objects) close() error {
	if o.done {
		return nil
	}
	o.done = true
	o.in.Close()
	// Every object read and checked, and git gone: a pipe held open past
	// it by something it started (an ssh master) is no failure.
	if err := o.cmd.Wait(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return fmt.Errorf("git cat-file: %w\n%s", err, o.stderr.String())
	}
	return nil
}

// readObject reads one object of git cat-file --batch's output, which must
// be the object asked for, of the type asked for: "<id> <type> <size>\n",
// the bytes, and "\n".
func readObject(r *bufio.Reader, id, kind string) ([]byte, error) {
	head, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(head)
	if len(f) != 3 || f[0] != id || f[1] != kind {
		return nil, fmt.Errorf("git cat-file gave %q for %s %s", strings.TrimSpace(head), kind, id)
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
		return nil, errors.New("git cat-file's object was not ended by a newline")
	}
	return data[:size], nil
}

// writeFile writes data at name under root, whose directory is made
// already (writeTree): through root, so a name cannot land outside it,
// and as a new file, so a name a case-insensitive disk takes for one
// already written is refused, not written over it.
func writeFile(root *os.Root, name string, data []byte, executable bool) error {
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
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
		case len(fields) == 2 && fields[0] == "commit" && objectID.MatchString(fields[1]) && commit == "":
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
			return fmt.Errorf("%s/%s is not the pinned build of Clack %s: its SHA-256 is %s, the pin says %s", pinDir, name, short(commit), got, want[name])
		}
	}
	return nil
}

func sha256hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
