package pngchunk

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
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

// ImageOf reads a damaged PNG's image chunks, passing over what is
// damaged outside them, and Check finds its image whole, whatever follows
// it; one cut short in its image data is cut short (ErrCutShort); IDATs
// after another chunk
// are passed over, as Go passes over them: an empty one is nothing, and
// one the image needed leaves it short.
func TestImageOf(t *testing.T) {
	p := encoded(t)
	bad := chunk("tEXt", []byte("Comment\x00hi"))
	bad[len(bad)-1] ^= 1
	iend := len(p) - 12
	damaged := slices.Concat(p[:8], bad, p[8:iend], bad, chunk("IDAT", nil), p[iend:])
	im, err := ImageOf(damaged)
	if err != nil {
		t.Fatal(err)
	}
	if im.Width != 4 || im.Height != 4 || im.Check() != nil {
		t.Errorf("a damaged PNG of 4 by 4: %d by %d, %v", im.Width, im.Height, im.Check())
	}
	// Its image whole, what follows it is let be, cut short or damaged;
	// its image data cut short is cut short.
	long := chunk("tEXt", []byte("a\x00b"))
	long[0] |= 0x80
	at := bytes.Index(p, []byte("IDAT")) - 4
	for what, c := range map[string]struct {
		b     []byte
		whole bool
	}{
		"cut in its IEND":           {p[:len(p)-1], true},
		"lacking its IEND":          {p[:iend], true},
		"cut in a chunk after":      {slices.Concat(p[:iend], chunk("tEXt", []byte("a\x00b"))[:9]), true},
		"of a chunk after too long": {slices.Concat(p[:iend], long, p[iend:]), true},
		"cut in its image data":     {p[:at+12], false},
	} {
		im, err := ImageOf(c.b)
		if err == nil {
			err = im.Check()
		}
		if c.whole && err != nil || !c.whole && !errors.Is(err, ErrCutShort) {
			t.Errorf("a PNG %s: %v", what, err)
		}
	}
	idat := bytes.Index(p, []byte("IDAT")) - 4
	apart := slices.Concat(p[:idat], chunk("IDAT", nil), chunk("tEXt", []byte("a\x00b")), p[idat:])
	if im, err := ImageOf(apart); err != nil || im.Check() == nil {
		t.Errorf("IDATs apart, the image in the second: %v", err)
	}
	badIDAT := slices.Clone(p)
	badIDAT[iend-1] ^= 1 // its CRC, its data as it was
	if im, err := ImageOf(badIDAT); err != nil || im.Check() == nil {
		t.Errorf("an IDAT failing its CRC: %v", err)
	}
	ihdrOf := func(at int, v byte) []byte {
		d := slices.Clone(p[8+8 : 8+8+13])
		d[at] = v
		return slices.Concat(p[:8], chunk("IHDR", d), p[8+25:])
	}
	rgb := pngOf(4, 4, 8, 2, 0, make([]byte, 4*13), 0)
	rgbIDAT := bytes.Index(rgb, []byte("IDAT")) - 4
	for what, b := range map[string][]byte{
		"a second IHDR":           slices.Concat(p[:idat], p[8:8+25], p[idat:]),
		"a second PLTE":           slices.Concat(rgb[:rgbIDAT], chunk("PLTE", []byte{1, 2, 3}), rgb[rgbIDAT:]),
		"a compression method 1":  ihdrOf(10, 1),
		"a filter method 1":       ihdrOf(11, 1),
		"an IHDR failing its CRC": slices.Concat(p[:8+24], []byte{p[8+24] ^ 1}, p[8+25:]),
		"no IDAT":                 slices.Concat(p[:idat], p[iend:]),
	} {
		if _, err := ImageOf(b); err == nil {
			t.Errorf("%s taken", what)
		}
	}
}

// Check takes the rows Go's decoder takes, of every colour type and bit
// depth, interlaced or not, and refuses what it refuses: image data a
// byte short, a byte long, or of a row filter the format has not.
func TestCheckIsGos(t *testing.T) {
	// Every bit depth of every colour type, those the format has not
	// together too, and a colour type it has not (1).
	channels := map[byte]int{0: 1, 1: 1, 2: 3, 3: 1, 4: 2, 6: 4}
	for ct := range channels {
		for _, depth := range []byte{1, 2, 4, 8, 16} {
			for interlace := range byte(2) {
				for w := 1; w <= 17; w += 2 {
					for h := 1; h <= 9; h++ {
						size := 0
						rows := func(w, h int) {
							if w > 0 && h > 0 {
								size += h * (1 + (w*int(depth)*channels[ct]+7)/8)
							}
						}
						if interlace == 0 {
							rows(w, h)
						} else {
							for _, p := range [7][4]int{{0, 0, 8, 8}, {4, 0, 8, 8}, {0, 4, 4, 8}, {2, 0, 4, 4}, {0, 2, 2, 4}, {1, 0, 2, 2}, {0, 1, 1, 2}} {
								rows((w-p[0]+p[2]-1)/p[2], (h-p[1]+p[3]-1)/p[3])
							}
						}
						for i, raw := range [][]byte{make([]byte, size), make([]byte, size-1), make([]byte, size+1), append([]byte{5}, make([]byte, size-1)...), make([]byte, size), make([]byte, size), make([]byte, size)} {
							b := pngOf(w, h, depth, ct, interlace, raw, i-3)
							_, goErr := png.Decode(bytes.NewReader(b))
							im, err := ImageOf(b)
							if err == nil {
								err = im.Check()
							}
							if (err == nil) != (goErr == nil) {
								t.Fatalf("%dx%d, type %d, %d bits, interlace %d, %d bytes of %d: Check %v, Go %v", w, h, ct, depth, interlace, len(raw), size, err, goErr)
							}
						}
					}
				}
			}
		}
	}
}

