package pngchunk

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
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

func TestICCAndExif(t *testing.T) {
	p := encoded(t)
	if got, err := ICC(p); err != nil || got != nil {
		t.Errorf("none: %q, %v", got, err)
	}
	p = with(p, iccp("Display P3", []byte("the profile")), chunk("eXIf", []byte("MM\x00\x2a")))
	if got, err := ICC(p); err != nil || string(got) != "the profile" {
		t.Errorf("ICC: %q, %v", got, err)
	}
	if got, err := Exif(p); err != nil || string(got) != "MM\x00\x2a" {
		t.Errorf("Exif: %q, %v", got, err)
	}
	if _, err := png.Decode(bytes.NewReader(p)); err != nil {
		t.Errorf("no longer a PNG Go decodes: %v", err)
	}
}

func TestColour(t *testing.T) {
	p := with(encoded(t), chunk("cICP", []byte{12, 13, 0, 1}), chunk("gAMA", []byte{0, 0, 0xb1, 0x8f}))
	cicp, gama, chrm, srgb, err := Colour(p)
	if err != nil || !cicp || !gama || chrm || srgb {
		t.Errorf("%v %v %v %v %v", cicp, gama, chrm, srgb, err)
	}
}

func TestRefuses(t *testing.T) {
	p := encoded(t)
	bad := with(p, chunk("eXIf", []byte("x")))
	bad[8+12+13+8] ^= 1 // the eXIf data, after its CRC was made
	big := bytes.Repeat([]byte{0}, MaxProfile+1)
	for name, b := range map[string][]byte{
		"no signature":      p[1:],
		"cut short":         p[:len(p)-5],
		"a bad CRC":         bad,
		"no name":           with(p, iccp("", []byte("x"))),
		"method 1":          with(p, chunk("iCCP", []byte("n\x00\x01"))),
		"not zlib":          with(p, chunk("iCCP", []byte("n\x00\x00junk"))),
		"a profile too big": with(p, iccp("n", big)),
	} {
		if _, err := ICC(b); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func FuzzPNG(f *testing.F) {
	p := encoded(f)
	f.Add(p)
	f.Add(with(p, iccp("P3", []byte("profile")), chunk("eXIf", []byte("II\x2a\x00"))))
	f.Fuzz(func(t *testing.T, b []byte) {
		if prof, err := ICC(b); err == nil && len(prof) > MaxProfile {
			t.Errorf("a profile of %d bytes taken", len(prof))
		}
		Exif(b)
	})
}
