package media

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file is refused as not a photo by its first bytes, whatever its size,
// and as too large if they are a photo's.
func TestRead(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name string
		head []byte
		size int64
		want string // "" for ErrNotPhoto
	}{
		{"video", []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  "), MaxBytes + 1, ""},
		{"zeros", nil, MaxBytes + 1, ""},
		{"jpeg", []byte{0xff, 0xd8, 0xff, 0xe0}, MaxBytes + 1, "more than the 314572800 bytes"},
		{"png", []byte("\x89PNG\r\n\x1a\n"), MaxBytes + 1, "more than the 314572800 bytes"},
		{"small video", []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  "), 1000, ""},
		{"empty", nil, 0, ""},
		{"small jpeg", []byte{0xff, 0xd8, 0xff, 0xe0}, 1000, "ok"},
	} {
		path := filepath.Join(dir, c.name)
		if err := os.WriteFile(path, c.head, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, c.size); err != nil {
			t.Fatal(err)
		}
		b, err := Read(path)
		switch {
		case c.want == "ok":
			if err != nil || int64(len(b)) != c.size {
				t.Errorf("%s: %d bytes, %v", c.name, len(b), err)
			}
		case c.want == "":
			if !errors.Is(err, ErrNotPhoto) {
				t.Errorf("%s: %v, want ErrNotPhoto", c.name, err)
			}
		case err == nil || errors.Is(err, ErrNotPhoto) || !strings.Contains(err.Error(), c.want):
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
