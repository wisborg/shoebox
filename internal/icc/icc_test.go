package icc

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"testing"
)

// para writes a parametric curve tag.
func para(kind uint16, params ...float64) []byte {
	b := append([]byte("para"), 0, 0, 0, 0)
	b = binary.BigEndian.AppendUint16(b, kind)
	b = append(b, 0, 0)
	for _, p := range params {
		b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(p*65536))))
	}
	return b
}

// curv writes a curv tag of the given points (or a gamma, or none).
func curv(points ...uint16) []byte {
	b := append([]byte("curv"), 0, 0, 0, 0)
	b = binary.BigEndian.AppendUint32(b, uint32(len(points)))
	for _, p := range points {
		b = binary.BigEndian.AppendUint16(b, p)
	}
	return b
}

func xyz() []byte { return append([]byte("XYZ "), make([]byte, 16)...) }

// profile writes a profile of the given tags, in the colour space given.
func profile(space string, tags map[string][]byte) []byte {
	header := make([]byte, 128)
	header[8] = 4 // version 4
	copy(header[12:], "mntr")
	copy(header[16:], space)
	copy(header[20:], "XYZ ")
	copy(header[36:], "acsp")
	table := binary.BigEndian.AppendUint32(nil, uint32(len(tags)))
	var data []byte
	off := 128 + 4 + 12*len(tags)
	for sig, d := range tags {
		table = append(table, sig...)
		table = binary.BigEndian.AppendUint32(table, uint32(off+len(data)))
		table = binary.BigEndian.AppendUint32(table, uint32(len(d)))
		data = append(data, d...)
		for len(data)%4 != 0 {
			data = append(data, 0)
		}
	}
	b := append(append(header, table...), data...)
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	return b
}

// srgb is the sRGB tone curve as a para tag (type 3).
var srgb = para(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045)

// matrixProfile is the tags of an RGB profile of sRGB's primaries and the
// tone curve given.
func matrixProfile(trc []byte) map[string][]byte {
	return map[string][]byte{"rXYZ": xyzOf(SRGBColorants[0]), "gXYZ": xyzOf(SRGBColorants[1]), "bXYZ": xyzOf(SRGBColorants[2]), "rTRC": trc, "gTRC": trc, "bTRC": trc, "wtpt": xyz()}
}

// xyzOf is an XYZ tag of the value given.
func xyzOf(v [3]float64) []byte {
	b := []byte("XYZ \x00\x00\x00\x00")
	for _, c := range v {
		b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(c*65536))))
	}
	return b
}

func TestSimple(t *testing.T) {
	p, err := Parse(profile("RGB ", matrixProfile(srgb)))
	if err != nil {
		t.Fatal(err)
	}
	curves, ok := p.Simple()
	if !ok {
		t.Fatal("a matrix and curves profile is not simple")
	}
	// sRGB's own: 0.5 encoded is about 0.214 of the light.
	if got := curves[0].Linear(0.5); math.Abs(got-0.2140) > 0.0005 {
		t.Errorf("sRGB at 0.5: %v", got)
	}
}

