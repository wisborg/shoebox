package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"syscall"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/icc"
	"github.com/wisborg/shoebox/internal/jpegseg"
	"github.com/wisborg/shoebox/internal/pngchunk"
)

// Limits on what a photo may be. A file's header is read and its size
// checked against them before its pixels are decoded -- by Go, or by sips
// -- so a small file claiming to be enormous costs nothing.
const (
	MaxPixels = 120_000_000 // past any camera Shoebox expects, by far
	MaxBytes  = 300 << 20
)

// displayP3 is macOS's Display P3 profile: what a photo whose profile is
// not simple is converted to at import (docs/plan.md, step 4). Its bytes
// are not served: a rendition carries a profile rebuilt from its colour
// alone (icc.Rebuild).
const displayP3 = "/System/Library/ColorSync/Profiles/Display P3.icc"

// photo is a photo as loaded: its pixels in linear light, the right way
// up; the transfers they came in by and go out by; the profile they go
// out in, rebuilt (nil: sRGB, which is served with none); and the hash of
// its pixels.
type photo struct {
	*frame
	in, out   *transfer
	profile   *icc.Profile
	rebuilt   []byte
	pixelHash string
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

// readFile reads a regular file of at most MaxBytes: opened without
// blocking, since opening a FIFO waits for a writer, and refused if it is
// not a regular file once open; read through a limit, so that one that
// grew past it after it was looked at is refused too.
func readFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxBytes {
		return nil, fmt.Errorf("more than the %d bytes a photo may be", MaxBytes)
	}
	return b, nil
}

// load reads the photo at path.
func load(ctx context.Context, path string) (*photo, error) {
	b, err := readFile(path)
	if err != nil {
		return nil, err
	}
	switch kind(b) {
	case "jpeg":
		return loadJPEG(ctx, b)
	case "png":
		return loadPNG(ctx, b, false)
	case "heic":
		// Decoded by the system's own decoder (docs/plan.md, "HEIC, and
		// Apple Photos").
		return throughSips(ctx, b, "heic")
	}
	return nil, errors.New("not a photo Shoebox takes: JPEG, PNG or HEIC, by its contents")
}

