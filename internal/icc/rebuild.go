package icc

import (
	"encoding/binary"
	"errors"
	"math"
	"unicode/utf16"
)

// Colorants returns a simple profile's three primaries -- red, green and
// blue -- as XYZ in the connection space (D50), from its rXYZ, gXYZ and
// bXYZ tags.
func (p *Profile) Colorants() ([3][3]float64, error) {
	var m [3][3]float64
	for i, t := range []string{"rXYZ", "gXYZ", "bXYZ"} {
		d := p.Tags[t]
		if len(d) < 20 || string(d[:4]) != "XYZ " {
			return m, errors.New("icc: no colorant " + t)
		}
		for j := range 3 {
			m[i][j] = float64(int32(binary.BigEndian.Uint32(d[8+4*j:]))) / 65536
		}
	}
	return m, nil
}

// SRGBCurve is sRGB's tone curve.
type SRGBCurve struct{}

func (SRGBCurve) Linear(v float64) float64 {
	v = clamp(v)
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

// SRGBColorants are sRGB's primaries, D50, as its own profile gives them.
var SRGBColorants = [3][3]float64{{0.4361, 0.2225, 0.0139}, {0.3851, 0.7169, 0.0971}, {0.1431, 0.0606, 0.7141}}

// d50 is an XYZ tag of the connection space's white, D50: the white point
// of every profile Shoebox writes, as of every display profile of ICC
// version 4.
var d50 = []byte("XYZ \x00\x00\x00\x00\x00\x00\xf6\xd6\x00\x01\x00\x00\x00\x00\xd3\x2d")

// adobeRGB and romm are the chromaticities of Adobe RGB (1998), under D65,
// and of ROMM RGB (ProPhoto), under D50: red, green, blue, then white.
var (
	adobeRGB = [4][2]float64{{0.64, 0.33}, {0.21, 0.71}, {0.15, 0.06}, {0.3127, 0.3290}}
	romm     = [4][2]float64{{0.7347, 0.2653}, {0.1596, 0.8404}, {0.0366, 0.0001}, {0.3457, 0.3585}}
)

// named are the spaces a photo is served in by name, with a profile of
// their own (Served), when its primaries and tone curve are theirs: D50
// colorants, worked out from their chromaticities as their own profiles
// are.
var named = []struct {
	name  string
	xyz   [3][3]float64
	curve Curve
}{
	{"sRGB", SRGBColorants, SRGBCurve{}},
	{"Display P3", colorantsOf(chromaticities[12]), SRGBCurve{}},
	{"Adobe RGB (1998)", colorantsOf(adobeRGB), gamma(563.0 / 256)},
	{"BT.709", colorantsOf(chromaticities[1]), bt709{}},
	{"BT.2020", colorantsOf(chromaticities[9]), bt709{}},
	{"ROMM RGB", colorantsOf(romm), gamma(1.8)},
}

// Space is a colour space as Shoebox serves it: its name, its primaries
// (D50 colorants) and tone curves, and the profile that holds them.
type Space struct {
	Name      string
	Colorants [3][3]float64
	Curves    [3]Curve
	Profile   []byte
}

// tablePoints is how many points a curve Shoebox knows no form of is
// drawn at, in the profile it is served in.
const tablePoints = 1000

// Served is the space a photo of these primaries and curves is served in:
// its profile written anew from its colour alone, so that nothing of the
// photo's own profile reaches what Shoebox serves -- not its header, which
// can name the device, its maker and a date, nor its tags' bytes, which
// can tell their writer apart, or carry data in a curve's low bits -- and
// two profiles of one space are served alike, whoever wrote them. A named
// space is served as its own; any other with its primaries rounded to
// 1/10000, each curve that is a known one (sRGB's, BT.709's, a gamma of
// 2.2 or 1.8, linear) as that, and any other drawn anew at a thousand
// points. The profile is of ICC version 4, its white point D50.
func Served(colorants [3][3]float64, curves [3]Curve) (Space, error) {
	s := Space{Name: Name(colorants, curves)}
	if n := namedSpace(colorants, curves); n >= 0 {
		s.Colorants = named[n].xyz
		s.Curves = [3]Curve{named[n].curve, named[n].curve, named[n].curve}
	} else {
		for i := range 3 {
			for j := range 3 {
				s.Colorants[i][j] = math.Round(colorants[i][j]*10000) / 10000
			}
			s.Curves[i] = servedCurve(curves[i])
		}
	}
	var trc [3][]byte
	for i, c := range s.Curves {
		var err error
		if trc[i], err = curveTag(c); err != nil {
			return Space{}, err
		}
	}
	xyz := func(v [3]float64) []byte {
		b := append([]byte("XYZ "), 0, 0, 0, 0)
		for _, c := range v {
			b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(c*65536))))
		}
		return b
	}
	s.Profile = write([]tag{
		{"wtpt", d50}, {"rXYZ", xyz(s.Colorants[0])}, {"gXYZ", xyz(s.Colorants[1])}, {"bXYZ", xyz(s.Colorants[2])},
		{"rTRC", trc[0]}, {"gTRC", trc[1]}, {"bTRC", trc[2]},
		{"desc", mluc(s.Name)}, {"cprt", mluc("No copyright, use freely")},
	})
	return s, nil
}