func TestNotSimple(t *testing.T) {
	withLUT := matrixProfile(srgb)
	withLUT["A2B0"] = []byte("mAB \x00\x00\x00\x00")
	noCurve := matrixProfile(srgb)
	delete(noCurve, "gTRC")
	for name, b := range map[string][]byte{
		"lookup tables too": profile("RGB ", withLUT),
		"a curve missing":   profile("RGB ", noCurve),
		"grey":              profile("GRAY", matrixProfile(srgb)),
		"a falling curve":   profile("RGB ", matrixProfile(curv(65535, 0))),
	} {
		p, err := Parse(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok := p.Simple(); ok {
			t.Errorf("%s: taken for simple", name)
		}
	}
}

func TestCurves(t *testing.T) {
	for name, c := range map[string]struct {
		tag      []byte
		at, want float64
	}{
		"identity":    {curv(), 0.3, 0.3},
		"gamma 2.2":   {curv(563), 0.5, math.Pow(0.5, 563.0/256)},
		"a table":     {curv(0, 16384, 65535), 0.25, 0.125},
		"para 0":      {para(0, 1.8), 0.5, math.Pow(0.5, 1.8)},
		"sRGB, toe":   {srgb, 0.02, 0.02 / 12.92},
		"sRGB, curve": {srgb, 0.8, math.Pow((0.8+0.055)/1.055, 2.4)},
	} {
		curve, err := ParseCurve(c.tag)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := curve.Linear(c.at); math.Abs(got-c.want) > 1e-3 {
			t.Errorf("%s at %v: %v, want %v", name, c.at, got, c.want)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	good := profile("RGB ", matrixProfile(srgb))
	for name, b := range map[string][]byte{
		"short": good[:100],
		"a size past the end": func() []byte {
			c := append([]byte{}, good...)
			binary.BigEndian.PutUint32(c, uint32(len(c)+1))
			return c
		}(),
		"no acsp":       func() []byte { c := append([]byte{}, good...); c[36] = 'x'; return c }(),
		"too many tags": func() []byte { c := append([]byte{}, good...); binary.BigEndian.PutUint32(c[128:], 1000); return c }(),
		"a tag outside": func() []byte {
			c := append([]byte{}, good...)
			binary.BigEndian.PutUint32(c[132+4:], uint32(len(c)))
			return c
		}(),
	} {
		if _, err := Parse(b); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// A profile of a version past 4 (iccMAX), one of tag data in its tag
// table, and one of more tags than any real one, are refused; versions 0
// to 4 are read, as browsers read them.
func TestParseRefusesWhatTheFormatHasNot(t *testing.T) {
	good := profile("RGB ", matrixProfile(srgb))
	for v := range byte(6) {
		b := append([]byte{}, good...)
		b[8] = v
		if _, err := Parse(b); (err == nil) != (v <= 4) {
			t.Errorf("version %d: %v", v, err)
		}
	}
	inTable := append([]byte{}, good...)
	binary.BigEndian.PutUint32(inTable[132+4:], 132)
	if _, err := Parse(inTable); err == nil {
		t.Error("a tag whose data is the tag table taken")
	}
	tags := map[string][]byte{}
	for i := range maxTags + 1 {
		tags[fmt.Sprintf("%04d", i)] = nil
	}
	if _, err := Parse(profile("RGB ", tags)); err == nil {
		t.Errorf("%d tags taken", maxTags+1)
	}
	delete(tags, "0000")
	if _, err := Parse(profile("RGB ", tags)); err != nil {
		t.Errorf("%d tags: %v", maxTags, err)
	}
}

// The profiles macOS ships, where there are: the simple ones it is
// expected to keep.
func TestSystemProfiles(t *testing.T) {
	for _, name := range []string{"sRGB Profile.icc", "Display P3.icc", "AdobeRGB1998.icc"} {
		b, err := os.ReadFile("/System/Library/ColorSync/Profiles/" + name)
		if err != nil {
			t.Skip("no macOS profiles here")
		}
		p, err := Parse(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok := p.Simple(); !ok {
			t.Errorf("%s: not simple", name)
		}
	}
}

func FuzzProfile(f *testing.F) {
	f.Add(profile("RGB ", matrixProfile(srgb)))
	f.Add(profile("RGB ", matrixProfile(curv(0, 1000, 65535))))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := Parse(b)
		if err != nil {
			return
		}
		if curves, ok := p.Simple(); ok {
			// Served, whatever it holds: read back, simple, never a panic.
			if c, err := p.Colorants(); err == nil {
				s, err := Served(c, curves)
				if err != nil {
					t.Fatal(err)
				}
				q, err := Parse(s.Profile)
				if err != nil {
					t.Fatalf("served, not read back: %v", err)
				}
				if _, ok := q.Simple(); !ok {
					t.Fatal("served, not simple")
				}
			}
			for _, c := range curves {
				for _, v := range []float64{-1, 0, 0.5, 1, 2} {
					if y := c.Linear(v); math.IsNaN(y) || y < 0 || y > 1 {
						t.Fatalf("Linear(%v) = %v", v, y)
					}
				}
			}
		}
	})
}
