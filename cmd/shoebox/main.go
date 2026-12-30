// Command shoebox is Shoebox: a self-hosted photo album (docs/plan.md).
//
//	shoebox import [-data dir] <folder>
//	shoebox albums [-data dir]
//	shoebox album  [-data dir] [-title title] [-publish | -unpublish] [-photos] <album>
//	shoebox photo  [-data dir] [-title title] [-caption caption] [-reset] <photo>
//	shoebox serve  [-data dir] [-addr 127.0.0.1:8080]
//
// The standard library's flag package, not a CLI framework: five commands
// of a few flags each need none, and every dependency of the binary is one
// more to hold to account (DEPENDENCIES.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/caption"
	"github.com/wisborg/shoebox/internal/fsync"
	"github.com/wisborg/shoebox/internal/importer"
	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/realpath"
	"github.com/wisborg/shoebox/internal/server"
	"github.com/wisborg/shoebox/internal/store"
)

const usage = `usage:
  shoebox import [-data dir] <folder>    import a folder's photos as an album, unpublished
  shoebox albums [-data dir]             list the albums
  shoebox album  [-data dir] [-title title] [-publish | -unpublish] [-photos] <album>
                                         retitle, publish or unpublish an album
                                         (unpublished, its photos are no longer served;
                                         what a browser has kept of them, it keeps);
                                         -photos lists its photos, with all their text
  shoebox photo  [-data dir] [-title title] [-caption caption] [-reset] <photo>
                                         say a photo's title and caption, or set them by
                                         hand, "" for none: they stay whatever is imported,
                                         until -reset has them be what its files say again
                                         (<photo> is its page's address, or its id, as
                                         album -photos lists it)
  shoebox serve  [-data dir] [-addr 127.0.0.1:8080]
                                         serve the published albums, on this machine alone

Options go before or after the folder, album or photo; -- ends them. The data
directory (-data, ./data by default) holds the database and every photo's
files.
`

func main() {
	ctx, stop := watch(context.Background())
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(exit(os.Stderr, err))
}

// stopping are the signals that stop shoebox as cleanly as it can be
// stopped: Ctrl-C, and SIGTERM and SIGHUP, as kill, a service manager or a
// closing terminal sends them -- serve runs until it is stopped.
var stopping = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// watch is parent, done on the first of stopping, and what stops watching
// (which may be called more than once).
//
// A signal ignored as shoebox began is left ignored: nohup ignores SIGHUP
// so that a closing terminal does not stop what it runs, and asking for it
// would undo that (os/signal: a signal ignored is no longer, once asked
// for). So too SIGINT; not SIGTERM, which the Go runtime catches whatever
// shoebox began with, so that it is never found ignored.
//
// After the first, Ctrl-C and SIGTERM are the system's again, so that a
// second stops shoebox at once if winding down takes long (a database
// another holds); but SIGHUP stays caught, and is let pass, as it comes in
// twos -- a closing terminal's and its shell's -- and the second would cut
// the clean stop short.
func watch(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	var asked []os.Signal
	for _, sig := range stopping {
		if !signal.Ignored(sig) {
			asked = append(asked, sig)
		}
	}
	if len(asked) == 0 {
		// Notify of none would be of every signal.
		return ctx, cancel
	}
	ch := make(chan os.Signal, len(stopping))
	signal.Notify(ch, asked...)
	done := make(chan struct{})
	go func() {
		select {
		case <-ch:
		case <-done:
			return
		}
		cancel()
		for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
			if slices.Contains(asked, sig) {
				signal.Reset(sig)
			}
		}
		for {
			select {
			case <-ch:
			case <-done:
				return
			}
		}
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			signal.Stop(ch)
			close(done)
			cancel()
		})
	}
}

// exit says what is wrong, if anything, and returns the status shoebox
// exits with: 0, or 2 for a command line not as usage says, or 1.
func exit(stderr io.Writer, err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		// -h, asked of a command, as the flag package would answer it.
		fmt.Fprint(stderr, usage)
		return 0
	case errors.Is(err, errUsage):
		var u usageError
		if errors.As(err, &u) {
			// Its reason quotes what was typed, all of it ASCII
			// (strconv.QuoteToASCII): shown as it is.
			fmt.Fprintln(stderr, "shoebox: "+u.reason)
		}
		fmt.Fprint(stderr, usage)
		return 2
	}
	// An error can carry a file's name, or a title typed: printed as the
	// progress is, each error errors.Join joined on a line of its own --
	// split where it joined, not at every newline, which a file's name can
	// hold too.
	for _, line := range joined(err) {
		fmt.Fprintln(stderr, "shoebox: "+printable(line))
	}
	return 1
}

