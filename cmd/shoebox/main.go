// Command shoebox is Shoebox: a self-hosted photo album (docs/plan.md).
//
//	shoebox import [-data dir] <folder>
//	shoebox albums [-data dir]
//	shoebox album  [-data dir] [-title title] [-publish | -unpublish] <album>
//
// The standard library's flag package, not a CLI framework: three commands
// of a few flags each need none, and every dependency of the binary is one
// more to hold to account (DEPENDENCIES.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/fsync"
	"github.com/wisborg/shoebox/internal/importer"
	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/store"
)

const usage = `usage:
  shoebox import [-data dir] <folder>    import a folder's photos as an album, unpublished
  shoebox albums [-data dir]             list the albums
  shoebox album  [-data dir] [-title title] [-publish | -unpublish] <album>
                                         retitle, publish or unpublish an album

The data directory (-data, ./data by default) holds the database and every
photo's files.
`

func main() {
	// The first Ctrl-C stops what is being done, as cleanly as it can be
	// stopped; then Ctrl-C is the system's again, so that a second stops
	// shoebox at once if winding down takes long (a database another holds).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	go func() {
		<-ctx.Done()
		stop()
	}()
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(exit(os.Stderr, err))
}

// exit says what is wrong, if anything, and returns the status shoebox
// exits with: 0, or 2 for a command line not as usage says, or 1.
func exit(stderr io.Writer, err error) int {
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprint(stderr, usage)
		return 2
	case errors.Is(err, errFlags):
		return 2
	}
	// An error can carry a file's name, or a title typed: printed as the
	// progress is.
	fmt.Fprintln(stderr, printable("shoebox: "+err.Error()))
	return 1
}

// errUsage is a command line that is not one of usage's.
var errUsage = errors.New("usage")

// errFlags is a command line whose flags are not its command's: the flag
// package has said so already, and shown the usage.
var errFlags = errors.New("flags")

// run runs the command line args.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet("shoebox "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	data := fs.String("data", "data", "the data `directory`")
	switch cmd {
	case "import":
		if err := parse(fs, args, 1); err != nil {
			return err
		}
		return runImport(ctx, *data, fs.Arg(0), stdout, stderr)
	case "albums":
		if err := parse(fs, args, 0); err != nil {
			return err
		}
		return runAlbums(ctx, *data, stdout)
	case "album":
		title := fs.String("title", "", "give the album this `title`")
		publish := fs.Bool("publish", false, "publish the album: shown to anyone")
		unpublish := fs.Bool("unpublish", false, "unpublish the album: shown to no one")
		if err := parse(fs, args, 1); err != nil {
			return err
		}
		if *publish && *unpublish {
			return errors.New("album: -publish and -unpublish together")
		}
		titled := false
		fs.Visit(func(f *flag.Flag) { titled = titled || f.Name == "title" })
		return runAlbum(ctx, *data, fs.Arg(0), titled, *title, *publish, *unpublish, stdout)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	fmt.Fprintf(stderr, "shoebox: no command %q\n", cmd)
	return errUsage
}

// parse parses args into fs, which must leave n arguments.
func parse(fs *flag.FlagSet, args []string, n int) error {
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return err
	} else if err != nil {
		return errFlags
	}
	if fs.NArg() != n {
		return errUsage
	}
	return nil
}

// open opens the data directory dir's database and library. create: making
// them if they are not there, the directory readable by its owner alone;
// otherwise a directory that is not there is refused, so that a mistyped
// -data is not taken for an empty Shoebox.
func open(ctx context.Context, dir string, create bool) (*store.Store, *library.Library, error) {
	if create {
		// Synced into what holds it, as the database and media/ are into it:
		// else a power cut could lose the whole of a first import.
		if err := fsync.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, err
		}
	} else if _, err := os.Stat(filepath.Join(dir, "shoebox.db")); err != nil {
		return nil, nil, fmt.Errorf("no Shoebox in %s (import a folder into it first): %w", dir, err)
	}
	st, err := store.Open(ctx, filepath.Join(dir, "shoebox.db"))
	if err != nil {
		return nil, nil, err
	}
	lib, err := library.Open(filepath.Join(dir, "media"))
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	return st, lib, nil
}

func runImport(ctx context.Context, data, folder string, stdout, stderr io.Writer) error {
	// The folder first, read as the import will read it: one mistyped, or
	// that cannot be listed, makes no Shoebox.
	if err := readable(folder); err != nil {
		return err
	}
	st, lib, err := open(ctx, data, true)
	if err != nil {
		return err
	}
	defer st.Close()
	defer lib.Close()
	start := time.Now()
	sum, err := importer.Folder(ctx, st, lib, folder, func(s importer.Step) {
		left := ""
		if s.Done < s.Total {
			per := time.Since(start) / time.Duration(s.Done)
			left = fmt.Sprintf(", about %s left", (per * time.Duration(s.Total-s.Done)).Round(time.Second))
		}
		line := fmt.Sprintf("%d/%d  %s  %s%s", s.Done, s.Total, s.Name, s.Outcome, left)
		if s.Err != nil {
			line = fmt.Sprintf("%d/%d  %s  %s: %v", s.Done, s.Total, s.Name, s.Outcome, s.Err)
		}
		fmt.Fprintln(stderr, printable(line))
	})
	report(stdout, sum, data, runtime.GOOS)
	return err
}

// readable reports why the folder dir cannot be imported from, if it
// cannot: it is not there, is not a folder, or cannot be listed (opening it
// to read is refused then).
func readable(dir string) error {
	f, err := os.Open(dir)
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
	if sum.Folders > 0 {
		fmt.Fprintf(w, "%d folders inside it were passed over: albums within albums come later.\n", sum.Folders)
	}
	if sum.Album.ID == "" {
		fmt.Fprintln(w, "No photo was imported, so no album was made.")
		return
	}
	quote := quoter(goos)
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
		fmt.Fprintf(w, "The album is unpublished. Its title is its folder's name: look at it before publishing it.%s\n"+
			"  %s -title %s %s\n", shell, cmd, quote(sum.Album.Title), sum.Album.ID)
	} else {
		fmt.Fprintf(w, "The album is unpublished.%s\n", shell)
	}
	fmt.Fprintf(w, "  %s -publish %s\n", cmd, sum.Album.ID)
}

// printable is s with each character a terminal would act on rather than
// show -- escapes, carriage returns, a file name's newlines -- written as
// Go writes it in a string (\x1b, \r, \n), so that a file's name cannot
// move the cursor, retitle the window, or pass for other lines.
func printable(s string) string {
	if !strings.ContainsFunc(s, notShown) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if notShown(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// notShown reports whether a terminal would act on r rather than show it:
// control characters, line and paragraph separators, the marks that turn
// the direction text is shown in, and bytes that are not UTF-8. Not every
// character of format: the joiners in an emoji, or in a Persian name, are
// shown as what they join.
func notShown(r rune) bool {
	return r == utf8.RuneError || unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control)
}

func runAlbums(ctx context.Context, data string, stdout io.Writer) error {
	st, lib, err := open(ctx, data, false)
	if err != nil {
		return err
	}
	defer st.Close()
	defer lib.Close()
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

func runAlbum(ctx context.Context, data, id string, titled bool, title string, publish, unpublish bool, stdout io.Writer) error {
	st, lib, err := open(ctx, data, false)
	if err != nil {
		return err
	}
	defer st.Close()
	defer lib.Close()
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
