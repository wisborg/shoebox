package icc

import (
	"bytes"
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
		if got := Name(a); got != c.name {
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
	points[546] = 0 // between the steps the check walks
	if _, err := ParseCurve(curv(points...)); err == nil {
		t.Error("a table with a dip taken")
	}
}