// joined is the texts of the errors err joins, as errors.Join joins them
// (a newline between each), or err's own text: whatever else has more
// than one error in it (fmt.Errorf with two %w) is one error, written as
// it is written. A join wrapped with a prefix -- "a.jpg: " and the join,
// as fmt.Errorf("%s: %w") wraps one -- is split too, the prefix before its
// first.
func joined(err error) []string {
	if u := errors.Unwrap(err); u != nil {
		if prefix, ok := strings.CutSuffix(err.Error(), u.Error()); ok {
			if inner := joined(u); len(inner) > 1 {
				inner[0] = prefix + inner[0]
				return inner
			}
		}
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		parts := j.Unwrap()
		texts := make([]string, len(parts))
		for i, p := range parts {
			texts[i] = p.Error()
		}
		if len(parts) > 0 && strings.Join(texts, "\n") == err.Error() {
			var out []string
			for _, p := range parts {
				out = append(out, joined(p)...)
			}
			return out
		}
	}
	return []string{err.Error()}
}

// options is the name of every option a command has.
var options = []string{"data", "addr", "title", "publish", "unpublish", "caption", "reset", "photos"}

// errUsage is a command line that is not one of usage's.
var errUsage = errors.New("usage")

// usageError is a command line that is not one of usage's, and what is
// wrong with it (errUsage).
type usageError struct{ reason string }

func (e usageError) Error() string        { return "usage: " + e.reason }
func (e usageError) Is(target error) bool { return target == errUsage }

// typed is args as a reason quotes them: each in double quotes, all of it
// ASCII, so that nothing typed acts on the terminal or hides there.
func typed(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = strconv.QuoteToASCII(a)
	}
	return strings.Join(q, " ")
}

// run runs the command line args.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usageError{"no command"}
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet("shoebox "+cmd, flag.ContinueOnError)
	// The flag package says nothing itself: what is wrong with an option is
	// said by parse, quoted, as the flag package's own words would show an
	// option's name as it was typed, escapes and all.
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	data := fs.String("data", "data", "the data `directory`")
	switch cmd {
	case "import":
		rest, err := parse(fs, args, 1, "a folder")
		if err != nil {
			return err
		}
		return runImport(ctx, *data, rest[0], stdout, stderr)
	case "serve":
		addr := fs.String("addr", "127.0.0.1:8080", "the `address` to serve on: a loopback one")
		if _, err := parse(fs, args, 0, ""); err != nil {
			return err
		}
		return runServe(ctx, *data, *addr, stdout, stderr)
	case "albums":
		if _, err := parse(fs, args, 0, ""); err != nil {
			return err
		}
		return runAlbums(ctx, *data, stdout)
	case "album":
		title := fs.String("title", "", "give the album this `title`")
		publish := fs.Bool("publish", false, "publish the album: shown to anyone")
		unpublish := fs.Bool("unpublish", false, "unpublish the album: shown to no one")
		photos := fs.Bool("photos", false, "list the album's photos")
		rest, err := parse(fs, args, 1, "an album")
		if err != nil {
			return err
		}
		if *publish && *unpublish {
			return usageError{"album takes -publish or -unpublish, not both"}
		}
		titled := false
		fs.Visit(func(f *flag.Flag) { titled = titled || f.Name == "title" })
		return runAlbum(ctx, *data, rest[0], titled, *title, *publish, *unpublish, *photos, stdout)
	case "photo":
		title := fs.String("title", "", "give the photo this `title`")
		text := fs.String("caption", "", "give the photo this `caption`")
		reset := fs.Bool("reset", false, "have its title and caption be what its files say again")
		rest, err := parse(fs, args, 1, "a photo")
		if err != nil {
			return err
		}
		var set struct{ title, caption *string }
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "title":
				set.title = title
			case "caption":
				set.caption = text
			}
		})
		return runPhoto(ctx, *data, rest[0], set.title, set.caption, *reset, stdout)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	// An option some command has, put before it, is said to go after it;
	// any other word is no command, "--" and "--version" among them.
	if name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(cmd, "-"), "-"), "="); cmd != name && slices.Contains(options, name) {
		return usageError{"an option goes after its command: " + typed([]string{cmd})}
	}
	return usageError{"no command " + typed([]string{cmd})}
}

