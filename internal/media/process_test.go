package media

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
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
	"strings"
	"testing"
	"time"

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
	if want := []int{224, 448, 700}; !slices.Equal(widths, want) {
		t.Errorf("widths %v, want %v: the ladder's squares below it, and its own", widths, want)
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
// its profile, or whose profile cannot be read, is read by its cICP, which
// comes first. A gAMA of 1/2.2 alone is sRGB.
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
	srgbSaid := pngStated(pngchunk.Colour{CICP: &[4]byte{1, 13, 0, 1}}, true, false)
	if !srgbSaid.set || srgbSaid.unknown {
		t.Errorf("an sRGB cICP: %+v", srgbSaid)
	}
	// BT.2100 PQ, or limited range: the system's.
	for _, c := range [][4]byte{{9, 16, 0, 1}, {1, 13, 0, 0}} {
		if s := pngStated(pngchunk.Colour{CICP: &c}, false, false); !s.unknown {
			t.Errorf("a cICP of %v: %+v, want the system's to read", c, s)
		}
	}
	runs := watchSips(t)
	untagged, err := Process(t.Context(), writePNG(t, dir, "untagged.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	over := writePNGWithProfile(t, dir, "over.png", img, simpleProfile(t))
	withChunk(t, over, "cICP", []byte{1, 13, 0, 1})
	broken := writePNG(t, dir, "broken.png", img, 0)
	withChunk(t, broken, "iCCP", []byte("broken\x00\x00not zlib"))
	withChunk(t, broken, "cICP", []byte{1, 13, 0, 1})
	for _, path := range []string{over, broken} {
		r, err := Process(t.Context(), path)
		if err != nil || r.PixelHash != untagged.PixelHash || r.Space != "sRGB" {
			t.Errorf("%s: a cICP of sRGB over another profile not read by it: %v", filepath.Base(path), err)
		}
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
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
	return greyOf(append([]byte("curv"), 0, 0, 0, 0, 0, 0, 0, 1, byte(n>>8), byte(n)))
}

// greyOf is a grey profile of one tone curve tag, ktrc.
func greyOf(ktrc []byte) []byte {
	header := make([]byte, 128)
	header[8] = 2 // version 2, as grey profiles of cameras and scanners mostly are
	copy(header[12:], "mntr")
	copy(header[16:], "GRAY")
	copy(header[20:], "XYZ ")
	copy(header[36:], "acsp")
	table := binary.BigEndian.AppendUint32(nil, 1)
	table = append(table, "kTRC"...)
	table = binary.BigEndian.AppendUint32(table, 128+4+12)
	table = binary.BigEndian.AppendUint32(table, uint32(len(ktrc)))
	b := append(append(header, table...), ktrc...)
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	return b
}

// Two grey photos of the same values but different curves are not the
// same photo, nor either the same as one untagged; two of the same curve,
// written two ways -- a gamma of 2.2 as a curv and as a para tag -- are.
func TestGreyCurvesHashApart(t *testing.T) {
	dir := t.TempDir()
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = uint8(i)
	}
	var hashes []string
	for i, profile := range [][]byte{greyProfile(256), greyProfile(563), nil, greyOf(paraOf(0, 2.2))} {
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
	if hashes[1] != hashes[3] {
		t.Error("grey photos of one curve, written two ways, hashed apart")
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
	if !onMac {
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
func TestASpaceHashesByItsColour(t *testing.T) {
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

// A profile of another space than the photo's -- grey, CMYK or Lab on a
// colour photo, CMYK on a grey one -- is passed over, as browsers pass
// over it: the photo is as if untagged, and read by Go, not sips. So are
// a gAMA and cHRM after it, as they are after any profile.
func TestAProfileOfAnotherSpaceIsPassedOver(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	img := marked(300, 200)
	plain, err := Process(t.Context(), writePNG(t, dir, "plain.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	of := func(space string) []byte {
		b := greyProfile(563)
		copy(b[16:], space)
		return b
	}
	for _, space := range []string{"GRAY", "CMYK", "Lab "} {
		png, err1 := Process(t.Context(), writePNGWithProfile(t, dir, "p.png", img, of(space)))
		jpg, err2 := Process(t.Context(), writeJPEG(t, dir, "p.jpg", img, 0, of(space)))
		plainJPEG, err3 := Process(t.Context(), writeJPEG(t, dir, "plain.jpg", img, 0, nil))
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatalf("%s: %v, %v, %v", space, err1, err2, err3)
		}
		if png.PixelHash != plain.PixelHash || png.Space != "sRGB" || jpg.PixelHash != plainJPEG.PixelHash {
			t.Errorf("a profile of %q on a colour photo was used", space)
		}
	}
	gamma := writePNGWithProfile(t, dir, "gamma.png", img, of("GRAY"))
	withChunk(t, gamma, "gAMA", binary.BigEndian.AppendUint32(nil, 100000))
	if r, err := Process(t.Context(), gamma); err != nil || r.PixelHash != plain.PixelHash {
		t.Errorf("a gAMA after a profile of another space was used: %v", err)
	}
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	g1, err1 := Process(t.Context(), writePNG(t, dir, "g.png", grey, 0))
	g2, err2 := Process(t.Context(), writePNGWithProfile(t, dir, "gc.png", grey, of("CMYK")))
	if err1 != nil || err2 != nil || g1.PixelHash != g2.PixelHash {
		t.Errorf("a CMYK profile on a grey photo was used: %v, %v", err1, err2)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}

// watchSips has sips run through a script that counts its runs, for this
// test, and returns how many there have been. Elsewhere than macOS, sips
// is never run, and none are counted.
func watchSips(t *testing.T) func() int {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "runs")
	script := filepath.Join(dir, "sips")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho >> '"+log+"'\nexec /usr/bin/sips \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := sipsPath
	sipsPath = script
	t.Cleanup(func() { sipsPath = old })
	return func() int {
		b, _ := os.ReadFile(log)
		return bytes.Count(b, []byte("\n"))
	}
}

// A PNG's gAMA and cHRM make its space, as browsers make it, read by Go
// on any system: a gAMA of 1 alone is linear light in sRGB's primaries,
// the space of a cICP of BT.709's primaries and a linear curve; a gAMA of
// 1/2.2 with Display P3's chromaticities is P3's primaries with a curve of
// their own, served as Display P3, encoded anew. Primaries
// with no gAMA, a power out of all reason, and primaries that make no
// space are the system's.
func TestGAMAAndCHRMMakeASpace(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	img := marked(300, 200)
	linear := writePNG(t, dir, "linear.png", img, 0)
	withChunk(t, linear, "gAMA", binary.BigEndian.AppendUint32(nil, 100000))
	byCICP := writePNG(t, dir, "cicp.png", img, 0)
	withChunk(t, byCICP, "cICP", []byte{1, 8, 0, 1})
	a, err1 := Process(t.Context(), linear)
	b, err2 := Process(t.Context(), byCICP)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	// Linear light, which 8 bits hold badly, is served as sRGB, its
	// renditions encoded anew by sRGB's curve; still keyed as linear.
	plain, err := Process(t.Context(), writePNG(t, dir, "plain.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	if a.PixelHash != b.PixelHash || a.PixelHash == plain.PixelHash || a.Space != "sRGB" || a.Profile != nil || a.AsStored {
		t.Errorf("a gAMA of 1: in %q, hashed apart from cICP 1/8, or as sRGB", a.Space)
	}
	var p3 []byte
	for _, v := range []uint32{31270, 32900, 68000, 32000, 26500, 69000, 15000, 6000} {
		p3 = binary.BigEndian.AppendUint32(p3, v)
	}
	wide := writePNG(t, dir, "wide.png", img, 0)
	withChunk(t, wide, "cHRM", p3)
	withChunk(t, wide, "gAMA", binary.BigEndian.AppendUint32(nil, 45455))
	r, err := Process(t.Context(), wide)
	if err != nil {
		t.Fatal(err)
	}
	// P3's primaries, with a curve that makes no named space with them:
	// served as Display P3, encoded anew by its curve.
	if r.Space != "Display P3" || r.Profile == nil || r.AsStored {
		t.Errorf("gamma 2.2 in P3's primaries came out in %q", r.Space)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
	chrm := make([]uint32, 8)
	for i := range chrm {
		chrm[i] = binary.BigEndian.Uint32(p3[4*i:])
	}
	for name, c := range map[string]pngchunk.Colour{
		"primaries alone": {Chromaticities: chrm},
		"a gAMA of 1e-5":  {Gamma: 1},
		"no space":        {Gamma: 45455, Chromaticities: make([]uint32, 8)},
	} {
		if s := pngStated(c, false, false); !s.unknown {
			t.Errorf("%s: %+v, want the system's to read", name, s)
		}
	}
}

// A JPEG Go's decoder does not take -- twelve bits a sample, here; one
// of arithmetic coding goes the same way -- is decoded by sips on a Mac,
// its size asked of it first, and turned by its EXIF orientation;
// untagged, it stays sRGB. Elsewhere it is refused, saying why.
func TestJPEGsGoCannotDecode(t *testing.T) {
	level := func(bx, by int) int { return 20 + 30*bx + 25*by } // 8 bits
	b := twelveBitJPEG(48, 32, func(bx, by int) int { return (level(bx, by)*4095 + 127) / 255 })
	if _, err := jpeg.DecodeConfig(bytes.NewReader(b)); err == nil {
		t.Fatal("Go's decoder takes it")
	}
	dir := t.TempDir()
	plainPath := filepath.Join(dir, "plain.jpg")
	if err := os.WriteFile(plainPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	app1 := append([]byte("Exif\x00\x00"), exifWith(6)...)
	turned := append(append([]byte{}, b[:2]...), 0xff, 0xe1, byte((len(app1)+2)>>8), byte(len(app1)+2))
	turned = append(append(turned, app1...), b[2:]...)
	path := filepath.Join(dir, "turned.jpg")
	if err := os.WriteFile(path, turned, 0o644); err != nil {
		t.Fatal(err)
	}
	plain, err1 := Process(t.Context(), plainPath)
	r, err2 := Process(t.Context(), path)
	if !onMac {
		if err1 == nil || err2 == nil || !strings.Contains(err1.Error(), "only macOS's sips") || !strings.Contains(err1.Error(), "precision") {
			t.Errorf("taken off macOS, where only sips could read it, or refused saying otherwise: %v", err1)
		}
		return
	}
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if plain.Width != 48 || plain.Height != 32 || plain.Space != "sRGB" || r.Width != 32 || r.Height != 48 {
		t.Errorf("%dx%d in %q, turned %dx%d", plain.Width, plain.Height, plain.Space, r.Width, r.Height)
	}
	img, err := jpeg.Decode(bytes.NewReader(plain.Renditions[0].JPEG))
	if err != nil {
		t.Fatal(err)
	}
	// Grey, though sips writes it as RGB: of one component, as the same
	// grey Go decodes is.
	if _, ok := img.(*image.Gray); !ok {
		t.Errorf("a grey JPEG through sips made into a %T", img)
	}
	for _, at := range [][2]int{{0, 0}, {3, 1}, {5, 3}} {
		c := color.GrayModel.Convert(img.At(at[0]*8+4, at[1]*8+4)).(color.Gray)
		if d := int(c.Y) - level(at[0], at[1]); d < -3 || d > 3 {
			t.Errorf("block %v: %d, want %d", at, c.Y, level(at[0], at[1]))
		}
	}
}

// A photo through sips that fails for anything but its colour -- here,
// transparency -- is not said to have failed though Display P3 was asked
// for; a HEIC so is not decoded a second time, converted.
func TestASipsFailureIsTold(t *testing.T) {
	if !onMac {
		t.Skip("HEIC is decoded by macOS's sips")
	}
	dir := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	for i := range img.Pix {
		img.Pix[i] = []uint8{200, 30, 30, 128}[i%4]
	}
	src := writePNG(t, dir, "clear.png", img, 0)
	heic := filepath.Join(dir, "clear.heic")
	if out, err := exec.Command("/usr/bin/sips", "-s", "format", "heic", src, "--out", heic).CombinedOutput(); err != nil {
		t.Skipf("sips cannot write HEIC here: %v\n%s", err, out)
	}
	runs := watchSips(t)
	_, err := Process(t.Context(), heic)
	if err == nil || !strings.Contains(err.Error(), "transparency") || strings.Contains(err.Error(), "Display P3") {
		t.Errorf("a transparent HEIC: %v", err)
	}
	// Its size and profile, then its pixels: no more.
	if n := runs(); n != 2 {
		t.Errorf("sips run %d times, want 2", n)
	}
	// A PNG of a space Shoebox does not know, converted from the start.
	hdr := writePNG(t, dir, "hdr.png", img, 0)
	withChunk(t, hdr, "cICP", []byte{9, 16, 0, 1})
	_, err = Process(t.Context(), hdr)
	if err == nil || !strings.Contains(err.Error(), "transparency") || strings.Contains(err.Error(), "Display P3") {
		t.Errorf("a transparent PNG through sips: %v", err)
	}
}

// cancelsAfter is a context that is cancelled once Err has been asked n
// times.
type cancelsAfter struct {
	context.Context
	n int
}

func (c *cancelsAfter) Err() error {
	if c.n > 0 {
		c.n--
		return nil
	}
	return context.Canceled
}

// A cancelled import stops: as the photo is decoded, and between its
// renditions.
func TestProcessStopsWhenCancelled(t *testing.T) {
	img := marked(300, 200)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, err := decode(ctx, img, reading{in: srgb, o: 1, w: 300, h: 200}); !errors.Is(err, context.Canceled) {
		t.Errorf("decode, cancelled: %v", err)
	}
	// 4000 wide, so made into six renditions, the widest of them as it is
	// read: twice asked as its 300 rows are read, at the first and the
	// 257th; cancelled before the first rendition is made of the frame.
	path := writeJPEG(t, t.TempDir(), "p.jpg", marked(4000, 300), 0, nil)
	if _, err := Process(&cancelsAfter{t.Context(), 2}, path); !errors.Is(err, context.Canceled) {
		t.Errorf("Process, cancelled: %v", err)
	}
}

// Resizing as the photo is decoded, across and down or either alone, is
// resizing the whole photo decoded, to the bit; and its hash is of the
// photo, whatever size it is made to.
func TestDecodeResizesAsItGoes(t *testing.T) {
	img := marked(300, 200)
	_, _, full, _ := decode(t.Context(), img, reading{in: srgb, o: 6, w: 200, h: 300})
	for _, size := range [][2]int{{70, 101}, {70, 300}, {200, 101}} {
		want := fromImage(img, srgb, 6).resize(size[0], size[1])
		f, _, hash, err := decode(t.Context(), img, reading{in: srgb, o: 6, w: size[0], h: size[1]})
		if err != nil {
			t.Fatal(err)
		}
		if f.w != want.w || f.h != want.h || !slices.Equal(f.px, want.px) {
			t.Errorf("%v: resized as it was decoded, it differs from the whole resized", size)
		}
		if hash != full {
			t.Errorf("%v: the hash depends on the size made", size)
		}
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

// An RGB profile on a grey JPEG is applied, as Chrome and Firefox apply
// it: 128 of a linear curve is half the light, sRGB's 188.
func TestAnRGBProfileOnGreyIsApplied(t *testing.T) {
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = 128
	}
	r, err := Process(t.Context(), writeJPEG(t, t.TempDir(), "g.jpg", grey, 0, linearRGB()))
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(r.Renditions[0].JPEG))
	if err != nil {
		t.Fatal(err)
	}
	if c := color.RGBAModel.Convert(img.At(20, 15)).(color.RGBA); c.R < 184 || c.R > 192 {
		t.Errorf("grey 128 in a linear RGB profile came out as %d, want about 188", c.R)
	}
}

// linearRGB is an RGB profile of sRGB's primaries and linear light.
func linearRGB() []byte {
	lin := []byte("curv\x00\x00\x00\x00\x00\x00\x00\x00")
	return rgbProfile(icc.SRGBColorants, [3][]byte{lin, lin, lin})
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
	return greyOf(paraOf(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045))
}

// paraOf is a para curve tag of the given kind and parameters.
func paraOf(kind uint16, params ...float64) []byte {
	b := append([]byte("para"), 0, 0, 0, 0, byte(kind>>8), byte(kind), 0, 0)
	for _, v := range params {
		b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(v*65536))))
	}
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
	if !onMac {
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
	if r.Space != "BT.709" {
		t.Errorf("a BT.709 HEIC came out in %q", r.Space)
	}
}

// A photo's sizes fit the ladder's squares, whichever way it is long, each
// larger than the last; its own size is one only if it fits the largest.
func TestSizesFitASquare(t *testing.T) {
	for _, c := range []struct {
		w, h int
		last [2]int
		n    int
	}{
		{4032, 3024, [2]int{3840, 2880}, 6},
		{3024, 4032, [2]int{2880, 3840}, 6},
		{3841, 31240, [2]int{472, 3840}, 6},
		{1000, 700, [2]int{1000, 700}, 3},
		{700, 1000, [2]int{700, 1000}, 3},
		{3840, 100, [2]int{3840, 100}, 6},
		{70000, 70, [2]int{3840, 4}, 6},
	} {
		got := sizes(c.w, c.h)
		if len(got) != c.n || got[len(got)-1] != c.last {
			t.Errorf("%d by %d: %v", c.w, c.h, got)
			continue
		}
		for i, s := range got {
			if max(s[0], s[1]) > Ladder[len(Ladder)-1] || i > 0 && max(s[0], s[1]) <= max(got[i-1][0], got[i-1][1]) {
				t.Errorf("%d by %d: %v, not each larger, within the largest square", c.w, c.h, got)
			}
		}
	}
}

// A tall photo's renditions are no taller than the ladder's largest
// square: its widest is narrower than the ladder's widest, not as tall as
// its width would make it.
func TestATallPhotosRenditionsFitTheSquare(t *testing.T) {
	r, err := Process(t.Context(), writePNG(t, t.TempDir(), "tall.png", marked(500, 5000), 0))
	if err != nil {
		t.Fatal(err)
	}
	if widest := r.Renditions[len(r.Renditions)-1]; widest.Width != 384 || widest.Height != 3840 {
		t.Errorf("widest %d by %d", widest.Width, widest.Height)
	}
}

// A JPEG's frame header is its first: one too short to say what it is of
// says nothing, and a later one is not read in its place -- by how many
// components it is of, or whether it is of one scan, alike.
func TestTheFirstFrameHeaderCounts(t *testing.T) {
	c := writtenJPEG(t, marked(16, 16))
	short := slices.Concat(c[:2], []byte{0xff, 0xc0, 0x00, 0x04, 0x08, 0x00}, c[2:])
	if jpegComponents(short) != 0 || oneScan(short) {
		t.Errorf("a short frame header before a whole one: %d components, one scan %v", jpegComponents(short), oneScan(short))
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
	if !onMac {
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
	if !onMac {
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
// renditions carry it, written anew.
func TestProcessKeepsROMM(t *testing.T) {
	romm, err := os.ReadFile("/System/Library/ColorSync/Profiles/ROMM RGB.icc")
	if err != nil {
		t.Skip("needs macOS's ROMM RGB profile")
	}
	r, err := Process(t.Context(), writeJPEG(t, t.TempDir(), "romm.jpg", marked(400, 300), 0, romm))
	if err != nil {
		t.Fatal(err)
	}
	if r.Space != "ROMM RGB" || r.Profile == nil {
		t.Errorf("ROMM RGB came out as %q", r.Space)
	}
}

// On a Mac: a JPEG whose profile is lookup tables is converted by sips to
// Display P3, which its renditions then carry.
func TestProcessConvertsAProfileThatIsNotSimple(t *testing.T) {
	if !onMac {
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

// A grey photo has a curve and no primaries, whichever way its curve is
// given: a gAMA alone is the same photo as a grey profile of that curve;
// a cICP that agrees with its grey profile, or names any primaries with
// sRGB's curve and no profile, leaves it as it was -- read by Go, served
// as sRGB.
func TestAGreyIsItsCurve(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = uint8(i)
	}
	process := func(name string, profile []byte, chunks ...[]byte) *Result {
		t.Helper()
		path := writePNG(t, dir, name, grey, 0)
		if profile != nil {
			path = writePNGWithProfile(t, dir, name, grey, profile)
		}
		for _, c := range chunks {
			withChunk(t, path, string(c[:4]), c[4:])
		}
		r, err := Process(t.Context(), path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r.Space != "sRGB" || r.Profile != nil {
			t.Errorf("%s: served in %q", name, r.Space)
		}
		return r
	}
	gamma := append([]byte("gAMA"), binary.BigEndian.AppendUint32(nil, 100000)...)
	if a, b := process("profile.png", greyProfile(256)), process("gama.png", nil, gamma); a.PixelHash != b.PixelHash {
		t.Error("a linear grey, by a profile and by gAMA, hashed apart")
	}
	plain := process("plain.png", nil)
	if r := process("agreeing.png", greySRGB(), []byte("cICP\x01\x0d\x00\x01")); r.PixelHash != plain.PixelHash {
		t.Error("a grey of sRGB's curve with a cICP that agrees, hashed apart from it untagged")
	}
	if r := process("p3.png", nil, []byte("cICP\x0c\x0d\x00\x01")); r.PixelHash != plain.PixelHash {
		t.Error("a grey said to be in Display P3 hashed apart from it untagged")
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
	// A cICP of a linear curve comes before a grey profile of sRGB's: the
	// photo is the one of a linear grey profile.
	linear := process("linear.png", greyProfile(256))
	if r := process("over.png", greySRGB(), []byte("cICP\x01\x08\x00\x01")); r.PixelHash != linear.PixelHash {
		t.Error("a grey with a cICP of another curve than its profile's not read by the cICP")
	}
	// An RGB profile on a grey PNG, which the format forbids, is passed
	// over, as libpng passes over it.
	if r := process("rgb.png", linearRGB()); r.PixelHash != plain.PixelHash {
		t.Error("an RGB profile on a grey PNG applied")
	}
}

// A photo at its own size, encoded straight from its values, is what it
// would be taken whole into linear light and encoded, to the bit, and
// hashes alike.
func TestTheWholeIsDecodedAndEncoded(t *testing.T) {
	img := marked(300, 200)
	p, _ := icc.Parse(simpleProfile(t))
	c, ok := colourOf(p, false, stated{})
	if !ok {
		t.Fatal("not read")
	}
	f, _, want, err := decode(t.Context(), img, reading{in: c.in, o: 6, key: c.key, w: 200, h: 300})
	if err != nil {
		t.Fatal(err)
	}
	// Encoded whole as the next size down is made of it, in one pass.
	_, got, hash, err := decode(t.Context(), img, reading{in: c.in, o: 6, key: c.key, w: 140, h: 210, whole: c.out})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.(*image.RGBA).Pix, f.toRGBA(c.out).Pix) || hash != want {
		t.Error("encoded straight from its values, it differs")
	}
}

// A file is read into one buffer of its own size, not grown into.
func TestReadUpToHoldsTheFileOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, make([]byte, 8<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	b, err := readUpTo(path, MaxBytes, false)
	runtime.ReadMemStats(&after)
	if err != nil || len(b) != 8<<20 {
		t.Fatal(err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 9<<20 {
		t.Errorf("reading 8 MiB allocated %d bytes", got)
	}
}

// Curves read once share their tables, and sRGB's are srgb's own.
func TestTransfersShareTheirTables(t *testing.T) {
	p, _ := icc.Parse(simpleProfile(t))
	curves, _ := p.Simple()
	tr := newTransfer(curves)
	if &tr.toLinear[1][0] != &tr.toLinear[0][0] || &tr.toCode[2][0] != &tr.toCode[0][0] {
		t.Error("one curve, read once, made three tables")
	}
	s := newTransfer([3]icc.Curve{icc.SRGBCurve{}, icc.SRGBCurve{}, icc.SRGBCurve{}})
	if &s.toLinear[0][0] != &srgb.toLinear[0][0] || &s.toCode[0][0] != &srgb.toCode[0][0] {
		t.Error("sRGB's curve made tables of its own")
	}
}

// A photo no wider than the widest rendition is never held whole in
// linear light: 1000 by 4000 pixels would be 48 MB of it, and making all
// of it costs about 140 MB in all, written, against 185 MB with it.
func TestAPhotoAtItsOwnSizeIsNotHeldInLinearLight(t *testing.T) {
	path := writeJPEG(t, t.TempDir(), "tall.jpg", marked(1000, 4000), 0, nil)
	if _, err := Process(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := Process(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := (after.TotalAlloc - before.TotalAlloc) >> 20; got > 160 {
		t.Errorf("%d MiB allocated, as if it were held whole in linear light", got)
	}
}

// Each channel is encoded by its own curve, straight from its values.
func TestTheWholeTakesEachChannelByItsOwn(t *testing.T) {
	img := marked(64, 48)
	tr := newTransfer([3]icc.Curve{icc.Gamma(1), icc.SRGBCurve{}, icc.Gamma(2.2)})
	f, got, _, err := decode(t.Context(), img, reading{in: tr, o: 1, w: 64, h: 48, whole: srgb})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.(*image.RGBA).Pix, f.toRGBA(srgb).Pix) {
		t.Error("a channel encoded by another's curve")
	}
}

// A photo is encoded by the curve of the profile it is served in: a P3
// profile whose curve is near enough sRGB's to be it is served with
// sRGB's, and encoded by it.
func TestEncodedByTheServedCurve(t *testing.T) {
	p, _ := icc.Parse(simpleProfile(t))
	near := p.Tags["rTRC"]
	near = append(append([]byte{}, near[:12]...), near[12:]...)
	binary.BigEndian.PutUint32(near[12:], uint32(math.Round(2.398*65536)))
	for _, sig := range []string{"rTRC", "gTRC", "bTRC"} {
		p.Tags[sig] = near
	}
	c, ok := colourOf(p, false, stated{})
	if !ok || c.space != "Display P3" {
		t.Fatalf("read as %q", c.space)
	}
	if &c.out.toCode[0][0] != &srgb.toCode[0][0] || &c.in.toLinear[0][0] == &srgb.toLinear[0][0] {
		t.Error("not read by its own curve and encoded by the served one")
	}
	// What it is read by is not written by: no tables for that are made.
	if c.in.toCode[0] != nil {
		t.Error("encoding tables made for the curve it is read by")
	}
}

// A grey photo served as sRGB is made into grey renditions, of one
// component, the one at its own size as well as those made smaller, and
// the same grey; one with an RGB profile of another space applied (here
// Display P3) keeps three.
func TestGreyRenditionsAreGrey(t *testing.T) {
	dir := t.TempDir()
	for _, size := range [][2]int{{300, 200}, {4000, 100}} {
		grey := image.NewGray(image.Rect(0, 0, size[0], size[1]))
		for i := range grey.Pix {
			grey.Pix[i] = 90
		}
		r, err := Process(t.Context(), writeJPEG(t, dir, "g.jpg", grey, 0, nil))
		if err != nil {
			t.Fatal(err)
		}
		for _, rend := range r.Renditions {
			img, err := jpeg.Decode(bytes.NewReader(rend.JPEG))
			if err != nil {
				t.Fatal(err)
			}
			g, ok := img.(*image.Gray)
			if !ok {
				t.Errorf("%v, %d wide: a %T", size, rend.Width, img)
				continue
			}
			if v := g.GrayAt(g.Rect.Dx()/2, g.Rect.Dy()/2).Y; v < 88 || v > 92 {
				t.Errorf("%v, %d wide: grey 90 came out as %d", size, rend.Width, v)
			}
		}
	}
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	r, err := Process(t.Context(), writeJPEG(t, dir, "rgb.jpg", grey, 0, simpleProfile(t)))
	if err != nil {
		t.Fatal(err)
	}
	if img, _ := jpeg.Decode(bytes.NewReader(r.Renditions[0].JPEG)); img == nil || img.ColorModel() == color.GrayModel {
		t.Error("a grey photo in an RGB profile made grey, which the profile is not of")
	}
}

// A JPEG whose header Go reads, but whose coding it refuses only as it
// decodes (a DC coefficient past its range), is the system's to read too:
// sips is asked, on a Mac; elsewhere it is refused, saying why.
func TestAJPEGGoRefusesAsItDecodes(t *testing.T) {
	b := greyJPEG(8, 16, 16, func(bx, by int) int { return 100 }, true, false)
	if _, err := jpeg.DecodeConfig(bytes.NewReader(b)); err != nil {
		t.Fatalf("its header not read: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(b)); err == nil {
		t.Fatal("Go decodes it")
	}
	path := filepath.Join(t.TempDir(), "odd.jpg")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	runs := watchSips(t)
	_, err := Process(t.Context(), path)
	if !onMac {
		if err == nil || !strings.Contains(err.Error(), "only macOS's sips") {
			t.Errorf("refused saying otherwise: %v", err)
		}
		return
	}
	// Asked, and saying, as it cannot read it either, that it could not.
	if runs() == 0 || err == nil || !strings.Contains(err.Error(), "sips could not read it") {
		t.Errorf("sips not asked, or its failure not told: %v", err)
	}
}

// A photo tagged sRGB is read as one untagged is, by sRGB's own curve, not
// by its profile's way of writing it.
func TestSRGBTaggedIsReadAsSRGB(t *testing.T) {
	b, err := os.ReadFile("/System/Library/ColorSync/Profiles/sRGB Profile.icc")
	if err != nil {
		t.Skip("needs macOS's sRGB profile")
	}
	p, _ := icc.Parse(b)
	c, ok := colourOf(p, false, stated{})
	if !ok || c.in != srgb || c.key != nil {
		t.Error("an sRGB profile not read as sRGB")
	}
}

// rgbProfile is a simple RGB profile of these primaries (D50) and a curve
// tag for each channel, made here.
func rgbProfile(colorants [3][3]float64, trc [3][]byte) []byte {
	xyz := func(v [3]float64) []byte {
		b := append([]byte("XYZ "), 0, 0, 0, 0)
		for _, c := range v {
			b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(c*65536))))
		}
		return b
	}
	tags := []struct {
		sig  string
		data []byte
	}{
		{"wtpt", xyz([3]float64{0.9642, 1, 0.8249})},
		{"rXYZ", xyz(colorants[0])}, {"gXYZ", xyz(colorants[1])}, {"bXYZ", xyz(colorants[2])},
		{"rTRC", trc[0]}, {"gTRC", trc[1]}, {"bTRC", trc[2]},
	}
	header := make([]byte, 128)
	header[8] = 4
	copy(header[12:], "mntr")
	copy(header[16:], "RGB ")
	copy(header[20:], "XYZ ")
	copy(header[36:], "acsp")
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

// A grey JPEG with an RGB profile of sRGB's primaries but a curve of its
// own for each channel is tinted by them, as browsers show it: it is
// served as sRGB, no longer grey, its channels apart.
func TestAGreyTintedByItsProfileIsNotMadeGrey(t *testing.T) {
	profile := rgbProfile(icc.SRGBColorants, [3][]byte{paraOf(0, 2.6), paraOf(0, 1.6), paraOf(0, 3.0)})
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = 128
	}
	r, err := Process(t.Context(), writeJPEG(t, t.TempDir(), "tinted.jpg", grey, 0, profile))
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(r.Renditions[0].JPEG))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := img.(*image.Gray); ok {
		t.Fatal("made grey")
	}
	c := color.RGBAModel.Convert(img.At(20, 15)).(color.RGBA)
	if c.G < c.R+20 || c.G < c.B+20 {
		t.Errorf("tinted grey 128 came out as %v, want green the brightest, as its curves make it", c)
	}
}

// A photo Go cannot read for damage outside its image data -- a PNG one
// of whose chunks fails its CRC -- is the system's to make sense of, and
// sips reads it truly: on a Mac it is imported, the same photo as the
// undamaged; elsewhere it is refused, saying what Go found. Damage to its
// image data -- a JPEG cut short, or with a stray marker in its scan -- is
// no one's to read whole, sips filling what it cannot read with grey or
// black: refused, on every system.
func TestADamagedPhotoIsTheSystemsToRead(t *testing.T) {
	dir := t.TempDir()
	img := marked(400, 300)
	whole, err := os.ReadFile(writeJPEG(t, dir, "whole.jpg", img, 0, nil))
	if err != nil {
		t.Fatal(err)
	}
	sos := bytes.Index(whole, []byte{0xff, 0xda})
	at := sos + (len(whole)-sos)/2
	stray := append(append(append([]byte{}, whole[:at]...), 0xff, 0xd5), whole[at:]...)
	for name, b := range map[string][]byte{"cut short": whole[:len(whole)*2/3], "a stray marker": stray} {
		if _, err := Process(t.Context(), writeRaw(t, b)); err == nil || !strings.Contains(err.Error(), "image data is damaged") {
			t.Errorf("a JPEG %s: %v", name, err)
		}
	}
	plain, err := Process(t.Context(), writePNG(t, dir, "plain.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	png := writePNG(t, dir, "bad.png", img, 0)
	withChunk(t, png, "tEXt", []byte("Comment\x00hello"))
	b, err := os.ReadFile(png)
	if err != nil {
		t.Fatal(err)
	}
	b[8+25+8+4] ^= 1 // the tEXt chunk's data, after its CRC was made
	must(t, os.WriteFile(png, b, 0o644))
	runs := watchSips(t)
	r, err := Process(t.Context(), png)
	if !onMac {
		if err == nil || !strings.Contains(err.Error(), "only macOS's sips") || !strings.Contains(err.Error(), "cannot decode") {
			t.Errorf("refused saying otherwise: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("not read by sips: %v", err)
	}
	if runs() == 0 || r.PixelHash != plain.PixelHash {
		t.Errorf("not the same photo as the undamaged, or sips run %d times", runs())
	}
	// Its image data damaged, an IDAT failing its CRC: refused.
	idat := bytes.Index(b, []byte("IDAT"))
	b[idat+4+20] ^= 1
	if _, err := Process(t.Context(), writeRaw(t, b)); err == nil || !strings.Contains(err.Error(), "image data is damaged") {
		t.Errorf("a PNG whose IDAT fails its CRC: %v", err)
	}
}

// must fails the test on an error.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Whether a photo's own values are what its served profile describes: so
// for sRGB, a known space, and a grey of sRGB's curve; not for a curve of
// no known form, served as sRGB's, nor a grey of another curve, served as
// sRGB.
func TestAsStored(t *testing.T) {
	dir := t.TempDir()
	img := marked(64, 48)
	grey := image.NewGray(image.Rect(0, 0, 64, 48))
	for name, c := range map[string]struct {
		path string
		want bool
	}{
		"untagged":        {writePNG(t, dir, "u.png", img, 0), true},
		"Display P3":      {writePNGWithProfile(t, dir, "p3.png", img, simpleProfile(t)), true},
		"a gamma of 1.6":  {writePNGWithProfile(t, dir, "g.png", img, rgbProfile(icc.SRGBColorants, [3][]byte{paraOf(0, 1.6), paraOf(0, 1.6), paraOf(0, 1.6)})), false},
		"grey, sRGB's":    {writePNGWithProfile(t, dir, "gs.png", grey, greySRGB()), true},
		"grey, linear":    {writePNGWithProfile(t, dir, "gl.png", grey, greyProfile(256)), false},
		"P3, unknown TRC": {writePNGWithProfile(t, dir, "pu.png", img, rgbProfile([3][3]float64{{0.5151, 0.2412, -0.0011}, {0.2920, 0.6922, 0.0419}, {0.1571, 0.0666, 0.7841}}, [3][]byte{paraOf(0, 1.6), paraOf(0, 1.6), paraOf(0, 1.6)})), false},
	} {
		r, err := Process(t.Context(), c.path)
		if err != nil {
			t.Fatal(err)
		}
		if r.AsStored != c.want {
			t.Errorf("%s: as stored %v, want %v", name, r.AsStored, c.want)
		}
	}
}

// A photo sips decoded is not as stored, converted or not: its values are
// sips's, not its file's.
func TestThroughSipsIsNotAsStored(t *testing.T) {
	if !onMac {
		t.Skip("only macOS's sips decodes such a photo")
	}
	dir := t.TempDir()
	for name, path := range map[string]string{
		"a profile of lookup tables": writeJPEG(t, dir, "lut.jpg", marked(64, 48), 0, lutProfile(t)),
		"of 12 bits":                 writeRaw(t, twelveBitJPEG(48, 32, func(bx, by int) int { return 1000 + 300*bx })),
	} {
		r, err := Process(t.Context(), path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r.AsStored {
			t.Errorf("%s: as stored, though sips decoded it", name)
		}
	}
}

// A photo in primaries of no known space is served in BT.2020's, its light
// taken into them: so its pure red is BT.2020's red as near as that, at
// its own size and made smaller alike; and it is not as stored.
func TestUnknownPrimariesAreConverted(t *testing.T) {
	odd := [3][3]float64{{0.4543, 0.2419, 0.0149}, {0.3533, 0.6736, 0.0906}, {0.1566, 0.0845, 0.7196}} // Generic RGB's
	s := paraOf(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045)
	profile := rgbProfile(odd, [3][]byte{s, s, s})
	m := icc.Between(odd, func() [3][3]float64 {
		colorants, _, _ := icc.CICP(9, 13)
		return colorants
	}())
	var want [3]uint8
	for c := range 3 {
		want[c] = srgb.encode(c, float32(m[c][0]))
	}
	dir := t.TempDir()
	for _, size := range [][2]int{{300, 200}, {4000, 100}} {
		img := image.NewRGBA(image.Rect(0, 0, size[0], size[1]))
		for i := range img.Pix {
			img.Pix[i] = []uint8{255, 0, 0, 255}[i%4]
		}
		r, err := Process(t.Context(), writePNGWithProfile(t, dir, "odd.png", img, profile))
		if err != nil {
			t.Fatal(err)
		}
		if r.AsStored || r.Profile == nil {
			t.Fatalf("%v: as stored %v, profile %d bytes", size, r.AsStored, len(r.Profile))
		}
		p, _ := icc.Parse(r.Profile)
		served, _ := p.Colorants()
		bt2020, _, _ := icc.CICP(9, 13)
		if !icc.SamePrimaries(served, bt2020) {
			t.Errorf("%v: served in primaries %v", size, served)
		}
		for _, rend := range []Rendition{r.Renditions[0], r.Renditions[len(r.Renditions)-1]} {
			dec, err := jpeg.Decode(bytes.NewReader(rend.JPEG))
			if err != nil {
				t.Fatal(err)
			}
			c := color.RGBAModel.Convert(dec.At(rend.Width/2, rend.Height/2)).(color.RGBA)
			for i, v := range []uint8{c.R, c.G, c.B} {
				if d := int(v) - int(want[i]); d < -6 || d > 6 {
					t.Errorf("%v, %d wide: red came out as %v, want about %v", size, rend.Width, c, want)
					break
				}
			}
		}
	}
}

// A strip of 320 by 20000 pixels, 77 MB in linear light, is not held
// whole: its renditions fit the ladder's squares, and the widest, 61 by
// 3840, is made as it is read.
func TestAStripIsNotHeldInLinearLight(t *testing.T) {
	path := writeJPEG(t, t.TempDir(), "strip.jpg", marked(320, 20000), 0, nil)
	if _, err := Process(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r, err := Process(t.Context(), path)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if widest := r.Renditions[len(r.Renditions)-1]; widest.Width != 61 || widest.Height != 3840 {
		t.Errorf("widest %d by %d", widest.Width, widest.Height)
	}
	if got := (after.TotalAlloc - before.TotalAlloc) >> 20; got > 60 {
		t.Errorf("%d MiB allocated, as if it were held whole in linear light", got)
	}
}

// A grey photo's primaries mean nothing: a cHRM alone, or beside a gAMA,
// and a cICP of any primaries, leave it as its curve says -- read by Go,
// never sent to sips for them.
func TestAGreysPrimariesSayNothing(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = uint8(i)
	}
	var p3 []byte
	for _, v := range []uint32{31270, 32900, 68000, 32000, 26500, 69000, 15000, 6000} {
		p3 = binary.BigEndian.AppendUint32(p3, v)
	}
	gamma := binary.BigEndian.AppendUint32(nil, 45455)
	process := func(name string, chunks ...[2]any) *Result {
		t.Helper()
		path := writePNG(t, dir, name, grey, 0)
		for _, c := range chunks {
			withChunk(t, path, c[0].(string), c[1].([]byte))
		}
		r, err := Process(t.Context(), path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r
	}
	plain := process("plain.png", [2]any{"gAMA", gamma})
	for name, chunks := range map[string][][2]any{
		"cHRM alone":                     {{"cHRM", p3}},
		"cHRM beside gAMA":               {{"cHRM", p3}, {"gAMA", gamma}},
		"cICP of BT.470 M, sRGB's curve": {{"cICP", []byte{6, 13, 0, 1}}},
	} {
		if r := process(fmt.Sprintf("c%d.png", len(name)), chunks...); r.PixelHash != plain.PixelHash || !r.AsStored {
			t.Errorf("%s: read otherwise than the same grey without them", name)
		}
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}

// A tall photo costs memory in proportion to its renditions, with nothing
// held whole besides the frame each is made of: 3900 by 5000 pixels came
// to about 1630 MiB in all, written, with every step's intermediates held,
// and comes to about 570.
func TestATallPhotoHoldsNoIntermediates(t *testing.T) {
	path := writeJPEG(t, t.TempDir(), "tall.jpg", marked(3900, 5000), 0, nil)
	if _, err := Process(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := Process(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := (after.TotalAlloc - before.TotalAlloc) >> 20; got > 800 {
		t.Errorf("%d MiB allocated, as if each step's intermediates were held", got)
	}
}

// A rendition made smaller is that size of the photo, sharpened, to the
// byte: made of the next wider, as it is read, then resized and sharpened
// as it is encoded.
func TestARenditionMadeSmallerIsSharpened(t *testing.T) {
	path := writeJPEG(t, t.TempDir(), "p.jpg", marked(1000, 700), 0, nil)
	r, err := Process(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	// 320, 640, and the photo's own 1000: the 640 is made as it is read.
	if len(r.Renditions) != 3 || r.Renditions[1].Width != 640 {
		t.Fatalf("renditions %d wide", len(r.Renditions))
	}
	mid := r.Renditions[1]
	f, _, _, err := decode(t.Context(), img, reading{in: srgb, o: 1, w: mid.Width, h: mid.Height})
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := jpeg.Encode(&want, f.sharpenedImage(sharpness, srgb, false), &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mid.JPEG, want.Bytes()) {
		t.Error("the 640 rendition is not the photo at 640, sharpened")
	}
}

// A grey JPEG Go cannot decode, whose header past its frame header is
// damaged (a stray marker), is still known to be grey by that frame
// header, so that sips's RGB PNG of it is read as grey (throughSips).
func TestAGreyKnownByItsFrameHeader(t *testing.T) {
	b := twelveBitJPEG(48, 32, func(bx, by int) int { return 1000 + 300*bx })
	// A stray TEM marker after the frame header, which jpegseg refuses.
	sof := bytes.Index(b, []byte{0xff, 0xc1})
	n := int(b[sof+2])<<8 | int(b[sof+3])
	odd := append(append(append([]byte{}, b[:sof+2+n]...), 0xff, 0x01), b[sof+2+n:]...)
	if _, err := jpegseg.Segments(odd); err == nil {
		t.Fatal("the stray marker not refused")
	}
	if jpegComponents(odd) != 1 || jpegComponents(writtenJPEG(t, marked(16, 16))) != 3 {
		t.Error("grey not known by the frame header, or colour taken for it")
	}
}

// writtenJPEG is img as Go writes a JPEG of it.
func writtenJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestMain runs the tests as elsewhere than macOS, where sips is not, if
// SHOEBOX_TEST_OFF_MAC is 1: so that what is refused there, and why, is
// tested on a Mac too (the gates run it so).
func TestMain(m *testing.M) {
	if os.Getenv("SHOEBOX_TEST_OFF_MAC") == "1" {
		onMac = false
	}
	os.Exit(m.Run())
}

// cut is the file at path cut to two thirds of its bytes, written beside
// it.
func cut(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := path + ".cut" + filepath.Ext(path)
	must(t, os.WriteFile(out, b[:len(b)*2/3], 0o644))
	return out
}

// A photo sent to sips for its coding alone -- damaged -- whose colour Go
// reads from its own bytes is read in that colour, with sips's pixels: not
// in what sips writes of a colour it does not keep (an RGB profile on a
// grey JPEG, which it passes over; a grey profile ColorSync refuses, which
// it replaces; a cICP, which it does not write).
func TestThroughSipsAPhotoKeepsItsOwnColour(t *testing.T) {
	if !onMac {
		t.Skip("only macOS's sips decodes a damaged photo")
	}
	romm, err := os.ReadFile("/System/Library/ColorSync/Profiles/ROMM RGB.icc")
	if err != nil {
		t.Skip("needs macOS's ROMM RGB profile")
	}
	dir := t.TempDir()
	grey := func(v uint8) *image.Gray {
		g := image.NewGray(image.Rect(0, 0, 400, 300))
		for i := range g.Pix {
			g.Pix[i] = v
		}
		return g
	}
	top := func(r *Result) color.RGBA {
		img, err := jpeg.Decode(bytes.NewReader(r.Renditions[0].JPEG))
		if err != nil {
			t.Fatal(err)
		}
		return color.RGBAModel.Convert(img.At(img.Bounds().Dx()/2, 2)).(color.RGBA)
	}
	// A 12-bit grey JPEG in ROMM RGB, which Go cannot decode: its own
	// colour from its header, its values sips's, as an 8-bit grey JPEG in
	// ROMM RGB Go decodes comes out.
	want, err := Process(t.Context(), writeJPEG(t, dir, "romm8.jpg", grey(100), 0, romm))
	if err != nil {
		t.Fatal(err)
	}
	b12, err := jpegseg.WithICC(twelveBitJPEG(48, 32, func(bx, by int) int { return (100*4095 + 127) / 255 }), romm)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Process(t.Context(), writeRaw(t, b12))
	if err != nil {
		t.Fatalf("a 12-bit grey JPEG in ROMM RGB: %v", err)
	}
	if r.Space != "ROMM RGB" || r.Space != want.Space {
		t.Errorf("a 12-bit grey JPEG in ROMM RGB served in %q, as Go decodes one in %q", r.Space, want.Space)
	}
	if got, w := top(r), top(want); absDiff(got.R, w.R) > 3 {
		t.Errorf("a 12-bit grey JPEG in ROMM RGB came out as %v, as Go decodes one as %v", got, w)
	}
	// A PNG of a cICP of BT.2020, one of whose chunks fails its CRC.
	png := writePNG(t, dir, "bt2020.png", marked(400, 300), 0)
	withChunk(t, png, "tEXt", []byte("Comment\x00hello"))
	withChunk(t, png, "cICP", []byte{9, 1, 0, 1})
	b, err := os.ReadFile(png)
	if err != nil {
		t.Fatal(err)
	}
	text := bytes.Index(b, []byte("tEXt"))
	b[text+4] ^= 1 // its data, after its CRC was made
	must(t, os.WriteFile(png, b, 0o644))
	r, err = Process(t.Context(), png)
	if err != nil {
		t.Fatalf("a damaged BT.2020 PNG: %v", err)
	}
	if r.Space != "BT.2020" {
		t.Errorf("a damaged BT.2020 PNG served in %q", r.Space)
	}
	// Cut short, refused: sips would give it back black.
	whole := writePNG(t, dir, "bt2020w.png", marked(400, 300), 0)
	withChunk(t, whole, "cICP", []byte{9, 1, 0, 1})
	if _, err = Process(t.Context(), cut(t, whole)); err == nil || !strings.Contains(err.Error(), "cut short") {
		t.Errorf("a cut PNG: %v", err)
	}
}

// absDiff is how far apart a and b are.
func absDiff(a, b uint8) int {
	return max(int(a)-int(b), int(b)-int(a))
}

// A grey JPEG with an RGB profile, applied (as Chrome and Firefox apply
// it), is not as stored: macOS's own decoder passes the profile over, so
// its file would be shown otherwise than its renditions.
func TestAGreyInAnRGBProfileIsNotAsStored(t *testing.T) {
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	r, err := Process(t.Context(), writeJPEG(t, t.TempDir(), "g.jpg", grey, 0, simpleProfile(t)))
	if err != nil {
		t.Fatal(err)
	}
	if r.Space != "Display P3" || r.AsStored {
		t.Errorf("a grey JPEG in an RGB profile: %q, as stored %v", r.Space, r.AsStored)
	}
}

// A photo sips cannot write as it is -- a 12-bit grey JPEG of a grey
// profile ColorSync refuses -- it gives back black, every pixel, however
// it is converted: refused, not imported black.
func TestThroughSipsBlackIsRefused(t *testing.T) {
	if !onMac {
		t.Skip("only macOS's sips decodes a 12-bit JPEG")
	}
	b := twelveBitJPEG(48, 32, func(bx, by int) int { return 1000 + 300*bx })
	// A grey profile of version 0, which ColorSync reads as black.
	profile := greyProfile(256)
	profile[8] = 0
	var err error
	if b, err = jpegseg.WithICC(b, profile); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "g.jpg")
	must(t, os.WriteFile(path, b, 0o644))
	if _, err := Process(t.Context(), path); !errors.Is(err, errSipsBlack) {
		t.Errorf("not refused as black: %v", err)
	}
}

// An import cancelled while sips decodes says it was cancelled, not that
// sips was killed.
func TestCancelledInSipsIsCancelled(t *testing.T) {
	if !onMac {
		t.Skip("sips is run only on macOS")
	}
	dir := t.TempDir()
	slow := filepath.Join(dir, "sips")
	must(t, os.WriteFile(slow, []byte("#!/bin/sh\nsleep 10\n"), 0o755))
	old := sipsPath
	sipsPath = slow
	t.Cleanup(func() { sipsPath = old })
	heic := filepath.Join(dir, "p.heic")
	must(t, os.WriteFile(heic, heicHeader(), 0o644))
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := Process(ctx, heic); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled in sips: %v", err)
	}
}

// A PNG's cICP Go does not read is the system's only if it is of high
// dynamic range (PQ, HLG), which sips converts; any other -- limited
// range, BT.470's gamma of 2.8 -- sips passes over too, and is refused on
// every system alike.
func TestACICPNeitherReadsIsRefused(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	for name, c := range map[string][]byte{
		"limited range": {1, 13, 0, 0},
		"gamma 2.8":     {1, 5, 0, 1},
		"unspecified":   {2, 13, 0, 1},
	} {
		path := writePNG(t, dir, "c.png", marked(64, 48), 0)
		withChunk(t, path, "cICP", c)
		if _, err := Process(t.Context(), path); err == nil || !strings.Contains(err.Error(), "neither Shoebox nor the system reads") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
	if !cicpForSystem([4]byte{9, 16, 0, 1}, false) || !cicpForSystem([4]byte{12, 18, 0, 1}, false) || cicpForSystem([4]byte{2, 16, 0, 1}, false) {
		t.Error("PQ and HLG of known primaries not the system's, or of unknown ones")
	}
}

// A CMYK JPEG Go cannot decode has no colour of its own for sips to read
// its pixels in: the system converts it, as it converts one Go decodes.
func TestADamagedCMYKJPEGHasNoOwnColour(t *testing.T) {
	// Go writes no CMYK JPEG: one of its own, its frame header saying four
	// components (and so not one Go decodes, its header not as it says).
	data := writtenJPEG(t, marked(16, 16))
	sof := bytes.Index(data, []byte{0xff, 0xc0})
	data[sof+4+5] = 4
	if jpegComponents(data) != 4 {
		t.Fatalf("a CMYK JPEG of %d components", jpegComponents(data))
	}
	seen := false
	var own *colour
	sipsJobSeen = func(j sipsJob) { seen, own = true, j.own }
	t.Cleanup(func() { sipsJobSeen = nil })
	Process(t.Context(), writeRaw(t, data))
	if !seen || own != nil {
		t.Error("a CMYK JPEG Go cannot decode sent to sips with a colour of its own")
	}
}

// writeRaw writes bytes to a file of their own.
func writeRaw(t *testing.T, b []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "raw.jpg")
	must(t, os.WriteFile(path, b, 0o644))
	return path
}

// A file larger than the limit already is refused at once, unread.
func TestAFileTooLargeIsNotRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.jpg")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	must(t, f.Truncate(MaxBytes+1<<20))
	f.Close()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = readUpTo(path, MaxBytes, false)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("taken")
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("refusing it allocated %d bytes", got)
	}
}

// A PNG cut short is refused, on every system: sips gives one back black,
// every pixel of it, as if it were the photo.
func TestAPNGCutShortIsRefused(t *testing.T) {
	runs := watchSips(t)
	path := cut(t, writePNG(t, t.TempDir(), "p.png", marked(400, 300), 0))
	if _, err := Process(t.Context(), path); err == nil || !strings.Contains(err.Error(), "cut short") {
		t.Errorf("a cut PNG: %v", err)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}

// A HEIC cut short is refused, unread by sips, which gives one back
// black, every pixel of it, at its whole size; one whole is not.
func TestAHEICCutShortIsRefused(t *testing.T) {
	if !boxesWhole(heicHeader()) {
		t.Fatal("a whole HEIC header taken for cut short")
	}
	b := heicHeader()
	if boxesWhole(b[:len(b)-1]) {
		t.Error("a HEIC header cut short taken for whole")
	}
	if !onMac {
		return
	}
	dir := t.TempDir()
	src := writePNG(t, dir, "src.png", marked(800, 600), 0)
	heic := filepath.Join(dir, "p.heic")
	if out, err := exec.Command("/usr/bin/sips", "-s", "format", "heic", src, "--out", heic).CombinedOutput(); err != nil {
		t.Skipf("sips cannot write HEIC here: %v\n%s", err, out)
	}
	runs := watchSips(t)
	if _, err := Process(t.Context(), cut(t, heic)); err == nil || !strings.Contains(err.Error(), "cut short") {
		t.Errorf("a HEIC cut short: %v", err)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}

// heicHeader is a HEIC's ftyp box and an empty meta box, whole.
func heicHeader() []byte {
	b := []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic")
	return append(b, "\x00\x00\x00\x0cmeta\x00\x00\x00\x00"...)
}

// Off macOS, a HEIC is refused, saying only sips reads it, and sips is
// not run.
func TestAHEICOffMacIsRefused(t *testing.T) {
	if onMac {
		t.Skip("on macOS, sips reads a HEIC")
	}
	path := filepath.Join(t.TempDir(), "p.heic")
	must(t, os.WriteFile(path, heicHeader(), 0o644))
	if _, err := Process(t.Context(), path); err == nil || !strings.Contains(err.Error(), "a HEIC, which only macOS's sips reads") {
		t.Errorf("a HEIC off macOS: %v", err)
	}
}

// An ftyp box claiming to be of most of a file costs nothing to look at:
// no ftyp is more than a few brands.
func TestAHugeFtypIsNoHEIC(t *testing.T) {
	b := make([]byte, 16<<20)
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	copy(b[4:], "ftypmif1")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := kind(b)
	runtime.ReadMemStats(&after)
	if got != "" || after.TotalAlloc-before.TotalAlloc > 1<<20 {
		t.Errorf("a huge ftyp: %q, %d bytes allocated", got, after.TotalAlloc-before.TotalAlloc)
	}
	// Even of HEIC's brand: past maxFtyp, it is no ftyp a HEIC has.
	copy(b[4:], "ftypheic")
	binary.BigEndian.PutUint32(b, maxFtyp+4)
	if got := kind(b); got != "" {
		t.Errorf("an ftyp of %d bytes taken for a %s", maxFtyp+4, got)
	}
}

// A PNG of too few pixels, its chunks whole and every CRC passing, and a
// damaged PNG of a cICP neither Go nor the system reads, are refused on
// every system: sips would fill the one with black, and pass the other's
// cICP over.
func TestADamagedPNGIsRefusedAsItWouldBeWhole(t *testing.T) {
	runs := watchSips(t)
	full, err := os.ReadFile(writePNG(t, t.TempDir(), "p.png", marked(400, 300), 0))
	if err != nil {
		t.Fatal(err)
	}
	// IHDR, then an IDAT of an empty zlib stream, then IEND.
	var z bytes.Buffer
	zlib.NewWriter(&z).Close()
	chunk := func(typ string, d []byte) []byte {
		c := binary.BigEndian.AppendUint32(nil, uint32(len(d)))
		c = append(append(c, typ...), d...)
		return binary.BigEndian.AppendUint32(c, crc32.Update(crc32.ChecksumIEEE([]byte(typ)), crc32.IEEETable, d))
	}
	few := append(append(append([]byte{}, full[:8+25]...), chunk("IDAT", z.Bytes())...), chunk("IEND", nil)...)
	if _, err := Process(t.Context(), writeRaw(t, few)); err == nil || !strings.Contains(err.Error(), "image data is damaged") {
		t.Errorf("a PNG of too few pixels: %v", err)
	}
	// Its eXIf failing its CRC, which Read checks, so the photo is taken
	// for damaged before its cICP is looked at.
	limited := writePNG(t, t.TempDir(), "l.png", marked(400, 300), 1)
	withChunk(t, limited, "cICP", []byte{1, 13, 0, 0})
	b, err := os.ReadFile(limited)
	if err != nil {
		t.Fatal(err)
	}
	b[bytes.Index(b, []byte("eXIf"))+4] ^= 1
	if _, err := Process(t.Context(), writeRaw(t, b)); err == nil || !strings.Contains(err.Error(), "neither Shoebox nor the system reads") {
		t.Errorf("a damaged PNG of a limited-range cICP: %v", err)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}

// A photo whose file lacks only its end -- a JPEG its EOI, a PNG its IEND
// -- has every pixel there, and is taken, the same photo as the whole; a
// HEIC with a few bytes past its last box is too.
func TestAPhotoLackingOnlyItsEndIsTaken(t *testing.T) {
	dir := t.TempDir()
	img := marked(400, 300)
	for name, path := range map[string]string{"JPEG": writeJPEG(t, dir, "w.jpg", img, 0, nil), "PNG": writePNG(t, dir, "w.png", img, 0)} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		end := 2 // FF D9
		if name == "PNG" {
			end = 12 // IEND
		}
		whole, err1 := Process(t.Context(), path)
		r, err2 := Process(t.Context(), writeRaw(t, b[:len(b)-end]))
		if err1 != nil || err2 != nil {
			t.Fatalf("a %s lacking only its end: %v, %v", name, err1, err2)
		}
		if r.PixelHash != whole.PixelHash {
			t.Errorf("a %s lacking only its end, another photo than the whole", name)
		}
	}
	if !boxesWhole(append(heicHeader(), 0, 0, 0, 1)) {
		t.Error("a HEIC with four bytes past its last box taken for cut short")
	}
	if !onMac {
		return
	}
	src := writePNG(t, dir, "src.png", img, 0)
	heic := filepath.Join(dir, "p.heic")
	if out, err := exec.Command("/usr/bin/sips", "-s", "format", "heic", src, "--out", heic).CombinedOutput(); err != nil {
		t.Skipf("sips cannot write HEIC here: %v\n%s", err, out)
	}
	b, err := os.ReadFile(heic)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Process(t.Context(), writeRaw(t, append(b, 0, 0, 0, 1))); err != nil {
		t.Errorf("a HEIC with four bytes past its last box: %v", err)
	}
}

// A damaged PNG's colour chunks are each judged on their own: a whole
// cICP neither Go nor the system reads is refused, whatever other colour
// chunk fails its CRC; a whole profile stands, a gAMA beside it failing
// its CRC, and the photo is read in it.
func TestADamagedColourChunkIsPassedOver(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	badGamma := func(path string) []byte {
		withChunk(t, path, "gAMA", []byte{0, 0, 0xb1, 0x8f})
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		b[bytes.Index(b, []byte("gAMA"))+4] ^= 1
		return b
	}
	limited := writePNG(t, dir, "l.png", marked(64, 48), 0)
	withChunk(t, limited, "cICP", []byte{1, 13, 0, 0})
	if _, err := Process(t.Context(), writeRaw(t, badGamma(limited))); err == nil || !strings.Contains(err.Error(), "neither Shoebox nor the system reads") {
		t.Errorf("a limited-range cICP beside a damaged gAMA: %v", err)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
	// A whole cICP Go reads stands beside a damaged gAMA, as it comes
	// before it; a damaged gAMA alone, which would have spoken, does not.
	bt2020 := writePNG(t, dir, "b.png", marked(64, 48), 0)
	withChunk(t, bt2020, "cICP", []byte{9, 1, 0, 1})
	if f, failed, ok := pngchunk.ReadColour(badGamma(bt2020)); !ok || !colourStands(f, failed, false) {
		t.Error("a whole cICP, beside a damaged gAMA, not taken to stand")
	}
	if f, failed, ok := pngchunk.ReadColour(badGamma(writePNG(t, dir, "p.png", marked(64, 48), 0))); !ok || colourStands(f, failed, false) {
		t.Error("a damaged gAMA, alone, taken to say nothing")
	}
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range grey.Pix {
		grey.Pix[i] = uint8(i)
	}
	whole, err := Process(t.Context(), writePNGWithProfile(t, dir, "g.png", grey, greyProfile(256)))
	if err != nil {
		t.Fatal(err)
	}
	b := badGamma(writePNGWithProfile(t, dir, "gb.png", grey, greyProfile(256)))
	f, failed, ok := pngchunk.ReadColour(b)
	if !ok || !colourStands(f, failed, true) {
		t.Fatal("a whole profile, beside a damaged gAMA, not taken to stand")
	}
	if !onMac {
		return
	}
	r, err := Process(t.Context(), writeRaw(t, b))
	if err != nil {
		t.Fatal(err)
	}
	if r.PixelHash != whole.PixelHash {
		t.Error("a grey of a linear profile, beside a damaged gAMA, read otherwise than it is")
	}
}

// withCRC gives the chunk of a PNG at at (its length's first byte) the
// CRC of what it now holds.
func withCRC(b []byte, at int) {
	n := int(binary.BigEndian.Uint32(b[at:]))
	binary.BigEndian.PutUint32(b[at+8+n:], crc32.ChecksumIEEE(b[at+4:at+8+n]))
}

// A photo whose image data is damaged is refused whatever is to be done
// with its colour, before sips is asked to make sense of that: sips fills
// what it cannot read with grey or black, and says nothing. Of a PNG
// damaged outside its image too, its image is decoded on its own: its
// zlib stream, not only its CRCs.
func TestDamagedImageDataIsRefusedWhateverItsColour(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	img := marked(400, 300)
	refused := func(what string, b []byte) {
		t.Helper()
		if _, err := Process(t.Context(), writeRaw(t, b)); err == nil || !strings.Contains(err.Error(), "image data is damaged") {
			t.Errorf("%s: %v", what, err)
		}
	}
	read := func(path string) []byte {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := read(writeJPEG(t, dir, "lut.jpg", img, 0, lutProfile(t)))
	refused("a JPEG of a lookup-table profile, cut short", b[:len(b)*2/3])
	idat := func(b []byte) int { return bytes.Index(b, []byte("IDAT")) - 4 }
	b = read(writePNGWithProfile(t, dir, "lut.png", img, lutProfile(t)))
	b[idat(b)+8+40] ^= 1
	refused("a PNG of a lookup-table profile, its IDAT failing its CRC", b)
	hdr := writePNG(t, dir, "hdr.png", img, 0)
	withChunk(t, hdr, "cICP", []byte{9, 16, 0, 1})
	b = read(hdr)
	b[idat(b)+8+40] ^= 1
	refused("a PNG of a PQ cICP, its IDAT failing its CRC", b)
	// Its eXIf failing its CRC, and its IDAT: of its CRC, then of what it
	// holds, its CRC made again.
	b = read(writePNG(t, dir, "exif.png", img, 1))
	b[bytes.Index(b, []byte("eXIf"))+4] ^= 1
	b[idat(b)+8+40] ^= 1
	refused("a PNG of a damaged eXIf, its IDAT failing its CRC", b)
	at := idat(b)
	clear(b[at+8+20 : at+8+220])
	withCRC(b, at)
	refused("a PNG of a damaged eXIf, its IDAT not as zlib makes it", b)
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}

// A JPEG of more than one scan lacking its end-of-image marker is
// refused: Go takes its end after any scan, so what is missing of it
// cannot be told from what is not. One of one scan is taken (as in
// TestAPhotoLackingOnlyItsEndIsTaken).
func TestAJPEGOfScansLackingItsEndIsRefused(t *testing.T) {
	p := greyJPEG(8, 16, 16, func(bx, by int) int { return 60 + 100*bx }, false, true)
	whole, err := Process(t.Context(), writeRaw(t, p))
	if err != nil {
		t.Fatalf("a progressive JPEG of its DC scan alone, whole: %v", err)
	}
	if _, err := Process(t.Context(), writeRaw(t, p[:len(p)-2])); err == nil || !strings.Contains(err.Error(), "image data is damaged") {
		t.Errorf("a progressive JPEG lacking its end: %v", err)
	}
	s := greyJPEG(8, 16, 16, func(bx, by int) int { return 60 + 100*bx }, false, false)
	if r, err := Process(t.Context(), writeRaw(t, s[:len(s)-2])); err != nil || r.PixelHash != whole.PixelHash {
		t.Errorf("a sequential JPEG of the same, lacking its end: %v", err)
	}
	c := writtenJPEG(t, marked(16, 16))
	if !oneScan(c) {
		t.Error("a baseline JPEG of one scan not taken for one")
	}
	sos := bytes.Index(c, []byte{0xff, 0xda})
	c[sos+4] = 1 // of one of its three components
	if oneScan(c) {
		t.Error("a first scan of one of three components taken for all of them")
	}
	if oneScan(p) {
		t.Error("a progressive JPEG taken for one of one scan")
	}
}

// A JPEG Go cannot decode is refused if it has no end-of-image marker
// past its header -- cut short, which sips would fill in -- though an
// EXIF thumbnail in its header has one of its own; sips is not asked.
func TestAJPEGGoCannotDecodeCutShortIsRefused(t *testing.T) {
	runs := watchSips(t)
	twelve := twelveBitJPEG(48, 32, func(bx, by int) int { return 1000 + 300*bx })
	past := greyJPEG(8, 16, 16, func(bx, by int) int { return 100 }, true, false)
	thumb := []byte("\xff\xe1\x00\x12Exif\x00\x00\xff\xd8\xff\xda\x00\x02\x00\x00\xff\xd9")
	withThumb := append(append(append([]byte{}, twelve[:2]...), thumb...), twelve[2:]...)
	for what, b := range map[string][]byte{
		"of 12 bits, lacking its end":                twelve[:len(twelve)-2],
		"of 12 bits, cut short":                      twelve[:len(twelve)*2/3],
		"of 12 bits and a thumbnail, cut short":      withThumb[:len(withThumb)-2],
		"of a coefficient past its range, cut short": past[:len(past)-2],
	} {
		if _, err := Process(t.Context(), writeRaw(t, b)); err == nil || !strings.Contains(err.Error(), "cut short") {
			t.Errorf("a JPEG %s: %v", what, err)
		}
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
	if endsWhole(withThumb) != nil {
		t.Error("a whole JPEG of a thumbnail taken for cut short")
	}
}

// A HEIF image sequence, its images in its moov and no meta of the file's
// own, is whole; its moov cut short is not, with a meta before it or not.
func TestAHEIFSequenceIsWhole(t *testing.T) {
	b := []byte("\x00\x00\x00\x14ftypmsf1\x00\x00\x00\x00hevc")
	if kind(b) != "heic" {
		t.Fatalf("a HEIF sequence's ftyp taken for %q", kind(b))
	}
	moov := []byte("\x00\x00\x00\x10moov\x00\x00\x00\x08mvhd")
	mdat := []byte("\x00\x00\x00\x0cmdat\x01\x02\x03\x04")
	seq := slices.Concat(b, moov, mdat)
	if !boxesWhole(seq) {
		t.Error("a whole HEIF sequence taken for cut short")
	}
	// Of images and a sequence of them both, its moov cut short after its
	// meta: cut short still.
	meta := []byte("\x00\x00\x00\x0cmeta\x00\x00\x00\x00")
	for _, cut := range [][]byte{slices.Concat(b, moov[:12]), slices.Concat(b, meta, moov[:12])} {
		if boxesWhole(cut) {
			t.Errorf("a HEIF sequence, its moov cut short, taken for whole (% x)", cut[len(b):])
		}
	}
}

// Asking whether sips gave back nothing but black stops when cancelled.
func TestAllBlackStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := allBlack(ctx, image.NewGray(image.Rect(0, 0, 8, 8))); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if black, err := allBlack(t.Context(), image.NewGray(image.Rect(0, 0, 8, 8))); err != nil || !black {
		t.Errorf("black: %v, %v", black, err)
	}
}

// A PNG lacking only its IEND is given one where its file was read into,
// not copied: a large file is not held twice.
func TestAPNGIsGivenItsIENDInPlace(t *testing.T) {
	path := writePNG(t, t.TempDir(), "p.png", marked(40, 30), 0)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	must(t, os.WriteFile(path, b[:len(b)-12], 0o644))
	b, err = readUpTo(path, MaxBytes, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, endless := withIEND(b); !endless || len(got) != len(b)+12 || &got[0] != &b[0] {
		t.Error("given its IEND in a copy")
	}
}

// A damaged PNG, sent to sips, is held to the limits of its size before
// its image is decoded: a small file claiming to be of a great many
// pixels is refused at once, unallocated for.
func TestADamagedPNGIsHeldToItsSizeFirst(t *testing.T) {
	runs := watchSips(t)
	chunk := func(typ string, d []byte) []byte {
		c := binary.BigEndian.AppendUint32(nil, uint32(len(d)))
		c = append(append(c, typ...), d...)
		return binary.BigEndian.AppendUint32(c, crc32.Update(crc32.ChecksumIEEE([]byte(typ)), crc32.IEEETable, d))
	}
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 20000), 20000)
	ihdr = append(ihdr, 8, 0, 0, 0, 0) // grey, 8 bits
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	w.Write(make([]byte, 1000))
	w.Close()
	bad := chunk("tEXt", []byte("a\x00b"))
	bad[len(bad)-1] ^= 1
	b := slices.Concat([]byte("\x89PNG\r\n\x1a\n"), bad, chunk("IHDR", ihdr), chunk("IDAT", z.Bytes()), chunk("IEND", nil))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Process(t.Context(), writeRaw(t, b))
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "a photo may be") {
		t.Errorf("a damaged PNG of 20000 by 20000 pixels: %v", err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 16<<20 {
		t.Errorf("refusing it allocated %d bytes", got)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}

// A PNG whose IDATs have another chunk between them is refused: sips
// stops at it, and fills the rows after with black.
func TestAPNGOfIDATsApartIsRefused(t *testing.T) {
	runs := watchSips(t)
	b, err := os.ReadFile(writePNG(t, t.TempDir(), "p.png", marked(400, 300), 0))
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(b, []byte("IDAT")) - 4
	n := int(binary.BigEndian.Uint32(b[at:]))
	data := b[at+8 : at+8+n]
	idat := func(d []byte) []byte {
		c := binary.BigEndian.AppendUint32(nil, uint32(len(d)))
		c = append(append(c, "IDAT"...), d...)
		return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
	}
	text := []byte("\x00\x00\x00\x03tEXta\x00b")
	text = binary.BigEndian.AppendUint32(text, crc32.ChecksumIEEE(text[4:]))
	split := slices.Concat(b[:at], idat(data[:n/2]), text, idat(data[n/2:]), b[at+12+n:])
	if _, err := Process(t.Context(), writeRaw(t, split)); err == nil || !strings.Contains(err.Error(), "image data is damaged") {
		t.Errorf("a PNG of IDATs apart: %v", err)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}

// A damaged PNG's whole sRGB chunk stands beside a gAMA failing its CRC,
// as it comes before it; a gAMA beside an sRGB failing its CRC does not,
// nor an sRGB beside a profile failing its, which comes before it.
func TestAWholeSRGBStandsBesideADamagedGAMA(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		broken string
		stands bool
	}{{"gAMA", true}, {"sRGB", false}, {"iCCP", false}} {
		path := writePNG(t, dir, c.broken+".png", marked(64, 48), 0)
		if c.broken == "iCCP" {
			path = writePNGWithProfile(t, dir, c.broken+".png", marked(64, 48), simpleProfile(t))
		}
		withChunk(t, path, "gAMA", []byte{0, 0, 0xb1, 0x8f})
		withChunk(t, path, "sRGB", []byte{0})
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		b[bytes.Index(b, []byte(c.broken))+4] ^= 1
		f, failed, ok := pngchunk.ReadColour(b)
		if !ok || colourStands(f, failed, false) != c.stands {
			t.Errorf("%s failing its CRC: stands %v, not %v", c.broken, !c.stands, c.stands)
		}
	}
}

// A damaged PNG whose image is whole, with an empty IDAT after another
// chunk -- which Go's decoder and sips pass over -- is whole; its image
// is checked without being decoded, a row of it held; and one cut short
// is refused as cut short.
func TestADamagedPNGsImageIsCheckedAsItIs(t *testing.T) {
	chunk := func(typ string, d []byte) []byte {
		c := binary.BigEndian.AppendUint32(nil, uint32(len(d)))
		c = append(append(c, typ...), d...)
		return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
	}
	bad := chunk("tEXt", []byte("a\x00b"))
	bad[len(bad)-1] ^= 1
	dir := t.TempDir()
	img := marked(400, 300)
	b, err := os.ReadFile(writePNG(t, dir, "p.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	iend := len(b) - 12
	trailing := slices.Concat(b[:8+25], bad, b[8+25:iend], chunk("tEXt", []byte("a\x00b")), chunk("IDAT", nil), b[iend:])
	if err := imageWhole(trailing, false); err != nil {
		t.Errorf("an empty IDAT after another chunk: %v", err)
	}
	if err := imageWhole(slices.Concat(b[:8], bad, b[8:len(b)/2]), false); err == nil || !strings.HasPrefix(err.Error(), "a PNG cut short") {
		t.Errorf("a damaged PNG cut short: %v", err)
	}
	// 2000 by 2000 RGB, of 12 MB decoded: checked in far less.
	big := image.NewNRGBA(image.Rect(0, 0, 2000, 2000))
	for i := range big.Pix {
		big.Pix[i] = 255
	}
	var buf bytes.Buffer
	must(t, png.Encode(&buf, big))
	large := slices.Concat(buf.Bytes()[:8], bad, buf.Bytes()[8:])
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err = imageWhole(large, false)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("checking a damaged PNG of 2000 by 2000 allocated %d bytes", got)
	}
	if !onMac {
		return
	}
	whole, err := Process(t.Context(), writePNG(t, dir, "w.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	if r, err := Process(t.Context(), writeRaw(t, trailing)); err != nil || r.PixelHash != whole.PixelHash {
		t.Errorf("a damaged PNG of an empty IDAT after another chunk: %v", err)
	}
}

// A grey PNG's cHRM says nothing of it, failing its CRC or not: its whole
// gAMA stands beside it.
func TestAGreysDamagedCHRMSaysNothing(t *testing.T) {
	grey := image.NewGray(image.Rect(0, 0, 40, 30))
	path := writePNG(t, t.TempDir(), "g.png", grey, 0)
	withChunk(t, path, "gAMA", []byte{0, 1, 0x86, 0xa0})
	withChunk(t, path, "cHRM", make([]byte, 32))
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[bytes.Index(b, []byte("cHRM"))+4] ^= 1
	f, failed, ok := pngchunk.ReadColour(b)
	if !ok || !colourStands(f, failed, true) || colourStands(f, failed, false) {
		t.Errorf("a damaged cHRM: stands %v of grey, %v of colour", colourStands(f, failed, true), colourStands(f, failed, false))
	}
}

// A PNG with a chunk before its IHDR, which Go's decoder passes over, is
// of the colour type its IHDR says, not the byte where an IHDR would have
// it: a colour photo is not taken for grey.
func TestAChunkBeforeTheIHDRSaysNothingOfGrey(t *testing.T) {
	b, err := os.ReadFile(writePNG(t, t.TempDir(), "p.png", marked(64, 48), 0))
	if err != nil {
		t.Fatal(err)
	}
	text := []byte("\x00\x00\x00\x11tEXtCopyright\x00someone")
	text = binary.BigEndian.AppendUint32(text, crc32.ChecksumIEEE(text[4:]))
	whole, err := Process(t.Context(), writeRaw(t, b))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Process(t.Context(), writeRaw(t, slices.Concat(b[:8], text, b[8:])))
	if err != nil {
		t.Fatal(err)
	}
	if r.PixelHash != whole.PixelHash {
		t.Error("a colour PNG with a tEXt before its IHDR read otherwise than without it")
	}
	// Its red corner red still, in its widest rendition.
	if !redAt(t, r.Renditions[len(r.Renditions)-1], 0.02, 0.02) {
		t.Error("a colour PNG with a tEXt before its IHDR made grey")
	}
}

// A PNG of two IDATs one after the other, cut short after the first --
// its chunks whole, its IEND missing -- is refused as cut short; whole,
// it is taken.
func TestAPNGCutBetweenIDATsIsCutShort(t *testing.T) {
	b, err := os.ReadFile(writePNG(t, t.TempDir(), "p.png", marked(400, 300), 0))
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(b, []byte("IDAT")) - 4
	n := int(binary.BigEndian.Uint32(b[at:]))
	data := b[at+8 : at+8+n]
	idat := func(d []byte) []byte {
		c := binary.BigEndian.AppendUint32(nil, uint32(len(d)))
		c = append(append(c, "IDAT"...), d...)
		return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
	}
	two := slices.Concat(b[:at], idat(data[:n/2]), idat(data[n/2:]), b[at+12+n:])
	if _, err := Process(t.Context(), writeRaw(t, two)); err != nil {
		t.Fatalf("a PNG of two IDATs, whole: %v", err)
	}
	cut := slices.Concat(b[:at], idat(data[:n/2]))
	if _, err := Process(t.Context(), writeRaw(t, cut)); err == nil || !strings.Contains(err.Error(), ": a PNG cut short") {
		t.Errorf("a PNG cut between its IDATs: %v", err)
	}
	// Lacking its IEND, its IDAT failing its CRC: damaged, not cut short.
	crc := slices.Concat(b[:at], idat(data))
	crc[len(crc)-1] ^= 1
	if _, err := Process(t.Context(), writeRaw(t, crc)); err == nil || !strings.Contains(err.Error(), "image data is damaged") {
		t.Errorf("a PNG lacking its IEND, its IDAT failing its CRC: %v", err)
	}
}

// A damaged PNG whose image is whole is taken whatever follows its image
// data -- a chunk cut short, or of a length past what any chunk may be --
// as sips reads past it; one of a second IHDR is refused, as sips does
// not; and one with a chunk before its IHDR, which sips does not read, is
// refused saying so, sips not asked.
func TestWhatFollowsAPNGsImage(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	img := marked(64, 48)
	b, err := os.ReadFile(writePNG(t, dir, "p.png", img, 0))
	if err != nil {
		t.Fatal(err)
	}
	chunk := func(typ string, d []byte) []byte {
		c := binary.BigEndian.AppendUint32(nil, uint32(len(d)))
		c = append(append(c, typ...), d...)
		return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
	}
	bad := chunk("tEXt", []byte("a\x00b"))
	bad[len(bad)-1] ^= 1
	iend := len(b) - 12
	damaged := slices.Concat(b[:8+25], bad, b[8+25:iend])
	long := chunk("tEXt", []byte("a\x00b"))
	long[0] |= 0x80
	for what, f := range map[string][]byte{
		"a chunk cut short":            slices.Concat(damaged, chunk("tEXt", []byte("a\x00b"))[:9]),
		"a chunk of too long a length": slices.Concat(damaged, long, b[iend:]),
	} {
		if err := imageWhole(f, false); err != nil {
			t.Errorf("a damaged PNG, its image whole, after it %s: %v", what, err)
		}
	}
	second := slices.Concat(damaged, b[8:8+25], b[iend:])
	if _, err := Process(t.Context(), writeRaw(t, second)); err == nil || !strings.Contains(err.Error(), "a PNG of a second IHDR") {
		t.Errorf("a damaged PNG of a second IHDR: %v", err)
	}
	before := slices.Concat(b[:8], chunk("tEXt", []byte("a\x00b")), damaged[8:], b[iend:])
	if _, err := Process(t.Context(), writeRaw(t, before)); err == nil || !strings.Contains(err.Error(), "a chunk before its IHDR") {
		t.Errorf("a damaged PNG with a chunk before its IHDR: %v", err)
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
	if !onMac {
		return
	}
	whole, err := Process(t.Context(), writeRaw(t, b))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Process(t.Context(), writeRaw(t, slices.Concat(damaged, chunk("tEXt", []byte("a\x00b"))[:9])))
	if err != nil || r.PixelHash != whole.PixelHash {
		t.Errorf("a damaged PNG, its image whole, a chunk after it cut short: %v", err)
	}
}

// A grey PNG with a chunk before its IHDR is grey still, whatever byte
// stands where an IHDR's colour type would.
func TestAGreyWithAChunkBeforeItsIHDRIsGrey(t *testing.T) {
	grey := image.NewGray(image.Rect(0, 0, 64, 48))
	for i := range grey.Pix {
		grey.Pix[i] = uint8(i)
	}
	b, err := os.ReadFile(writePNG(t, t.TempDir(), "g.png", grey, 0))
	if err != nil {
		t.Fatal(err)
	}
	text := []byte("\x00\x00\x00\x0dtEXtComment\x00hello")
	text = binary.BigEndian.AppendUint32(text, crc32.ChecksumIEEE(text[4:]))
	before := slices.Concat(b[:8], text, b[8:])
	if before[25] == 0 || before[25] == 4 {
		t.Fatalf("byte 25 is %d, which says grey", before[25])
	}
	r, err := Process(t.Context(), writeRaw(t, before))
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(r.Renditions[0].JPEG))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := img.(*image.Gray); !ok {
		t.Errorf("a grey PNG with a chunk before its IHDR made a %T", img)
	}
}

// A JPEG whose profile's colorants make no space -- none at all -- is
// read as sRGB, the profile passed over as browsers pass it over: not
// black, and not the system's to read.
func TestAProfileOfNoSpaceIsPassedOver(t *testing.T) {
	runs := watchSips(t)
	dir := t.TempDir()
	img := marked(64, 48)
	trc := paraOf(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045)
	plain, err := Process(t.Context(), writeJPEG(t, dir, "plain.jpg", img, 0, nil))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Process(t.Context(), writeJPEG(t, dir, "none.jpg", img, 0, rgbProfile([3][3]float64{}, [3][]byte{trc, trc, trc})))
	if err != nil {
		t.Fatal(err)
	}
	if r.PixelHash != plain.PixelHash || r.Profile != nil || !redAt(t, r.Renditions[0], 0.02, 0.02) {
		t.Error("a profile of no space not passed over")
	}
	if n := runs(); n != 0 {
		t.Errorf("sips run %d times", n)
	}
}
