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
	"strings"
	"text/tabwriter"
	"time"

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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	switch {
	case errors.Is(err, flag.ErrHelp):
		os.Exit(0)
	case errors.Is(err, errUsage):
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	case errors.Is(err, errFlags):
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "shoebox:", err)
		os.Exit(1)
	}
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
		if err := os.MkdirAll(dir, 0o700); err != nil {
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
		fmt.Fprintln(stderr, line)
	})
	report(stdout, sum, data)
	return err
}

// report says what an import did, whether or not it finished, and what is
// next: the commands to run, with the data directory if it is not the
// default, so that they can be run as they are.
func report(w io.Writer, sum importer.Summary, data string) {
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
	fmt.Fprintf(w, "%d added to the album %s, which holds %d.\n", sum.Added, shellQuote(sum.Album.Title), sum.Album.Photos)
	if sum.Album.Published {
		return
	}
	cmd := "shoebox album"
	if data != "data" {
		cmd += " -data " + shellQuote(data)
	}
	if sum.Album.Title == sum.Proposed {
		fmt.Fprintf(w, "The album is unpublished. Its title is its folder's name: look at it before publishing it.\n"+
			"  %s -title %s %s\n", cmd, shellQuote(sum.Album.Title), sum.Album.ID)
	} else {
		fmt.Fprintln(w, "The album is unpublished.")
	}
	fmt.Fprintf(w, "  %s -publish %s\n", cmd, sum.Album.ID)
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

// shellQuote quotes s for a POSIX shell, so that a title shown as a
// command to run is run as it reads.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