// parse parses args into fs, its options before, after or among the
// command's arguments, and returns the arguments, which must be n: what
// names the one there is (a folder, an album). Go's flag package stops at
// the first argument, so that "album <id> -publish" would be two albums;
// so options and arguments are told apart here first, in one pass, by the
// flag package's own rules -- an option that takes a value takes the next
// argument, unless it is written -name=value; "-" alone is an argument;
// "--" ends the options -- and the flag package parses the options alone.
// What is wrong with an option is found in that pass and said here,
// quoted (typed): an option the command has not, one missing its value,
// a boolean given another value than true or false.
func parse(fs *flag.FlagSet, args []string, n int, what string) ([]string, error) {
	cmd := strings.TrimPrefix(fs.Name(), "shoebox ")
	var opts, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			rest = append(rest, a)
			continue
		}
		opts = append(opts, a)
		name, value, valued := strings.Cut(strings.TrimPrefix(a[1:], "-"), "=")
		f := fs.Lookup(name)
		switch {
		case f == nil && (name == "h" || name == "help"):
			return nil, flag.ErrHelp
		case f == nil:
			return nil, usageError{cmd + " has no option " + typed([]string{a})}
		case isBool(f):
			if _, err := strconv.ParseBool(value); valued && err != nil {
				return nil, usageError{cmd + ": " + typed([]string{a}) + " takes true or false"}
			}
		case valued:
		case i+1 < len(args):
			i++
			opts = append(opts, args[i])
		default:
			return nil, usageError{cmd + ": " + typed([]string{a}) + " needs a value"}
		}
	}
	// What the pass let through, the flag package takes: were the two ever
	// to disagree -- a word taken for a value that is none, or the other
	// way about -- it is said, not passed over.
	if err := fs.Parse(opts); err != nil || fs.NArg() != 0 {
		return nil, usageError{cmd + ": the options are not as usage says: " + typed(opts)}
	}
	switch {
	case len(rest) == n:
		return rest, nil
	case n == 0:
		return nil, usageError{cmd + " takes no arguments: " + typed(rest)}
	case len(rest) == 0:
		return nil, usageError{cmd + " needs " + what}
	}
	return nil, usageError{fmt.Sprintf("%s takes %s, not %d: %s", cmd, what, len(rest), typed(rest))}
}

