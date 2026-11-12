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

// named are the spaces a rebuilt profile is called by, when its primaries
// are theirs: D50 colorants as their own profiles give them.
var named = []struct {
	name string
	xyz  [3][3]float64
}{
	{"sRGB", [3][3]float64{{0.4361, 0.2225, 0.0139}, {0.3851, 0.7169, 0.0971}, {0.1431, 0.0606, 0.7141}}},
	{"Display P3", [3][3]float64{{0.5151, 0.2412, -0.0011}, {0.2920, 0.6922, 0.0419}, {0.1571, 0.0666, 0.7841}}},
	{"Adobe RGB (1998)", [3][3]float64{{0.6097, 0.3111, 0.0195}, {0.2053, 0.6257, 0.0609}, {0.1492, 0.0632, 0.7446}}},
}

// Name is what a rebuilt profile of these primaries is called: a common
// space's name, or "RGB".
func Name(colorants [3][3]float64) string {
	for _, n := range named {
		close := true
		for i := range 3 {
			for j := range 3 {
				close = close && math.Abs(n.xyz[i][j]-colorants[i][j]) < 0.003
			}
		}
		if close {
			return n.name
		}
	}
	return "RGB"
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
	if _, ok := p.Simple(); !ok {
		return nil, errors.New("icc: only a simple profile is rebuilt")
	}
	colorants, err := p.Colorants()
	if err != nil {
		return nil, err
	}
	name := Name(colorants)
	type tag struct {
		sig  string
		data []byte
	}
	var tags []tag
	for _, sig := range []string{"wtpt", "rXYZ", "gXYZ", "bXYZ", "rTRC", "gTRC", "bTRC", "chad"} {
		if d, ok := p.Tags[sig]; ok {
			tags = append(tags, tag{sig, d})
		}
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