// pngOf is a PNG of the given IHDR and raw image data, and a PLTE of as
// many entries as its bit depth can index if it is paletted, or of RGB in
// 8 bits (which may have one, suggested); of whatever colour type, one of
// as many if palette is 2, or one more if 1; none at all if it is 3.
func pngOf(w, h int, depth, colourType, interlace byte, raw []byte, palette int) []byte {
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, uint32(w)), uint32(h))
	ihdr = append(ihdr, depth, colourType, 0, 0, interlace)
	b := slices.Concat(signature, chunk("IHDR", ihdr))
	n := 1 << min(depth, 8)
	if palette == 1 {
		n++
	}
	if palette != 3 && (colourType == 3 || palette > 0 || colourType == 2 && depth == 8) {
		b = append(b, chunk("PLTE", make([]byte, 3*n))...)
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(raw)
	zw.Close()
	return slices.Concat(b, chunk("IDAT", z.Bytes()), chunk("IEND", nil))
}

// Check is no stricter than Go's decoder: a PNG Go decodes, Check finds
// whole. (Not the other way round: Go refuses what is damaged outside its
// image, which Check passes over.)
func FuzzImage(f *testing.F) {
	f.Add(encoded(f))
	f.Add(pngOf(5, 3, 2, 3, 1, make([]byte, 30), 0))
	f.Add(pngOf(9, 4, 16, 6, 1, make([]byte, 400), 0))
	f.Fuzz(func(t *testing.T, b []byte) {
		im, err := ImageOf(b)
		if err != nil || im.Width*im.Height > 1<<16 {
			return
		}
		checkErr := im.Check()
		cfg, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width*cfg.Height > 1<<16 {
			return
		}
		if _, err := png.Decode(bytes.NewReader(b)); err == nil && checkErr != nil {
			t.Errorf("Go decodes it, Check refuses it: %v", checkErr)
		}
	})
}

// ColourType is of the IHDR wherever it is, a chunk before it or not; of
// none, none. A chunk's length past what any may be is no PNG cut short,
// and a second IHDR after the image data is refused.
func TestColourTypeAndWhatFollows(t *testing.T) {
	p := pngOf(4, 4, 8, 2, 0, make([]byte, 4*13), 0)
	before := slices.Concat(p[:8], chunk("tEXt", []byte("Copyright\x00someone")), p[8:])
	if ct, ok := ColourType(before); !ok || ct != 2 {
		t.Errorf("an IHDR after a tEXt: colour type %d, %v", ct, ok)
	}
	if _, ok := ColourType(slices.Concat(p[:8], p[8+25:])); ok {
		t.Error("a colour type of a PNG with no IHDR")
	}
	long := slices.Clone(p)
	idat := bytes.Index(long, []byte("IDAT")) - 4
	long[idat] |= 0x80
	if _, err := ImageOf(long); err == nil || errors.Is(err, ErrCutShort) {
		t.Errorf("an IDAT of a length past any chunk's: %v", err)
	}
	iend := len(p) - 12
	if im, err := ImageOf(slices.Concat(p[:iend], p[8:8+25], p[iend:])); err != nil || im.Check() == nil {
		t.Errorf("a second IHDR after the image data: %v", err)
	}
}

// An sRGB chunk says sRGB only of one byte, a rendering intent of 0 to 3,
// as libpng takes it.
func TestSRGBIsOfOneByte(t *testing.T) {
	for _, c := range []struct {
		data []byte
		srgb bool
	}{{[]byte{0}, true}, {[]byte{3}, true}, {nil, false}, {[]byte{0, 0}, false}, {[]byte{4}, false}} {
		if got := read(t, with(encoded(t), chunk("sRGB", c.data))).Colour().SRGB; got != c.srgb {
			t.Errorf("an sRGB chunk of % x: sRGB %v", c.data, got)
		}
	}
}
