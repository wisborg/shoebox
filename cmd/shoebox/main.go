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
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/fsync"
	"github.com/wisborg/shoebox/internal/importer"
	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/realpath"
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

// openStore opens the data directory dir's database. create: making the
// directory if it is not there, readable by its owner alone; otherwise one
// that is not there is refused, so that a mistyped -data is not taken for
// an empty Shoebox.
//
// It returns the directory as the system resolves it (realpath), the
// library to be opened in it: as the database's is, so that the two are
// one place however -data is written.
func openStore(ctx context.Context, dir string, create bool) (*store.Store, string, error) {
	if dir == "" {
		// Else, filepath.Join's, the current directory.
		return nil, "", errors.New("-data names no directory")
	}
	dir, err := realpath.Of(dir)
	if err != nil {
		return nil, "", err
	}
	if create {
		// Synced into what holds it, as the database and media/ are into it:
		// else a power cut could lose the whole of a first import.
		if err := fsync.MkdirAll(dir, 0o700); err != nil {
			return nil, "", err
		}
	} else if _, err := os.Stat(filepath.Join(dir, "shoebox.db")); err != nil {
		return nil, "", fmt.Errorf("no Shoebox in %s (import a folder into it first): %w", dir, err)
	}
	st, err := store.Open(ctx, filepath.Join(dir, "shoebox.db"))
	return st, dir, err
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
	lib, err := library.Open(ctx, filepath.Join(dir, "media"))
	if err != nil {
		return err
	}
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
	if sum.Folders > 0 {
		fmt.Fprintf(w, "%d folders inside it were passed over: albums within albums come later.\n", sum.Folders)
	}
	quote := quoter(goos)
	switch {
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
		fmt.Fprintf(w, "The album is unpublished. Its title is its folder's name: look at it before publishing it.%s\n"+
			"  %s -title %s %s\n", shell, cmd, quote(sum.Album.Title), sum.Album.ID)
	} else {
		fmt.Fprintf(w, "The album is unpublished.%s\n", shell)
	}
	fmt.Fprintf(w, "  %s -publish %s\n", cmd, sum.Album.ID)
}

// printable is s as it is, if a terminal shows it as it is; else s quoted
// as Go quotes a string -- in double quotes, a backslash and a quote mark
// escaped -- with each character it would act on or show as nothing
// (hidden) written as Go writes it (\x1b, \r, \n, \u200b), and each byte
// that is not UTF-8 as \x and its value. So a file's name cannot move the
// cursor, retitle the window, pass for other lines, or look like
// another's: a name written as it is holds no quote mark, so one quoted is
// known for one, and in it, a backslash is a backslash only if doubled.
// (A Windows path, with its backslashes, is shown as it is.)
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
// it, or show nothing of it where it is: a byte that is not UTF-8 (bad);
// control characters, line and paragraph separators, characters of format
// (Cf: U+200B, the marks that turn the direction of text), those Unicode
// says to show as nothing (Other_Default_Ignorable_Code_Point: the Hangul
// fillers, U+034F), variation selectors, and U+2800, the braille pattern of
// no dots -- what store.CheckTitle takes for nothing to see. But a few draw
// what they are among, and are shown there, and only there:
//   - a zero-width joiner between two emoji (the first with its skin tone
//     or its U+FE0F, if it has one), as in an emoji of several;
//   - a zero-width non-joiner between two letters of a script whose letters
//     join (Arabic, the Indic scripts, Syriac...), as in a Persian word;
//   - a variation selector after an emoji, or after a digit, a "#" or a
//     "*" when a keycap's U+20E3 follows;
//   - the tags of the three flags made of them (England's, Scotland's,
//     Wales's).
//
// Elsewhere they show as nothing, and two names, one with one and one
// without, would look alike.
func hidden(rs []rune, bad []bool, i int) bool {
	if bad[i] {
		return true
	}
	at := func(j int) (rune, bool) {
		if j < 0 || j >= len(rs) || bad[j] {
			return 0, false
		}
		return rs[j], true
	}
	r := rs[i]
	prev, hasPrev := at(i - 1)
	next, hasNext := at(i + 1)
	switch {
	case r == '\u200d':
		return !(hasPrev && hasNext && emojiEnds(rs, bad, i-1) && emoji(next))
	case r == '\u200c':
		return !(hasPrev && hasNext && joining(prev) && joining(next))
	case unicode.Is(unicode.Variation_Selector, r):
		if hasPrev && strings.ContainsRune("0123456789#*", prev) {
			return !(hasNext && next == '\u20e3')
		}
		return !(hasPrev && emoji(prev))
	case tag(r):
		return !inFlag(rs, bad, i)
	}
	return unicode.IsControl(r) || ignorable(r)
}

// emoji reports whether r is drawn as an emoji, or as a symbol that can be
// one: Unicode's Other Symbol (So), which emoji are.
func emoji(r rune) bool { return unicode.Is(unicode.So, r) }

// emojiEnds reports whether an emoji ends at rs[j]: an emoji, or one's skin
// tone, or the U+FE0F after one.
func emojiEnds(rs []rune, bad []bool, j int) bool {
	switch r := rs[j]; {
	case bad[j]:
		return false
	case emoji(r), '\U0001F3FB' <= r && r <= '\U0001F3FF':
		return true
	case r == '\ufe0f':
		return j > 0 && !bad[j-1] && emoji(rs[j-1])
	}
	return false
}

// joiningScripts are the scripts whose letters join, which a zero-width
// non-joiner keeps apart.
var joiningScripts = []*unicode.RangeTable{
	unicode.Arabic, unicode.Syriac, unicode.Nko, unicode.Mongolian, unicode.Devanagari, unicode.Bengali,
	unicode.Gurmukhi, unicode.Gujarati, unicode.Oriya, unicode.Tamil, unicode.Telugu, unicode.Kannada,
	unicode.Malayalam, unicode.Sinhala,
}

func joining(r rune) bool { return unicode.In(r, joiningScripts...) }

// ignorable is a character that draws nothing: hidden's, but for where it
// is.
func ignorable(r rune) bool {
	return unicode.In(r, unicode.Zl, unicode.Zp, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) || r == '\u2800'
}

// tag reports whether r is a tag character (U+E0020-E007F).
func tag(r rune) bool { return '\U000E0020' <= r && r <= '\U000E007F' }

// tagFlags are the flags made of tags: U+1F3F4, the tags of its code, and
// U+E007F.
var tagFlags = func() [][]rune {
	var out [][]rune
	for _, code := range []string{"gbeng", "gbsct", "gbwls"} {
		f := []rune{'\U0001F3F4'}
		for _, c := range code {
			f = append(f, 0xE0000+c)
		}
		out = append(out, append(f, '\U000E007F'))
	}
	return out
}()

// inFlag reports whether the tag rs[i] is in one of tagFlags.
func inFlag(rs []rune, bad []bool, i int) bool {
	for _, f := range tagFlags {
		for start := max(0, i-len(f)+1); start < i && start+len(f) <= len(rs); start++ {
			if slices.Equal(rs[start:start+len(f)], f) && !slices.Contains(bad[start:start+len(f)], true) {
				return true
			}
		}
	}
	return false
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

func runAlbum(ctx context.Context, data, id string, titled bool, title string, publish, unpublish bool, stdout io.Writer) error {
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
