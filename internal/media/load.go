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
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
	MaxAspect = 1000 // past any panorama, by far
)

// displayP3 is macOS's Display P3 profile: what a photo whose profile is
// not simple is converted to at import (docs/plan.md, step 4). Its bytes
// are not served: a rendition carries a profile rebuilt from its colour
// alone (icc.Rebuild).
const displayP3 = "/System/Library/ColorSync/Profiles/Display P3.icc"

// photo is a photo as loaded: its pixels as decoded, as stored; the
// orientation they are shown at; and their colour. They are taken into
// linear light, the right way up, and hashed, by decode.
type photo struct {
	img image.Image
	o   int
	colour
}

// heicBrands are the HEIF brands of an HEVC-coded image (or sequence of
// them): HEIC. mif1 and msf1 say only "HEIF", which an AVIF is too.
var heicBrands = []string{"heic", "heix", "heim", "heis", "hevc", "hevx"}

// kind is a photo file's format, by its first bytes, not its name. A HEIF
// is a HEIC if its major brand, or one of the brands it is compatible
// with, is HEIC's; an AVIF is not taken (docs/plan.md: AVIF, not yet).
func kind(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "jpeg"
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case len(b) >= 16 && string(b[4:8]) == "ftyp":
		size := int(binary.BigEndian.Uint32(b))
		if size < 16 || size > len(b) || size%4 != 0 {
			return ""
		}
		// The major brand, the minor version, then the compatible brands.
		brands := []string{string(b[8:12])}
		for at := 16; at+4 <= size; at += 4 {
			brands = append(brands, string(b[at:at+4]))
		}
		if slices.Contains(brands, "avif") || slices.Contains(brands, "avis") {
			return ""
		}
		for _, brand := range brands {
			if slices.Contains(heicBrands, brand) {
				return "heic"
			}
		}
	}
	return ""
}

// readFile reads a regular file of at most MaxBytes (readUpTo).
func readFile(path string) ([]byte, error) {
	return readUpTo(path, MaxBytes)
}

// readUpTo reads a regular file of at most limit bytes: opened without
// blocking, since opening a FIFO waits for a writer, and refused if it is
// not a regular file once open; read through the limit, so that one that
// grew past it after it was looked at is refused too.
func readUpTo(path string, limit int64) ([]byte, error) {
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
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("more than the %d bytes it may be", limit)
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
		return throughSips(ctx, b, "heic", false, true)
	}
	return nil, errors.New("not a photo Shoebox takes: JPEG, PNG or HEIC, by its contents")
}

