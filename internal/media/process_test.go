package media

import (
	"bytes"
	"encoding/binary"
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
	"syscall"
	"testing"
	"time"

	"github.com/wisborg/shoebox/internal/icc"
	"github.com/wisborg/shoebox/internal/jpegseg"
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
	data := b.Bytes()
	if o != 0 {
		chunk := func(typ string, d []byte) []byte {
			c := binary.BigEndian.AppendUint32(nil, uint32(len(d)))
			c = append(append(c, typ...), d...)
			return binary.BigEndian.AppendUint32(c, crc32.Update(crc32.ChecksumIEEE([]byte(typ)), crc32.IEEETable, d))
		}
		at := 8 + 12 + 13
		data = append(append(append([]byte{}, data[:at]...), chunk("eXIf", exifWith(o))...), data[at:]...)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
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
	b, _ := os.ReadFile(path)
	sos := bytes.Index(b, []byte{0xff, 0xda})
	b = append(append(append([]byte{}, b[:sos]...), 0, 0), b[sos:]...)
	os.WriteFile(path, b, 0o644)
	if _, err := Process(t.Context(), path); err != nil {
		t.Error(err)
	}
}

func TestProcessRefusesWhatIsNotAFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no FIFOs")
	}
	fifo := filepath.Join(t.TempDir(), "photo.jpg")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { _, err := Process(t.Context(), fifo); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO taken")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a FIFO read, and waited on")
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

// On a Mac: a JPEG whose profile is not simple (ROMM RGB) is converted by
// sips to Display P3, which its renditions then carry.
func TestProcessConvertsAProfileThatIsNotSimple(t *testing.T) {
	romm, err := os.ReadFile("/System/Library/ColorSync/Profiles/ROMM RGB.icc")
	if err != nil || runtime.GOOS != "darwin" {
		t.Skip("needs macOS, its sips and its ROMM RGB profile")
	}
	// Named as a sips option would be, and given relatively, as an
	// import of "." gives names: still the photo's name, to sips.
	dir := t.TempDir()
	writeJPEG(t, dir, "-x.jpg", marked(400, 300), 0, romm)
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
		t.Errorf("the renditions carry %q in place of ROMM RGB", r.Space)
	}
	if !redAt(t, r.Renditions[len(r.Renditions)-1], 0.03, 0.03) {
		t.Error("the marked corner is lost")
	}
}
