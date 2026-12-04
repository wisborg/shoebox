// Package store is Shoebox's database: its albums, its photos and what each
// photo was made into. Nothing outside it writes SQL (docs/plan.md,
// "Decision 3"), so that PostgreSQL can be added behind it later.
//
// SQLite, through modernc.org/sqlite: a pure-Go translation of SQLite's C,
// so the binary stays one static file with no C toolchain to build it
// (DEPENDENCIES.md). WAL mode, so that the server's reads never wait for an
// import's writes.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/emoji"
	"github.com/wisborg/shoebox/internal/fsync"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"modernc.org/sqlite" // the "sqlite" driver
)

// ErrNotFound is an album or photo that is not there.
var ErrNotFound = errors.New("not found")

// Store is an open database.
type Store struct {
	db *sql.DB
}

// migrations are the schema, as numbered steps: 0001.sql, 0002.sql, … Each
// is run once, in order, in a transaction of its own, and the database
// records the last it ran. One is never edited once released: a change is a
// new step.
//
//go:embed migrations/sqlite/*.sql
var migrations embed.FS

// Open opens the database at path, creating it if it is not there, and
// brings its schema up to date. A database of a newer schema than this
// build knows is refused, not used: an older Shoebox would not know what
// the newer one's tables mean.
func Open(ctx context.Context, path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// Created by us, readable by its owner alone, as it will hold where and
	// when each photo was taken: SQLite would create it by the umask, and
	// gives its WAL and shared-memory files the database's own mode.
	f, err := os.OpenFile(abs, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	// It is synced into its directory, so that it is there after a power
	// cut: SQLite syncs what it writes to the file, not the file's name in
	// its directory. On every open, not only the one that made it, which
	// may have been stopped before it could.
	if err := fsync.Dir(filepath.Dir(abs)); err != nil {
		return nil, err
	}
	// A file: URI, so that a ? or # in the path is escaped, not taken for
	// the start of the options. Not journal_mode, which is set once, below. busy_timeout before anything else, so a
	// second process waits for the first rather than failing; immediate
	// transactions, so a transaction that writes takes the write lock when
	// it begins, not when it first writes (which, in WAL mode, fails at once
	// if another wrote in between, busy_timeout or not).
	q := url.Values{}
	q.Set("_busy_timeout", strconv.Itoa(int(busyTimeout.Milliseconds())))
	q.Set("_foreign_keys", "1")
	q.Set("_synchronous", "NORMAL")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", uri(abs, q))
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}
	err = s.wal(ctx)
	if err == nil {
		err = s.migrate(ctx)
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// uri is the file: URI of the file at the absolute path abs, with the
// query q. Its path begins with a slash, as a URI's must when it has an
// authority: on Windows, C:/x would otherwise be written file://C:/x, and C:
// read as the name of a host.
func uri(abs string, q url.Values) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}).String()
}