// isBool reports whether f is a boolean flag, which takes no value but
// written -name=value.
func isBool(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// openStore opens the data directory dir's database. create: making the
// directory if it is not there, readable by its owner alone; otherwise one
// that is not there is refused, so that a mistyped -data is not taken for
// an empty Shoebox.
//
// It returns the directory as the system resolves it (realpath), the
// library to be opened in it: as the database's is, so that the two are
// one place however -data is written.
func openStore(ctx context.Context, dir string, create bool) (*store.Store, string, error) {
	dir, err := dataDir(dir, create)
	if err != nil {
		return nil, "", err
	}
	if create {
		// Synced into what holds it, as the database and media/ are into it:
		// else a power cut could lose the whole of a first import.
		if err := fsync.MkdirAll(dir, 0o700); err != nil {
			return nil, "", err
		}
	}
	st, err := store.Open(ctx, filepath.Join(dir, "shoebox.db"))
	return st, dir, err
}

// dataDir is the data directory dir as the system resolves it, if it names
// one (realpath); and, unless create, if a Shoebox is there. It reads, and
// changes nothing.
func dataDir(dir string, create bool) (string, error) {
	if dir == "" {
		// Else, filepath.Join's, the current directory.
		return "", errors.New("-data names no directory")
	}
	dir, err := realpath.Of(dir)
	if err != nil {
		return "", err
	}
	if !create {
		if _, err := os.Stat(filepath.Join(dir, "shoebox.db")); err != nil {
			return "", fmt.Errorf("no Shoebox in %s (import a folder into it first): %w", dir, err)
		}
	}
	return dir, nil
}

func runImport(ctx context.Context, data, folder string, stdout, stderr io.Writer) error {
	// The folder first, read as the import will read it: one mistyped, or
	// that cannot be listed, makes no Shoebox.
	folder, err := realpath.Of(folder)
	if err != nil {
		return err
	}
	if err := readable(folder); err != nil {
		return err
	}
	st, dir, err := openStore(ctx, data, true)
	if err != nil {
		return err
	}
	defer st.Close()
	// The library only here: the commands that read and change albums
	// neither need it nor make it.
	lib, err := library.Open(filepath.Join(dir, "media"))
	if err != nil {
		return err
	}
	defer lib.Close()
	if err := describe(ctx, st, stderr); err != nil {
		return err
	}
	start := time.Now()
	sum, err := importer.Folder(ctx, st, lib, folder, func(s importer.Step) {
		left := ""
		if s.Left > 0 {
			per := time.Since(start) / time.Duration(s.Done)
			left = fmt.Sprintf(", about %s left", (per * time.Duration(s.Left)).Round(time.Second))
		}
		line := fmt.Sprintf("%d/%d  %s  %s%s", s.Done, s.Total, s.Name, s.Outcome, left)
		if s.Err != nil {
			line = fmt.Sprintf("%d/%d  %s  %s: %v", s.Done, s.Total, s.Name, s.Outcome, s.Err)
		}
		fmt.Fprintln(stderr, printable(line))
		if s.Metadata != nil {
			// Each on its own line, as exit writes the errors of a join.
			for _, why := range joined(s.Metadata) {
				fmt.Fprintln(stderr, printable(fmt.Sprintf("  some of its metadata could not be read: %s", why)))
			}
		}
	})
	report(stdout, sum, data, runtime.GOOS)
	return err
}

// madePublic says that the titles or captions of n photos are shown in
// published albums and were not.
func madePublic(n int) string {
	return fmt.Sprintf("Photos in published albums whose title or caption is not what it was there: %d. Anyone sees it now.\n", n)
}

// describe chooses the title and caption of each photo that has none chosen
// as this Shoebox chooses them: after an upgrade, of every photo.
func describe(ctx context.Context, st *store.Store, stderr io.Writer) error {
	ids, err := st.Undescribed(ctx, caption.Version)
	if err != nil || len(ids) == 0 {
		return err
	}
	fmt.Fprintf(stderr, "Choosing the captions of the photos already here (%d).\n", len(ids))
	public := 0
	defer func() {
		if public > 0 {
			fmt.Fprint(stderr, madePublic(public))
		}
	}()
	since := time.Now()
	for _, id := range ids {
		d, err := caption.Remake(ctx, st, id)
		if err != nil {
			return err
		}
		if d.Changed && d.Published {
			public++
		}
		// Another shoebox that waits to write looks every 100 ms at most
		// whether it may (SQLite's busy handler), for 10 s: let it find that
		// it may, as each photo here takes the database again at once.
		if time.Since(since) > 2*time.Second {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
			since = time.Now()
		}
	}
	return nil
}

// readable reports why the folder dir cannot be imported from, if it
// cannot: it is not there, is not a folder, or cannot be listed (opening it
// to read is refused then).
func readable(dir string) error {
	// Looked at before it is opened: opening a named pipe waits for a
	// writer, and a device's opening can do what the device does. And
	// opened without waiting, in case it became one between the two.
	if info, err := os.Stat(dir); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s: not a folder", dir)
	}
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s: not a folder", dir)
	}
	return nil
}

