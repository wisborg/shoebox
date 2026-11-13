package media

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/wisborg/shoebox/internal/icc"
	"github.com/wisborg/shoebox/internal/jpegseg"
	"github.com/wisborg/shoebox/internal/pngchunk"
)

// marked is a w by h image, a gradient, with its top left corner red: so
// that where the corner ends up shows which way the photo was turned.
func marked(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.RGBA{40, uint8(60 + 100*y/h), uint8(60 + 100*x/w), 255}
			if x < w/8 && y < h/8 {
				c = color.RGBA{230, 20, 20, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// exifWith is an EXIF TIFF structure holding an orientation.
func exifWith(o uint16) []byte {
	b := []byte("MM\x00\x2a\x00\x00\x00\x08\x00\x01")
	b = append(b, 0x01, 0x12, 0, 3, 0, 0, 0, 1, byte(o>>8), byte(o), 0, 0)
	return append(b, 0, 0, 0, 0)
}

// writeJPEG writes img as a JPEG, with an EXIF orientation (0 for none)
// and a profile (nil for none), to a file in dir.
func writeJPEG(t testing.TB, dir, name string, img image.Image, o uint16, profile []byte) string {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	if o != 0 {
		app1 := append([]byte("Exif\x00\x00"), exifWith(o)...)
		n := len(app1) + 2
		data = append(append(append([]byte{}, data[:2]...), append([]byte{0xff, 0xe1, byte(n >> 8), byte(n)}, app1...)...), data[2:]...)
	}
	if profile != nil {
		var err error
		if data, err = jpegseg.WithICC(data, profile); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// writePNG writes img as a PNG, with an EXIF orientation in eXIf (0 for
// none), to a file in dir.
func writePNG(t testing.TB, dir, name string, img image.Image, o uint16) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if o != 0 {
		withChunk(t, path, "eXIf", exifWith(o))
	}
	return path
}

// redAt reports whether the pixel at x, y of a decoded rendition is the
// marker's red.
func redAt(t *testing.T, r Rendition, fx, fy float64) bool {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(r.JPEG))
	if err != nil {
		t.Fatal(err)
	}
	c := color.RGBAModel.Convert(img.At(int(fx*float64(r.Width)), int(fy*float64(r.Height)))).(color.RGBA)
	return c.R > 180 && c.G < 90 && c.B < 90
}

// simpleProfile is a profile Shoebox keeps, of Display P3's primaries and
// sRGB's curve, made here (as a camera's own might be, its header naming
// its maker and a date), so the tests need no system's profiles.
func simpleProfile(t testing.TB) []byte {
	xyz := func(x, y, z float64) []byte {
		b := append([]byte("XYZ "), 0, 0, 0, 0)
		for _, v := range []float64{x, y, z} {
			b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(v*65536))))
		}
		return b
	}
	trc := append([]byte("para"), 0, 0, 0, 0, 0, 3, 0, 0)
	for _, v := range []float64{2.4, 1 / 1.055, 0.055 / 1.055, 1 / 12.92, 0.04045} {
		trc = binary.BigEndian.AppendUint32(trc, uint32(int32(math.Round(v*65536))))
	}
	tags := []struct {
		sig  string
		data []byte
	}{
		{"wtpt", xyz(0.9642, 1, 0.8249)},
		{"rXYZ", xyz(0.5151, 0.2412, -0.0011)}, {"gXYZ", xyz(0.2920, 0.6922, 0.0419)}, {"bXYZ", xyz(0.1571, 0.0666, 0.7841)},
		{"rTRC", trc}, {"gTRC", trc}, {"bTRC", trc},
		{"dmnd", []byte("desc\x00\x00\x00\x00 ACME Camera Co.")},
	}
	header := make([]byte, 128)
	header[8] = 4
	copy(header[12:], "mntr")
	copy(header[16:], "RGB ")
	copy(header[20:], "XYZ ")
	copy(header[24:], "\x07\xea\x00\x05\x00\x11") // a date
	copy(header[36:], "acsp")
	copy(header[48:], "ACME")
	copy(header[52:], "CAM1")
	table := binary.BigEndian.AppendUint32(nil, uint32(len(tags)))
	var data []byte
	for _, tg := range tags {
		table = append(table, tg.sig...)
		table = binary.BigEndian.AppendUint32(table, uint32(128+4+12*len(tags)+len(data)))
		table = binary.BigEndian.AppendUint32(table, uint32(len(tg.data)))
		data = append(data, tg.data...)
		for len(data)%4 != 0 {
			data = append(data, 0)
		}
	}
	b := append(append(header, table...), data...)
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	return b
}