// busyTimeout is how long a statement waits for another process's lock.
const busyTimeout = 10 * time.Second

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// wal puts the database in WAL mode, so that the server's reads never wait
// for an import's writes. The mode is kept in the file, so it is set once,
// here, not as each connection opens (the driver's _journal_mode). To
// switch, SQLite reads the database, then wants it to itself; if another is
// writing it then, the switch is answered SQLITE_BUSY at once, busy_timeout
// or not, as a reader waiting on a writer that may be waiting on it could
// wait for ever (TestOpenWaitsToSwitchToWAL; seen too as several processes
// open a new database together, the first of them creating its tables). So
// it is tried until it is made, or a while has passed; once made, a switch
// to it changes nothing and waits for no one.
func (s *Store) wal(ctx context.Context) error {
	deadline := time.Now().Add(busyTimeout)
	for {
		var mode string
		err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode = WAL`).Scan(&mode)
		var se *sqlite.Error
		switch {
		case err == nil && mode != "wal":
			return fmt.Errorf("journal_mode is %s, not wal", mode)
		case err == nil:
			return nil
		case !errors.As(err, &se) || se.Code()&0xff != sqliteBusy || time.Now().After(deadline):
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// sqliteBusy is SQLITE_BUSY, the primary result code of a database locked
// by another connection.
const sqliteBusy = 5

// steps are the migrations in fsys, by number, in order.
func steps(fsys fs.FS) ([]int, error) {
	names, err := fs.Glob(fsys, "migrations/sqlite/*.sql")
	if err != nil {
		return nil, err
	}
	var out []int
	for _, name := range names {
		base := strings.TrimSuffix(filepath.Base(name), ".sql")
		n, err := strconv.Atoi(base)
		if err != nil || n < 1 || len(base) != 4 {
			return nil, fmt.Errorf("migration %s: not named 0001.sql to 9999.sql", name)
		}
		out = append(out, n)
	}
	slices.Sort(out)
	for i, n := range out {
		if n != i+1 {
			return nil, fmt.Errorf("migration %04d: expected %04d (none may be missing)", n, i+1)
		}
	}
	return out, nil
}

// migrate runs each migration the database has not run.
func (s *Store) migrate(ctx context.Context) error {
	all, err := steps(migrations)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	for {
		done, err := s.step(ctx, len(all))
		if err != nil || done {
			return err
		}
	}
}

// step runs the next migration, of the last of which is latest, and
// reports whether there was none to run. Each is its own transaction: one
// that fails leaves the database as the one before it left it. Two
// processes opening one database at once each run a step only after
// reading, inside their transaction, which step it is at.
func (s *Store) step(ctx context.Context, latest int) (done bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var at int
	var rows int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(version), 0) FROM schema_version`).Scan(&rows, &at); err != nil {
		return false, err
	}
	switch {
	case rows > 1:
		return false, fmt.Errorf("schema_version has %d rows, not one", rows)
	case at > latest:
		return false, fmt.Errorf("its schema is at version %d, newer than this Shoebox knows (%d): use a newer Shoebox", at, latest)
	case at == latest:
		return true, nil
	}
	sqlText, err := migrations.ReadFile(fmt.Sprintf("migrations/sqlite/%04d.sql", at+1))
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, string(sqlText)); err != nil {
		return false, fmt.Errorf("migration %04d: %w", at+1, err)
	}
	if rows == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (?)`, at+1)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, at+1)
	}
	if err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// MaxTitle is the most characters an album's title may have.
const MaxTitle = 200

// CheckTitle reports what is wrong with t as an album's title, if anything.
// A title is shown to every visitor of the album, as text: one line of
// valid UTF-8, with something in it to see -- not only spaces, nor only
// characters that are not drawn (blank) -- and no control
// characters, line or paragraph separators, or marks that turn the
// direction text is shown in, which could make it read as something it is
// not.
func CheckTitle(t string) error {
	switch {
	case !utf8.ValidString(t):
		return errors.New("a title must be valid UTF-8")
	case utf8.RuneCountInString(t) > MaxTitle:
		return fmt.Errorf("a title must be at most %d characters", MaxTitle)
	}
	seen := false
	for _, r := range t {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return fmt.Errorf("a title must not hold the control character %U", r)
		}
		seen = seen || !blank(r)
	}
	if !seen {
		return errors.New("a title must have something in it to see")
	}
	return nil
}

// blank reports whether r draws nothing: a space; a character of format
// (Cf: U+200B and the like); one Unicode says to show as nothing where it
// is not understood (Other_Default_Ignorable_Code_Point: the Hangul
// fillers, U+034F, U+180B-180F...) or a variation selector; or U+2800, the
// braille pattern of no dots.
func blank(r rune) bool {
	return unicode.IsSpace(r) || unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) || r == '\u2800'
}

// Album is an album, with the number of photos it holds.
type Album struct {
	ID        string
	Title     string
	Published bool
	Photos    int
}

// AddToFolder puts the photo photoID last in the album imported from the
// folder source (AddToAlbum), making the album if there is none, with the
// id id and the title title, unpublished; made reports whether it was made
// now. All in one transaction, so that no album is made without a photo in
// it. An album found keeps its own title: one given it since its first
// import is not undone by the next. It returns the album's id: not the
// album, whose count of photos (Album) costs a look at each, once a photo.
func (s *Store) AddToFolder(ctx context.Context, source, id, title, photoID string) (albumID string, made, added bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, false, err
	}
	defer tx.Rollback()
	if albumID, made, err = albumFor(ctx, tx, source, id, title); err != nil {
		return "", false, false, err
	}
	if added, err = addTo(ctx, tx, albumID, photoID); err != nil {
		return "", false, false, err
	}
	return albumID, made, added, tx.Commit()
}

// AlbumOf returns the album imported from the folder source, or ErrNotFound.
func (s *Store) AlbumOf(ctx context.Context, source string) (Album, error) {
	return album(ctx, s.db, `a.source = ?`, source)
}

// albumFor returns the id of the album imported from the folder source, in
// the transaction tx, making it if there is none (AddToFolder); made reports
// whether it was made now.
func albumFor(ctx context.Context, tx *sql.Tx, source, id, title string) (string, bool, error) {
	if err := CheckTitle(title); err != nil {
		return "", false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO albums (id, title, source) VALUES (?, ?, ?) ON CONFLICT (source) DO NOTHING`, id, title, source)
	if err != nil {
		return "", false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", false, err
	}
	var albumID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM albums WHERE source = ?`, source).Scan(&albumID)
	return albumID, n == 1, err
}

// querier is what a transaction and the database both do.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// albumColumns are an Album's, from albums a.
const albumColumns = `a.id, a.title, a.published, (SELECT COUNT(*) FROM album_photos p WHERE p.album_id = a.id)`

// album is the one album where is true of, with the argument arg.
func album(ctx context.Context, q querier, where string, arg any) (Album, error) {
	var a Album
	err := q.QueryRowContext(ctx, `SELECT `+albumColumns+` FROM albums a WHERE `+where, arg).Scan(&a.ID, &a.Title, &a.Published, &a.Photos)
	if errors.Is(err, sql.ErrNoRows) {
		return Album{}, ErrNotFound
	}
	return a, err
}

// Album returns the album id.
func (s *Store) Album(ctx context.Context, id string) (Album, error) {
	return album(ctx, s.db, `a.id = ?`, id)
}

// Albums returns every album, published or not, by title (byTitle).
func (s *Store) Albums(ctx context.Context) ([]Album, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+albumColumns+` FROM albums a`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Album
	for rows.Next() {
		var a Album
		if err := rows.Scan(&a.ID, &a.Title, &a.Published, &a.Photos); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortByTitle(out, func(a Album) Album { return a })
	return out, nil
}

// byTitle orders albums by title as Unicode's default collation orders
// text (CLDR's root, through golang.org/x/text/collate): letters before
// their accents and their case, so that Å is sorted with A, Æ as "ae", and
// "anniversary" beside "Anniversary"; numbers by their value, so that "Day
// 2" comes before "Day 10" (decided with the user, 2026-12-04); then as
// written, then by id, so that the order is the same every time. The root
// order, not a language's (Danish's puts Æ, Ø, Å after Z): decided with
// the user, 2026-12-04, until Shoebox has site settings to choose one by.
//
// Emoji are compared as one symbol, wherever they are, a sequence drawn as
// one emoji as one (titleKey): x/text's tables are of Unicode 6.2 and CLDR
// 23 (2013), and what Unicode has added since, most emoji among it, they
// rank by code point after every letter, while what it had they rank
// before; so titles with emoji would be split between the top of the list
// and the bottom. As one symbol, they come before digits and letters, as
// the tables have symbols, and titles that differ only in which emoji they
// hold are ordered as written. What Unicode tells an emoji by is its own
// data (internal/emoji), less the few pictographs shown as text and drawn
// as Latin letters (ℹ, Ⓜ, ™, 🅰: letterlike), which stay with them
// unless an emoji is asked for. What else Unicode has added since 2013
// -- letters of a few scripts, symbols and currency signs (₿), among them
// symbols in the blocks of most emoji that are not emoji (🕮, chess's)
// -- is ranked after every letter. And a number is ranked after the digit-like
// characters x/text does not read as one (½, ²): "Day ½" before
// "Day 0".
//
// c is the collator to compare with: one a sort, as one is not safe to
// share between goroutines. SQL's ORDER BY is not used: SQLite knows
// nothing of collation past ASCII.
func byTitle(c *collate.Collator, a, b titled) int {
	if r := c.CompareString(a.key, b.key); r != 0 {
		return r
	}
	if r := strings.Compare(a.album.Title, b.album.Title); r != 0 {
		return r
	}
	return strings.Compare(a.album.ID, b.album.ID)
}

// titled is an album with its title's key (titleKey).
type titled struct {
	key   string
	album Album
}

// sortByTitle sorts xs by their albums' titles (byTitle), each title's key
// made once.
func sortByTitle[T any](xs []T, album func(T) Album) {
	type keyed struct {
		t titled
		x T
	}
	ks := make([]keyed, len(xs))
	for i, x := range xs {
		a := album(x)
		ks[i] = keyed{titled{titleKey(a.Title), a}, x}
	}
	c := titleCollator()
	slices.SortStableFunc(ks, func(a, b keyed) int { return byTitle(c, a.t, b.t) })
	for i, k := range ks {
		xs[i] = k.x
	}
}

// emojiAs is the one symbol emoji are compared as (byTitle): a star, which
// Unicode 6.2 had, and so the tables rank among the symbols, and which is
// not itself an emoji.
const emojiAs = '\u2605'

// titleKey is title as byTitle compares it: each emoji in it as emojiAs,
// but for the letterlike.
func titleKey(title string) string {
	l := letterlike()
	return emoji.Replace(title, emojiAs, func(r rune) bool { return l[r] })
}

// afterLatin is Greek's first letter, which Unicode's collation ranks
// after every Latin letter, and before every other script's, ideographs
// and code points its tables do not know.
const afterLatin = "\u03b1"

// letterlike is the pictographs drawn as Latin letters or digits, shown as
// text unless an emoji is asked for (emoji.Replace): not shown as emoji by
// default (emoji.Presentation), and ranked by the collation's tables among
// the digits and Latin letters, not before them, as symbols, nor after:
// ℹ with i, Ⓜ with M, ™ as TM, 🅰 with A. Those drawn as kana or
// ideographs (㊗) are emoji, so that a title beginning with one does not go
// to the bottom of the list. Made once; the collator it is made with is its
// own.
var letterlike = sync.OnceValue(func() map[rune]bool {
	c := collate.New(language.Und)
	m := map[rune]bool{}
	for r := range emoji.Pictographs() {
		s := string(r)
		if !emoji.Presentation(r) && c.CompareString(s, "0") >= 0 && c.CompareString(s, afterLatin) < 0 {
			m[r] = true
		}
	}
	return m
})

// titleCollator is a collator of the order byTitle sorts by.
func titleCollator() *collate.Collator { return collate.New(language.Und, collate.Numeric) }

// SetTitle gives the album id the title title.
func (s *Store) SetTitle(ctx context.Context, id, title string) error {
	if err := CheckTitle(title); err != nil {
		return err
	}
	return s.update(ctx, `UPDATE albums SET title = ? WHERE id = ?`, title, id)
}

// SetPublished publishes the album id, or takes it back.
func (s *Store) SetPublished(ctx context.Context, id string, published bool) error {
	return s.update(ctx, `UPDATE albums SET published = ? WHERE id = ?`, published, id)
}

// update runs a statement that changes one row, which is not there if it
// changes none.
func (s *Store) update(ctx context.Context, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Size is a rendition's size.
type Size struct{ Width, Height int }

// Photo is what Shoebox keeps of a photo (media.Result, but the renditions'
// bytes, which are files: package library).
type Photo struct {
	ID            string
	Width, Height int
	PixelHash     string
	ThumbHash     []byte
	Space         string
	Profile       []byte
	AsStored      bool
	Renditions    []Size
}

// PhotoOfFile returns the id of the photo imported from a file whose bytes'
// SHA-256 is fileHash, or ErrNotFound.
func (s *Store) PhotoOfFile(ctx context.Context, fileHash string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT photo_id FROM sources WHERE file_hash = ?`, fileHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// AddPhoto records p, imported from a file whose bytes' SHA-256 is
// fileHash, and returns its id. If a photo of the same pixels is there
// already, p is not recorded, and the id is that photo's; added reports
// which. Either way, the file is recorded as the photo's.
func (s *Store) AddPhoto(ctx context.Context, p Photo, fileHash string) (id string, added bool, err error) {
	if len(p.Renditions) == 0 {
		return "", false, errors.New("a photo with no renditions")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO photos (id, width, height, pixel_hash, thumbhash, space, profile, as_stored)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (pixel_hash) DO NOTHING`,
		p.ID, p.Width, p.Height, p.PixelHash, p.ThumbHash, p.Space, p.Profile, p.AsStored)
	if err != nil {
		return "", false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", false, err
	}
	id, added = p.ID, n == 1
	if added {
		for _, r := range p.Renditions {
			if _, err := tx.ExecContext(ctx, `INSERT INTO renditions (photo_id, width, height) VALUES (?, ?, ?)`, id, r.Width, r.Height); err != nil {
				return "", false, err
			}
		}
	} else if err := tx.QueryRowContext(ctx, `SELECT id FROM photos WHERE pixel_hash = ?`, p.PixelHash).Scan(&id); err != nil {
		return "", false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sources (file_hash, photo_id) VALUES (?, ?) ON CONFLICT (file_hash) DO NOTHING`, fileHash, id); err != nil {
		return "", false, err
	}
	return id, added, tx.Commit()
}

