package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMetadata(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for _, f := range []string{"f1", "f2"} {
		if _, _, err := s.AddPhoto(ctx, photo("p1", "pix1", Size{4, 3}), f); err != nil {
			t.Fatal(err)
		}
	}
	kept := func(file string, want Metadata) {
		t.Helper()
		got, err := s.Metadata(ctx, file)
		want.File = file
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v; want %+v", file, got, err, want)
		}
		if v, err := s.MetadataVersion(ctx, file); err != nil || v != want.Version {
			t.Errorf("%s: version %d, %v; want %d", file, v, err, want.Version)
		}
	}
	kept("f1", Metadata{})

	// A sidecar before anything is read of the file itself, and changed.
	for _, c := range []struct {
		place, data string
		changed     bool
	}{{"a", "side", true}, {"a", "side", false}, {"b", "b's", true}, {"a", "side 2", true}, {"b", "b's", false}, {"c", "b's", true}} {
		if changed, err := s.SetSidecar(ctx, "f1", c.place, []byte(c.data)); err != nil || changed != c.changed {
			t.Errorf("sidecar %+v: %v, %v", c, changed, err)
		}
	}
	// Each place's own, the last to change last.
	sidecars := []Sidecar{{"b", []byte("b's")}, {"a", []byte("side 2")}, {"c", []byte("b's")}}
	kept("f1", Metadata{Sidecars: sidecars})

	one := Metadata{Version: 1, Blocks: []Block{{"k", 2, []byte("two")}, {"j", 10, []byte("ten")}}}
	noErr(t, s.SetMetadata(ctx, "f1", one))
	one.Sidecars = sidecars
	kept("f1", one)

	// Not again of the same reading; of a newer one, in place of it all but
	// the sidecar, which is not the file's own.
	noErr(t, s.SetMetadata(ctx, "f1", Metadata{Version: 1, Blocks: []Block{{"k", 0, []byte("other")}}}))
	kept("f1", one)
	noErr(t, s.SetMetadata(ctx, "f1", Metadata{Version: 2, Blocks: []Block{{"k", 3, []byte("y")}}, Sidecars: []Sidecar{{"z", []byte("not looked at")}}}))
	kept("f1", Metadata{Version: 2, Blocks: []Block{{"k", 3, []byte("y")}}, Sidecars: sidecars})

	// Another file of the same photo has its own; one of none was read.
	noErr(t, s.SetMetadata(ctx, "f2", Metadata{Version: 1}))
	kept("f2", Metadata{Version: 1})

	if _, err := s.SetSidecar(ctx, "f1", "a", []byte{}); err == nil {
		t.Error("a sidecar of nothing was kept")
	}
	_, err := s.Metadata(ctx, "none")
	_, verr := s.MetadataVersion(ctx, "none")
	_, serr := s.SetSidecar(ctx, "none", "a", []byte("x"))
	for _, err := range []error{err, verr, serr, s.SetMetadata(ctx, "none", Metadata{Version: 1})} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("of a file not there: %v", err)
		}
	}

	// It goes with its photo.
	if _, err := s.db.Exec(`DELETE FROM photos`); err != nil {
		t.Fatal(err)
	}
	var n int
	noErr(t, s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM metadata) + (SELECT COUNT(*) FROM sidecars)`).Scan(&n))
	if n != 0 {
		t.Errorf("%d rows left of a photo deleted", n)
	}
}

// A database of the first version keeps what it holds, its files known to
// have had no metadata read.
func TestMigrateFromTheFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shoebox.db")
	first, err := os.ReadFile("migrations/sqlite/0001.sql")
	noErr(t, err)
	db, err := sql.Open("sqlite", path)
	noErr(t, err)
	_, err = db.Exec(string(first) + `
		CREATE TABLE schema_version (version INTEGER NOT NULL);
		INSERT INTO schema_version VALUES (1);
		INSERT INTO photos VALUES ('p1', 4, 3, 'pix1', x'01', 'sRGB', NULL, 1);
		INSERT INTO sources VALUES ('f1', 'p1');`)
	noErr(t, err)
	noErr(t, db.Close())
	s, err := Open(t.Context(), path)
	noErr(t, err)
	defer s.Close()
	if id, err := s.PhotoOfFile(t.Context(), "f1"); err != nil || id != "p1" {
		t.Errorf("%s, %v", id, err)
	}
	if m, err := s.Metadata(t.Context(), "f1"); err != nil || !reflect.DeepEqual(m, Metadata{File: "f1"}) {
		t.Errorf("%+v, %v", m, err)
	}
	noErr(t, s.SetMetadata(t.Context(), "f1", Metadata{Version: 1, Blocks: []Block{{"k", 0, []byte("e")}}}))
}
