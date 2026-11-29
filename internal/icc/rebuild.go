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

// knownSpaces are the primaries a photo is commonly in, D50, as their
// profiles give them, with the white their own is (xy): what a cICP names,
// and the common working spaces.
var knownSpaces = []struct {
	name  string
	xyz   [3][3]float64
	white [2]float64
}{
	{"BT.709", SRGBColorants, chromaticities[1][3]}, // sRGB's
	{"Display P3", colorantsOf(chromaticities[12]), chromaticities[12][3]},
	{"Adobe RGB (1998)", colorantsOf(adobeRGB), adobeRGB[3]},
	{"BT.2020", colorantsOf(chromaticities[9]), chromaticities[9][3]},
	{"ROMM", colorantsOf(romm), romm[3]},
}

// knownCurves are the tone curves a photo is commonly in: what a cICP
// names, and the common working spaces'. All but linear light are served
// as they are; linear light, at 8 bits, would crush the shadows (every
// value below 0.002 of the light one code), so it is known, and keyed by
// its name, but served as sRGB's.
var knownCurves = []struct {
	name   string
	curve  Curve
	served bool
}{
	{"sRGB", SRGBCurve{}, true},
	{"BT.709", bt709{}, true},
	{"gamma 2.2", gamma(563.0 / 256), true}, // Adobe RGB's own, and 2.2 as others write it
	{"gamma 1.8", gamma(1.8), true},         // ROMM's
	{"linear", linear{}, false},
}

// named are the spaces a photo is served in that are called by a name:
// their primaries' and their curve's.
var named = []struct{ name, primaries, curve string }{
	{"sRGB", "BT.709", "sRGB"},
	{"Display P3", "Display P3", "sRGB"},
	{"Adobe RGB (1998)", "Adobe RGB (1998)", "gamma 2.2"},
	{"BT.709", "BT.709", "BT.709"},
	{"BT.2020", "BT.2020", "BT.709"},
	{"ROMM RGB", "ROMM", "gamma 1.8"},
}

// Space is a colour space as Shoebox serves it: its name, its primaries
// (D50 colorants) and tone curves, and the profile that holds them; the
// key of the space the photo was in (Key); whether its primaries are
// another's than the photo's (Converted), so that its light must be taken
// into them (Between); and whether the profile holds the photo's own
// primaries and curves, so that its values as stored are what the profile
// describes (AsStored) -- false where they are converted, or a curve is
// served as sRGB's, and the photo must be encoded anew to be shown in it.
type Space struct {
	Name      string
	Colorants [3][3]float64
	Curves    [3]Curve
	Profile   []byte
	Key       []byte
	Converted bool
	AsStored  bool
}

// Served is the space a photo of these primaries and curves is served in,
// its profile written anew from known values alone, so that nothing of
// the photo's own profile reaches what Shoebox serves -- not its header,
// which can name the device, its maker and a date, nor its tags' bytes,
// which can tell their writer apart, or carry data in a curve's low bits,
// nor a space of a device's own -- and a photo of one space is served
// alike, whoever wrote its profile. A rendition is encoded anew, from
// linear light, so the space it is served in need not be the photo's:
// primaries that are a known space's (SamePrimaries) are served as that
// space's, and others are converted into BT.2020's, which hold nearly
// every colour there is (Converted), with sRGB's curve. The photo's own
// curve is served where, with its primaries, it is a named space's, one
// curve for all three: any other -- of no known form, linear light, which
// 8 bits hold badly, or a rarer mix of known ones, which would tell its
// writer apart -- is served as sRGB's.
//
// Its Key is what the space the photo is in is known by, so that its
// pixels are hashed by what they mean: its primaries by their name, or
// their own values rounded to 1/500, and each curve by its name, or, if it
// is of no known form, by its light at a few points, rounded. So the same
// photo, whichever profile or cICP gave its space, however it was written,
// has one key -- an unknown space as near as the rounding holds it -- and
// one key is always served as one profile. Nil for sRGB, which is the same
// photo untagged.
func Served(colorants [3][3]float64, curves [3]Curve) (Space, error) {
	var s Space
	key := []byte("RGB ")
	primaries := ""
	white := chromaticities[9][3] // BT.2020's, of a space converted into it
	for _, k := range knownSpaces {
		if SamePrimaries(colorants, k.xyz) {
			s.Colorants, primaries, white = k.xyz, k.name, k.white
			key = append(append(key, 'n'), k.name...)
			key = append(key, 0)
			break
		}
	}
	exactly := true
	if primaries == "" {
		// Keyed by its own, rounded, so that its pixels are hashed by what
		// they mean; served in BT.2020's, into which its light is taken: a
		// space of a device's own would tell the device apart.
		key = append(key, 'r')
		for i := range 3 {
			for j := range 3 {
				key = binary.BigEndian.AppendUint32(key, uint32(int32(math.Round(colorants[i][j]*500))))
			}
		}
		s.Colorants, primaries = colorantsOf(chromaticities[9]), "BT.2020"
		s.Converted, exactly = true, false
	}
	// The photo's own curves are served only where, with its primaries,
	// they are a named space's, one curve for all three (or sRGB's, which
	// any other is served as): a rarer mix of known values would tell its
	// writer apart too, as a device's own primaries would. A converted
	// photo is served with sRGB's curve whatever its own.
	var own [3]string
	for i, c := range curves {
		key = curveKey(key, c)
		if name, known := knownCurve(c); known && servedAsItIs(name) {
			own[i] = name
		}
	}
	keep := !s.Converted && own[0] != "" && own[0] == own[1] && own[1] == own[2] && (own[0] == "sRGB" || isNamed(primaries, own[0]))
	served := [3]string{"sRGB", "sRGB", "sRGB"}
	if keep {
		served = own
	} else {
		exactly = false
	}
	for i := range served {
		for _, k := range knownCurves {
			if k.name == served[i] {
				s.Curves[i] = k.curve
			}
		}
	}
	s.Name = "RGB"
	for _, n := range named {
		if n.primaries == primaries && served == [3]string{n.curve, n.curve, n.curve} {
			s.Name = n.name
		}
	}
	if s.Name != "sRGB" || !exactly {
		s.Key = key
	}
	s.AsStored = exactly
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
	tags := []tag{
		{"wtpt", d50}, {"rXYZ", xyz(s.Colorants[0])}, {"gXYZ", xyz(s.Colorants[1])}, {"bXYZ", xyz(s.Colorants[2])},
		{"rTRC", trc[0]}, {"gTRC", trc[1]}, {"bTRC", trc[2]},
	}
	// A version 4 display profile's white point is D50's; where the space's
	// own white is another (D65, for all but ROMM), its colorants are
	// adapted from it, and the adaptation is given (chad), as the format
	// requires.
	if w := whiteXYZ(white); math.Abs(w[0]-0.9642) > 1e-3 || math.Abs(w[2]-0.8249) > 1e-3 {
		chad := append([]byte("sf32"), 0, 0, 0, 0)
		for _, row := range adaptation(w) {
			for _, v := range row {
				chad = binary.BigEndian.AppendUint32(chad, uint32(int32(math.Round(v*65536))))
			}
		}
		tags = append(tags, tag{"chad", chad})
	}
	tags = append(tags, tag{"desc", mluc(s.Name)}, tag{"cprt", mluc("No copyright, use freely")})
	s.Profile = write(tags)
	return s, nil
}

