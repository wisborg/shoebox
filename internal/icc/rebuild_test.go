package icc

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"testing"
)

// servedOf is the space p is served in.
func servedOf(t *testing.T, p *Profile) Space {
	t.Helper()
	curves, ok := p.Simple()
	if !ok {
		t.Fatal("not simple")
	}
	c, err := p.Colorants()
	if err != nil {
		t.Fatal(err)
	}
	s, err := Served(c, curves)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A served profile is simple, of the same primaries and curves as near as
// profiles write them, called by its space's name, of a D50 white, and
// names no device, maker, creator or date.
func TestServed(t *testing.T) {
	needSystemProfiles(t)
	for _, c := range []struct{ file, name string }{
		{"Display P3.icc", "Display P3"},
		{"sRGB Profile.icc", "sRGB"},
		{"AdobeRGB1998.icc", "Adobe RGB (1998)"},
		{"ITU-709.icc", "BT.709"},
		{"ITU-2020.icc", "BT.2020"},
		{"ROMM RGB.icc", "ROMM RGB"},
		{"Generic RGB Profile.icc", "RGB"},
		{"DCI(P3) RGB.icc", "RGB"},
	} {
		b, err := os.ReadFile(systemProfiles + c.file)
		if err != nil {
			// One a system has not (an older macOS's): the rest are still
			// checked.
			t.Logf("%s: not here: %v", c.file, err)
			continue
		}
		// Device and maker fields filled in, as a camera's might be.
		dirty := append([]byte{}, b...)
		copy(dirty[48:], "CAMR")
		copy(dirty[52:], "MDL1")
		copy(dirty[80:], "crtr")
		dirty[24] = 0x07
		orig, err := Parse(dirty)
		if err != nil {
			t.Fatal(err)
		}
		s := servedOf(t, orig)
		out := s.Profile
		p, err := Parse(out)
		if err != nil {
			t.Fatalf("%s: served, not read back: %v", c.file, err)
		}
		curves, ok := p.Simple()
		if !ok {
			t.Fatalf("%s: served, not simple", c.file)
		}
		a, _ := p.Colorants()
		was, _ := orig.Simple()
		o, _ := orig.Colorants()
		// Of its own primaries, or BT.2020's if they are of no known space
		// (Generic RGB's, DCI-P3's), and its own curve if that is a known
		// one, or sRGB's (DCI-P3's gamma of 2.6).
		want := was[0]
		if name, known := knownCurve(want); !known || !servedAsItIs(name) {
			want = SRGBCurve{}
		}
		if s.Converted {
			// And with sRGB's curve, whatever its own (Generic RGB's 1.8).
			o, want = colorantsOf(chromaticities[9]), SRGBCurve{}
		}
		if !Same(a, curves, o, want) || !Same(a, curves, s.Colorants, s.Curves[0]) {
			t.Errorf("%s: served otherwise than it is", c.file)
		}
		if s.Converted != (c.file == "Generic RGB Profile.icc" || c.file == "DCI(P3) RGB.icc") {
			t.Errorf("%s: converted %v", c.file, s.Converted)
		}
		if got := Name(a, curves); got != c.name || s.Name != c.name {
			t.Errorf("%s: called %q and %q, want %q", c.file, got, s.Name, c.name)
		}
		if p.Version != 4 || !bytes.Equal(p.Tags["wtpt"], d50) {
			t.Errorf("%s: version %d, white %q", c.file, p.Version, p.Tags["wtpt"])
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

// Nothing of a profile's tags' bytes is served: not what is past a tag's
// value, nor a curve's own points, which can carry data in their low bits
// -- a curve of no known form is served as sRGB's, whatever its length,
// 1000 points as well as 4096 -- and two profiles of one known space,
// written apart, are served alike.
func TestServedCarriesNothingOfTheOriginal(t *testing.T) {
	srgbTag, _ := curveTag(SRGBCurve{})
	for _, n := range []int{1000, 4096} {
		tags := matrixProfile(srgb)
		tags["rXYZ"] = append(xyzOf(SRGBColorants[0]), "ACME Camera Co."...)
		// A gamma of 1.6, of no known form, its low four bits a serial
		// number.
		serial := []byte("SN-0042-7731-ACME-CAMERA-SERIAL")
		points := make([]uint16, n)
		for i := range points {
			v := math.Pow(float64(i)/float64(n-1), 1.6)
			points[i] = uint16(math.Round(v*65535))&^15 | uint16(serial[i%len(serial)]&15)
		}
		tags["rTRC"] = curv(points...)
		p, err := Parse(profile("RGB ", tags))
		if err != nil {
			t.Fatal(err)
		}
		s := servedOf(t, p)
		if bytes.Contains(s.Profile, []byte("ACME")) {
			t.Errorf("%d points: something past a tag's value was carried across", n)
		}
		q, _ := Parse(s.Profile)
		if r := q.Tags["rTRC"]; !bytes.Equal(r, srgbTag) {
			t.Errorf("%d points: a curve of no known form served as %q", n, r[:min(len(r), 12)])
		}
	}

	apple, err := os.ReadFile("/System/Library/ColorSync/Profiles/Display P3.icc")
	if err != nil {
		t.Skip("no macOS profiles here")
	}
	a, _ := Parse(apple)
	other := matrixProfile(para(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045))
	for sig, v := range map[string][3]float64{"rXYZ": {0.5151, 0.2412, -0.00099}, "gXYZ": {0.2920, 0.6922, 0.0419}, "bXYZ": {0.1571, 0.0666, 0.7841}} {
		b := append([]byte("XYZ "), 0, 0, 0, 0)
		for _, c := range v {
			b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(c*65536))))
		}
		other[sig] = b
	}
	o, _ := Parse(profile("RGB ", other))
	if !bytes.Equal(servedOf(t, a).Profile, servedOf(t, o).Profile) {
		t.Error("two profiles of Display P3 served apart")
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

// A named space's profile, served of its colorants and curve, is called by
// its name and read as simple.
func TestServedNamed(t *testing.T) {
	for _, n := range named {
		var xyz [3][3]float64
		var curve Curve
		for _, k := range knownSpaces {
			if k.name == n.primaries {
				xyz = k.xyz
			}
		}
		for _, k := range knownCurves {
			if k.name == n.curve {
				curve = k.curve
			}
		}
		s, err := Served(xyz, [3]Curve{curve, curve, curve})
		if err != nil {
			t.Fatal(err)
		}
		p, err := Parse(s.Profile)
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
	needSystemProfiles(t)
	for _, c := range []struct {
		file                string
		primaries, transfer byte
	}{
		{"sRGB Profile.icc", 1, 13},
		{"Display P3.icc", 12, 13},
		{"ITU-709.icc", 1, 1},
		{"ITU-2020.icc", 9, 14},
	} {
		b, err := os.ReadFile(systemProfiles + c.file)
		if err != nil {
			// One a system has not (an older macOS's): the rest are still
			// checked.
			t.Logf("%s: not here: %v", c.file, err)
			continue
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

// A space served of a cICP's colorants and curve is read back as that
// space.
func TestServedOfACICP(t *testing.T) {
	colorants, curve, _ := CICP(9, 14)
	s, err := Served(colorants, [3]Curve{curve, curve, curve})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Parse(s.Profile)
	c, _ := p.Colorants()
	cs, ok := p.Simple()
	if !ok || !Same(c, cs, colorants, curve) {
		t.Error("made, and read back otherwise")
	}
}

// Two profiles of one known space, written to the edges of a rounding --
// Display P3's red Z as Apple writes it, -0.001053, and as another might,
// -65/65536, which a rounding to 1/500 puts either side of -0.001 -- have
// one key; so do BT.709's curve and the same written as a para tag.
// Unknown primaries keep a key of their own.
func TestKeyHoldsAKnownSpaceWhateverItsRounding(t *testing.T) {
	apple := [3][3]float64{{0.5151, 0.2412, -0.001053}, {0.2920, 0.6922, 0.0419}, {0.1571, 0.0666, 0.7841}}
	other := apple
	other[0][2] = -65.0 / 65536
	s := [3]Curve{SRGBCurve{}, SRGBCurve{}, SRGBCurve{}}
	if !bytes.Equal(Key(apple, s), Key(other, s)) {
		t.Error("Display P3, written two ways, keyed apart")
	}
	written, err := ParseCurve(para(3, 1/0.45, 1/1.099, 0.099/1.099, 1/4.5, 0.081))
	if err != nil {
		t.Fatal(err)
	}
	b := [3]Curve{bt709{}, bt709{}, bt709{}}
	if !bytes.Equal(Key(SRGBColorants, b), Key(SRGBColorants, [3]Curve{written, written, written})) {
		t.Error("BT.709's curve, written as a para tag, keyed apart")
	}
	if bytes.Equal(Key(SRGBColorants, b), Key(SRGBColorants, s)) {
		t.Error("two curves keyed alike")
	}
	odd := [3][3]float64{{0.45, 0.24, 0.015}, {0.35, 0.67, 0.09}, {0.16, 0.08, 0.72}}
	if bytes.Equal(Key(odd, s), Key(SRGBColorants, s)) || bytes.Equal(Key(odd, s), Key(apple, s)) {
		t.Error("unknown primaries keyed as a known space's")
	}
	// Of a curve that makes no named space with them, the known primaries
	// are still served as the known space's, with sRGB's curve: one key,
	// one profile.
	g := [3]Curve{Gamma(2.2), Gamma(2.2), Gamma(2.2)}
	sa, _ := Served(apple, g)
	so, _ := Served(other, g)
	if !bytes.Equal(sa.Key, so.Key) || !bytes.Equal(sa.Profile, so.Profile) || sa.Name != "Display P3" || sa.AsStored {
		t.Error("Display P3's primaries with gamma 2.2, written two ways, served apart")
	}
}

// A grey space is keyed by its curve, however it was written: a gamma of
// 2.2 as a curv of 563/256 and as a para tag; none for sRGB's.
func TestGreyKey(t *testing.T) {
	c, err1 := ParseCurve(curv(563))
	p, err2 := ParseCurve(para(0, 2.2))
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if !bytes.Equal(GreyKey(c), GreyKey(p)) {
		t.Error("a gamma of 2.2, written two ways, keyed apart")
	}
	// 564/256: as near 2.2 as 563/256 is, on the other side of a rounding
	// of the light at 0.5 to 1/1000.
	near, err := ParseCurve(curv(564))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(GreyKey(near), GreyKey(p)) {
		t.Error("a gamma near 2.2, keyed apart from 2.2")
	}
	if GreyKey(SRGBCurve{}) != nil || GreyKey(c) == nil || bytes.Equal(GreyKey(c), GreyKey(gamma(1.8))) {
		t.Error("grey keys not of their curves")
	}
}

// A cHRM's primaries make a space as a cICP's do; ones that make none are
// refused.
func TestFromChromaticities(t *testing.T) {
	p3, _, _ := CICP(12, 13)
	got, ok := FromChromaticities([2]float64{0.3127, 0.3290}, [2]float64{0.680, 0.320}, [2]float64{0.265, 0.690}, [2]float64{0.150, 0.060})
	if !ok || !SamePrimaries(got, p3) {
		t.Errorf("Display P3's chromaticities: %v, %v", got, ok)
	}
	for name, ch := range map[string][4][2]float64{
		"a y of 0":            {{0.3127, 0}, {0.64, 0.33}, {0.3, 0.6}, {0.15, 0.06}},
		"past 1":              {{0.3127, 0.329}, {0.8, 0.33}, {0.3, 0.6}, {0.15, 0.06}},
		"an x below 0":        {{0.3127, 0.329}, {0.64, 0.33}, {-0.1, 0.6}, {0.15, 0.06}},
		"primaries in a line": {{0.3127, 0.329}, {0.64, 0.33}, {0.64, 0.33}, {0.15, 0.06}},
		"a white outside":     {{0.15, 0.60}, {0.64, 0.33}, {0.3, 0.6}, {0.15, 0.06}},
	} {
		if _, ok := FromChromaticities(ch[0], ch[1], ch[2], ch[3]); ok {
			t.Errorf("%s: taken", name)
		}
	}
	// A white inside them, as given, whatever adapting it to D50 makes of
	// a primary of small y: ROMM's under D65, BT.2020's red and green with
	// a deep blue.
	for name, ch := range map[string][4][2]float64{
		"ROMM, D65":             {{0.3127, 0.3290}, {0.7347, 0.2653}, {0.1596, 0.8404}, {0.0366, 0.0001}},
		"BT.2020 and deep blue": {{0.3127, 0.3290}, {0.708, 0.292}, {0.170, 0.797}, {0.10, 0.01}},
	} {
		if _, ok := FromChromaticities(ch[0], ch[1], ch[2], ch[3]); !ok {
			t.Errorf("%s: refused", name)
		}
	}
}

// A profile of colorants that make no space -- none, or two the same --
// is not simple, and says so; sRGB's are a space.
func TestNoSpace(t *testing.T) {
	zero := matrixProfile(srgb)
	zero["rXYZ"], zero["gXYZ"], zero["bXYZ"] = xyz(), xyz(), xyz()
	same := matrixProfile(srgb)
	same["gXYZ"] = same["rXYZ"]
	for name, tags := range map[string]map[string][]byte{"none": zero, "two the same": same} {
		p, err := Parse(profile("RGB ", tags))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := p.Simple(); ok || !p.NoSpace() {
			t.Errorf("colorants of %s: simple %v, no space %v", name, ok, p.NoSpace())
		}
	}
	p, _ := Parse(profile("RGB ", matrixProfile(srgb)))
	if _, ok := p.Simple(); !ok || p.NoSpace() {
		t.Error("sRGB's colorants taken for no space")
	}
	// One of lookup tables is read by them, whatever its colorants.
	zero["A2B0"] = []byte("mft2")
	if p, _ := Parse(profile("RGB ", zero)); p.NoSpace() {
		t.Error("a profile of lookup tables taken for no space by its colorants")
	}
}

// A para curve of parts that fall is refused, though the steps it is
// checked at do not find it: one whose straight part leaps past its
// power's start between two of them, and one whose power falls.
func TestAParaCurveOfPartsThatFallIsRefused(t *testing.T) {
	d := 0.5 + 0.6/1024
	for name, tag := range map[string][]byte{
		"a leap at its seam": para(4, 2.2, 1, 0, 30000, d, 0, -30000*(0.5+0.1/1024)),
		"a power that falls": para(1, 2.2, -1, 1),
		// From 0.01 down to 0.005 below d, between the first two steps,
		// and up past 0.01 again above it.
		"a part that falls": para(4, 1, 1, 0, -10, 0.0005, 0.0105, 0.01),
	} {
		if _, err := ParseCurve(tag); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	// ROMM's own curve, which falls by 1e-4 at its seam, stands.
	if _, err := ParseCurve(para(3, 1.8, 1, 0, 1.0/16, 1.0/512)); err != nil {
		t.Errorf("ROMM's curve: %v", err)
	}
}

// Two curves are the same only if they are at every point of a table
// too, not only at the steps they are compared at.
func TestACurveIsComparedAtATablesPoints(t *testing.T) {
	tb := &table{v: make([]float64, 4097)}
	for k := range tb.v {
		tb.v[k] = SRGBCurve{}.Linear(float64(k) / 4096)
		if k%4 == 2 {
			tb.v[k] += 0.002 // between the steps, only
		}
	}
	if SameCurve(tb, SRGBCurve{}) || SameCurve(SRGBCurve{}, tb) {
		t.Error("a table off sRGB's curve between the steps taken for it")
	}
}

// A PNG's gAMA of 1/2.2 is served as Adobe RGB's gamma, which it is, in
// Adobe RGB's primaries; one of 1/2.4, of no known form, as sRGB's curve
// -- in a profile of a dozen bytes a channel, not a table -- and keyed by
// its own.
func TestServedGamma(t *testing.T) {
	g := Gamma(100000 / 45455.0)
	s, _ := Served(colorantsOf(adobeRGB), [3]Curve{g, g, g})
	if s.Curves[0] != gamma(563.0/256) || s.Name != "Adobe RGB (1998)" || !s.AsStored {
		t.Errorf("a gamma of 1/2.2 in Adobe RGB's primaries served as %v", s.Curves[0])
	}
	// In BT.709's, which with it make no named space: as sRGB, keyed apart.
	s, _ = Served(SRGBColorants, [3]Curve{g, g, g})
	if s.Curves[0] != (SRGBCurve{}) || s.Key == nil || s.AsStored {
		t.Errorf("a gamma of 1/2.2 in BT.709's primaries served as %v", s.Curves[0])
	}
	g = Gamma(2.4)
	s, _ = Served(SRGBColorants, [3]Curve{g, g, g})
	p, _ := Parse(s.Profile)
	if s.Curves[0] != (SRGBCurve{}) || s.Name != "sRGB" || s.Key == nil || len(p.Tags["rTRC"]) > 40 {
		t.Errorf("a gamma of 2.4 served as %q, %d bytes, keyed %q", s.Name, len(p.Tags["rTRC"]), s.Key)
	}
}

// A curve that is sRGB's only as far as 0.92, and steeper above, is not
// sRGB's: the whole of a curve is compared, not some few points of it.
func TestACurveIsComparedWhole(t *testing.T) {
	points := make([]uint16, 1024)
	for i := range points {
		v := float64(i) / 1023
		l := SRGBCurve{}.Linear(v)
		if v > 0.92 {
			l = min(1, SRGBCurve{}.Linear(0.92)+(v-0.92)*2.2)
		}
		points[i] = uint16(math.Round(l * 65535))
	}
	c, err := ParseCurve(curv(points...))
	if err != nil {
		t.Fatal(err)
	}
	if SameCurve(c, SRGBCurve{}) || Key(SRGBColorants, [3]Curve{c, c, c}) == nil || GreyKey(c) == nil {
		t.Error("a curve that is sRGB's only in part taken for sRGB's")
	}
}

// Of primaries no space is known by, converted into BT.2020's, any curve
// -- a known one, as gamma 1.8, or of no known form -- is served as
// sRGB's, which the profile holds; and primaries that differ by their
// last bits are served alike, and keyed alike.
func TestServedOfAnUnknownSpace(t *testing.T) {
	odd := [3][3]float64{{0.45, 0.24, 0.0151}, {0.35, 0.67, 0.0901}, {0.1601, 0.0801, 0.7201}}
	c, err := ParseCurve(curv(461)) // a gamma of 1.8
	if err != nil {
		t.Fatal(err)
	}
	s, err := Served(odd, [3]Curve{c, c, c})
	if err != nil {
		t.Fatal(err)
	}
	srgbTag, _ := curveTag(SRGBCurve{})
	p, _ := Parse(s.Profile)
	if !s.Converted || s.Curves[0] != (SRGBCurve{}) || !bytes.Equal(p.Tags["rTRC"], srgbTag) {
		t.Errorf("a gamma of 1.8, converted, served as %q", p.Tags["rTRC"][:4])
	}
	g := Gamma(1.6)
	s, _ = Served(odd, [3]Curve{g, g, g})
	p, _ = Parse(s.Profile)
	held, _ := p.Simple()
	if s.Curves[0] != (SRGBCurve{}) || !SameCurve(held[0], s.Curves[0]) {
		t.Error("a curve of no known form not served as sRGB's")
	}
	nudged := odd
	nudged[0][0] += 1.0 / 65536
	a, _ := Served(odd, [3]Curve{g, g, g})
	b, _ := Served(nudged, [3]Curve{g, g, g})
	if !bytes.Equal(a.Profile, b.Profile) || !bytes.Equal(a.Key, b.Key) {
		t.Error("primaries a last bit apart served, or keyed, apart")
	}
	// Nor three ten-thousandths, past any writer's rounding, but not past
	// the 1/500 they are served to.
	nudged[0][0] = odd[0][0] + 0.0003
	b, _ = Served(nudged, [3]Curve{g, g, g})
	if !bytes.Equal(a.Profile, b.Profile) {
		t.Error("primaries served to finer than 1/500")
	}
}

// Curves of one table's bytes are read once: the same curve, ==.
func TestOneTableIsReadOnce(t *testing.T) {
	p, _ := Parse(profile("RGB ", matrixProfile(curv(0, 1000, 30000, 65535))))
	curves, ok := p.Simple()
	if !ok || curves[0] != curves[1] || curves[1] != curves[2] {
		t.Error("one table's bytes read as three curves")
	}
}

// A table that falls a little at each point, less than the tolerance from
// one to the next, but far in all, and rises again between two of the
// steps the whole curve is checked at, is refused: each point is held to
// the highest before it.
func TestATableThatFallsSlowlyIsRefused(t *testing.T) {
	points := make([]uint16, 65536)
	for i := range points {
		v := float64(i) / 65535
		// Between the steps at 64*500 and 64*501: thirty points down, by
		// 0.0008 each, then thirty back up.
		if d := i - 64*500 - 1; d >= 0 && d < 61 {
			v -= 0.0008 * float64(min(d+1, 61-d))
		}
		points[i] = uint16(math.Round(v * 65535))
	}
	if _, err := ParseCurve(curv(points...)); err == nil {
		t.Error("a table that falls slowly taken")
	}
}

// systemProfiles is where macOS keeps its colour profiles.
const systemProfiles = "/System/Library/ColorSync/Profiles/"

// needSystemProfiles skips a test that is of macOS's profiles where there
// are none.
func needSystemProfiles(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(systemProfiles); err != nil {
		t.Skip("no macOS profiles here")
	}
}

// A served profile of a space whose own white is D65 gives the adaptation
// its colorants were made by, from D65 to D50 (chad), as ICC version 4
// requires; one of D50's own, ROMM's, has none to give.
func TestServedGivesItsAdaptation(t *testing.T) {
	sr := [3]Curve{SRGBCurve{}, SRGBCurve{}, SRGBCurve{}}
	p3, _ := Served(colorantsOf(chromaticities[12]), sr)
	p, _ := Parse(p3.Profile)
	chad := p.Tags["chad"]
	if len(chad) != 8+36 || string(chad[:4]) != "sf32" {
		t.Fatalf("Display P3's chad: %q", chad)
	}
	var m [3][3]float64
	for i := range 9 {
		m[i/3][i%3] = float64(int32(binary.BigEndian.Uint32(chad[8+4*i:]))) / 65536
	}
	if got := apply(m, whiteXYZ(chromaticities[12][3])); math.Abs(got[0]-0.9642) > 1e-3 || math.Abs(got[1]-1) > 1e-3 || math.Abs(got[2]-0.8249) > 1e-3 {
		t.Errorf("Display P3's chad takes D65 to %v, not D50", got)
	}
	g := [3]Curve{gamma(1.8), gamma(1.8), gamma(1.8)}
	romm, _ := Served(colorantsOf(romm), g)
	q, _ := Parse(romm.Profile)
	if _, ok := q.Tags["chad"]; ok || romm.Name != "ROMM RGB" {
		t.Errorf("ROMM's profile, of D50's own white, given a chad (%q)", romm.Name)
	}
}

// A photo converted out of a device's own primaries is served with sRGB's
// curve, whatever known curve its own profile had: every converted photo
// carries the one profile.
func TestAConvertedPhotoIsServedOneWay(t *testing.T) {
	odd := [3][3]float64{{0.45, 0.24, 0.0151}, {0.35, 0.67, 0.0901}, {0.1601, 0.0801, 0.7201}}
	a, _ := Served(odd, [3]Curve{gamma(1.8), gamma(1.8), gamma(1.8)})
	b, _ := Served(odd, [3]Curve{SRGBCurve{}, SRGBCurve{}, SRGBCurve{}})
	if !a.Converted || a.Curves[0] != (SRGBCurve{}) || !bytes.Equal(a.Profile, b.Profile) {
		t.Error("converted photos of two curves served apart")
	}
	if bytes.Equal(a.Key, b.Key) {
		t.Error("converted photos of two curves keyed alike")
	}
}

// Known primaries with a mix of known curves that is no named space's --
// BT.709's with gamma 1.8 on two channels and sRGB's on the third -- are
// served with sRGB's curve: the mix would tell its writer apart.
func TestARareMixIsNotServed(t *testing.T) {
	s, _ := Served(SRGBColorants, [3]Curve{gamma(1.8), gamma(1.8), SRGBCurve{}})
	if s.Curves != [3]Curve{SRGBCurve{}, SRGBCurve{}, SRGBCurve{}} || s.AsStored || s.Key == nil {
		t.Errorf("a rare mix served as %v", s.Curves)
	}
}
