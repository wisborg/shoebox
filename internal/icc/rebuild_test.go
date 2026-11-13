package icc

import (
	"bytes"
	"math"
	"os"
	"testing"
)

// A rebuilt profile is simple, of the same primaries and curves, called by
// its space's name, and names no device, maker, creator or date.
func TestRebuild(t *testing.T) {
	for _, c := range []struct{ file, name string }{
		{"Display P3.icc", "Display P3"},
		{"sRGB Profile.icc", "sRGB"},
		{"AdobeRGB1998.icc", "Adobe RGB (1998)"},
	} {
		b, err := os.ReadFile("/System/Library/ColorSync/Profiles/" + c.file)
		if err != nil {
			t.Skip("no macOS profiles here")
		}
		orig, err := Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		// Device and maker fields filled in, as a camera's might be.
		dirty := append([]byte{}, b...)
		copy(dirty[48:], "CAMR")
		copy(dirty[52:], "MDL1")
		copy(dirty[80:], "crtr")
		dirty[24] = 0x07
		orig, _ = Parse(dirty)
		out, err := Rebuild(orig, orig.Version)
		if err != nil {
			t.Fatal(err)
		}
		p, err := Parse(out)
		if err != nil {
			t.Fatalf("%s: rebuilt, not read back: %v", c.file, err)
		}
		curves, ok := p.Simple()
		if !ok {
			t.Fatalf("%s: rebuilt, not simple", c.file)
		}
		was, _ := orig.Simple()
		for i := range 3 {
			for _, v := range []float64{0.1, 0.5, 0.9} {
				if curves[i].Linear(v) != was[i].Linear(v) {
					t.Errorf("%s: curve %d differs at %v", c.file, i, v)
				}
			}
		}
		a, _ := p.Colorants()
		o, _ := orig.Colorants()
		if a != o {
			t.Errorf("%s: primaries differ", c.file)
		}
		cs, _ := p.Simple()
		if got := Name(a, cs); got != c.name {
			t.Errorf("%s: called %q, want %q", c.file, got, c.name)
		}
		for _, field := range [][2]int{{4, 8}, {40, 68}, {80, 100}} {
			if !bytes.Equal(out[field[0]:field[1]], make([]byte, field[1]-field[0])) {
				t.Errorf("%s: bytes %v of the header not blank: %q", c.file, field, out[field[0]:field[1]])
			}
		}
		if bytes.Contains(out, []byte("CAMR")) || bytes.Contains(out, []byte("MDL1")) || bytes.Contains(out, []byte("crtr")) {
			t.Errorf("%s: something of the original's header kept", c.file)
		}
		for sig := range p.Tags {
			switch sig {
			case "wtpt", "rXYZ", "gXYZ", "bXYZ", "rTRC", "gTRC", "bTRC", "chad", "desc", "cprt":
			default:
				t.Errorf("%s: tag %q kept", c.file, sig)
			}
		}
	}
}

func TestRebuildRefusesWhatIsNotSimple(t *testing.T) {
	tags := matrixProfile(srgb)
	tags["A2B0"] = []byte("mAB \x00\x00\x00\x00")
	p, _ := Parse(profile("RGB ", tags))
	if _, err := Rebuild(p, 4); err == nil {
		t.Error("a profile of lookup tables rebuilt")
	}
}

func TestATableThatDipsIsRefused(t *testing.T) {
	points := make([]uint16, 4096)
	for i := range points {
		points[i] = uint16(i * 16)
	}
	points[546] = 0 // between the steps the check walks, and far below its neighbours
	if _, err := ParseCurve(curv(points...)); err == nil {
		t.Error("a table with a dip taken")
	}
}

// Of sRGB's primaries but BT.709's curve: not called sRGB.
func TestNameNeedsTheCurveToo(t *testing.T) {
	b, err := os.ReadFile("/System/Library/ColorSync/Profiles/ITU-709.icc")
	if err != nil {
		t.Skip("no macOS profiles here")
	}
	p, _ := Parse(b)
	c, _ := p.Colorants()
	cs, _ := p.Simple()
	if got := Name(c, cs); got == "sRGB" {
		t.Errorf("BT.709 called %q", got)
	}
}

// A tag declared longer than its value carries nothing past it into the
// rebuilt profile: a maker's name hidden there stays behind.
func TestRebuildTakesEachValueAndNoMore(t *testing.T) {
	tags := matrixProfile(srgb)
	tags["rXYZ"] = append(xyz(), "ACME Camera Co."...)
	trc := append(append([]byte{}, srgb...), " MODEL-7 "...)
	trc[5] = 'X' // a reserved byte, not zero
	tags["rTRC"] = trc
	p, err := Parse(profile("RGB ", tags))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Rebuild(p, 4)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("ACME")) || bytes.Contains(out, []byte("MODEL")) {
		t.Error("something past a tag's value was carried across")
	}
	q, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if r := q.Tags["rTRC"]; !bytes.Equal(r[4:8], []byte{0, 0, 0, 0}) {
		t.Errorf("rTRC's reserved bytes carried across: %q", r[4:8])
	}
}