// AddToAlbum puts the photo photoID last in the album albumID, unless it is
// in it already; added reports whether it was put there now.
func (s *Store) AddToAlbum(ctx context.Context, albumID, photoID string) (added bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if added, err = addTo(ctx, tx, albumID, photoID); err != nil {
		return false, err
	}
	return added, tx.Commit()
}

// addTo is AddToAlbum, in the transaction tx.
func addTo(ctx context.Context, tx *sql.Tx, albumID, photoID string) (bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO album_photos (album_id, photo_id, position)
		SELECT ?, ?, COALESCE(MAX(position), -1) + 1 FROM album_photos WHERE album_id = ?
		ON CONFLICT (album_id, photo_id) DO NOTHING`, albumID, photoID, albumID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Photo returns the photo id.
func (s *Store) Photo(ctx context.Context, id string) (Photo, error) {
	p := Photo{ID: id}
	err := s.db.QueryRowContext(ctx, `SELECT width, height, pixel_hash, thumbhash, space, profile, as_stored FROM photos WHERE id = ?`, id).
		Scan(&p.Width, &p.Height, &p.PixelHash, &p.ThumbHash, &p.Space, &p.Profile, &p.AsStored)
	if errors.Is(err, sql.ErrNoRows) {
		return Photo{}, ErrNotFound
	}
	if err != nil {
		return Photo{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT width, height FROM renditions WHERE photo_id = ? ORDER BY width, height`, id)
	if err != nil {
		return Photo{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Size
		if err := rows.Scan(&r.Width, &r.Height); err != nil {
			return Photo{}, err
		}
		p.Renditions = append(p.Renditions, r)
	}
	return p, rows.Err()
}