// report says what an import did, whether or not it finished, and what is
// next: the commands to run, with the data directory if it is not the
// default, so that they can be run as they are in the shell of the system
// goos.
func report(w io.Writer, sum importer.Summary, data, goos string) {
	c := sum.Counts
	fmt.Fprintf(w, "%d new, %d already here, %d failed, %d not photos set aside.\n",
		c[importer.New], c[importer.Known], c[importer.Failed], c[importer.NotPhoto])
	if n := c[importer.Sidecar]; n > 0 {
		fmt.Fprintf(w, "%d sidecars (.xmp) read with their photos.\n", n)
	}
	if sum.Described > 0 {
		fmt.Fprintf(w, "The metadata of %d already here was read now, or has changed.\n", sum.Described)
	}
	if n := len(sum.Public); n > 0 {
		fmt.Fprint(w, madePublic(n))
		for _, p := range sum.Public {
			fmt.Fprintf(w, "  %s  %s\n", p.ID, printable(p.Name))
		}
	}
	if sum.Folders > 0 {
		fmt.Fprintf(w, "%d folders inside it were passed over: albums within albums come later.\n", sum.Folders)
	}
	if sum.Waiting > 0 {
		fmt.Fprintf(w, "%d imported, but not in the album yet: import the folder again to put them there.\n", sum.Waiting)
	}
	quote := quoter(goos)
	switch {
	case sum.Waiting > 0 && !sum.Unread && sum.Album.ID == "":
		return
	case sum.Unread && sum.Album.ID == "":
		fmt.Fprintln(w, "Whether the folder has an album could not be read.")
		return
	case sum.Unread:
		fmt.Fprintf(w, "%d added to the album %s, which could not be read since.\n", sum.Added, sum.Album.ID)
		return
	case sum.Album.ID == "":
		fmt.Fprintln(w, "No photo was imported, so no album was made.")
		return
	}
	if sum.Album.Published {
		// Its photos are shown as they are added: say so, as those added
		// are seen by anyone now.
		shown := ""
		if sum.Added > 0 {
			shown = ": shown to anyone now"
		}
		fmt.Fprintf(w, "%d added to the published album %s, which holds %d%s.\n", sum.Added, quote(sum.Album.Title), sum.Album.Photos, shown)
		return
	}
	fmt.Fprintf(w, "%d added to the album %s, which holds %d.\n", sum.Added, quote(sum.Album.Title), sum.Album.Photos)
	cmd := "shoebox album"
	if data != "data" {
		cmd += " -data " + quote(data)
	}
	// On Windows, the quoting is PowerShell's (quoter): said, as cmd.exe
	// would take the quotes for part of the title.
	shell := ""
	if goos == "windows" {
		shell = " In PowerShell:"
	}
	if sum.Album.Title == sum.Proposed {
		fmt.Fprintf(w, "The album is unpublished; published, it shows its photos' titles and captions too. Its title is its folder's name: look at it before publishing it.%s\n"+
			"  %s -title %s %s\n", shell, cmd, quote(sum.Album.Title), sum.Album.ID)
	} else {
		fmt.Fprintf(w, "The album is unpublished; published, it shows its photos' titles and captions too.%s\n", shell)
	}
	fmt.Fprintf(w, "  %s -publish %s\n", cmd, sum.Album.ID)
}