// ROMM RGB's curve drops by 1e-4 of the light at the seam of its two
// parts: matrix and curves, and kept as such.
func TestROMMIsSimple(t *testing.T) {
	b, err := os.ReadFile("/System/Library/ColorSync/Profiles/ROMM RGB.icc")
	if err != nil {
		t.Skip("no macOS profiles here")
	}
	p, _ := Parse(b)
	if _, ok := p.Simple(); !ok {
		t.Error("ROMM RGB not simple")
	}
}

func TestGrey(t *testing.T) {
	p, _ := Parse(profile("GRAY", map[string][]byte{"kTRC": curv(563), "wtpt": xyz()}))
	c, ok := p.Grey()
	if !ok || math.Abs(c.Linear(0.5)-math.Pow(0.5, 563.0/256)) > 1e-6 {
		t.Errorf("a grey profile of gamma 2.2: %v", ok)
	}
}

// A profile with no white point, or an odd one, is rebuilt with D50's:
// every display profile has one.
func TestRebuildAlwaysHasAWhitePoint(t *testing.T) {
	for name, wtpt := range map[string][]byte{"none": nil, "cut short": []byte("XYZ \x00\x00"), "of another type": srgb} {
		tags := matrixProfile(srgb)
		delete(tags, "wtpt")
		if wtpt != nil {
			tags["wtpt"] = wtpt
		}
		p, err := Parse(profile("RGB ", tags))
		if err != nil {
			t.Fatal(err)
		}
		out, err := Rebuild(p, 4)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		q, _ := Parse(out)
		if w := q.Tags["wtpt"]; !bytes.Equal(w, d50) {
			t.Errorf("%s: white point %q, want D50", name, w)
		}
	}
}

// A named space's profile, made of its colorants and curve, is called by
// its name and read as simple.
func TestMakeOfNamed(t *testing.T) {
	for _, n := range named {
		b, err := MakeOf(n.xyz, n.curve)
		if err != nil {
			t.Fatal(err)
		}
		p, err := Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		curves, ok := p.Simple()
		c, _ := p.Colorants()
		if !ok || Name(c, curves) != n.name {
			t.Errorf("%s: made, read back as %q", n.name, Name(c, curves))
		}
	}
}

// One space, given two ways -- macOS's ITU-709 profile, and BT.709's cICP
// -- has one key.
func TestKeyIsOfTheColour(t *testing.T) {
	b, err := os.ReadFile("/System/Library/ColorSync/Profiles/ITU-709.icc")
	if err != nil {
		t.Skip("no macOS profiles here")
	}
	p, _ := Parse(b)
	colorants, _ := p.Colorants()
	curves, _ := p.Simple()
	c, curve, _ := CICP(1, 1)
	if !bytes.Equal(Key(colorants, curves), Key(c, [3]Curve{curve, curve, curve})) {
		t.Error("BT.709 by profile and by cICP keyed apart")
	}
	p3, _, _ := CICP(12, 13)
	if bytes.Equal(Key(colorants, curves), Key(p3, [3]Curve{curve, curve, curve})) {
		t.Error("two spaces keyed alike")
	}
}

// A cICP's spaces, as worked out from their chromaticities, are those the
// spaces' own profiles give, as near as profiles write them.
func TestCICPIsAsTheProfilesAre(t *testing.T) {
	for _, c := range []struct {
		file                string
		primaries, transfer byte
	}{
		{"sRGB Profile.icc", 1, 13},
		{"Display P3.icc", 12, 13},
		{"ITU-709.icc", 1, 1},
		{"ITU-2020.icc", 9, 14},
	} {
		b, err := os.ReadFile("/System/Library/ColorSync/Profiles/" + c.file)
		if err != nil {
			t.Skip("no macOS profiles here")
		}
		p, _ := Parse(b)
		colorants, _ := p.Colorants()
		curves, _ := p.Simple()
		want, curve, ok := CICP(c.primaries, c.transfer)
		if !ok || !Same(colorants, curves, want, curve) {
			t.Errorf("%s: not the space of cICP %d/%d", c.file, c.primaries, c.transfer)
		}
	}
	if _, _, ok := CICP(9, 16); ok {
		t.Error("PQ taken for a space Shoebox knows")
	}
}

// A space made of a cICP's colorants and curve is read back as that space.
func TestMakeOf(t *testing.T) {
	colorants, curve, _ := CICP(9, 14)
	b, err := MakeOf(colorants, curve)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Parse(b)
	c, _ := p.Colorants()
	cs, ok := p.Simple()
	if !ok || !Same(c, cs, colorants, curve) {
		t.Error("made, and read back otherwise")
	}
}
