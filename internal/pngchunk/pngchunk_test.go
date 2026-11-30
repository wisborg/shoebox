package pngchunk

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"runtime"
	"slices"
	"testing"
)

// encoded is a small PNG as Go's encoder writes one.
func encoded(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// chunk makes a chunk of the given type and data, CRC and all.
func chunk(typ string, data []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	b = append(b, typ...)
	b = append(b, data...)
	return binary.BigEndian.AppendUint32(b, crc32.Update(crc32.ChecksumIEEE([]byte(typ)), crc32.IEEETable, data))
}

// with puts chunks after IHDR, as iCCP and eXIf come.
func with(p []byte, chunks ...[]byte) []byte {
	ihdrEnd := 8 + 12 + 13
	out := append([]byte{}, p[:ihdrEnd]...)
	for _, c := range chunks {
		out = append(out, c...)
	}
	return append(out, p[ihdrEnd:]...)
}

func iccp(name string, profile []byte) []byte {
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	w.Write(profile)
	w.Close()
	return chunk("iCCP", append(append([]byte(name), 0, 0), z.Bytes()...))
}

func read(t testing.TB, b []byte) *PNG {
	t.Helper()
	p, err := Read(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestICCAndExif(t *testing.T) {
	p := encoded(t)
	if got, err := read(t, p).ICC(); err != nil || got != nil {
		t.Errorf("none: %q, %v", got, err)
	}
	p = with(p, iccp("Display P3", []byte("the profile")), chunk("eXIf", []byte("MM\x00\x2a")))
	if got, err := read(t, p).ICC(); err != nil || string(got) != "the profile" {
		t.Errorf("ICC: %q, %v", got, err)
	}
	if got := read(t, p).Exif(); string(got) != "MM\x00\x2a" {
		t.Errorf("Exif: %q", got)
	}
	if _, err := png.Decode(bytes.NewReader(p)); err != nil {
		t.Errorf("no longer a PNG Go decodes: %v", err)
	}
}

func TestColour(t *testing.T) {
	c := read(t, with(encoded(t), chunk("cICP", []byte{12, 13, 0, 1}), chunk("gAMA", []byte{0, 0, 0xb1, 0x8f}))).Colour()
	if c.CICP == nil || *c.CICP != [4]byte{12, 13, 0, 1} || c.Gamma != 45455 || c.Chromaticities != nil || c.SRGB {
		t.Errorf("%+v", c)
	}
}

// A colour chunk after the image data is out of place, and passed over.
func TestColourAfterTheImageIsPassedOver(t *testing.T) {
	p := encoded(t)
	iend := len(p) - 12
	late := append(append(append([]byte{}, p[:iend]...), append(iccp("P3", []byte("profile")), chunk("cICP", []byte{12, 13, 0, 1})...)...), p[iend:]...)
	f := read(t, late)
	if got, err := f.ICC(); err != nil || got != nil {
		t.Errorf("a late iCCP taken: %q, %v", got, err)
	}
	if f.Colour().CICP != nil {
		t.Error("a late cICP taken")
	}
}

func TestRefuses(t *testing.T) {
	p := encoded(t)
	bad := with(p, chunk("eXIf", []byte("x")))
	bad[8+12+13+8] ^= 1 // the eXIf data, after its CRC was made
	big := bytes.Repeat([]byte{0}, MaxProfile+1)
	for name, b := range map[string][]byte{
		"no signature":         p[1:],
		"cut short":            p[:len(p)-5],
		"a bad CRC":            bad,
		"no name":              with(p, iccp("", []byte("x"))),
		"method 1":             with(p, chunk("iCCP", []byte("n\x00\x01"))),
		"not zlib":             with(p, chunk("iCCP", []byte("n\x00\x00junk"))),
		"a profile too big":    with(p, iccp("n", big)),
		"a profile of nothing": with(p, iccp("n", nil)),
	} {
		f, err := Read(b)
		if err == nil {
			_, err = f.ICC()
		}
		if err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// An IDAT's CRC is the image decoder's to check, as it reads it: not
// checked twice.
func TestIDATIsTheDecodersToCheck(t *testing.T) {
	p := encoded(t)
	at := 8 + 12 + 13
	n := int(binary.BigEndian.Uint32(p[at:]))
	if string(p[at+4:at+8]) != "IDAT" {
		t.Fatal("no IDAT after the header")
	}
	p[at+8+n] ^= 1 // its CRC
	if _, err := Read(p); err != nil {
		t.Errorf("an IDAT's CRC checked: %v", err)
	}
}

func FuzzPNG(f *testing.F) {
	p := encoded(f)
	f.Add(p)
	f.Add(with(p, iccp("P3", []byte("profile")), chunk("eXIf", []byte("II\x2a\x00"))))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := Read(b)
		if err != nil {
			return
		}
		if prof, err := p.ICC(); err == nil && len(prof) > MaxProfile {
			t.Errorf("a profile of %d bytes taken", len(prof))
		}
		p.Exif()
		p.Colour()
	})
}

// A colour chunk after the palette is out of place too, and passed over:
// the format puts them all before it.
func TestColourAfterThePaletteIsPassedOver(t *testing.T) {
	p := encoded(t)
	at := 8 + 12 + 13
	late := append(append([]byte{}, p[:at]...), chunk("PLTE", []byte{0, 0, 0})...)
	late = append(late, chunk("gAMA", []byte{0, 1, 0x86, 0xa0})...)
	late = append(late, p[at:]...)
	if g := read(t, late).Colour().Gamma; g != 0 {
		t.Errorf("a gAMA after the palette taken: %d", g)
	}
}

// A PNG of a great many chunks Shoebox does not read costs nothing held:
// they are checked, and passed over.
func TestReadKeepsOnlyWhatItReads(t *testing.T) {
	p := encoded(t)
	at := 8 + 12 + 13
	text := chunk("tEXt", nil)
	many := append([]byte{}, p[:at]...)
	for range 200_000 {
		many = append(many, text...)
	}
	many = append(many, p[at:]...)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f, err := Read(many)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("reading 200,000 tEXt chunks allocated %d bytes", got)
	}
	if f.Exif() != nil {
		t.Error("EXIF where there is none")
	}
}

// A chunk Read does not read, failing its CRC, is the image decoder's to
// refuse: what Read keeps still reads. One it keeps is refused.
func TestOnlyWhatIsReadIsChecked(t *testing.T) {
	p := with(encoded(t), chunk("tEXt", []byte("a")), chunk("gAMA", []byte{0, 0, 0xb1, 0x8f}))
	bad := append([]byte{}, p...)
	text := bytes.Index(bad, []byte("tEXt"))
	bad[text+4] ^= 1
	f, err := Read(bad)
	if err != nil || f.Colour().Gamma != 45455 {
		t.Errorf("a tEXt failing its CRC lost the gAMA: %v", err)
	}
	if _, err := Chunks(bad); err == nil {
		t.Error("Chunks took a chunk failing its CRC")
	}
}

// ImageOnly gives a decoder a PNG's image chunks alone, damaged chunks
// besides them left out, without copying them; of one cut short, or
// whose chunks do not end in IEND, nothing.
func TestImageOnly(t *testing.T) {
	p := encoded(t)
	bad := chunk("tEXt", []byte("Comment\x00hi"))
	bad[len(bad)-1] ^= 1
	damaged := with(p, bad, chunk("gAMA", []byte{0, 0, 0xb1, 0x8f}))
	if _, err := png.Decode(bytes.NewReader(damaged)); err == nil {
		t.Fatal("a tEXt failing its CRC not refused by the decoder")
	}
	// A chunk after the IDATs, too, left out.
	iend := len(damaged) - 12
	damaged = append(append(append([]byte{}, damaged[:iend]...), bad...), damaged[iend:]...)
	r, err := ImageOnly(damaged)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, p) {
		t.Errorf("not the image chunks alone, in their order: %v", err)
	}
	if _, err := ImageOnly(p[:len(p)-1]); !errors.Is(err, ErrCutShort) {
		t.Errorf("a PNG cut short: %v", err)
	}
	if _, err := ImageOnly(p[:len(p)-12]); !errors.Is(err, ErrCutShort) {
		t.Errorf("a PNG lacking its IEND: %v", err)
	}
	// Its IDATs apart, a chunk between them, which a decoder of the PNG
	// itself stops at: not joined.
	idat := bytes.Index(p, []byte("IDAT")) - 4
	split := slices.Concat(p[:idat], chunk("IDAT", nil), chunk("tEXt", []byte("a\x00b")), p[idat:])
	if _, err := ImageOnly(split); !errors.Is(err, ErrIDATApart) {
		t.Errorf("IDATs apart: %v", err)
	}
}