// AlbumPhotos returns the ids of the photos in the album id, in order.
func (s *Store) AlbumPhotos(ctx context.Context, id string) ([]string, error) {
	if _, err := s.Album(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT photo_id FROM album_photos WHERE album_id = ? ORDER BY position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Published is a published album, as a visitor's home page lists it: the
// album, and its first photo, its cover (none if it holds none).
type Published struct {
	Album
	Cover *Shown
}

// PublishedAlbums returns every published album, by title (byTitle), with
// its cover.
func (s *Store) PublishedAlbums(ctx context.Context) ([]Published, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+albumColumns+` FROM albums a WHERE a.published = 1`)
	if err != nil {
		return nil, err
	}
	var out []Published
	for rows.Next() {
		var p Published
		if err := rows.Scan(&p.ID, &p.Title, &p.Published, &p.Photos); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// Their covers, each with its renditions, in one query, not one an
	// album: each album's first photo.
	rows, err = s.db.QueryContext(ctx, `SELECT a.id, p.id, p.width, p.height, p.thumbhash, r.width, r.height
		FROM albums a
		JOIN photos p ON p.id = (SELECT c.photo_id FROM album_photos c WHERE c.album_id = a.id ORDER BY c.position LIMIT 1)
		JOIN renditions r ON r.photo_id = p.id
		WHERE a.published = 1 ORDER BY a.id, r.width, r.height`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	covers := map[string]*Shown{}
	for rows.Next() {
		var album string
		var p Shown
		var r Size
		if err := rows.Scan(&album, &p.ID, &p.Width, &p.Height, &p.ThumbHash, &r.Width, &r.Height); err != nil {
			return nil, err
		}
		if c := covers[album]; c != nil {
			c.Renditions = append(c.Renditions, r)
			continue
		}
		p.Renditions = []Size{r}
		covers[album] = &p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Cover = covers[out[i].ID]
	}
	sortByTitle(out, func(p Published) Album { return p.Album })
	return out, nil
}

// PhotoPublished reports whether the photo id is in a published album:
// whether its files may be served to anyone.
func (s *Store) PhotoPublished(ctx context.Context, id string) (bool, error) {
	var yes bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM album_photos ap JOIN albums a ON a.id = ap.album_id
		WHERE ap.photo_id = ? AND a.published = 1)`, id).Scan(&yes)
	return yes, err
}

// Shown is a photo as a page shows it: its size, its renditions, and its
// ThumbHash; not the rest of what is kept of it (its profile, its pixel
// hash), which a page has no use for.
type Shown struct {
	ID            string
	Width, Height int
	ThumbHash     []byte
	Renditions    []Size
}

// AlbumShown returns the photos of the album id, in order, as a page shows
// them: in one query, not one a photo.
func (s *Store) AlbumShown(ctx context.Context, id string) ([]Shown, error) {
	if _, err := s.Album(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.width, p.height, p.thumbhash, r.width, r.height
		FROM album_photos ap JOIN photos p ON p.id = ap.photo_id JOIN renditions r ON r.photo_id = p.id
		WHERE ap.album_id = ? ORDER BY ap.position, r.width, r.height`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Shown
	for rows.Next() {
		var p Shown
		var r Size
		if err := rows.Scan(&p.ID, &p.Width, &p.Height, &p.ThumbHash, &r.Width, &r.Height); err != nil {
			return nil, err
		}
		if n := len(out); n > 0 && out[n-1].ID == p.ID {
			out[n-1].Renditions = append(out[n-1].Renditions, r)
			continue
		}
		p.Renditions = []Size{r}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Place is a photo in an album: the photo, as a page shows it, its
// position (from 1) among the album's Total, and the ids of the photos
// before and after it ("" at either end).
type Place struct {
	Photo           Shown
	Position, Total int
	Previous, Next  string
}

// PhotoIn returns the photo photoID in the album albumID, and its place
// there, or ErrNotFound if it is not in it: by its position, not by reading
// the album.
func (s *Store) PhotoIn(ctx context.Context, albumID, photoID string) (Place, error) {
	var pl Place
	var at int
	err := s.db.QueryRowContext(ctx, `SELECT ap.position,
		(SELECT COUNT(*) FROM album_photos c WHERE c.album_id = ap.album_id AND c.position < ap.position),
		(SELECT COUNT(*) FROM album_photos c WHERE c.album_id = ap.album_id),
		COALESCE((SELECT c.photo_id FROM album_photos c WHERE c.album_id = ap.album_id AND c.position < ap.position ORDER BY c.position DESC LIMIT 1), ''),
		COALESCE((SELECT c.photo_id FROM album_photos c WHERE c.album_id = ap.album_id AND c.position > ap.position ORDER BY c.position LIMIT 1), '')
		FROM album_photos ap WHERE ap.album_id = ? AND ap.photo_id = ?`, albumID, photoID).
		Scan(&at, &pl.Position, &pl.Total, &pl.Previous, &pl.Next)
	if errors.Is(err, sql.ErrNoRows) {
		return Place{}, ErrNotFound
	}
	if err != nil {
		return Place{}, err
	}
	pl.Position++
	p, err := s.Photo(ctx, photoID)
	if err != nil {
		return Place{}, err
	}
	pl.Photo = Shown{ID: p.ID, Width: p.Width, Height: p.Height, ThumbHash: p.ThumbHash, Renditions: p.Renditions}
	return pl, nil
}