func loadJPEG(ctx context.Context, b []byte) (*photo, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if _, ok := errors.AsType[jpeg.UnsupportedError](err); ok {
		// Coded as Go's decoder does not take -- twelve bits a channel, or
		// arithmetic coding -- which the system's does: its size asked of
		// sips, since Go cannot read it, and its colour kept if Go can
		// read by the profile sips finds (sRGB, if it has none).
		return throughSips(ctx, b, "jpg", false, true)
	}
	if err := checkSize(cfg, err); err != nil {
		return nil, err
	}
	if cfg.ColorModel == color.CMYKModel {
		// Go would take CMYK into RGB with no regard to ink: the system's.
		return throughSips(ctx, b, "jpg", true, true)
	}
	segs, err := jpegseg.Read(b)
	if err != nil {
		return throughSips(ctx, b, "jpg", true, true)
	}
	raw, err := segs.ICC()
	if err != nil {
		// A profile that cannot be put together is the system's to make
		// sense of, as a browser's colour management would, not a reason
		// to lose the photo.
		return throughSips(ctx, b, "jpg", true, true)
	}
	grey := cfg.ColorModel == color.GrayModel
	p, ok := profileOf(raw, grey)
	var c colour
	if ok {
		c, ok = colourOf(p, stated{})
	}
	if !ok {
		return throughSips(ctx, b, "jpg", true, true)
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return &photo{img, orientation(segs.Exif()), c}, nil
}

// errSipsColour is sips's PNG coming out in colour Go cannot read.
var errSipsColour = errors.New("sips gave colour Shoebox cannot read")

// loadPNG reads a PNG. fromSips: it is sips's decoding of a photo, whose
// colour must be one Go reads by now.
func loadPNG(ctx context.Context, b []byte, fromSips bool) (*photo, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err := checkSize(cfg, err); err != nil {
		return nil, err
	}
	f, err := pngchunk.Read(b)
	if err != nil {
		return nil, err
	}
	raw, err := f.ICC()
	var c colour
	ok := err == nil
	if ok {
		// Grey by its header's colour type (grey, or grey and alpha),
		// not by the model Go decodes it to.
		grey := b[25] == 0 || b[25] == 4
		var p *icc.Profile
		if p, ok = profileOf(raw, grey); ok {
			// Whether it has a profile, used or not: gAMA and cHRM come
			// after any, and a profile of another space, passed over, does
			// not let them speak -- browsers show the photo as sRGB.
			c, ok = colourOf(p, pngStated(f.Colour(), raw != nil))
		}
	}
	if !ok {
		if fromSips {
			return nil, errSipsColour
		}
		return throughSips(ctx, b, "png", true, true)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	// A photo is opaque, and is served as JPEG, which has no transparency:
	// what is transparent would show what was under it.
	if o, ok := img.(interface{ Opaque() bool }); ok && !o.Opaque() {
		return nil, errors.New("it has transparency, which a photo has not, and a JPEG cannot keep")
	}
	return &photo{img, orientation(f.Exif()), c}, nil
}

// profileOf is a photo's raw profile, parsed, and whether Go may go on to
// read the photo: nil, for none, or for one of another space than the
// photo's (grey, CMYK or Lab on a colour photo; CMYK or Lab on a grey
// one), which is passed over, as browsers pass over it. An RGB profile on
// a grey photo is applied, as Chrome and Firefox apply it: each grey
// value is the same in all three of its channels. A profile that cannot
// be parsed is the system's to make sense of.
func profileOf(raw []byte, grey bool) (*icc.Profile, bool) {
	if raw == nil {
		return nil, true
	}
	p, err := icc.Parse(raw)
	if err != nil {
		return nil, false
	}
	if p.Space == "RGB " || (grey && p.Space == "GRAY") {
		return p, true
	}
	return nil, true
}

// stated is what a PNG's colour chunks other than its profile say of its
// space: nothing (set false), a space (its colorants and curve), or one
// Shoebox does not know (unknown).
type stated struct {
	set, unknown bool
	colorants    [3][3]float64
	curve        icc.Curve
}

// pngStated is what a PNG's colour chunks say of its space, besides its
// profile (hasProfile). A cICP comes before a profile, and must be the
// same space as it, or makes one of none; a cICP of a space Shoebox does
// not know (PQ, HLG), or of limited range or a matrix, is the system's
// to read. gAMA and cHRM come after a profile and an sRGB chunk; without
// either, they make a space as browsers make it: gAMA's power for a curve,
// and cHRM's primaries, or sRGB's without one. A gAMA of 1/2.2 of sRGB's
// primaries is how many tools write sRGB, and is taken for it; primaries
// with no gAMA, a power out of all reason, or primaries that make no
// space, are the system's to read.
func pngStated(c pngchunk.Colour, hasProfile bool) stated {
	if c.CICP != nil {
		colorants, curve, ok := icc.CICP(c.CICP[0], c.CICP[1])
		if !ok || c.CICP[2] != 0 || c.CICP[3] != 1 {
			return stated{unknown: true}
		}
		return stated{set: true, colorants: colorants, curve: curve}
	}
	if hasProfile || c.SRGB || (c.Gamma == 0 && c.Chromaticities == nil) {
		return stated{}
	}
	power := 100000 / float64(c.Gamma)
	if c.Gamma == 0 || power < 0.2 || power > 5 {
		return stated{unknown: true}
	}
	colorants := icc.SRGBColorants
	if ch := c.Chromaticities; ch != nil {
		xy := func(i int) [2]float64 { return [2]float64{float64(ch[2*i]) / 100000, float64(ch[2*i+1]) / 100000} }
		var ok bool
		if colorants, ok = icc.FromChromaticities(xy(0), xy(1), xy(2), xy(3)); !ok {
			return stated{unknown: true}
		}
	}
	if c.Gamma >= 45450 && c.Gamma <= 45460 && icc.SamePrimaries(colorants, icc.SRGBColorants) {
		return stated{}
	}
	return stated{set: true, colorants: colorants, curve: icc.Gamma(power)}
}

func checkSize(c image.Config, err error) error {
	if err != nil {
		return err
	}
	return checkPixels(c.Width, c.Height)
}

func checkPixels(w, h int) error {
	if w <= 0 || h <= 0 {
		return fmt.Errorf("a size of %d by %d pixels, which is none", w, h)
	}
	// Side by side, so that two large sides cannot overflow their product
	// into one that passes.
	if w > MaxPixels/h {
		return fmt.Errorf("%d by %d pixels, more than the %d a photo may be", w, h, MaxPixels)
	}
	// No photo is a thousand times longer than it is wide; a strip that
	// is would cost resizing in proportion to its length, and fit no JPEG.
	if w > MaxAspect*h || h > MaxAspect*w {
		return fmt.Errorf("%d by %d pixels, longer than %d times its width", w, h, MaxAspect)
	}
	return nil
}

// colour is how a photo's values are read and written: the transfer they
// come in by and the one they go out by; the profile they go out in,
// rebuilt (nil for sRGB), and its space's name and primaries; and what is
// hashed of its colour space with its pixels.
type colour struct {
	in, out   *transfer
	rebuilt   []byte
	space     string
	colorants [3][3]float64
	key       []byte
}

// srgbColour is the colour of a photo in sRGB, tagged or not: served as
// sRGB, with no profile -- the same photo either way.
var srgbColour = colour{srgb, srgb, nil, "sRGB", icc.SRGBColorants, nil}

// colourOf is the colour of a photo's profile (profileOf), and whether Go
// can read by it: none, sRGB itself, any other simple RGB profile, or a
// grey one of a tone curve. A grey photo's values are read by its curve
// and written as sRGB's. said is the space the photo's other colour chunks
// say it is in (pngStated): it must be the profile's, or makes one of
// none.
func colourOf(p *icc.Profile, said stated) (colour, bool) {
	if said.unknown {
		return colour{}, false
	}
	if p == nil {
		if !said.set || icc.Same(icc.SRGBColorants, [3]icc.Curve{icc.SRGBCurve{}, icc.SRGBCurve{}, icc.SRGBCurve{}}, said.colorants, said.curve) {
			return srgbColour, true
		}
		// A space said and no profile of it given: its own, made.
		made, err := icc.MakeOf(said.colorants, said.curve)
		if err != nil {
			return colour{}, false
		}
		return rgbColour(said.colorants, [3]icc.Curve{said.curve, said.curve, said.curve}, made), true
	}
	if g, ok := p.Grey(); ok {
		if said.set {
			return colour{}, false
		}
		// Keyed by its curve, as an RGB space is (icc.GreyKey): none for
		// sRGB's, whose grey is the same photo untagged.
		return colour{newTransfer([3]icc.Curve{g, g, g}), srgb, nil, "sRGB", icc.SRGBColorants, icc.GreyKey(g)}, true
	}
	curves, ok := p.Simple()
	if !ok {
		return colour{}, false
	}
	colorants, err := p.Colorants()
	if err != nil {
		return colour{}, false
	}
	if said.set && !icc.Same(colorants, curves, said.colorants, said.curve) {
		return colour{}, false
	}
	if icc.Name(colorants, curves) == "sRGB" {
		return srgbColour, true
	}
	rebuilt, err := icc.Rebuild(p, p.Version)
	if err != nil {
		return colour{}, false
	}
	return rgbColour(colorants, curves, rebuilt), true
}

// rgbColour is the colour of an RGB space other than sRGB, served in
// profile. Hashed by its colour, not by how a profile wrote it: the same
// photo in Display P3, or BT.709, is the same whichever profile (or cICP),
// in whatever form, it came with (icc.Key).
func rgbColour(colorants [3][3]float64, curves [3]icc.Curve, profile []byte) colour {
	t := newTransfer(curves)
	return colour{t, t, profile, icc.Name(colorants, curves), colorants, icc.Key(colorants, curves)}
}

// readable reports whether Go can read by a raw profile, without making
// what reading by it takes.
func readable(raw []byte) bool {
	p, err := icc.Parse(raw)
	return err == nil && p.Readable()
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
// photo's reaches sips's options. sized: its size was read by Go already;
// if not, it is asked of sips, from its header, before it is decoded, with
// its profile. Converted to Display P3 if convert, unless the profile sips
// finds is one Go can read, which is kept (converting sRGB into the wider
// space at 8 bits invites banding). Only on macOS: elsewhere such a photo
// is refused, with the reason.
func throughSips(ctx context.Context, b []byte, ext string, sized, convert bool) (*photo, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("its colour, or its coding, is read only through macOS's sips: a HEIC; a CMYK JPEG, or one of 12 bits or arithmetic coding; a colour profile of lookup tables, or that cannot be read; a PNG whose cICP names a space Shoebox does not know (PQ, HLG) or disagrees with its profile, or whose cHRM comes without a gAMA or makes no space (shoebox import, on a Mac)")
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
	if !sized {
		// Its size and its profile, in one call. No profile -- sips could
		// not give one -- leaves convert as it was.
		extracted := filepath.Join(dir, "profile.icc")
		out, err := sips(ctx, "-g", "pixelWidth", "-g", "pixelHeight", "--extractProfile", extracted, in)
		if err != nil {
			// No profile to extract fails the call: its size, then, alone.
			if out, err = sips(ctx, "-g", "pixelWidth", "-g", "pixelHeight", in); err != nil {
				return nil, err
			}
		}
		size := map[string]int{}
		for _, m := range sipsSize.FindAllStringSubmatch(string(out), -1) {
			size[m[1]], _ = strconv.Atoi(m[2])
		}
		if err := checkPixels(size["Width"], size["Height"]); err != nil {
			return nil, err
		}
		if raw, err := readUpTo(extracted, pngchunk.MaxProfile); err == nil && readable(raw) {
			convert = false
		}
	}
	p, err := sipsDecode(ctx, in, filepath.Join(dir, "decoded.png"), convert)
	if !convert && errors.Is(err, errSipsColour) {
		// Kept as it was, it came out in colour Go cannot read after all --
		// a HEIC with a readable profile and an HDR colour box (PQ, HLG),
		// which sips writes as a cICP Shoebox does not know: converted, it
		// can be read. Only that: any other failure would fail again.
		p, err = sipsDecode(ctx, in, filepath.Join(dir, "converted.png"), true)
	}
	return p, err
}

// sipsDecode decodes in with sips into a PNG at out, converted to Display
// P3 if convert, and reads it.
func sipsDecode(ctx context.Context, in, out string, convert bool) (*photo, error) {
	args := []string{"-s", "format", "png"}
	if convert {
		args = append(args, "-m", displayP3)
	}
	if _, err := sips(ctx, append(args, in, "--out", out)...); err != nil {
		return nil, err
	}
	decoded, err := readUpTo(out, maxSipsPNG)
	if err != nil {
		return nil, fmt.Errorf("sips's PNG: %w", err)
	}
	p, err := loadPNG(ctx, decoded, true)
	if convert && errors.Is(err, errSipsColour) {
		return nil, fmt.Errorf("%w, though Display P3 was asked for", err)
	}
	return p, err
}

// maxSipsPNG is the most bytes sips's PNG may be: as large as a PNG of the
// most pixels a photo may have, at 16 bits a channel, might come to. The
// photo's own file was limited by MaxBytes; sips's has more to hold.
const maxSipsPNG = MaxPixels*8 + 1<<20

// sipsPath is sips's. A variable for the tests, which watch what is
// asked of it.
var sipsPath = "/usr/bin/sips"

// sips runs macOS's sips, and returns what it wrote, or its own words.
func sips(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, sipsPath, args...)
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

// decode takes an image's pixels into linear light, through t, shown at
// orientation o, and hashes them as decoded, in one pass in the order they
// are shown, resizing them as it goes to w by h (no larger than they are
// shown): only a row at a time is held at the photo's full width. The
// hash is the SHA-256 of the pixels 16 bits a channel, with the size and
// the colour space (key: icc.Key's of an RGB space, icc.GreyKey's of a
// grey one, none for sRGB): the same photo, stored upright or turned with
// a tag, tagged sRGB or not, from two files, hashes alike; the same values
// in two colour spaces -- two grey curves too -- do not. Decoded values,
// not Shoebox's own arithmetic on them, so that a change to that does not
// change every photo's hash. (A photo decoded by sips is hashed as sips
// decodes it.)
func decode(ctx context.Context, img image.Image, t *transfer, o int, key []byte, w, h int) (*frame, string, error) {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	fw, fh := shownSize(o, sw, sh)
	at := sampler(img)
	sum := sha256.New()
	fmt.Fprintf(sum, "shoebox pixels 1\n%d %d\n", fw, fh)
	keySum := sha256.Sum256(key)
	sum.Write(keySum[:])
	across := newFrame(w, fh)
	var ws weights
	var line []float32
	if w != fw {
		ws, line = newWeights(fw, w), make([]float32, fw*3)
	}
	row := make([]byte, 0, fw*6)
	for y := range fh {
		// A large photo takes seconds: a cancelled import stops it.
		if y%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, "", err
			}
		}
		dst := across.px[y*w*3:][:w*3]
		src := dst
		if line != nil {
			src = line
		}
		row = row[:0]
		for x := range fw {
			sx, sy := stored(o, sw, sh, x, y)
			r, g, bl := at(sx, sy)
			row = binary.BigEndian.AppendUint16(row, r)
			row = binary.BigEndian.AppendUint16(row, g)
			row = binary.BigEndian.AppendUint16(row, bl)
			src[x*3], src[x*3+1], src[x*3+2] = t.toLinear[0][r], t.toLinear[1][g], t.toLinear[2][bl]
		}
		sum.Write(row)
		if line != nil {
			acrossRow(line, dst, ws)
		}
	}
	return across.down(h), hex.EncodeToString(sum.Sum(nil)), nil
}
