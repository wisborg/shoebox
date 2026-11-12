// Command dev builds, checks and tests Shoebox. It is the one place each of
// those jobs is spelled out.
//
//	go run ./tools/dev gates                 # everything a branch must pass
//	go run ./tools/dev clack <commit>        # pin Clack, built at that commit of ../clack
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
		{"clack", "<commit> [-from ../clack]", "build Clack at that commit and pin the result in web/clack/", cmdClack},
		{"help", "", "this list", nil},
	}
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// silent marks an error whose explanation has already been printed.
var silent = errors.New("")

func main() {
	name, err := dispatch()
	code := 0
	switch {
	case err == nil:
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

// chdirRoot moves to the repository root -- the directory holding go.work
// -- so every command works the same from any directory inside it.
func chdirRoot() error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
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
		{"go vet", func() error { return run(ctx, "go", "vet", "./...", "./tools/...") }},
		{"go test", func() error { return run(ctx, "go", "test", "./...", "./tools/...") }},
		{"govulncheck", func() error { return run(ctx, "go", "tool", "govulncheck", "./...", "./tools/...") }},
		{"clack pin", checkPin},
	}
	status := make([]string, len(gates))
	failed := false
	for i, g := range gates {
		fmt.Printf("--- %s\n", g.name)
		status[i] = "ok"
		if err := g.run(); err != nil {
			if msg := err.Error(); msg != "" {
				fmt.Println(msg)
			}
			status[i] = "FAILED"
			failed = true
		}
	}
	fmt.Println()
	for i, g := range gates {
		fmt.Printf("  %-12s %s\n", g.name, status[i])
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
	cmd := exec.CommandContext(ctx, bin, "-l", ".")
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

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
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

// pinned are the files of Clack's build that Shoebox serves.
var pinned = []string{"clack.min.js", "clack.min.js.map"}

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

func cmdClack(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("clack", flag.ContinueOnError)
	from := fs.String("from", "../clack", "the Clack repository to build from")
	// The commit may come before the flags or after them.
	var rev string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		rev, args = args[0], args[1:]
	}
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	if rev == "" {
		rev = fs.Arg(0)
	}
	if rev == "" {
		return usageError{"dev clack: which commit? (go run ./tools/dev clack <commit>)"}
	}
	out, err := exec.CommandContext(ctx, "git", "-C", *from, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}").Output()
	if err != nil {
		return fmt.Errorf("dev clack: %q is no commit in %s: %w", rev, *from, err)
	}
	commit := strings.TrimSpace(string(out))
	if !commitHash.MatchString(commit) {
		return fmt.Errorf("dev clack: git gave %q for %s", commit, rev)
	}

	// The commit as it is, not the working tree: whatever is uncommitted
	// there is not what the pin says.
	tmp, err := os.MkdirTemp("", "shoebox-clack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := extract(ctx, *from, commit, tmp); err != nil {
		return err
	}
	fmt.Printf("building Clack %s\n", commit[:12])
	build := exec.CommandContext(ctx, "go", "run", "./tools/dev", "build")
	build.Dir = tmp
	build.Env = append(os.Environ(), "GOWORK=off")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("dev clack: building Clack: %w", err)
	}

	if err := os.MkdirAll(pinDir, 0o755); err != nil {
		return err
	}
	var pin strings.Builder
	pin.WriteString("# Clack, as Shoebox serves it: built from this commit of\n")
	pin.WriteString("# github.com/wisborg/clack by `go run ./tools/dev clack <commit>`.\n")
	pin.WriteString("# Not edited by hand: pinned again instead. The gates check each file's hash.\n")
	fmt.Fprintf(&pin, "commit %s\n", commit)
	for _, name := range pinned {
		data, err := os.ReadFile(filepath.Join(tmp, "dist", name))
		if err != nil {
			return fmt.Errorf("dev clack: Clack's build made no %s: %w", name, err)
		}
		if err := os.WriteFile(filepath.Join(pinDir, name), data, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(&pin, "sha256 %s %s\n", sha256hex(data), name)
	}
	if err := os.WriteFile(filepath.Join(pinDir, pinFile), []byte(pin.String()), 0o644); err != nil {
		return err
	}
	fmt.Printf("pinned Clack %s in %s/\n", commit[:12], pinDir)
	return checkPin()
}

// extract writes the tree of commit in the repository at repo into dir.
func extract(ctx context.Context, repo, commit, dir string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "archive", "--format=tar", commit)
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

// checkPin checks that web/clack holds exactly the files the pin names,
// each with the hash it gives.
func checkPin() error {
	f, err := os.Open(filepath.Join(pinDir, pinFile))
	if err != nil {
		return fmt.Errorf("no Clack pinned (go run ./tools/dev clack <commit>): %w", err)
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
			return fmt.Errorf("%s/%s:%d: not a line a pin holds: %q", pinDir, pinFile, line, text)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if commit == "" || len(want) != len(pinned) {
		return fmt.Errorf("%s/%s: a pin names one commit and the hash of each of %s", pinDir, pinFile, strings.Join(pinned, ", "))
	}
	entries, err := os.ReadDir(pinDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != pinFile && want[e.Name()] == "" {
			return fmt.Errorf("%s/%s: not of the pinned build; pin again rather than add to it", pinDir, e.Name())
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
