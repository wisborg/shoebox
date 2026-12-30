package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"

	"github.com/wisborg/shoebox/internal/text"
)

// Texts are a photo's title and caption, "" for none.
type Texts struct{ Title, Caption string }

// Same reports whether t and u say the same, however their accents are
// written (text.Same).
func (t Texts) Same(u Texts) bool {
	return text.Same(t.Title, u.Title) && text.Same(t.Caption, u.Caption)
}

// The kinds of Reading.
const (
	FromSidecar = "sidecar" // the sidecar at Place, beside File
	FromFile    = "file"    // File itself
	Unread      = "unread"  // nothing: File's only sidecar, at Place, could not be read
)

// Reading is what a folder a photo was imported from said of it when last
// it was imported.
type Reading struct {
	Folder string // its path, hashed
	Kind   string
	File   string // the SHA-256 of the file's bytes
	Path   string // the file's, hashed (HashPath)
	Place  string // of the sidecar (SetSidecar)
	// Changed is the higher the later what it says was new, among the
	// photo's readings.
	Changed int
	Texts
}

// Said is all that is said of a photo: by its folders, and by hand.
type Said struct {
	// Version is the way (caption.Version) its texts were made, 0 for none.
	Version  int
	Readings []Reading
	// Title and Caption are those set by hand, nil for not set.
	Title, Caption *string
	// Shown are its texts as they are shown.
	Shown Texts
}

// Described is what Describe did.
type Described struct {
	Texts // as shown now
	// Changed is whether either is other than it was; Published whether the
	// photo is in a published album, and they are shown to anyone.
	Changed, Published bool
}

// Undescribed returns the ids of the photos with readings whose texts were
// not made as version has it or a later one.
func (s *Store) Undescribed(ctx context.Context, version int) ([]string, error) {
	return texts(ctx, s.db, `SELECT id FROM photos WHERE caption_version < ? AND id IN (SELECT photo_id FROM readings) ORDER BY id`, version)
}

// texts are the one column of a query's rows.
func texts(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaidOf returns what is said of the photo id, or ErrNotFound.
func (s *Store) SaidOf(ctx context.Context, id string) (Said, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Said{}, err
	}
	defer tx.Rollback()
	return saidOf(ctx, tx, id)
}

func saidOf(ctx context.Context, q querier, id string) (Said, error) {
	var said Said
	err := q.QueryRowContext(ctx, `SELECT caption_version, set_title, set_caption, title, caption FROM photos WHERE id = ?`, id).
		Scan(&said.Version, &said.Title, &said.Caption, &said.Shown.Title, &said.Shown.Caption)
	if errors.Is(err, sql.ErrNoRows) {
		return Said{}, ErrNotFound
	} else if err != nil {
		return Said{}, err
	}
	rows, err := q.QueryContext(ctx, `SELECT folder, kind, file_hash, path, place, changed, title, caption FROM readings WHERE photo_id = ? ORDER BY changed, folder`, id)
	if err != nil {
		return Said{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Reading
		if err := rows.Scan(&r.Folder, &r.Kind, &r.File, &r.Path, &r.Place, &r.Changed, &r.Title, &r.Caption); err != nil {
			return Said{}, err
		}
		said.Readings = append(said.Readings, r)
	}
	return said, rows.Err()
}

// HashPath is path, hashed, as readings and sidecars are kept by it: a path
// can say when or where a photo was taken.
func HashPath(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])
}

// Describe has change change what is said of the photo id, and keeps that
// and the texts it returns, made as version has it. ErrNotFound if there is
// no such photo. In one transaction, so that nothing said meanwhile is lost,
// and what is published is known of the moment it changes: change must not
// use the store, but for files, which gives what is kept of the metadata of
// each file the photo was imported from, the first imported first.
func (s *Store) Describe(ctx context.Context, id string, version int, change func(said *Said, files func() ([]Metadata, error)) (Texts, error)) (Described, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Described{}, err
	}
	defer tx.Rollback()
	said, err := saidOf(ctx, tx, id)
	if err != nil {
		return Described{}, err
	}
	d := Described{}
	d.Texts, err = change(&said, func() ([]Metadata, error) {
		hashes, err := texts(ctx, tx, `SELECT file_hash FROM sources WHERE photo_id = ? ORDER BY rowid`, id)
		if err != nil {
			return nil, err
		}
		var ms []Metadata
		for _, h := range hashes {
			m, err := metadata(ctx, tx, h)
			if err != nil {
				return nil, err
			}
			ms = append(ms, m)
		}
		return ms, nil
	})
	if err != nil {
		return Described{}, err
	}
	d.Changed = !d.Texts.Same(said.Shown)
	if _, err := tx.ExecContext(ctx, `UPDATE photos SET title = ?, caption = ?, caption_version = ?, set_title = ?, set_caption = ? WHERE id = ?`,
		d.Title, d.Caption, version, said.Title, said.Caption, id); err != nil {
		return Described{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM readings WHERE photo_id = ?`, id); err != nil {
		return Described{}, err
	}
	for _, r := range said.Readings {
		if _, err := tx.ExecContext(ctx, `INSERT INTO readings (photo_id, folder, changed, kind, file_hash, path, place, title, caption) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, r.Folder, r.Changed, r.Kind, r.File, r.Path, r.Place, r.Title, r.Caption); err != nil {
			return Described{}, err
		}
	}
	if d.Published, err = photoPublished(ctx, tx, id); err != nil {
		return Described{}, err
	}
	return d, tx.Commit()
}