// printable is s as it is, if a terminal shows it as it is; else s quoted
// as Go quotes a string -- in double quotes, a backslash and a quote mark
// escaped -- with each character it would act on or show as nothing
// (hidden) written as Go writes it (\x1b, \r, \n, \u200b), and each byte
// that is not UTF-8 as \x and its value. So a file's name cannot move the
// cursor, retitle the window, pass for other lines, or look like another's
// but as hidden says it may: a name written as it is holds no quote mark,
// so one quoted is known for one, and in it, a backslash is a backslash only
// if doubled. (A Windows path, with its backslashes, is shown as it is.)
// All this on a terminal that reads UTF-8: one that reads 8-bit control
// codes (xterm in a Latin-1 locale) can take bytes of a character written
// as it is for one of them.
func printable(s string) string {
	rs, bad := decode(s)
	quote := strings.ContainsRune(s, '"')
	for i := range rs {
		quote = quote || hidden(rs, bad, i)
	}
	if !quote {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	for i, r := range rs {
		switch {
		case bad[i]:
			fmt.Fprintf(&b, "\\x%02x", r)
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case hidden(rs, bad, i):
			// ToASCII: some that show nothing Go counts as printable, and
			// QuoteRune would write as themselves.
			q := strconv.QuoteRuneToASCII(r)
			b.WriteString(q[1 : len(q)-1])
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// decode is s as runes, a byte that is not UTF-8 as its value, with bad
// saying which those are.
func decode(s string) (rs []rune, bad []bool) {
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			rs, bad = append(rs, rune(s[i])), append(bad, true)
		} else {
			rs, bad = append(rs, r), append(bad, false)
		}
		i += n
	}
	return rs, bad
}

// hidden reports whether a terminal would act on rs[i] rather than show
// it, or shows nothing of it by itself: a byte that is not UTF-8 (bad);
// control characters, line and paragraph separators, characters of format
// (Cf: U+200B, the joiners, the marks that turn the direction of text),
// those Unicode says to show as nothing (Other_Default_Ignorable_Code_Point:
// the Hangul fillers, U+034F), variation selectors, the tags, U+2800, the
// braille pattern of no dots, and every space but U+0020, U+00A0 and
// U+202F (U+2009, U+3000...), which shows as one.
//
// Wherever it is, even where it draws something with what is beside it --
// a joiner in an emoji of several or a Persian or Sinhala word, a variation
// selector after an emoji, the tags of a flag -- so that such a name is
// shown quoted, with them escaped. Rejected: showing them as they are where
// they draw something, which takes Unicode's emoji and joining data
// (Extended_Pictographic, Joining_Type) that the standard library has not;
// every approximation of it tried showed two names alike somewhere.
// Progress is read by the one importing, for whom a name told apart from
// every other matters more than one shown at its best.
//
// Not told apart: two forms of one name in Unicode, a letter and its accent
// apart ("e\u0301") and as one ("\u00e9"). A Mac's file system takes them
// for one name, so a folder cannot hold both; elsewhere it can, but
// telling them apart takes Unicode's normalisation, which the standard
// library has not either, and quoting every accent kept apart would quote
// every name in a script that keeps them so.
//
// Nor U+00A0 and U+202F, the no-break spaces macOS and editors put in
// names, from a space: they are shown as they are, as macOS puts U+202F
// before the AM or PM of every screenshot's name, and quoting each of
// those was the price of telling "IMG 1.jpg" from "IMG\u202f1.jpg", which
// a folder seldom holds both of (decided with the user, 2026-12-02). Other
// spaces that do not break, as U+2007, are escaped as any other.
//
// Nor names whose letters run right to left, shown in a terminal that
// orders them so: their letters move the digits and spaces beside them, so
// that two names in another order can show alike. Telling that takes the
// bidirectional algorithm, which the standard library has not either.
func hidden(rs []rune, bad []bool, i int) bool {
	r := rs[i]
	return bad[i] || unicode.IsControl(r) || r == '\u2800' || r != ' ' && r != '\u00a0' && r != '\u202f' && unicode.Is(unicode.Zs, r) ||
		unicode.In(r, unicode.Zl, unicode.Zp, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// runServe serves the data directory's published albums on addr, until ctx
// is done. Only on a loopback address: Shoebox has no accounts yet, nor the
// hardening it is to have before it faces a network (docs/plan.md, phase
// 5), so it refuses to be reached from anywhere but this machine. The
// address is checked as the system listens on it, not as it is written:
// "localhost" is whatever it resolves to.
func runServe(ctx context.Context, data, addr string, stdout, stderr io.Writer) error {
	// The address and the data directory first, each looked at, and the
	// address listened on, so that one refused, or taken by another, changes
	// nothing: not the database's schema, not media/. Listened on as resolved
	// and checked: never bound, even for a moment, to an address that is not
	// loopback.
	tcp, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		return err
	}
	if !tcp.IP.IsLoopback() {
		return fmt.Errorf("%s is not a loopback address: Shoebox serves this machine alone until it has accounts", addr)
	}
	dir, err := dataDir(data, false)
	if err != nil {
		return err
	}
	ln, err := net.ListenTCP("tcp", tcp)
	if err != nil {
		return err
	}
	defer ln.Close()
	st, err := store.Open(ctx, filepath.Join(dir, "shoebox.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	lib, err := library.Open(filepath.Join(dir, "media"))
	if err != nil {
		return err
	}
	defer lib.Close()
	if err := describe(ctx, st, stderr); err != nil {
		return err
	}
	logger := log.New(stderr, "shoebox: ", log.LstdFlags)
	srv, err := server.New(st, lib, logger)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Serving the published albums on http://%s/ (Ctrl-C to stop)\n", ln.Addr())
	hs := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          logger,
	}
	return server.Run(ctx, hs, ln)
}

func runAlbums(ctx context.Context, data string, stdout io.Writer) error {
	st, _, err := openStore(ctx, data, false)
	if err != nil {
		return err
	}
	defer st.Close()
	albums, err := st.Albums(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ALBUM\tPHOTOS\tSTATE\tTITLE")
	for _, a := range albums {
		state := "unpublished"
		if a.Published {
			state = "published"
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", a.ID, a.Photos, state, a.Title)
	}
	return tw.Flush()
}

func runAlbum(ctx context.Context, data, id string, titled bool, title string, publish, unpublish, photos bool, stdout io.Writer) error {
	st, _, err := openStore(ctx, data, false)
	if err != nil {
		return err
	}
	defer st.Close()
	if titled {
		if err := st.SetTitle(ctx, id, title); err != nil {
			return fmt.Errorf("album %s: %w", id, err)
		}
	}
	if publish || unpublish {
		if err := st.SetPublished(ctx, id, publish); err != nil {
			return fmt.Errorf("album %s: %w", id, err)
		}
	}
	a, err := st.Album(ctx, id)
	if err != nil {
		return fmt.Errorf("album %s: %w", id, err)
	}
	state := "unpublished"
	if a.Published {
		state = "published"
	}
	fmt.Fprintf(stdout, "%s  %d photos  %s  %s\n", a.ID, a.Photos, state, a.Title)
	if !photos {
		return nil
	}
	shown, err := st.AlbumShown(ctx, id)
	if err != nil {
		return fmt.Errorf("album %s: %w", id, err)
	}
	for i, p := range shown {
		// All that would be shown of it, so that it can be looked over
		// before the album is published.
		fmt.Fprintf(stdout, "%d  %s\n", i+1, p.ID)
		for _, t := range []struct{ what, text string }{{"title", p.Title}, {"caption", p.Caption}} {
			if t.text == "" {
				continue
			}
			fmt.Fprintf(stdout, "    %s:\n", t.what)
			sayLines(stdout, "      ", t.text)
		}
	}
	return nil
}

// sayLines writes the lines of text, each after indent.
func sayLines(w io.Writer, indent, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		fmt.Fprintf(w, "%s%s\n", indent, printable(line))
	}
}

// runPhoto sets the title and caption of a photo by hand, if either is
// given or reset is, and says what they are. photo is its id, or its page's
// address, which ends with it.
func runPhoto(ctx context.Context, data, photo string, title, text *string, reset bool, stdout io.Writer) error {
	st, _, err := openStore(ctx, data, false)
	if err != nil {
		return err
	}
	defer st.Close()
	id := photo
	if i := strings.LastIndex(photo, "/photos/"); i >= 0 {
		id = photo[i+len("/photos/"):]
	}
	public := false
	if title != nil || text != nil || reset {
		d, err := caption.Set(ctx, st, id, title, text, reset)
		if err != nil {
			return fmt.Errorf("photo %s: %w", id, err)
		}
		public = d.Changed && d.Published
	} else if d, err := caption.Remake(ctx, st, id); err != nil {
		return fmt.Errorf("photo %s: %w", id, err)
	} else {
		public = d.Changed && d.Published
	}
	said, err := st.SaidOf(ctx, id)
	if err != nil {
		return fmt.Errorf("photo %s: %w", id, err)
	}
	for _, t := range []struct {
		what, text string
		set        bool
	}{{"title", said.Shown.Title, said.Title != nil}, {"caption", said.Shown.Caption, said.Caption != nil}} {
		how := ""
		if t.set {
			how = " (set by hand)"
		}
		if t.text == "" {
			fmt.Fprintf(stdout, "No %s%s.\n", t.what, how)
			continue
		}
		fmt.Fprintf(stdout, "Its %s%s:\n", t.what, how)
		sayLines(stdout, "  ", t.text)
	}
	if public {
		fmt.Fprintln(stdout, "It is in a published album: anyone sees this now.")
	}
	return nil
}

// powerShellQuotes doubles each quote mark PowerShell takes to end a
// string in single quotes: the curly ones too, as "Bob\u2019s" is a folder's
// name a Mac gives as often as "Bob's".
var powerShellQuotes = strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")

// quoter quotes a word for the shell of the system goos, so that a command
// shown to run is run as it reads: a POSIX shell's, or on Windows
// PowerShell's (cmd.exe's quoting cannot hold every title).
func quoter(goos string) func(string) string {
	if goos == "windows" {
		return func(s string) string { return "'" + powerShellQuotes.Replace(s) + "'" }
	}
	return func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
}