func TestProcessTurnsSizesAndKeepsTheProfileAlone(t *testing.T) {
	dir := t.TempDir()
	profile := simpleProfile(t)
	// Stored 1000 wide and 700 high, to be turned a quarter clockwise:
	// shown 700 wide, 1000 high, the stored top left at the top right.
	path := writeJPEG(t, dir, "turned.jpg", marked(1000, 700), 6, profile)
	r, err := Process(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if r.Width != 700 || r.Height != 1000 {
		t.Fatalf("%dx%d, want 700x1000", r.Width, r.Height)
	}
	var widths []int
	for _, rend := range r.Renditions {
		widths = append(widths, rend.Width)
		if want := (1000*rend.Width + 350) / 700; rend.Height != want {
			t.Errorf("%d wide: %d high, want %d", rend.Width, rend.Height, want)
		}
		got, err := jpegseg.ICC(rend.JPEG)
		if err != nil || !bytes.Equal(got, r.Profile) {
			t.Errorf("%d wide: carries %d bytes of profile, want the rebuilt %d", rend.Width, len(got), len(r.Profile))
		}
		if exif, _ := jpegseg.Exif(rend.JPEG); exif != nil {
			t.Errorf("%d wide: carries EXIF", rend.Width)
		}
		if !redAt(t, rend, 0.95, 0.03) || redAt(t, rend, 0.05, 0.03) {
			t.Errorf("%d wide: the marked corner is not at the top right", rend.Width)
		}
	}
	if want := []int{320, 640, 700}; !slices.Equal(widths, want) {
		t.Errorf("widths %v, want %v: the ladder below it, and its own", widths, want)
	}
	if len(r.ThumbHash) < 5 || len(r.PixelHash) != 64 {
		t.Errorf("thumbhash %x, pixel hash %q", r.ThumbHash, r.PixelHash)
	}
	// The profile served is the photo's colour, rebuilt: called by its
	// space's name, naming no maker, camera or date.
	if r.Space != "Display P3" || bytes.Contains(r.Profile, []byte("ACME")) || bytes.Contains(r.Profile, []byte("CAM1")) || bytes.Contains(r.Profile, []byte("\x07\xea")) {
		t.Errorf("space %q; the profile served keeps something of the camera's", r.Space)
	}
	if bytes.Equal(r.Profile, profile) {
		t.Error("the photo's own profile served as it was")
	}
}

func TestProcessWithoutAProfileLeavesNone(t *testing.T) {
	path := writeJPEG(t, t.TempDir(), "plain.jpg", marked(400, 300), 0, nil)
	r, err := Process(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if r.Profile != nil {
		t.Error("a profile made up")
	}
	for _, rend := range r.Renditions {
		if p, _ := jpegseg.ICC(rend.JPEG); p != nil {
			t.Errorf("%d wide: carries a profile", rend.Width)
		}
	}
}

func TestProcessNeverEnlarges(t *testing.T) {
	path := writePNG(t, t.TempDir(), "wide.png", marked(5000, 100), 0)
	r, err := Process(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	var widths []int
	for _, rend := range r.Renditions {
		widths = append(widths, rend.Width)
	}
	if !slices.Equal(widths, Ladder) {
		t.Errorf("widths %v, want the ladder %v", widths, Ladder)
	}
}

// The same pixels from two files, stored differently, hash the same: one
// upright, one stored on its side with the orientation to turn it.
func TestPixelHashIsOfThePhotoShown(t *testing.T) {
	dir := t.TempDir()
	upright := marked(60, 40)
	// Stored turned a quarter anticlockwise, to be turned back clockwise.
	stored := image.NewRGBA(image.Rect(0, 0, 40, 60))
	for y := range 40 {
		for x := range 60 {
			stored.SetRGBA(y, 59-x, upright.RGBAAt(x, y))
		}
	}
	a, err := Process(t.Context(), writePNG(t, dir, "a.png", upright, 0))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Process(t.Context(), writePNG(t, dir, "b.png", stored, 6))
	if err != nil {
		t.Fatal(err)
	}
	if a.PixelHash != b.PixelHash {
		t.Error("the same photo, stored two ways, hashed apart")
	}
	c, err := Process(t.Context(), writePNG(t, dir, "c.png", marked(60, 41), 0))
	if err != nil {
		t.Fatal(err)
	}
	if c.PixelHash == a.PixelHash {
		t.Error("two photos hashed alike")
	}
}

// Stray bytes between a JPEG's segments, as some cameras leave, do not
// lose the photo.
func TestProcessTakesStrayBytes(t *testing.T) {
	dir := t.TempDir()
	path := writeJPEG(t, dir, "stray.jpg", marked(400, 300), 1, simpleProfile(t))
	clean, err := Process(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sos := bytes.Index(b, []byte{0xff, 0xda})
	b = append(append(append([]byte{}, b[:sos]...), 0, 0), b[sos:]...)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	stray, err := Process(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	// Decoded by Go, as the clean one is: not left to sips, which would
	// decode it otherwise.
	if stray.PixelHash != clean.PixelHash {
		t.Error("taken another way than the same JPEG without the stray bytes")
	}
}

// A photo tagged sRGB is served as one not tagged: no profile, and the
// same pixel hash.
func TestSRGBTaggedIsSRGB(t *testing.T) {
	b, err := os.ReadFile("/System/Library/ColorSync/Profiles/sRGB Profile.icc")
	if err != nil {
		t.Skip("needs macOS's sRGB profile")
	}
	dir := t.TempDir()
	img := marked(300, 200)
	plain, err := Process(t.Context(), writePNG(t, dir, "plain.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	tagged, err := Process(t.Context(), writePNGWithProfile(t, dir, "tagged.png", img, b))
	if err != nil {
		t.Fatal(err)
	}
	if tagged.Profile != nil || tagged.Space != "sRGB" {
		t.Errorf("tagged sRGB: a %d-byte profile, in %q", len(tagged.Profile), tagged.Space)
	}
	if tagged.PixelHash != plain.PixelHash {
		t.Error("the same photo, tagged sRGB and not, hashed apart")
	}
}

// writePNGWithProfile writes img as a PNG with an iCCP profile: lossless,
// so its pixels are the plain PNG's.
func writePNGWithProfile(t testing.TB, dir, name string, img image.Image, profile []byte) string {
	t.Helper()
	path := writePNG(t, dir, name, img, 0)
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	w.Write(profile)
	w.Close()
	withChunk(t, path, "iCCP", append([]byte("profile\x00\x00"), z.Bytes()...))
	return path
}

// A grey photo with a grey profile is read by its curve, by Go, and
// served as sRGB.
func TestProcessGrey(t *testing.T) {
	profile := greyProfile(256) // gamma 1: linear
	grey := image.NewGray(image.Rect(0, 0, 300, 200))
	for i := range grey.Pix {
		grey.Pix[i] = 128
	}
	r, err := Process(t.Context(), writeJPEG(t, t.TempDir(), "grey.jpg", grey, 0, profile))
	if err != nil {
		t.Fatal(err)
	}
	if r.Space != "sRGB" || r.Profile != nil {
		t.Errorf("a grey photo came out in %q", r.Space)
	}
	// Half the light, by its linear curve: sRGB's 188, not the 128 it
	// would be if its values were taken for sRGB's.
	img, _ := jpeg.Decode(bytes.NewReader(r.Renditions[0].JPEG))
	if c := color.RGBAModel.Convert(img.At(10, 10)).(color.RGBA); c.R < 184 || c.R > 192 {
		t.Errorf("grey 128 of a linear curve came out as %d, want about 188", c.R)
	}
}

// withChunk puts a chunk into a PNG file, after its header.
func withChunk(t testing.TB, path, typ string, data []byte) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	chunk = append(append(chunk, typ...), data...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.Update(crc32.ChecksumIEEE([]byte(typ)), crc32.IEEETable, data))
	at := 8 + 12 + 13
	if err := os.WriteFile(path, append(append(append([]byte{}, b[:at]...), chunk...), b[at:]...), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A Display P3 PNG with a cICP that agrees, as macOS writes them, is read
// by Go, as it would be without the cICP; one whose cICP disagrees with
// its profile is not taken as either. A gAMA of 1/2.2 alone is sRGB.
func TestPNGColourChunksThatAgree(t *testing.T) {
	dir := t.TempDir()
	img := marked(300, 200)
	plain := writePNGWithProfile(t, dir, "plain.png", img, simpleProfile(t))
	agreeing := writePNGWithProfile(t, dir, "agreeing.png", img, simpleProfile(t))
	withChunk(t, agreeing, "cICP", []byte{12, 13, 0, 1})
	a, err1 := Process(t.Context(), plain)
	b, err2 := Process(t.Context(), agreeing)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if a.PixelHash != b.PixelHash || b.Space != "Display P3" {
		t.Error("a P3 PNG with an agreeing cICP not read as one without it")
	}
	srgbSaid := pngStated(pngchunk.Colour{CICP: &[4]byte{1, 13, 0, 1}}, true)
	if !srgbSaid.set || srgbSaid.unknown {
		t.Errorf("an sRGB cICP: %+v", srgbSaid)
	}
	// BT.2100 PQ, or limited range: the system's.
	for _, c := range [][4]byte{{9, 16, 0, 1}, {1, 13, 0, 0}} {
		if s := pngStated(pngchunk.Colour{CICP: &c}, false); !s.unknown {
			t.Errorf("a cICP of %v: %+v, want the system's to read", c, s)
		}
	}
	if _, ok := colourOf(simpleProfile(t), false, srgbSaid); ok {
		t.Error("a cICP of sRGB over a P3 profile taken as either")
	}
	gamma := writePNG(t, dir, "gamma.png", img, 0)
	withChunk(t, gamma, "gAMA", []byte{0, 0, 0xb1, 0x8f})
	srgbPlain, err := Process(t.Context(), writePNG(t, dir, "srgb.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	g, err := Process(t.Context(), gamma)
	if err != nil || g.PixelHash != srgbPlain.PixelHash {
		t.Errorf("a gAMA of 1/2.2 alone not read as sRGB: %v", err)
	}
}

// HEIC by its brands, the major one or among those it is compatible with;
// AVIF, which says HEIF too, not.
func TestKind(t *testing.T) {
	ftyp := func(major string, compatible ...string) []byte {
		b := binary.BigEndian.AppendUint32(nil, uint32(16+4*len(compatible)))
		b = append(append(b, "ftyp"...), major...)
		b = append(b, 0, 0, 0, 0)
		for _, c := range compatible {
			b = append(b, c...)
		}
		return b
	}
	for name, c := range map[string]struct {
		b    []byte
		want string
	}{
		"heic":                {ftyp("heic", "mif1", "heic"), "heic"},
		"mif1, heic among":    {ftyp("mif1", "mif1", "heic"), "heic"},
		"avif":                {ftyp("avif", "mif1", "avif"), ""},
		"mif1, avif among":    {ftyp("mif1", "mif1", "avif", "miaf"), ""},
		"mif1 alone":          {ftyp("mif1", "mif1"), ""},
		"a box of odd length": {append(ftyp("heic"), 0)[:17], ""},
	} {
		b := c.b
		if name == "a box of odd length" {
			binary.BigEndian.PutUint32(b, 17)
		}
		if got := kind(b); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// greyProfile is a grey profile of one tone curve, a gamma of n/256.
func greyProfile(n uint16) []byte {
	header := make([]byte, 128)
	copy(header[12:], "mntr")
	copy(header[16:], "GRAY")
	copy(header[20:], "XYZ ")
	copy(header[36:], "acsp")
	ktrc := append([]byte("curv"), 0, 0, 0, 0, 0, 0, 0, 1, byte(n>>8), byte(n))
	table := binary.BigEndian.AppendUint32(nil, 1)
	table = append(table, "kTRC"...)
	table = binary.BigEndian.AppendUint32(table, 128+4+12)
	table = binary.BigEndian.AppendUint32(table, uint32(len(ktrc)))
	b := append(append(header, table...), ktrc...)
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	return b
}

// Two grey photos of the same values but different curves are not the
// same photo, nor either the same as one untagged.
func TestGreyCurvesHashApart(t *testing.T) {
	dir := t.TempDir()
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = uint8(i)
	}
	var hashes []string
	for i, profile := range [][]byte{greyProfile(256), greyProfile(563), nil} {
		path := writePNG(t, dir, fmt.Sprintf("g%d.png", i), grey, 0)
		if profile != nil {
			path = writePNGWithProfile(t, dir, fmt.Sprintf("g%d.png", i), grey, profile)
		}
		r, err := Process(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, r.PixelHash)
	}
	if hashes[0] == hashes[1] || hashes[0] == hashes[2] || hashes[1] == hashes[2] {
		t.Error("grey photos of two curves, or none, hashed alike")
	}
}

// A PNG whose colour is given by a cICP of Display P3 alone is read by
// Go, as Display P3; one of a space Shoebox does not know (BT.2100) is not
// taken for sRGB: on a Mac, sips reads it; elsewhere it is refused.
func TestProcessCICPWithoutAProfile(t *testing.T) {
	dir := t.TempDir()
	img := marked(300, 200)
	p3 := writePNG(t, dir, "p3.png", img, 0)
	withChunk(t, p3, "cICP", []byte{12, 13, 0, 1})
	r, err := Process(t.Context(), p3)
	if err != nil {
		t.Fatal(err)
	}
	withProfile, err := Process(t.Context(), writePNGWithProfile(t, dir, "p3profile.png", img, simpleProfile(t)))
	if err != nil {
		t.Fatal(err)
	}
	if r.Space != "Display P3" || r.Profile == nil || r.PixelHash != withProfile.PixelHash {
		t.Errorf("a cICP of Display P3 alone came out in %q, or hashed apart from the same in a P3 profile", r.Space)
	}

	hdr := writePNG(t, dir, "hdr.png", img, 0)
	withChunk(t, hdr, "cICP", []byte{9, 16, 0, 1})
	r, err = Process(t.Context(), hdr)
	if runtime.GOOS != "darwin" {
		if err == nil {
			t.Error("taken off macOS, where only sips could read it")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if r.Space == "sRGB" {
		t.Error("its cICP colour taken for sRGB")
	}
}

// The same pixels in Display P3, whichever P3 profile they come with --
// macOS's, or one written otherwise -- are the same photo; so are the
// same pixels in BT.709, by its profile or its cICP.
func TestP3HashesByItsName(t *testing.T) {
	apple, err := os.ReadFile(displayP3)
	if err != nil {
		t.Skip("needs macOS's Display P3 profile")
	}
	dir := t.TempDir()
	img := marked(300, 200)
	a, err1 := Process(t.Context(), writePNGWithProfile(t, dir, "a.png", img, apple))
	b, err2 := Process(t.Context(), writePNGWithProfile(t, dir, "b.png", img, simpleProfile(t)))
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if a.PixelHash != b.PixelHash {
		t.Error("the same P3 pixels under two P3 profiles hashed apart")
	}
	bt709, err := os.ReadFile("/System/Library/ColorSync/Profiles/ITU-709.icc")
	if err != nil {
		t.Skip("needs macOS's ITU-709 profile")
	}
	byProfile, err := Process(t.Context(), writePNGWithProfile(t, dir, "709p.png", img, bt709))
	if err != nil {
		t.Fatal(err)
	}
	byCICP := writePNG(t, dir, "709c.png", img, 0)
	withChunk(t, byCICP, "cICP", []byte{1, 1, 0, 1})
	c, err := Process(t.Context(), byCICP)
	if err != nil {
		t.Fatal(err)
	}
	if byProfile.PixelHash != c.PixelHash {
		t.Error("the same BT.709 pixels, by profile and by cICP, hashed apart")
	}
}

// A grey profile on a colour photo is passed over, as browsers pass over
// it: the photo is as if untagged.
func TestAProfileOfAnotherSpaceIsPassedOver(t *testing.T) {
	dir := t.TempDir()
	img := marked(300, 200)
	plain, err := Process(t.Context(), writePNG(t, dir, "plain.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	tagged, err := Process(t.Context(), writePNGWithProfile(t, dir, "grey.png", img, greyProfile(563)))
	if err != nil {
		t.Fatal(err)
	}
	if tagged.PixelHash != plain.PixelHash || tagged.Space != "sRGB" {
		t.Error("a grey profile on a colour photo was used")
	}
}

// A grey PNG with an alpha channel is grey, by its header's colour type,
// whatever model Go decodes it to: its grey profile is read by.
func TestGreyWithAlphaIsGrey(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	for i := range img.Pix {
		img.Pix[i] = []uint8{128, 128, 128, 255}[i%4]
	}
	var b bytes.Buffer
	(&png.Encoder{}).Encode(&b, img)
	data := b.Bytes()
	data[25] = 4 // grey and alpha
	// Rewrite the image data as grey and alpha: two bytes a pixel.
	var raw bytes.Buffer
	for y := 0; y < 30; y++ {
		raw.WriteByte(0)
		for x := 0; x < 40; x++ {
			raw.Write([]byte{128, 255})
		}
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(raw.Bytes())
	zw.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "ga.png")
	ihdr := append([]byte{}, data[8+8:8+8+13]...)
	ihdr[9] = 4
	chunk := func(typ string, d []byte) []byte {
		c := binary.BigEndian.AppendUint32(nil, uint32(len(d)))
		c = append(append(c, typ...), d...)
		return binary.BigEndian.AppendUint32(c, crc32.Update(crc32.ChecksumIEEE([]byte(typ)), crc32.IEEETable, d))
	}
	file := append([]byte("\x89PNG\r\n\x1a\n"), chunk("IHDR", ihdr)...)
	file = append(file, chunk("IDAT", z.Bytes())...)
	file = append(file, chunk("IEND", nil)...)
	if err := os.WriteFile(path, file, 0o644); err != nil {
		t.Fatal(err)
	}
	var zp bytes.Buffer
	zw = zlib.NewWriter(&zp)
	zw.Write(greyProfile(256))
	zw.Close()
	withChunk(t, path, "iCCP", append([]byte("grey\x00\x00"), zp.Bytes()...))
	r, err := Process(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	dec, _ := jpeg.Decode(bytes.NewReader(r.Renditions[0].JPEG))
	if c := color.RGBAModel.Convert(dec.At(5, 5)).(color.RGBA); c.R < 184 || c.R > 192 {
		t.Errorf("grey 128 of a linear curve, with alpha: %d, want about 188", c.R)
	}
}

// An RGB profile on a grey JPEG is applied, as Chrome and Firefox apply it.
func TestAnRGBProfileOnGreyIsApplied(t *testing.T) {
	colorants, curve, _ := icc.CICP(1, 8) // sRGB's primaries, a linear curve
	linear, err := icc.MakeOf(colorants, curve)
	if err != nil {
		t.Fatal(err)
	}
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = 128
	}
	r, err := Process(t.Context(), writeJPEG(t, t.TempDir(), "g.jpg", grey, 0, linear))
	if err != nil {
		t.Fatal(err)
	}
	if r.Space != "RGB" {
		t.Errorf("an RGB profile on a grey JPEG: served in %q", r.Space)
	}
}

// A PNG in BT.709, with a profile and a cICP that agrees (as Preview and
// Photos write them), is read by Go, as it would be without the cICP.
func TestAgreeingCICPOfAnotherSpace(t *testing.T) {
	b, err := os.ReadFile("/System/Library/ColorSync/Profiles/ITU-709.icc")
	if err != nil {
		t.Skip("needs macOS's ITU-709 profile")
	}
	dir := t.TempDir()
	img := marked(300, 200)
	plain, err := Process(t.Context(), writePNGWithProfile(t, dir, "plain.png", img, b))
	if err != nil {
		t.Fatal(err)
	}
	with := writePNGWithProfile(t, dir, "with.png", img, b)
	withChunk(t, with, "cICP", []byte{1, 1, 0, 1})
	r, err := Process(t.Context(), with)
	if err != nil {
		t.Fatal(err)
	}
	if r.PixelHash != plain.PixelHash {
		t.Error("a BT.709 PNG with an agreeing cICP not read as one without it")
	}
}

// A grey photo in sRGB's curve is the same photo untagged.
func TestGreyInSRGBIsUntagged(t *testing.T) {
	sgrey := greySRGB()
	dir := t.TempDir()
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = uint8(i)
	}
	a, err1 := Process(t.Context(), writePNG(t, dir, "a.png", grey, 0))
	b, err2 := Process(t.Context(), writePNGWithProfile(t, dir, "b.png", grey, sgrey))
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if a.PixelHash != b.PixelHash {
		t.Error("a grey in sRGB's curve hashed apart from the same untagged")
	}
}

// greySRGB is a grey profile of sRGB's curve.
func greySRGB() []byte {
	header := make([]byte, 128)
	copy(header[12:], "mntr")
	copy(header[16:], "GRAY")
	copy(header[20:], "XYZ ")
	copy(header[36:], "acsp")
	ktrc := append([]byte("para"), 0, 0, 0, 0, 0, 3, 0, 0)
	for _, v := range []float64{2.4, 1 / 1.055, 0.055 / 1.055, 1 / 12.92, 0.04045} {
		ktrc = binary.BigEndian.AppendUint32(ktrc, uint32(int32(math.Round(v*65536))))
	}
	table := binary.BigEndian.AppendUint32(nil, 1)
	table = append(table, "kTRC"...)
	table = binary.BigEndian.AppendUint32(table, 128+4+12)
	table = binary.BigEndian.AppendUint32(table, uint32(len(ktrc)))
	b := append(append(header, table...), ktrc...)
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	return b
}

func TestTransparencyIsRefused(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	for i := range img.Pix {
		img.Pix[i] = []uint8{255, 0, 0, 0}[i%4]
	}
	if _, err := Process(t.Context(), writePNG(t, t.TempDir(), "clear.png", img, 0)); err == nil {
		t.Error("a transparent PNG taken")
	}
}

func TestCheckPixels(t *testing.T) {
	for _, wh := range [][2]int{{0, 10}, {10, 0}, {math.MaxInt32, math.MaxInt32}, {MaxPixels, 2}, {20000, 20000}, {120_000_000, 1}, {MaxAspect*10 + 1, 10}} {
		if err := checkPixels(wh[0], wh[1]); err == nil {
			t.Errorf("%v: taken", wh)
		}
	}
	if err := checkPixels(4032, 3024); err != nil {
		t.Error(err)
	}
}

// On a Mac: a HEIC in BT.709, a profile Go reads, which sips writes into
// its PNG with a cICP of BT.709's that agrees, is kept in BT.709.
func TestProcessHEICInBT709(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("HEIC is decoded by macOS's sips")
	}
	dir := t.TempDir()
	src := writePNG(t, dir, "src.png", marked(300, 200), 0)
	heic := filepath.Join(dir, "709.heic")
	if out, err := exec.Command("/usr/bin/sips", "-m", "/System/Library/ColorSync/Profiles/ITU-709.icc", "-s", "format", "heic", src, "--out", heic).CombinedOutput(); err != nil {
		t.Skipf("sips cannot write this HEIC here: %v\n%s", err, out)
	}
	r, err := Process(t.Context(), heic)
	if err != nil {
		t.Fatal(err)
	}
	// Kept in its own space, not widened to Display P3.
	if r.Space != "RGB" {
		t.Errorf("a BT.709 HEIC came out in %q", r.Space)
	}
}

// A photo too tall for a JPEG at its own width is served narrower, and
// its sizes only ever grow.
func TestSizesKeepToWhatAJPEGHolds(t *testing.T) {
	for _, wh := range [][2]int{{1500, 70000}, {700, 143358}, {330, 67583}, {320, 70000}} {
		got := sizes(wh[0], wh[1])
		for i, s := range got {
			if s[1] > maxSide {
				t.Errorf("%v: %d by %d, taller than a JPEG may be", wh, s[0], s[1])
			}
			if i > 0 && s[0] <= got[i-1][0] {
				t.Errorf("%v: %v, not ever wider", wh, got)
			}
		}
	}
	if got := sizes(1000, 700); len(got) != 3 || got[2] != [2]int{1000, 700} {
		t.Errorf("1000 by 700: %v", got)
	}
}

func TestProcessRefuses(t *testing.T) {
	dir := t.TempDir()
	text := filepath.Join(dir, "photo.jpg")
	os.WriteFile(text, []byte("not a photo at all"), 0o644)
	// A JPEG whose header claims 60000 by 60000 pixels.
	var b bytes.Buffer
	jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)), nil)
	huge := b.Bytes()
	sof := bytes.Index(huge, []byte{0xff, 0xc0})
	binary.BigEndian.PutUint16(huge[sof+5:], 60000)
	binary.BigEndian.PutUint16(huge[sof+7:], 60000)
	big := filepath.Join(dir, "big.jpg")
	os.WriteFile(big, huge, 0o644)
	for name, path := range map[string]string{"not a photo, named as one": text, "too many pixels": big, "no file": filepath.Join(dir, "none.jpg")} {
		if _, err := Process(t.Context(), path); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// On a Mac: a HEIC, made here by sips, decoded by it again.
func TestProcessHEIC(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("HEIC is decoded by macOS's sips")
	}
	dir := t.TempDir()
	src := writePNG(t, dir, "src.png", marked(800, 600), 0)
	heic := filepath.Join(dir, "photo.heic")
	if out, err := exec.Command("/usr/bin/sips", "-s", "format", "heic", src, "--out", heic).CombinedOutput(); err != nil {
		t.Skipf("sips cannot write HEIC here: %v\n%s", err, out)
	}
	r, err := Process(t.Context(), heic)
	if err != nil {
		t.Fatal(err)
	}
	// Made of a PNG with no profile: sRGB, and kept so.
	if r.Width != 800 || r.Height != 600 || r.Space != "sRGB" {
		t.Errorf("%dx%d, in %q", r.Width, r.Height, r.Space)
	}
	if !redAt(t, r.Renditions[len(r.Renditions)-1], 0.03, 0.03) {
		t.Error("the marked corner is not at the top left")
	}
}

// On a Mac: a HEIC already in sRGB stays sRGB: converting it to the wider
// space at 8 bits would only invite banding.
func TestProcessKeepsAHEICsSimpleProfile(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("HEIC is decoded by macOS's sips")
	}
	dir := t.TempDir()
	src := writePNG(t, dir, "src.png", marked(400, 300), 0)
	heic := filepath.Join(dir, "srgb.heic")
	if out, err := exec.Command("/usr/bin/sips", "-m", "/System/Library/ColorSync/Profiles/sRGB Profile.icc", "-s", "format", "heic", src, "--out", heic).CombinedOutput(); err != nil {
		t.Skipf("sips cannot write HEIC here: %v\n%s", err, out)
	}
	r, err := Process(t.Context(), heic)
	if err != nil {
		t.Fatal(err)
	}
	if r.Space != "sRGB" {
		t.Errorf("an sRGB HEIC came out in %q", r.Space)
	}
}

// lutProfile is simpleProfile with lookup tables too (an A2B0 of three
// identity curves): what a colour management system goes by, so not one
// Shoebox reads.
func lutProfile(t testing.TB) []byte {
	identity := append([]byte("curv"), make([]byte, 8)...)
	a2b := append([]byte("mAB "), 0, 0, 0, 0, 3, 3, 0, 0)
	a2b = binary.BigEndian.AppendUint32(a2b, 32) // B curves
	a2b = append(a2b, make([]byte, 16)...)       // no matrix, M curves, CLUT or A curves
	for range 3 {
		a2b = append(a2b, identity...)
	}
	return withTag(simpleProfile(t), "A2B0", a2b)
}

// withTag adds a tag to a profile.
func withTag(profile []byte, sig string, data []byte) []byte {
	n := int(binary.BigEndian.Uint32(profile[128:]))
	tableEnd := 132 + 12*n
	out := append([]byte{}, profile[:tableEnd]...)
	// Every existing tag's data moves 12 bytes along, for the new entry.
	for i := range n {
		off := binary.BigEndian.Uint32(out[132+12*i+4:])
		binary.BigEndian.PutUint32(out[132+12*i+4:], off+12)
	}
	binary.BigEndian.PutUint32(out[128:], uint32(n+1))
	entry := append([]byte(sig), make([]byte, 8)...)
	binary.BigEndian.PutUint32(entry[4:], uint32(len(profile)+12))
	binary.BigEndian.PutUint32(entry[8:], uint32(len(data)))
	out = append(append(append(out, entry...), profile[tableEnd:]...), data...)
	binary.BigEndian.PutUint32(out, uint32(len(out)))
	return out
}

// ROMM RGB is a profile of primaries and curves, kept as such: its
// renditions carry it, rebuilt.
func TestProcessKeepsROMM(t *testing.T) {
	romm, err := os.ReadFile("/System/Library/ColorSync/Profiles/ROMM RGB.icc")
	if err != nil {
		t.Skip("needs macOS's ROMM RGB profile")
	}
	r, err := Process(t.Context(), writeJPEG(t, t.TempDir(), "romm.jpg", marked(400, 300), 0, romm))
	if err != nil {
		t.Fatal(err)
	}
	if r.Space != "RGB" || r.Profile == nil {
		t.Errorf("ROMM RGB came out as %q", r.Space)
	}
}

// On a Mac: a JPEG whose profile is lookup tables is converted by sips to
// Display P3, which its renditions then carry.
func TestProcessConvertsAProfileThatIsNotSimple(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("needs macOS's sips")
	}
	lut := lutProfile(t)
	// Named as a sips option would be, and given relatively, as an
	// import of "." gives names: still the photo's name, to sips.
	dir := t.TempDir()
	writeJPEG(t, dir, "-x.jpg", marked(400, 300), 0, lut)
	t.Chdir(dir)
	r, err := Process(t.Context(), "-x.jpg")
	if err != nil {
		t.Fatal(err)
	}
	p, err := icc.Parse(r.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Simple(); !ok || r.Space != "Display P3" {
		t.Errorf("the renditions carry %q in place of a profile of lookup tables", r.Space)
	}
	if !redAt(t, r.Renditions[len(r.Renditions)-1], 0.03, 0.03) {
		t.Error("the marked corner is lost")
	}
}