// namedSpace is the index in named of the space these primaries and
// curves are (Same), or -1.
func namedSpace(colorants [3][3]float64, curves [3]Curve) int {
	for i, n := range named {
		if Same(colorants, curves, n.xyz, n.curve) {
			return i
		}
	}
	return -1
}

// servedCurve is the curve a profile of c is served with: a known curve,
// if c is one (SameCurve), or c drawn anew at tablePoints points.
func servedCurve(c Curve) Curve {
	for _, k := range knownCurves {
		if SameCurve(c, k.curve) {
			return k.curve
		}
	}
	t := &table{v: make([]float64, tablePoints)}
	for i := range t.v {
		// As a curv tag holds it, to 1/65535.
		t.v[i] = math.Round(c.Linear(float64(i)/(tablePoints-1))*65535) / 65535
	}
	return t
}

// curveTag is the tag of a curve Served writes.
func curveTag(c Curve) ([]byte, error) {
	switch c := c.(type) {
	case SRGBCurve:
		return paraTag(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045), nil
	case bt709:
		return paraTag(3, 1/0.45, 1/1.099, 0.099/1.099, 1/4.5, 0.081), nil
	case linear:
		return append([]byte("curv"), 0, 0, 0, 0, 0, 0, 0, 0), nil
	case gamma:
		// As a para curve, whose gamma is held to 1/65536, not a curv's
		// 1/256: a PNG's gAMA is given to 1/100000.
		return paraTag(0, float64(c)), nil
	case *table:
		b := binary.BigEndian.AppendUint32(append([]byte("curv"), 0, 0, 0, 0), uint32(len(c.v)))
		for _, v := range c.v {
			b = binary.BigEndian.AppendUint16(b, uint16(math.Round(v*65535)))
		}
		return b, nil
	}
	return nil, errors.New("icc: a curve no profile is written of")
}

// paraTag is a para curve tag of the given kind and parameters.
func paraTag(kind uint16, params ...float64) []byte {
	b := binary.BigEndian.AppendUint16(append([]byte("para"), 0, 0, 0, 0), kind)
	b = append(b, 0, 0)
	for _, v := range params {
		b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(v*65536))))
	}
	return b
}

// Name is what a profile of these primaries and curves is called: a
// common space's name, if both are that space's (Same), or "RGB".
// Primaries alone would call BT.709, of sRGB's primaries but another
// curve, sRGB.
func Name(colorants [3][3]float64, curves [3]Curve) string {
	if n := namedSpace(colorants, curves); n >= 0 {
		return named[n].name
	}
	return "RGB"
}

// Key is what a space of these primaries and curves is known by, so that
// the same space, whichever profile or cICP gave it, however it was
// written, has the same key. Primaries, and each curve, that are a known
// space's (Same) are keyed by its name: profiles of one space differ by
// their writers' rounding, which a rounding of their own would split
// wherever a value fell near one of its edges (Apple's Display P3 and
// another's do). Others are keyed by their values rounded past what such
// writers differ by, which is the best an unknown space can be held to.
func Key(colorants [3][3]float64, curves [3]Curve) []byte {
	key := []byte("RGB ")
	if name := knownPrimaries(colorants); name != "" {
		key = append(append(key, 'n'), name...)
		key = append(key, 0)
	} else {
		key = append(key, 'r')
		for i := range 3 {
			for j := range 3 {
				key = binary.BigEndian.AppendUint32(key, uint32(int32(math.Round(colorants[i][j]*500))))
			}
		}
	}
	for _, c := range curves {
		key = curveKey(key, c)
	}
	return key
}

// GreyKey is what a grey space of this tone curve is known by, as Key
// knows a curve: nil for sRGB's, whose grey is the same photo untagged.
func GreyKey(c Curve) []byte {
	if SameCurve(c, SRGBCurve{}) {
		return nil
	}
	return curveKey([]byte("GRAY"), c)
}

