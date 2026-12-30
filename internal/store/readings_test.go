package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// What is said of a photo is kept as it is changed, shown where its photo
// is, and told of if it is other than it was, and if it is public.
func TestDescribe(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for _, f := range []string{"f2", "f1"} {
		_, _, err := s.AddPhoto(ctx, photo("p1", "pix1", Size{4, 3}), f)
		noErr(t, err)
	}
	album, _, err := albumOf(t, s, "/f", "a1", "F")
	noErr(t, err)
	_, err = s.AddToAlbum(ctx, album.ID, "p1")
	noErr(t, err)
	stale := func(version int, want ...string) {
		t.Helper()
		if ids, err := s.Undescribed(ctx, version); err != nil || !slices.Equal(ids, want) {
			t.Errorf("%q, %v; want %q", ids, err, want)
		}
	}
	stale(1) // nothing is said of it yet
	hand := ""
	readings := []Reading{{"y", FromFile, "f1", "l1", "", 1, Texts{"b", ""}}, {"x", FromSidecar, "f2", "l2", "p", 3, Texts{"a", "c"}}}
	for i, c := range []struct {
		published bool
		texts     Texts
		want      Described
	}{
		{false, Texts{"T", "C\nC"}, Described{Texts{"T", "C\nC"}, true, false}},
		{true, Texts{"T", "C\nC"}, Described{Texts{"T", "C\nC"}, false, true}},
		{true, Texts{"T", "D"}, Described{Texts{"T", "D"}, true, true}},
		{true, Texts{"U", "D"}, Described{Texts{"U", "D"}, true, true}},
	} {
		noErr(t, s.SetPublished(ctx, album.ID, c.published))
		d, err := s.Describe(ctx, "p1", 2, func(said *Said, files func() ([]Metadata, error)) (Texts, error) {
			if ms, err := files(); err != nil || len(ms) != 2 || ms[0].File != "f2" || ms[1].File != "f1" {
				t.Errorf("files %+v, %v", ms, err)
			}
			if i == 0 {
				if said.Version != 0 || said.Readings != nil || said.Title != nil || said.Caption != nil {
					t.Errorf("said at first: %+v", said)
				}
				said.Readings, said.Caption = []Reading{readings[1], readings[0]}, &hand
			}
			return c.texts, nil
		})
		if err != nil || d != c.want {
			t.Errorf("%d: %+v, %v; want %+v", i, d, err, c.want)
		}
		said, err := s.SaidOf(ctx, "p1")
		if err != nil || !reflect.DeepEqual(said, Said{2, readings, nil, &hand, c.texts}) {
			t.Errorf("%d: said %+v, %v", i, said, err)
		}
		if shown, err := s.AlbumShown(ctx, "a1"); err != nil || len(shown) != 1 || shown[0].Title != c.texts.Title || shown[0].Caption != c.texts.Caption {
			t.Errorf("%d: shown %+v, %v", i, shown, err)
		}
		if pl, err := s.PhotoIn(ctx, "a1", "p1"); err != nil || pl.Photo.Title != c.texts.Title || pl.Photo.Caption != c.texts.Caption {
			t.Errorf("%d: placed %+v, %v", i, pl, err)
		}
	}
	stale(1) // a newer way is left
	stale(2)
	stale(3, "p1")
	stop := errors.New("stop")
	if _, err := s.Describe(ctx, "p1", 3, func(said *Said, _ func() ([]Metadata, error)) (Texts, error) {
		said.Readings = nil
		return Texts{}, stop
	}); err != stop {
		t.Error(err)
	}
	if said, err := s.SaidOf(ctx, "p1"); err != nil || said.Version != 2 || len(said.Readings) != 2 {
		t.Errorf("changed though stopped: %+v, %v", said, err)
	}
	_, err = s.SaidOf(ctx, "none")
	_, derr := s.Describe(ctx, "none", 1, nil)
	if !errors.Is(err, ErrNotFound) || !errors.Is(derr, ErrNotFound) {
		t.Errorf("of none: %v, %v", err, derr)
	}
}

// Nothing is said yet of a photo of a database of the second version.
func TestMigrateFromTheSecond(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shoebox.db")
	db, err := sql.Open("sqlite", path)
	noErr(t, err)
	for _, f := range []string{"0001", "0002"} {
		b, err := os.ReadFile("migrations/sqlite/" + f + ".sql")
		noErr(t, err)
		_, err = db.Exec(string(b))
		noErr(t, err)
	}
	_, err = db.Exec(`CREATE TABLE schema_version (version INTEGER NOT NULL);
		INSERT INTO schema_version VALUES (2);
		INSERT INTO photos VALUES ('p1', 4, 3, 'pix1', x'01', 'sRGB', NULL, 1);
		INSERT INTO sources VALUES ('f1', 'p1', 1);
		INSERT INTO sidecars VALUES ('f1', 'a', 1, x'61');`)
	noErr(t, err)
	noErr(t, db.Close())
	s, err := Open(t.Context(), path)
	noErr(t, err)
	defer s.Close()
	if ids, err := s.Undescribed(t.Context(), 1); err != nil || len(ids) != 0 {
		t.Errorf("%q, %v", ids, err)
	}
	if said, err := s.SaidOf(t.Context(), "p1"); err != nil || !reflect.DeepEqual(said, Said{}) {
		t.Errorf("%+v, %v", said, err)
	}
}
