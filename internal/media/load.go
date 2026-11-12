package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/icc"
	"github.com/wisborg/shoebox/internal/jpegseg"
	"github.com/wisborg/shoebox/internal/pngchunk"
)

// Limits on what a photo may be. A file's header is read and its size
// checked against them before anything is allocated for its pixels, so a
// small file claiming to be enormous costs nothing.
const (
	MaxPixels = 120_000_000 // past any camera Shoebox expects, by far
	MaxBytes  = 300 << 20
)

// displayP3 is macOS's Display P3 profile: what a photo whose profile is
// not simple is converted to at import (docs/plan.md, step 4).
const displayP3 = "/System/Library/ColorSync/Profiles/Display P3.icc"

// photo is a photo as loaded: its pixels in linear light, the right way
// up, and the profile they are in (nil for none: sRGB, as browsers take
// it), with its transfer.
type photo struct {
	*frame
	profile  []byte
	transfer *transfer
}

// kind is a photo file's format, by its first bytes, not its name.
func kind(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "jpeg"
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		switch string(b[8:12]) {
		case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1":
			return "heic"
		}
	}
	return ""
}

// load reads the photo at path.
func load(ctx context.Context, path string) (*photo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > MaxBytes {
		return nil, fmt.Errorf("%d bytes, more than the %d a photo may be", info.Size(), MaxBytes)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	switch kind(b) {
	case "jpeg":
		return loadJPEG(ctx, path, b)
	case "png":
		return loadPNG(ctx, path, b, false)
	case "heic":
		// Decoded by the system's own decoder (docs/plan.md, "HEIC, and
		// Apple Photos"), as it stands; converted if its profile is not
		// simple, as an iPhone's is not.
		return throughSips(ctx, path)
	}
	return nil, errors.New("not a photo Shoebox takes: JPEG, PNG or HEIC, by its contents")
}

func loadJPEG(ctx context.Context, path string, b []byte) (*photo, error) {
	if err := checkSize(jpeg.DecodeConfig(bytes.NewReader(b))); err != nil {
		return nil, err
	}
	profile, err := jpegseg.ICC(b)
	if err != nil {
		return nil, err
	}
	t, simple, err := transferOf(profile)
	if err != nil {
		return nil, err
	}
	if !simple {
		return throughSips(ctx, path)
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	tiff, err := jpegseg.Exif(b)
	if err != nil {
		return nil, err
	}
	return &photo{fromImage(img, t).orient(orientation(tiff)), profile, t}, nil
}

// loadPNG reads a PNG. fromSips: it is sips's decoding of a photo, whose
// profile must be simple by now.
func loadPNG(ctx context.Context, path string, b []byte, fromSips bool) (*photo, error) {
	if err := checkSize(png.DecodeConfig(bytes.NewReader(b))); err != nil {
		return nil, err
	}
	profile, err := pngchunk.ICC(b)
	if err != nil {
		return nil, err
	}
	t, simple, err := transferOf(profile)
	if err != nil {
		return nil, err
	}
	if !simple {
		if fromSips {
			return nil, errors.New("sips gave a profile that is not simple, though asked for Display P3")
		}
		return throughSips(ctx, path)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	tiff, err := pngchunk.Exif(b)
	if err != nil {
		return nil, err
	}
	return &photo{fromImage(img, t).orient(orientation(tiff)), profile, t}, nil
}

func checkSize(c image.Config, err error) error {
	if err != nil {
		return err
	}
	if c.Width <= 0 || c.Height <= 0 || int64(c.Width)*int64(c.Height) > MaxPixels {
		return fmt.Errorf("%d by %d pixels, more than the %d a photo may be", c.Width, c.Height, MaxPixels)
	}
	return nil
}

// transferOf is the transfer of a profile, and whether it is simple; a
// photo with none is sRGB, which is.
func transferOf(profile []byte) (*transfer, bool, error) {
	if profile == nil {
		return srgb, true, nil
	}
	p, err := icc.Parse(profile)
	if err != nil {
		return nil, false, err
	}
	curves, ok := p.Simple()
	if !ok {
		return nil, false, nil
	}
	return newTransfer(curves), true, nil
}

// orientation is the EXIF orientation in tiff, or 1. EXIF from cameras of
// 1999 on is often malformed; a malformed or missing orientation is taken
// as none, the pixels as they are, never as a guess.
func orientation(tiff []byte) int {
	if tiff == nil {
		return 1
	}
	o, err := exif.Orientation(tiff)
	if err != nil {
		return 1
	}
	return o
}

// throughSips decodes the photo at path with macOS's sips, into a PNG in
// Display P3, which it reads. Only on macOS: elsewhere a HEIC, or a photo
// of a profile that is not simple, is refused, with the reason.
func throughSips(ctx context.Context, path string) (*photo, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("a HEIC, or a photo whose colour profile is lookup tables, needs macOS's sips to import (shoebox import, on a Mac)")
	}
	dir, err := os.MkdirTemp("", "shoebox-sips-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "decoded.png")
	cmd := exec.CommandContext(ctx, "/usr/bin/sips", "-m", displayP3, "-s", "format", "png", path, "--out", out)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = nil, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("sips: %w\n%s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	b, err := os.ReadFile(out)
	if err != nil {
		return nil, fmt.Errorf("sips wrote no PNG: %w", err)
	}
	return loadPNG(ctx, out, b, true)
}