// isNamed reports whether primaries and a curve, by their names, are a
// named space's.
func isNamed(primaries, curve string) bool {
	for _, n := range named {
		if n.primaries == primaries && n.curve == curve {
			return true
		}
	}
	return false
}

// servedAsItIs reports whether the known curve of this name is served as
// it is (knownCurves).
func servedAsItIs(name string) bool {
	for _, k := range knownCurves {
		if k.name == name {
			return k.served
		}
	}
	return false
}

// knownCurve is the name of the known curve c is (SameCurve), and whether
// it is one.
func knownCurve(c Curve) (string, bool) {
	for _, k := range knownCurves {
		if SameCurve(c, k.curve) {
			return k.name, true
		}
	}
	return "", false
}

// curveTag is the tag of a known curve.
func curveTag(c Curve) ([]byte, error) {
	switch c := c.(type) {
	case SRGBCurve:
		return paraTag(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045), nil
	case bt709:
		return paraTag(3, 1/0.45, 1/1.099, 0.099/1.099, 1/4.5, 0.081), nil
	case linear:
		return append([]byte("curv"), 0, 0, 0, 0, 0, 0, 0, 0), nil
	case gamma:
		return paraTag(0, float64(c)), nil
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

// Name is what a photo of these primaries and curves is served as
// (Served): a common space's name, or "RGB". Primaries alone would call
// BT.709, of sRGB's primaries but another curve, sRGB.
func Name(colorants [3][3]float64, curves [3]Curve) string {
	s, _ := Served(colorants, curves)
	return s.Name
}

// Key is the key of the space of these primaries and curves (Served).
func Key(colorants [3][3]float64, curves [3]Curve) []byte {
	s, _ := Served(colorants, curves)
	return s.Key
}

// GreyKey is what a grey space of this tone curve is known by, as Served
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
	if name, ok := knownCurve(c); ok {
		key = append(append(key, 'n'), name...)
		return append(key, 0)
	}
	key = append(key, 'r')
	for _, v := range []float64{0.02, 0.1, 0.25, 0.5, 0.75, 0.9, 0.97} {
		key = binary.BigEndian.AppendUint32(key, uint32(int32(math.Round(c.Linear(v)*1000))))
	}
	return key
}

// ToSRGB is the matrix that takes linear light in a space of these
// colorants to linear light in sRGB's primaries, both D50, as profiles
// give them.
func ToSRGB(colorants [3][3]float64) [3][3]float64 {
	return Between(colorants, SRGBColorants)
}

// Between is the matrix that takes linear light in a space of colorants
// from to linear light in one of colorants to, both D50.
func Between(from, to [3][3]float64) [3][3]float64 {
	return mul(inv(columns(to)), columns(from))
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
