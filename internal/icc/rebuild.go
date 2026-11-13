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
// a rebuilt profile is given where the original's cannot be used.
var d50 = []byte("XYZ \x00\x00\x00\x00\x00\x00\xf6\xd6\x00\x01\x00\x00\x00\x00\xd3\x2d")

// named are the spaces a rebuilt profile is called by, when its primaries
// and tone curve are theirs: D50 colorants as their own profiles give
// them.
var named = []struct {
	name  string
	xyz   [3][3]float64
	curve Curve
}{
	{"sRGB", SRGBColorants, SRGBCurve{}},
	{"Display P3", [3][3]float64{{0.5151, 0.2412, -0.0011}, {0.2920, 0.6922, 0.0419}, {0.1571, 0.0666, 0.7841}}, SRGBCurve{}},
	{"Adobe RGB (1998)", [3][3]float64{{0.6097, 0.3111, 0.0195}, {0.2053, 0.6257, 0.0609}, {0.1492, 0.0632, 0.7446}}, gamma(563.0 / 256)},
}

// MakeOf makes the profile of a space of these colorants (D50, as Name
// takes them) and this curve, as Rebuild would make it of the space's own:
// for a photo that says its space (a PNG's cICP, or gAMA and cHRM) and
// gives no profile of it.
func MakeOf(colorants [3][3]float64, curve Curve) ([]byte, error) {
	xyz := func(v [3]float64) []byte {
		b := append([]byte("XYZ "), 0, 0, 0, 0)
		for _, c := range v {
			b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(c*65536))))
		}
		return b
	}
	var trc []byte
	switch c := curve.(type) {
	case SRGBCurve:
		trc = paraTag(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045)
	case bt709:
		trc = paraTag(3, 1/0.45, 1/1.099, 0.099/1.099, 1/4.5, 0.081)
	case linear:
		trc = append([]byte("curv"), 0, 0, 0, 0, 0, 0, 0, 0)
	case gamma:
		// As a para curve, whose gamma is held to 1/65536, not a curv's
		// 1/256: a PNG's gAMA is given to 1/100000.
		trc = paraTag(0, float64(c))
	default:
		return nil, errors.New("icc: a curve no profile is made of")
	}
	p := &Profile{Version: 4, Space: "RGB ", PCS: "XYZ ", Tags: map[string][]byte{
		"wtpt": d50, "rXYZ": xyz(colorants[0]), "gXYZ": xyz(colorants[1]), "bXYZ": xyz(colorants[2]),
		"rTRC": trc, "gTRC": trc, "bTRC": trc,
	}}
	return Rebuild(p, 4)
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
	for _, n := range named {
		if Same(colorants, curves, n.xyz, n.curve) {
			return n.name
		}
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
	if sameCurve(c, SRGBCurve{}) {
		return nil
	}
	return curveKey([]byte("GRAY"), c)
}

