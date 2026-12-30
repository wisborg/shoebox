package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
)

// Metadata is what a file a photo was imported from says of it, as the file
// holds it, not read (package metadata).
type Metadata struct {
	// File is the SHA-256 of the file's bytes.
	File string
	// Version is which gathering of the file's own metadata this is
	// (metadata.Version); 0 if there has been none.
	Version int
	// Blocks are the file's own, in their order in it.
	Blocks []Block
	// Sidecars are the XMP files found beside it, each as it was when last
	// it was there, one for each place: the latest to be new or to change is
	// last.
	Sidecars []Sidecar
}

// Sidecar is an XMP file found beside a photo's, at a path hashed.
type Sidecar struct {
	Place string
	Data  []byte
}

// Block is one part of a file that metadata is in (metadata.Block): of
// which kind, and its place in the file, which no other of its blocks has.
type Block struct {
	Kind string
	N    int
	Data []byte
}

// MetadataVersion returns which gathering of its own metadata is kept of the
// file whose bytes' SHA-256 is fileHash: 0 if none, or ErrNotFound if no
// photo was imported from it.
func (s *Store) MetadataVersion(ctx context.Context, fileHash string) (int, error) {
	return metadataVersion(ctx, s.db, fileHash)
}

func metadataVersion(ctx context.Context, q querier, fileHash string) (int, error) {
	var v int
	err := q.QueryRowContext(ctx, `SELECT metadata_version FROM sources WHERE file_hash = ?`, fileHash).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return v, err
}

// SetMetadata keeps m as the own metadata of the file whose bytes' SHA-256
// is fileHash, in place of what an earlier gathering (Version) found; m's
// Sidecars are not looked at (SetSidecar). One not newer than what is kept
// changes nothing, as another import may have read the file meanwhile.
// ErrNotFound if no photo was imported from the file.
func (s *Store) SetMetadata(ctx context.Context, fileHash string, m Metadata) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if at, err := metadataVersion(ctx, tx, fileHash); err != nil || at >= m.Version {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sources SET metadata_version = ? WHERE file_hash = ?`, m.Version, fileHash); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE file_hash = ?`, fileHash); err != nil {
		return err
	}
	for _, b := range m.Blocks {
		if _, err := tx.ExecContext(ctx, `INSERT INTO metadata (file_hash, n, kind, data) VALUES (?, ?, ?, ?)`, fileHash, b.N, b.Kind, b.Data); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetSidecar keeps data as the sidecar found at place of the file whose
// bytes' SHA-256 is fileHash, in place of any found there before, and
// reports whether it is another than was. ErrNotFound if no photo was
// imported from the file.
func (s *Store) SetSidecar(ctx context.Context, fileHash, place string, data []byte) (changed bool, err error) {
	if len(data) == 0 {
		return false, errors.New("a sidecar of nothing")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := metadataVersion(ctx, tx, fileHash); err != nil {
		return false, err
	}
	var kept []byte
	err = tx.QueryRowContext(ctx, `SELECT data FROM sidecars WHERE file_hash = ? AND place = ?`, fileHash, place).Scan(&kept)
	switch {
	case err == nil && bytes.Equal(kept, data):
		return false, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return false, err
	}
	var last int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(changed), 0) FROM sidecars WHERE file_hash = ?`, fileHash).Scan(&last); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sidecars (file_hash, place, changed, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (file_hash, place) DO UPDATE SET changed = excluded.changed, data = excluded.data`, fileHash, place, last+1, data); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// Metadata returns what is kept of the metadata of the file whose bytes'
// SHA-256 is fileHash, or ErrNotFound if no photo was imported from it. In
// one query, so that it is all of one gathering.
func (s *Store) Metadata(ctx context.Context, fileHash string) (Metadata, error) {
	return metadata(ctx, s.db, fileHash)
}

func metadata(ctx context.Context, q querier, fileHash string) (Metadata, error) {
	rows, err := q.QueryContext(ctx, `SELECT 0 AS part, metadata_version AS n, '' AS kind, NULL AS data FROM sources WHERE file_hash = ?
		UNION ALL SELECT 1, n, kind, data FROM metadata WHERE file_hash = ?
		UNION ALL SELECT 2, changed, place, data FROM sidecars WHERE file_hash = ?
		ORDER BY part, n`, fileHash, fileHash, fileHash)
	if err != nil {
		return Metadata{}, err
	}
	defer rows.Close()
	out := Metadata{File: fileHash}
	found := false
	for rows.Next() {
		var part int
		var b Block
		if err := rows.Scan(&part, &b.N, &b.Kind, &b.Data); err != nil {
			return Metadata{}, err
		}
		switch part {
		case 0:
			out.Version, found = b.N, true
		case 1:
			out.Blocks = append(out.Blocks, b)
		case 2:
			out.Sidecars = append(out.Sidecars, Sidecar{b.Kind, b.Data})
		}
	}
	if err := rows.Err(); err != nil {
		return Metadata{}, err
	}
	if !found {
		return Metadata{}, ErrNotFound
	}
	return out, nil
}
