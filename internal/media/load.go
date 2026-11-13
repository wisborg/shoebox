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

// photo is a photo as loaded: its pixels in linear light, the right way
// up; its colour; and the hash of its pixels.
type photo struct {
	*frame
	colour
	pixelHash string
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
		return throughSips(ctx, b, "heic")
	}
	return nil, errors.New("not a photo Shoebox takes: JPEG, PNG or HEIC, by its contents")
}

func loadJPEG(ctx context.Context, b []byte) (*photo, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err := checkSize(cfg, err); err != nil {
		return nil, err
	}
	if cfg.ColorModel == color.CMYKModel {
		// Go would take CMYK into RGB with no regard to ink: the system's.
		return throughSips(ctx, b, "jpg")
	}
	raw, err := jpegseg.ICC(b)
	if err != nil {
		// A profile that cannot be put together is the system's to make
		// sense of, as a browser's colour management would, not a reason
		// to lose the photo.
		return throughSips(ctx, b, "jpg")
	}
	grey := cfg.ColorModel == color.GrayModel
	c, ok := colourOf(matching(raw, grey), grey, stated{})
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
		raw = matching(raw, grey)
		c, ok = colourOf(raw, grey, pngStated(f.Colour(), raw != nil))
	}
	if !ok {
		if fromSips {
			return nil, errors.New("sips gave colour Shoebox cannot read")
		}
		return throughSips(ctx, b, "png")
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
	return newPhoto(img, c, orientation(f.Exif())), nil
}

// matching is raw unless it is a grey profile on a colour image, which is
// passed over, as browsers pass over it. An RGB profile on a grey image is
// applied, as Chrome and Firefox apply it: each grey value is the same in
// all three of its channels.
func matching(raw []byte, grey bool) []byte {
	if raw == nil {
		return nil
	}
	p, err := icc.Parse(raw)
	if err != nil {
		return raw // whether it is readable is colourOf's to say
	}
	if p.Space == "GRAY" && !grey {
		return nil
	}
	return raw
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
// either, a gAMA of 1/2.2, alone or with sRGB's chromaticities, is how many
// tools write sRGB and is taken for it, and anything else is the system's.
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
	srgbChromaticities := []uint32{31270, 32900, 64000, 33000, 30000, 60000, 15000, 6000}
	if c.Gamma >= 45450 && c.Gamma <= 45460 && (c.Chromaticities == nil || slices.Equal(c.Chromaticities, srgbChromaticities)) {
		return stated{}
	}
	return stated{unknown: true}
}