func loadJPEG(ctx context.Context, b []byte) (*photo, error) {
	if err := checkSize(jpeg.DecodeConfig(bytes.NewReader(b))); err != nil {
		return nil, err
	}
	raw, err := jpegseg.ICC(b)
	if err != nil {
		// A profile that cannot be put together is the system's to make
		// sense of, as a browser's colour management would, not a reason
		// to lose the photo.
		return throughSips(ctx, b, "jpg")
	}
	c, ok := colourOf(raw)
	if !ok {
		return throughSips(ctx, b, "jpg")
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	tiff, _ := jpegseg.Exif(b) // malformed: no orientation (orientation)
	return newPhoto(img, c, orientation(tiff)), nil
}

// loadPNG reads a PNG. fromSips: it is sips's decoding of a photo, whose
// colour must be a simple profile by now (sips writes a cICP beside it,
// which agrees).
func loadPNG(ctx context.Context, b []byte, fromSips bool) (*photo, error) {
	if err := checkSize(png.DecodeConfig(bytes.NewReader(b))); err != nil {
		return nil, err
	}
	raw, err := pngchunk.ICC(b)
	c, ok := colourOf(raw)
	if err == nil && ok && !fromSips {
		// Colour given otherwise than by a profile Go can read: cICP,
		// which comes before iCCP, or gAMA or cHRM where there is neither
		// iCCP nor sRGB. The system's to read, not taken for sRGB.
		cicp, gama, chrm, isSRGB, cerr := pngchunk.Colour(b)
		ok = cerr == nil && !cicp && (raw != nil || isSRGB || (!gama && !chrm))
	}
	if err != nil || !ok {
		if fromSips {
			return nil, errors.New("sips gave colour Shoebox cannot read, though asked for Display P3")
		}
		return throughSips(ctx, b, "png")
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	tiff, _ := pngchunk.Exif(b)
	return newPhoto(img, c, orientation(tiff)), nil
}

func newPhoto(img image.Image, c colour, o int) *photo {
	return &photo{fromImage(img, c.in, o), c.in, c.out, c.profile, c.rebuilt, pixelHash(img, o, c.rebuilt)}
}

func checkSize(c image.Config, err error) error {
	if err != nil {
		return err
	}
	return checkPixels(c.Width, c.Height)
}

func checkPixels(w, h int) error {
	if w <= 0 || h <= 0 || int64(w)*int64(h) > MaxPixels {
		return fmt.Errorf("%d by %d pixels, more than the %d a photo may be", w, h, MaxPixels)
	}
	return nil
}

// colour is how a photo's values are read and written: the transfer they
// come in by, the one they go out by, and the profile they go out in,
// rebuilt (nil for sRGB).
type colour struct {
	in, out *transfer
	profile *icc.Profile
	rebuilt []byte
}

// colourOf is the colour of a raw profile, and whether Go can read by it:
// none, sRGB itself, any other simple RGB profile, or a grey one of a
// tone curve. A photo in sRGB, tagged or not, is served as sRGB, with no
// profile -- the same photo either way. A grey photo's values are read by
// its curve and written as sRGB's.
func colourOf(raw []byte) (colour, bool) {
	if raw == nil {
		return colour{srgb, srgb, nil, nil}, true
	}
	p, err := icc.Parse(raw)
	if err != nil {
		return colour{}, false
	}
	if g, ok := p.Grey(); ok {
		return colour{newTransfer([3]icc.Curve{g, g, g}), srgb, nil, nil}, true
	}
	curves, ok := p.Simple()
	if !ok {
		return colour{}, false
	}
	t := newTransfer(curves)
	colorants, err := p.Colorants()
	if err != nil {
		return colour{}, false
	}
	if icc.Name(colorants, curves) == "sRGB" {
		return colour{t, t, nil, nil}, true
	}
	rebuilt, err := icc.Rebuild(p, p.Version)
	if err != nil {
		return colour{}, false
	}
	return colour{t, t, p, rebuilt}, true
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

var sipsSize = regexp.MustCompile(`(?m)^\s*pixel(Width|Height): (\d+)$`)

// throughSips decodes a photo, the bytes already read and checked, with
// macOS's sips, into a PNG, which it reads. The bytes are written to a
// file of its own for sips, so that what sips decodes is what was checked,
// whatever has become of the photo's own file since, and no name of the
// photo's reaches sips's options. Converted to Display P3 unless it is a
// HEIC whose own profile Go can read, which is kept (converting sRGB into
// the wider space at 8 bits invites banding). A HEIC's size is asked of
// sips, from its header, before it is decoded. Only on macOS: elsewhere
// such a photo is refused, with the reason.
func throughSips(ctx context.Context, b []byte, ext string) (*photo, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("its colour is read only through macOS's sips: a HEIC; a colour profile of lookup tables, of CMYK or that cannot be read; a PNG's colour given by cICP, gAMA or cHRM (shoebox import, on a Mac)")
	}
	dir, err := os.MkdirTemp("", "shoebox-sips-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "photo."+ext)
	if err := os.WriteFile(in, b, 0o600); err != nil {
		return nil, err
	}
	convert := true
	if ext == "heic" {
		out, err := sips(ctx, "-g", "pixelWidth", "-g", "pixelHeight", in)
		if err != nil {
			return nil, err
		}
		size := map[string]int{}
		for _, m := range sipsSize.FindAllStringSubmatch(string(out), -1) {
			size[m[1]], _ = strconv.Atoi(m[2])
		}
		if err := checkPixels(size["Width"], size["Height"]); err != nil {
			return nil, err
		}
		// Its profile: kept if Go can read by it. None at all is sRGB.
		extracted := filepath.Join(dir, "profile.icc")
		if _, err := sips(ctx, "--extractProfile", extracted, in); err != nil {
			convert = false
		} else if raw, err := os.ReadFile(extracted); err == nil {
			_, ok := colourOf(raw)
			convert = !ok
		}
	}
	out := filepath.Join(dir, "decoded.png")
	args := []string{"-s", "format", "png"}
	if convert {
		args = append(args, "-m", displayP3)
	}
	if _, err := sips(ctx, append(args, in, "--out", out)...); err != nil {
		return nil, err
	}
	decoded, err := readFile(out)
	if err != nil {
		return nil, fmt.Errorf("sips's PNG: %w", err)
	}
	return loadPNG(ctx, decoded, true)
}

// sips runs macOS's sips, and returns what it wrote, or its own words.
func sips(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/sips", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("sips: %w\n%s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

// stored is where the pixel shown at x, y is stored, in a w by h stored
// image turned to orientation o: shown, undone.
func stored(o, w, h, x, y int) (int, int) {
	switch o {
	case 2:
		return w - 1 - x, y
	case 3:
		return w - 1 - x, h - 1 - y
	case 4:
		return x, h - 1 - y
	case 5:
		return y, x
	case 6:
		return y, h - 1 - x
	case 7:
		return w - 1 - y, h - 1 - x
	case 8:
		return w - 1 - y, x
	}
	return x, y
}

// pixelHash is the SHA-256 of a photo's pixels as decoded, in the order
// they are shown, 16 bits a channel, with its size and its colour space
// (its profile as rebuilt, none for sRGB): the same photo, stored upright
// or turned with a tag, tagged sRGB or not, from two files, hashes alike;
// the same values in two colour spaces do not. Decoded values, not
// Shoebox's own arithmetic on them, so that a change to that does not
// change every photo's hash. (A photo decoded by sips is hashed as sips
// decodes it.)
func pixelHash(img image.Image, o int, profile []byte) string {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	fw, fh := shownSize(o, w, h)
	at := sampler(img)
	sum := sha256.New()
	fmt.Fprintf(sum, "shoebox pixels 1\n%d %d\n", fw, fh)
	profileSum := sha256.Sum256(profile)
	sum.Write(profileSum[:])
	row := make([]byte, 0, fw*6)
	for y := range fh {
		row = row[:0]
		for x := range fw {
			sx, sy := stored(o, w, h, x, y)
			r, g, bl := at(sx, sy)
			row = binary.BigEndian.AppendUint16(row, r)
			row = binary.BigEndian.AppendUint16(row, g)
			row = binary.BigEndian.AppendUint16(row, bl)
		}
		sum.Write(row)
	}
	return hex.EncodeToString(sum.Sum(nil))
}