// curveKey appends a curve's key to key: a known curve's name, or its
// light at a few points, rounded.
func curveKey(key []byte, c Curve) []byte {
	for _, k := range knownCurves {
		if SameCurve(c, k.curve) {
			key = append(append(key, 'n'), k.name...)
			return append(key, 0)
		}
	}
	key = append(key, 'r')
	for _, v := range []float64{0.02, 0.1, 0.25, 0.5, 0.75, 0.9, 0.97} {
		key = binary.BigEndian.AppendUint32(key, uint32(int32(math.Round(c.Linear(v)*1000))))
	}
	return key
}

// knownPrimaries is the name of the known primaries these are (Same), or
// "".
func knownPrimaries(colorants [3][3]float64) string {
	for _, k := range knownSpaces {
		if SamePrimaries(colorants, k.xyz) {
			return k.name
		}
	}
	return ""
}

// knownSpaces are the primaries a photo is commonly in, D50, as their
// profiles give them: what a cICP names, and the common working spaces.
var knownSpaces = []struct {
	name string
	xyz  [3][3]float64
}{
	{"BT.709", SRGBColorants}, // sRGB's
	{"Display P3", colorantsOf(chromaticities[12])},
	{"Adobe RGB (1998)", colorantsOf(adobeRGB)},
	{"BT.2020", colorantsOf(chromaticities[9])},
	{"ROMM", colorantsOf(romm)},
}

// knownCurves are the tone curves a photo is commonly in: what a cICP
// names, and the common working spaces'.
var knownCurves = []struct {
	name  string
	curve Curve
}{
	{"sRGB", SRGBCurve{}},
	{"BT.709", bt709{}},
	{"gamma 2.2", gamma(2.2)}, // Adobe RGB's, 563/256, among them
	{"gamma 1.8", gamma(1.8)}, // ROMM's
	{"linear", linear{}},
}

// ToSRGB is the matrix that takes linear light in a space of these
// colorants to linear light in sRGB's primaries, both D50, as profiles
// give them.
func ToSRGB(colorants [3][3]float64) [3][3]float64 {
	return mul(inv(columns(SRGBColorants)), columns(colorants))
}

// columns is the matrix whose columns are the colorants: RGB to XYZ.
func columns(c [3][3]float64) [3][3]float64 {
	var m [3][3]float64
	for i := range 3 {
		for j := range 3 {
			m[j][i] = c[i][j]
		}
	}
	return m
}

type tag struct {
	sig  string
	data []byte
}

// write is a version 4 display profile of these tags, its header naming
// no device, maker, creator or date.
func write(tags []tag) []byte {
	header := make([]byte, 128)
	binary.BigEndian.PutUint32(header[8:], 0x04300000)
	copy(header[12:], "mntr")
	copy(header[16:], "RGB ")
	copy(header[20:], "XYZ ")
	// A fixed date: the date a profile was made is no one's to know.
	for i, v := range []uint16{2000, 1, 1, 0, 0, 0} {
		binary.BigEndian.PutUint16(header[24+2*i:], v)
	}
	copy(header[36:], "acsp")
	// The connection space's illuminant, D50, as ICC gives it.
	for i, v := range []int32{0xf6d6, 0x10000, 0xd32d} {
		binary.BigEndian.PutUint32(header[68+4*i:], uint32(v))
	}

	table := binary.BigEndian.AppendUint32(nil, uint32(len(tags)))
	var data []byte
	offsetOf := map[string]int{} // tags of the same bytes share them, as rTRC, gTRC and bTRC often do
	start := 128 + 4 + 12*len(tags)
	for _, t := range tags {
		off, shared := offsetOf[string(t.data)]
		if !shared {
			off = start + len(data)
			offsetOf[string(t.data)] = off
			data = append(data, t.data...)
			for len(data)%4 != 0 {
				data = append(data, 0)
			}
		}
		table = append(table, t.sig...)
		table = binary.BigEndian.AppendUint32(table, uint32(off))
		table = binary.BigEndian.AppendUint32(table, uint32(len(t.data)))
	}
	out := append(append(header, table...), data...)
	binary.BigEndian.PutUint32(out, uint32(len(out)))
	return out
}

// mluc is a multiLocalizedUnicodeType of one record, in English.
func mluc(s string) []byte {
	units := utf16.Encode([]rune(s))
	b := append([]byte("mluc"), 0, 0, 0, 0)
	b = binary.BigEndian.AppendUint32(b, 1)  // records
	b = binary.BigEndian.AppendUint32(b, 12) // record size
	b = append(b, "enUS"...)
	b = binary.BigEndian.AppendUint32(b, uint32(2*len(units)))
	b = binary.BigEndian.AppendUint32(b, 28) // offset of the string
	for _, u := range units {
		b = binary.BigEndian.AppendUint16(b, u)
	}
	return b
}