// curveKey appends a curve's key to key: a known curve's name, or its
// light at a few points, rounded.
func curveKey(key []byte, c Curve) []byte {
	for _, k := range knownCurves {
		if sameCurve(c, k.curve) {
			key = append(append(key, 'n'), k.name...)
			return append(key, 0)
		}
	}
	key = append(key, 'r')
	for _, v := range samples {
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
	{"Display P3", named[1].xyz},
	{"Adobe RGB (1998)", named[2].xyz},
	{"BT.2020", colorantsOf(chromaticities[9])},
	{"ROMM", [3][3]float64{{0.7977, 0.2880, 0}, {0.1352, 0.7119, 0}, {0.0313, 0.0001, 0.8249}}},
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

// Rebuild makes, of a simple profile, one that holds its colour and
// nothing else: its white point, primaries, tone curves and chromatic
// adaptation, if it has one, copied as they are; a description that is
// only the space's name (Name); and a header that names no device, maker,
// creator or date. A photo's profile can name the camera or the app that
// made it, and its date, and what Shoebox serves carries none of that.
// The profile is of the version the original was (2 or 4), so that its
// tags are of types that version has.
func Rebuild(p *Profile, version byte) ([]byte, error) {
	curves, ok := p.Simple()
	if !ok {
		return nil, errors.New("icc: only a simple profile is rebuilt")
	}
	colorants, err := p.Colorants()
	if err != nil {
		return nil, err
	}
	name := Name(colorants, curves)
	type tag struct {
		sig  string
		data []byte
	}
	var tags []tag
	// Each written anew, of its type's own length and nothing past it,
	// its reserved bytes zero: a tag declared longer than its value, or
	// overlapping another, carries nothing more across.
	for _, sig := range []string{"wtpt", "rXYZ", "gXYZ", "bXYZ", "rTRC", "gTRC", "bTRC", "chad"} {
		d, ok := p.Tags[sig]
		if !ok {
			continue
		}
		if sig == "wtpt" {
			if exact, ok := exactly(d); ok && string(exact[:4]) == "XYZ " {
				tags = append(tags, tag{sig, exact})
			}
			continue
		}
		exact, ok := exactly(d)
		if !ok {
			if sig == "chad" {
				continue // not needed to draw the colour; dropped if odd
			}
			return nil, errors.New("icc: tag " + sig + " is of no type a rebuilt profile holds")
		}
		tags = append(tags, tag{sig, exact})
	}
	// Every display profile has a white point; one the original lacks, or
	// that is not an XYZ value, is the connection space's own.
	if len(tags) == 0 || tags[0].sig != "wtpt" {
		tags = append([]tag{{"wtpt", d50}}, tags...)
	}
	if version >= 4 {
		tags = append(tags, tag{"desc", mluc(name)}, tag{"cprt", mluc("No copyright, use freely")})
	} else {
		tags = append(tags, tag{"desc", textDescription(name)}, tag{"cprt", text("No copyright, use freely")})
	}

	header := make([]byte, 128)
	if version >= 4 {
		binary.BigEndian.PutUint32(header[8:], 0x04300000)
	} else {
		binary.BigEndian.PutUint32(header[8:], 0x02400000)
	}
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
	return out, nil
}

// exactly is a tag's value of one of the types a rebuilt profile holds
// (XYZ, curv, para, sf32 of a 3x3 matrix), of its type's length and
// nothing past it, its reserved bytes zero; false if it is none of those.
func exactly(d []byte) ([]byte, bool) {
	if len(d) < 12 {
		return nil, false
	}
	// In 64 bits: a count read from the file must not wrap on a 32-bit
	// machine into a length that passes.
	var n uint64
	switch string(d[:4]) {
	case "XYZ ":
		n = 20
	case "curv":
		n = 12 + 2*uint64(binary.BigEndian.Uint32(d[8:]))
	case "para":
		if fn := int(binary.BigEndian.Uint16(d[8:])); fn < len(paraCounts) {
			n = 12 + 4*uint64(paraCounts[fn])
		}
	case "sf32":
		n = 8 + 4*9
	}
	if n == 0 || n > uint64(len(d)) {
		return nil, false
	}
	out := append([]byte{}, d[:n]...)
	clear(out[4:8])
	if string(out[:4]) == "para" {
		clear(out[10:12])
	}
	return out, true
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

// textDescription is version 2's textDescriptionType: ASCII, with empty
// Unicode and ScriptCode parts.
func textDescription(s string) []byte {
	b := append([]byte("desc"), 0, 0, 0, 0)
	b = binary.BigEndian.AppendUint32(b, uint32(len(s)+1))
	b = append(append(b, s...), 0)
	b = append(b, make([]byte, 4+4)...)    // Unicode language and count
	b = append(b, make([]byte, 2+1+67)...) // ScriptCode code, count and its 67 bytes
	return b
}

// text is version 2's textType.
func text(s string) []byte {
	return append(append(append([]byte("text"), 0, 0, 0, 0), s...), 0)
}