func newPhoto(img image.Image, c colour, o int) *photo {
	f, hash := decode(img, c.in, o, c.key)
	return &photo{f, c, hash}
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

// colourOf is the colour of a raw profile, and whether Go can read by it:
// none, sRGB itself, any other simple RGB profile, or a grey one of a
// tone curve. A photo in sRGB, tagged or not, is served as sRGB, with no
// profile -- the same photo either way. A grey photo's values are read by
// its curve and written as sRGB's. said is the space the photo's other
// colour chunks say it is in (pngStated): it must be the profile's, or
// makes one of none.
func colourOf(raw []byte, grey bool, said stated) (colour, bool) {
	srgbColour := colour{srgb, srgb, nil, "sRGB", icc.SRGBColorants, nil}
	if said.unknown {
		return colour{}, false
	}
	if raw == nil {
		if !said.set || icc.Same(icc.SRGBColorants, [3]icc.Curve{icc.SRGBCurve{}, icc.SRGBCurve{}, icc.SRGBCurve{}}, said.colorants, said.curve) {
			return srgbColour, true
		}
		// A space said and no profile of it given: its own, made.
		made, err := icc.MakeOf(said.colorants, said.curve)
		if err != nil {
			return colour{}, false
		}
		raw, said = made, stated{}
	}
	p, err := icc.Parse(raw)
	if err != nil {
		return colour{}, false
	}
	if g, ok := p.Grey(); ok {
		if !grey || said.set {
			return colour{}, false
		}
		// A grey of sRGB's curve is sRGB's grey: the same photo untagged.
		var key []byte
		if !icc.Same(icc.SRGBColorants, [3]icc.Curve{g, g, g}, icc.SRGBColorants, icc.SRGBCurve{}) {
			key = append([]byte("GRAY"), p.GreyCurve()...)
		}
		return colour{newTransfer([3]icc.Curve{g, g, g}), srgb, nil, "sRGB", icc.SRGBColorants, key}, true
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
	name := icc.Name(colorants, curves)
	if name == "sRGB" {
		return srgbColour, true
	}
	t := newTransfer(curves)
	rebuilt, err := icc.Rebuild(p, p.Version)
	if err != nil {
		return colour{}, false
	}
	// Hashed by its colour, not by how a profile wrote it: the same photo
	// in Display P3, or BT.709, is the same whichever profile (or cICP),
	// in whatever form, it came with.
	key := icc.Key(colorants, curves)
	return colour{t, t, rebuilt, name, colorants, key}, true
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
// photo's reaches sips's options. Converted to Display P3 unless it is a
// HEIC whose own profile Go can read, which is kept (converting sRGB into
// the wider space at 8 bits invites banding). A HEIC's size is asked of
// sips, from its header, before it is decoded. Only on macOS: elsewhere
// such a photo is refused, with the reason.
func throughSips(ctx context.Context, b []byte, ext string) (*photo, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("its colour is read only through macOS's sips: a HEIC; a CMYK JPEG; a colour profile of lookup tables, or that cannot be read; a PNG whose cICP names a space Shoebox does not know (PQ, HLG) or disagrees with its profile, or whose gAMA or cHRM is not sRGB's (shoebox import, on a Mac)")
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
		// Its size and its profile, in one call: the profile is kept if
		// Go can read by it. Unknown -- sips could not give it -- is
		// converted, the side on which the photo is still imported.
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
		if raw, err := readUpTo(extracted, pngchunk.MaxProfile); err == nil {
			convert = !readable(raw)
		}
	}
	p, err := sipsDecode(ctx, in, filepath.Join(dir, "decoded.png"), convert)
	if err != nil && !convert {
		// Kept as it was, it came out in colour Go cannot read after all --
		// a HEIC with a readable profile and an HDR colour box (PQ, HLG),
		// which sips writes as a cICP Shoebox does not know: converted, it
		// can be read.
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
	// As large as a PNG of the most pixels a photo may have, at 16 bits a
	// channel, might come to: the photo's own file was limited by its own
	// size, and sips's has more to hold.
	decoded, err := readUpTo(out, MaxPixels*8+1<<20)
	if err != nil {
		return nil, fmt.Errorf("sips's PNG: %w", err)
	}
	p, err := loadPNG(ctx, decoded, true)
	if err != nil && convert {
		return nil, fmt.Errorf("%w, though Display P3 was asked for", err)
	}
	return p, err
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

// decode takes an image's pixels into linear light, through t, shown at
// orientation o, and hashes them as decoded, in one pass in the order they
// are shown. The hash is the SHA-256 of the pixels 16 bits a channel, with
// the size and the colour space (key: a named space's name, an unnamed
// one's profile as rebuilt, a grey one's curve; none for sRGB): the same
// photo, stored upright or turned with a tag, tagged sRGB or not, from two
// files, hashes alike; the same values in two colour spaces -- two grey
// curves too -- do not. Decoded values, not Shoebox's own arithmetic on
// them, so that a change to that does not change every photo's hash. (A
// photo decoded by sips is hashed as sips decodes it.)
func decode(img image.Image, t *transfer, o int, key []byte) (*frame, string) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	fw, fh := shownSize(o, w, h)
	f := newFrame(fw, fh)
	at := sampler(img)
	sum := sha256.New()
	fmt.Fprintf(sum, "shoebox pixels 1\n%d %d\n", fw, fh)
	keySum := sha256.Sum256(key)
	sum.Write(keySum[:])
	row := make([]byte, 0, fw*6)
	for y := range fh {
		row = row[:0]
		for x := range fw {
			sx, sy := stored(o, w, h, x, y)
			r, g, bl := at(sx, sy)
			row = binary.BigEndian.AppendUint16(row, r)
			row = binary.BigEndian.AppendUint16(row, g)
			row = binary.BigEndian.AppendUint16(row, bl)
			i := (y*fw + x) * 3
			f.px[i], f.px[i+1], f.px[i+2] = t.toLinear[0][r], t.toLinear[1][g], t.toLinear[2][bl]
		}
		sum.Write(row)
	}
	return f, hex.EncodeToString(sum.Sum(nil))
}
