package exif

import (
	"encoding/binary"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// ent is an IFD entry to write: its tag, type and count, and its values'
// bytes in the byte order given.
type ent struct {
	tag, typ uint16
	count    uint32
	enc      func(binary.AppendByteOrder) []byte
}

func asc(tag uint16, s string) ent {
	return ent{tag, typASCII, uint32(len(s) + 1), func(binary.AppendByteOrder) []byte { return append([]byte(s), 0) }}
}

func raw(tag, typ uint16, count uint32, b []byte) ent {
	return ent{tag, typ, count, func(binary.AppendByteOrder) []byte { return b }}
}

func shorts(tag uint16, vs ...uint16) ent {
	return ent{tag, typShort, uint32(len(vs)), func(o binary.AppendByteOrder) []byte {
		var b []byte
		for _, v := range vs {
			b = o.AppendUint16(b, v)
		}
		return b
	}}
}

func long(tag uint16, v uint32) ent {
	return ent{tag, typLong, 1, func(o binary.AppendByteOrder) []byte { return o.AppendUint32(nil, v) }}
}

// rats is RATIONALs, of numerators and denominators in turn.
func rats(tag uint16, nd ...uint32) ent {
	return ent{tag, typRational, uint32(len(nd) / 2), func(o binary.AppendByteOrder) []byte {
		var b []byte
		for _, v := range nd {
			b = o.AppendUint32(b, v)
		}
		return b
	}}
}

// utf16le is s as Windows's XP tags hold it: UTF-16LE, NUL-terminated.
func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return append(b, 0, 0)
}

func xpTag(tag uint16, s string) ent {
	b := utf16le(s)
	return raw(tag, typByte, uint32(len(b)), b)
}

// writeIFD appends an IFD of es to b, then the values too long for an
// entry; the next IFD is none.
func writeIFD(b []byte, o binary.AppendByteOrder, es []ent) []byte {
	at := len(b)
	data := at + 2 + 12*len(es) + 4
	var tail []byte
	b = o.AppendUint16(b, uint16(len(es)))
	for _, e := range es {
		v := e.enc(o)
		b = o.AppendUint16(b, e.tag)
		b = o.AppendUint16(b, e.typ)
		b = o.AppendUint32(b, e.count)
		if len(v) <= 4 {
			b = append(b, (append(v, 0, 0, 0, 0))[:4]...)
			continue
		}
		b = o.AppendUint32(b, uint32(data+len(tail)))
		tail = append(tail, v...)
		if len(tail)%2 != 0 {
			tail = append(tail, 0)
		}
	}
	b = o.AppendUint32(b, 0)
	return append(b, tail...)
}

// file writes a TIFF structure: IFD0 of ifd0, and, if they are not nil,
// an Exif IFD and a GPS IFD, which IFD0 points at.
func file(o binary.AppendByteOrder, ifd0, exifIFD, gps []ent) []byte {
	b := []byte("MM")
	if o == binary.LittleEndian {
		b = []byte("II")
	}
	b = o.AppendUint16(b, 42)
	b = o.AppendUint32(b, 0) // IFD0's place, below
	ifd0 = append([]ent{}, ifd0...)
	if exifIFD != nil {
		ifd0 = append(ifd0, long(tagExifIFD, uint32(len(b))))
		b = writeIFD(b, o, exifIFD)
	}
	if gps != nil {
		ifd0 = append(ifd0, long(tagGPSIFD, uint32(len(b))))
		b = writeIFD(b, o, gps)
	}
	if o == binary.LittleEndian {
		binary.LittleEndian.PutUint32(b[4:], uint32(len(b)))
	} else {
		binary.BigEndian.PutUint32(b[4:], uint32(len(b)))
	}
	return writeIFD(b, o, ifd0)
}

var orders = []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian}

// aPhoto's tags, of a photo with every field Read reads given.
func aPhoto() (ifd0, exifIFD, gps []ent) {
	ifd0 = []ent{
		asc(tagImageDescription, "  A long walk  "),
		asc(tagMake, "Maker"),
		asc(tagModel, "Model 7"),
		shorts(tagOrientation, 6),
		asc(tagArtist, "Ann Example"),
		raw(tagCopyright, typASCII, 23, []byte("(c) Ann Example\x00(c) Ed\x00")),
		xpTag(tagXPTitle, "Le café"),
		xpTag(tagXPComment, "A comment"),
		xpTag(tagXPSubject, "A subject"),
		xpTag(tagXPKeywords, "lake; ; walk;autumn "),
	}
	exifIFD = []ent{
		rats(tagExposureTime, 1, 250),
		rats(tagFNumber, 18, 10),
		shorts(tagISO, 400),
		ent{tagExposureBias, typSRational, 1, func(o binary.AppendByteOrder) []byte {
			return o.AppendUint32(o.AppendUint32(nil, uint32(0xffffffff-2)), 3)
		}}, // -3/3
		shorts(tagFlash, 0x19),
		asc(tagDateTimeOriginal, "2024:06:21 18:30:05"),
		asc(tagOffsetTimeOriginal, "+02:00"),
		asc(tagSubSecTimeOriginal, "25"),
		rats(tagFocalLength, 66, 10),
		raw(tagUserComment, typUndefined, 17, []byte("ASCII\x00\x00\x00On a hill")),
		shorts(tagFocalLength35mm, 26),
		asc(tagLensMake, "Lens Maker"),
		asc(tagLensModel, "Lens 2"),
	}
	gps = []ent{
		asc(gpsLatitudeRef, "N"),
		rats(gpsLatitude, 35, 1, 10, 1, 20, 1),
		asc(gpsLongitudeRef, "W"),
		rats(gpsLongitude, 150, 1, 2025, 100, 0, 1),
		raw(gpsAltitudeRef, typByte, 1, []byte{0}),
		rats(gpsAltitude, 1505, 100),
		rats(gpsTimeStamp, 16, 1, 30, 1, 455, 100),
		asc(gpsStatus, "A"),
		asc(gpsImgDirectionRef, "M"),
		rats(gpsImgDirection, 2705, 10),
		asc(gpsDateStamp, "2024:06:21"),
		rats(gpsHPositioningErr, 5, 1),
	}
	return
}

func TestRead(t *testing.T) {
	zone := time.FixedZone("", 2*3600)
	gpsAt := time.Date(2024, 6, 21, 16, 30, 4, 550_000_000, time.UTC)
	want := &Metadata{
		ImageDescription: "A long walk",
		Artist:           "Ann Example",
		Copyright:        "(c) Ann Example",
		CopyrightEditor:  "(c) Ed",
		UserComment:      "On a hill",
		XPTitle:          "Le café",
		XPComment:        "A comment",
		XPSubject:        "A subject",
		XPKeywords:       []string{"lake", "walk", "autumn"},
		Make:             "Maker",
		Model:            "Model 7",
		LensMake:         "Lens Maker",
		LensModel:        "Lens 2",
		ExposureTime:     Rational{1, 250},
		FNumber:          Rational{18, 10},
		FocalLength:      Rational{66, 10},
		FocalLength35mm:  26,
		ISO:              400,
		ExposureBias:     SRational{-3, 3},
		Flash:            &Flash{Fired: true},
		Taken:            &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 250_000_000, zone), Zoned: true},
		Place: &Place{
			Latitude:  35 + 10.0/60 + 20.0/3600,
			Longitude: -(150 + 20.25/60),
			Altitude:  ptr(15.05),
			Direction: &Direction{Degrees: 270.5, Magnetic: true},
			Accuracy:  ptr(5),
		},
		GPSTime: &gpsAt,
	}
	for _, o := range orders {
		ifd0, exifIFD, gps := aPhoto()
		got, err := Read(file(o, ifd0, exifIFD, gps))
		if err != nil {
			t.Fatalf("%v: %v", o, err)
		}
		same(t, o.String(), got, want)
		// The orientation is still read of the same bytes.
		if v, err := Orientation(file(o, ifd0, exifIFD, gps)); err != nil || v != 6 {
			t.Errorf("%v: orientation %d, %v", o, v, err)
		}
	}
}

// same fails t if got is not want, the times compared as instants and by
// their offsets, the floats within a nanodegree.
func same(t *testing.T, name string, got, want *Metadata) {
	t.Helper()
	g, w := *got, *want
	switch gt, wt := g.Taken, w.Taken; {
	case (gt == nil) != (wt == nil):
		t.Errorf("%s: taken %v, want %v", name, gt, wt)
	case gt != nil:
		_, gOff := gt.At.Zone()
		_, wOff := wt.At.Zone()
		if !gt.At.Equal(wt.At) || gOff != wOff || gt.Zoned != wt.Zoned {
			t.Errorf("%s: taken %v (zoned %v), want %v (zoned %v)", name, gt.At, gt.Zoned, wt.At, wt.Zoned)
		}
	}
	if (g.GPSTime == nil) != (w.GPSTime == nil) || g.GPSTime != nil && !g.GPSTime.Equal(*w.GPSTime) {
		t.Errorf("%s: GPS time %v, want %v", name, g.GPSTime, w.GPSTime)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	nearPtr := func(a, b *float64) bool { return (a == nil) == (b == nil) && (a == nil || near(*a, *b)) }
	switch gp, wp := g.Place, w.Place; {
	case (gp == nil) != (wp == nil):
		t.Errorf("%s: place %s, want %s", name, show(gp), show(wp))
	case gp != nil:
		if !near(gp.Latitude, wp.Latitude) || !near(gp.Longitude, wp.Longitude) ||
			!nearPtr(gp.Altitude, wp.Altitude) || !nearPtr(gp.Accuracy, wp.Accuracy) ||
			(gp.Direction == nil) != (wp.Direction == nil) ||
			gp.Direction != nil && (!near(gp.Direction.Degrees, wp.Direction.Degrees) || gp.Direction.Magnetic != wp.Direction.Magnetic) {
			t.Errorf("%s: place %s, want %s", name, show(gp), show(wp))
		}
	}
	g.Taken, w.Taken, g.GPSTime, w.GPSTime, g.Place, w.Place = nil, nil, nil, nil, nil, nil
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s:\n got %+v\nwant %+v", name, g, w)
	}
}

func show(p *Place) string {
	if p == nil {
		return "none"
	}
	s := func(f *float64) string {
		if f == nil {
			return "nil"
		}
		return strconv.FormatFloat(*f, 'f', -1, 64)
	}
	d := "nil"
	if p.Direction != nil {
		d = s(&p.Direction.Degrees)
		if p.Direction.Magnetic {
			d += " magnetic"
		}
	}
	return "lat " + s(&p.Latitude) + " lon " + s(&p.Longitude) + " alt " + s(p.Altitude) + " dir " + d + " acc " + s(p.Accuracy)
}

// A photo whose EXIF is IFD0 alone -- a scanner's, say -- has its
// description and camera, and no time or place.
func TestReadIFD0Alone(t *testing.T) {
	for _, o := range orders {
		got, err := Read(file(o, []ent{asc(tagMake, "Scanner Co"), asc(tagImageDescription, "Grandma")}, nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		same(t, o.String(), got, &Metadata{Make: "Scanner Co", ImageDescription: "Grandma"})
	}
}

// Each field given otherwise than the format says is left out, and the
// others are read as ever.
func TestReadLeavesOutWhatIsNotAsTheFormatSays(t *testing.T) {
	// noExif is m with no Exif IFD's fields: IFD0's and the GPS IFD's.
	noExif := func(m *Metadata) {
		*m = Metadata{ImageDescription: m.ImageDescription, Artist: m.Artist, Copyright: m.Copyright, CopyrightEditor: m.CopyrightEditor,
			XPTitle: m.XPTitle, XPComment: m.XPComment, XPSubject: m.XPSubject, XPKeywords: m.XPKeywords,
			Make: m.Make, Model: m.Model, Place: m.Place, GPSTime: m.GPSTime}
	}
	type change struct {
		in   int // 0: IFD0, 1: Exif, 2: GPS
		e    ent // in place of the tag's entry, or added if it has none
		drop bool
		want func(*Metadata)
	}
	// With no place, there is no time of a fix either.
	noPlace := func(m *Metadata) { m.Place, m.GPSTime = nil, nil }
	noTaken := func(m *Metadata) { m.Taken = nil }
	noFix := func(m *Metadata) { m.Place, m.GPSTime = nil, nil }
	cases := map[string]change{
		"a description not UTF-8":              {0, raw(tagImageDescription, typASCII, 4, []byte("F\xf8r\x00")), false, func(m *Metadata) { m.ImageDescription = "" }},
		"a description of UTF8":                {0, raw(tagImageDescription, typUTF8, 6, []byte("S\xc3\xb8en\x00")), false, func(m *Metadata) { m.ImageDescription = "Søen" }},
		"a model of UTF8 not UTF-8":            {0, raw(tagModel, typUTF8, 3, []byte("\xf8x\x00")), false, func(m *Metadata) { m.Model = "" }},
		"an editor's copyright alone":          {0, raw(tagCopyright, typASCII, 6, []byte(" \x00Ed\x00\x00")), false, func(m *Metadata) { m.Copyright, m.CopyrightEditor = "", "Ed" }},
		"a photographer's copyright alone":     {0, asc(tagCopyright, "Ann"), false, func(m *Metadata) { m.Copyright, m.CopyrightEditor = "Ann", "" }},
		"a copyright of UTF8":                  {0, raw(tagCopyright, typUTF8, 8, []byte("Ann\x00S\xc3\xb8\x00")), false, func(m *Metadata) { m.Copyright, m.CopyrightEditor = "Ann", "Sø" }},
		"a copyright's editor not ended":       {0, raw(tagCopyright, typASCII, 16, []byte("(c) Ann\x00 Example")), false, func(m *Metadata) { m.Copyright, m.CopyrightEditor = "(c) Ann", "" }},
		"a copyright of three parts":           {0, raw(tagCopyright, typASCII, 7, []byte("A\x00B\x00C\x00\x00")), false, func(m *Metadata) { m.Copyright, m.CopyrightEditor = "A", "B" }},
		"a copyright not UTF-8":                {0, raw(tagCopyright, typASCII, 6, []byte("A\x00\xf8\x00\x00\x00")), false, func(m *Metadata) { m.Copyright, m.CopyrightEditor = "A", "" }},
		"a copyright of BYTEs":                 {0, raw(tagCopyright, typByte, 4, []byte("Ann\x00")), false, func(m *Metadata) { m.Copyright, m.CopyrightEditor = "", "" }},
		"a description of spaces":              {0, asc(tagImageDescription, "    "), false, func(m *Metadata) { m.ImageDescription = "" }},
		"a make of BYTEs":                      {0, raw(tagMake, typByte, 6, []byte("Maker\x00")), false, func(m *Metadata) { m.Make = "" }},
		"a model past the bytes":               {0, raw(tagModel, typASCII, 1<<30, nil), false, func(m *Metadata) { m.Model, m.CutShort = "", true }},
		"a make past the bytes":                {0, ent{tagMake, typASCII, 8, func(o binary.AppendByteOrder) []byte { return o.AppendUint32(nil, 0xffff0000) }}, false, func(m *Metadata) { m.Make, m.CutShort = "", true }},
		"an ISO of an IFD":                     {1, ent{tagISO, typIFD, 1, func(o binary.AppendByteOrder) []byte { return o.AppendUint32(nil, 400) }}, false, func(m *Metadata) { m.ISO = 0 }},
		"a flash of an IFD":                    {1, ent{tagFlash, typIFD, 1, func(o binary.AppendByteOrder) []byte { return o.AppendUint32(nil, 1) }}, false, func(m *Metadata) { m.Flash = nil }},
		"an artist of no type":                 {0, raw(tagArtist, 99, 4, []byte("Ann\x00")), false, func(m *Metadata) { m.Artist = "" }},
		"an XP title of odd length":            {0, raw(tagXPTitle, typByte, 5, []byte{'A', 0, 'B', 0, 'C'}), false, func(m *Metadata) { m.XPTitle = "" }},
		"an XP title padded":                   {0, raw(tagXPTitle, typByte, 7, []byte{'A', 0, 'B', 0, 0, 0, ' '}), false, func(m *Metadata) { m.XPTitle = "AB" }},
		"an XP title half a pair":              {0, raw(tagXPTitle, typByte, 6, []byte{'A', 0, 0x3d, 0xd8, 0, 0}), false, func(m *Metadata) { m.XPTitle = "" }},
		"an XP title a low first":              {0, raw(tagXPTitle, typByte, 8, []byte{0x00, 0xdc, 0x3d, 0xd8, 'A', 0, 0, 0}), false, func(m *Metadata) { m.XPTitle = "" }},
		"an XP title of SHORTs":                {0, shorts(tagXPTitle, 'A', 0), false, func(m *Metadata) { m.XPTitle = "" }},
		"no XP keywords but ;":                 {0, xpTag(tagXPKeywords, " ; ;"), false, func(m *Metadata) { m.XPKeywords = nil }},
		"an exposure of 0":                     {1, rats(tagExposureTime, 0, 1), false, func(m *Metadata) { m.ExposureTime = Rational{} }},
		"an aperture over 0":                   {1, rats(tagFNumber, 18, 0), false, func(m *Metadata) { m.FNumber = Rational{} }},
		"a focal length of two":                {1, rats(tagFocalLength, 66, 10, 70, 10), false, func(m *Metadata) { m.FocalLength = Rational{} }},
		"a focal length of a LONG":             {1, long(tagFocalLength, 66), false, func(m *Metadata) { m.FocalLength = Rational{} }},
		"a 35mm length of two":                 {1, shorts(tagFocalLength35mm, 26, 27), false, func(m *Metadata) { m.FocalLength35mm = 0 }},
		"an ISO of a LONG":                     {1, long(tagISO, 400), false, func(m *Metadata) {}},
		"an ISO past an int of 32 bits":        {1, long(tagISO, 0xffffffff), false, func(m *Metadata) { m.ISO = 0 }},
		"a 35mm length past an int of 32 bits": {1, long(tagFocalLength35mm, 1<<31), false, func(m *Metadata) { m.FocalLength35mm = 0 }},
		"a 35mm length of an int of 32 bits":   {1, long(tagFocalLength35mm, 1<<31-1), false, func(m *Metadata) { m.FocalLength35mm = 1<<31 - 1 }},
		"a comment's code padded with spaces":  {1, raw(tagUserComment, typUndefined, 17, []byte("ASCII   On a hill")), false, func(m *Metadata) {}},
		"a comment's code padded with both":    {1, raw(tagUserComment, typUndefined, 17, []byte("ASCII\x00  On a hill")), false, func(m *Metadata) {}},
		"a comment's code of another name":     {1, raw(tagUserComment, typUndefined, 17, []byte("ASCIIX  On a hill")), false, func(m *Metadata) { m.UserComment = "" }},
		"an ISO of a RATIONAL":                 {1, rats(tagISO, 400, 1), false, func(m *Metadata) { m.ISO = 0 }},
		"a 35mm length of a LONG":              {1, long(tagFocalLength35mm, 26), false, func(m *Metadata) {}},
		"a 35mm length of an ASCII":            {1, asc(tagFocalLength35mm, "26"), false, func(m *Metadata) { m.FocalLength35mm = 0 }},
		"an ISO of none":                       {1, raw(tagISO, typShort, 0, nil), false, func(m *Metadata) { m.ISO = 0 }},
		"a bias of 0":                          {1, ent{tagExposureBias, typSRational, 1, func(o binary.AppendByteOrder) []byte { return o.AppendUint32(o.AppendUint32(nil, 0), 1) }}, false, func(m *Metadata) { m.ExposureBias = SRational{0, 1} }},
		"a bias over 0":                        {1, ent{tagExposureBias, typSRational, 1, func(o binary.AppendByteOrder) []byte { return o.AppendUint32(o.AppendUint32(nil, 1), 0) }}, false, func(m *Metadata) { m.ExposureBias = SRational{} }},
		"a bias of a RATIONAL":                 {1, rats(tagExposureBias, 1, 3), false, func(m *Metadata) { m.ExposureBias = SRational{} }},
		"a bias of two": {1, ent{tagExposureBias, typSRational, 2, func(o binary.AppendByteOrder) []byte {
			return o.AppendUint32(o.AppendUint32(o.AppendUint32(o.AppendUint32(nil, 1), 3), 1), 3)
		}}, false, func(m *Metadata) { m.ExposureBias = SRational{} }},
		"a flash not fired":       {1, shorts(tagFlash, 0x18), false, func(m *Metadata) { m.Flash = &Flash{} }},
		"no flash function":       {1, shorts(tagFlash, 0x20), false, func(m *Metadata) { m.Flash = &Flash{NoFlash: true} }},
		"a flash of a LONG":       {1, long(tagFlash, 1), false, func(m *Metadata) { m.Flash = &Flash{Fired: true} }},
		"a flash of a RATIONAL":   {1, rats(tagFlash, 1, 1), false, func(m *Metadata) { m.Flash = nil }},
		"an ISO of two":           {1, shorts(tagISO, 800, 400), false, func(m *Metadata) { m.ISO = 800 }},
		"a comment in JIS":        {1, raw(tagUserComment, typUndefined, 12, []byte("JIS\x00\x00\x00\x00\x00abcd")), false, func(m *Metadata) { m.UserComment = "" }},
		"a comment undefined":     {1, raw(tagUserComment, typUndefined, 12, []byte("\x00\x00\x00\x00\x00\x00\x00\x00abcd")), false, func(m *Metadata) { m.UserComment = "" }},
		"a comment too short":     {1, raw(tagUserComment, typUndefined, 7, []byte("ASCII\x00\x00")), false, func(m *Metadata) { m.UserComment = "" }},
		"a comment of ASCII type": {1, asc(tagUserComment, "ASCII\x00\x00\x00On a hill"), false, func(m *Metadata) { m.UserComment = "" }},
		"a comment of NULs":       {1, raw(tagUserComment, typUndefined, 16, []byte("ASCII\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00")), false, func(m *Metadata) { m.UserComment = "" }},
		"no exif IFD": {0, long(tagExifIFD, 1<<30), false, func(m *Metadata) {
			defer func() { m.CutShort = true }()
			noExif(m)
		}},
		"an exif IFD of 0": {0, long(tagExifIFD, 0), false, func(m *Metadata) {
			noExif(m)
		}},
		"an exif IFD in the header": {0, long(tagExifIFD, 4), false, func(m *Metadata) {
			noExif(m)
		}},
		"an exif IFD of two IFDs": {0, ent{tagExifIFD, typIFD, 2, func(o binary.AppendByteOrder) []byte { return o.AppendUint32(o.AppendUint32(nil, 8), 8) }}, false, func(m *Metadata) {
			noExif(m)
		}},
		"an exif IFD of RATIONAL": {0, rats(tagExifIFD, 8, 1), false, func(m *Metadata) {
			noExif(m)
		}},

		"an exif IFD of two LONGs": {0, ent{tagExifIFD, typLong, 2, func(o binary.AppendByteOrder) []byte { return o.AppendUint32(o.AppendUint32(nil, 8), 8) }}, false, func(m *Metadata) {
			noExif(m)
		}},
		"a time with a T": {1, asc(tagDateTimeOriginal, "2024:06:21T18:30:05"), false, noTaken},
		"an offset of another sign": {1, asc(tagOffsetTimeOriginal, "*02:00"), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 250_000_000, time.UTC)}
		}},
		"no time":                {1, ent{tag: tagDateTimeOriginal}, true, noTaken},
		"a time of zeros":        {1, asc(tagDateTimeOriginal, "0000:00:00 00:00:00"), false, noTaken},
		"a time of blanks":       {1, asc(tagDateTimeOriginal, "    :  :     :  :  "), false, noTaken},
		"a time of dashes":       {1, asc(tagDateTimeOriginal, "2024-06-21 18:30:05"), false, noTaken},
		"a time without seconds": {1, asc(tagDateTimeOriginal, "2024:06:21 18:30"), false, noTaken},
		"a 30th of February":     {1, asc(tagDateTimeOriginal, "2024:02:30 18:30:05"), false, noTaken},
		"a 24th hour":            {1, asc(tagDateTimeOriginal, "2024:06:21 24:00:00"), false, noTaken},
		"a 60th minute":          {1, asc(tagDateTimeOriginal, "2024:06:21 18:60:00"), false, noTaken},
		"a 60th second":          {1, asc(tagDateTimeOriginal, "2024:06:21 18:30:60"), false, noTaken},
		"a time with a sign":     {1, asc(tagDateTimeOriginal, "2024:06:21 18:30:+5"), false, noTaken},
		"a time twice":           {1, asc(tagDateTimeOriginal, "2024:06:21 18:30:06"), false, noTaken},
		"a make twice, as BYTEs": {0, raw(tagMake, typByte, 6, []byte("Maker\x00")), false, func(m *Metadata) { m.Make = "" }},
		"a make twice, longer":   {0, raw(tagMake, typASCII, 7, []byte("Maker\x00\x00")), false, func(m *Metadata) { m.Make = "" }},
		"a time twice alike":     {1, asc(tagDateTimeOriginal, "2024:06:21 18:30:05"), false, func(m *Metadata) {}},
		"a time of year 0":       {1, asc(tagDateTimeOriginal, "0000:01:01 00:00:00"), false, noTaken},
		"a GPS date of year 0":   {2, asc(gpsDateStamp, "0000:01:01"), false, func(m *Metadata) { m.GPSTime = nil }},

		"no offset": {1, ent{tag: tagOffsetTimeOriginal}, true, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 250_000_000, time.UTC)}
		}},
		"an offset of blanks": {1, asc(tagOffsetTimeOriginal, "   :  "), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 250_000_000, time.UTC)}
		}},
		"an offset without a sign": {1, asc(tagOffsetTimeOriginal, "02:00"), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 250_000_000, time.UTC)}
		}},
		"an offset of 60 minutes": {1, asc(tagOffsetTimeOriginal, "+01:60"), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 250_000_000, time.UTC)}
		}},
		"an offset west": {1, asc(tagOffsetTimeOriginal, "-09:30"), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 250_000_000, time.FixedZone("", -(9*3600+30*60))), Zoned: true}
		}},
		"a fraction of blanks": {1, asc(tagSubSecTimeOriginal, "   "), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 0, time.FixedZone("", 2*3600)), Zoned: true}
		}},
		"a fraction of a sign": {1, asc(tagSubSecTimeOriginal, "-5"), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 0, time.FixedZone("", 2*3600)), Zoned: true}
		}},
		"a fraction of eleven digits": {1, asc(tagSubSecTimeOriginal, "12345678912"), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 123456789, time.FixedZone("", 2*3600)), Zoned: true}
		}},
		"a fraction of one digit": {1, asc(tagSubSecTimeOriginal, "7"), false, func(m *Metadata) {
			m.Taken = &Time{At: time.Date(2024, 6, 21, 18, 30, 5, 700_000_000, time.FixedZone("", 2*3600)), Zoned: true}
		}},

		"a void fix":                          {2, asc(gpsStatus, "V"), false, noFix},
		"a fix of another status":             {2, asc(gpsStatus, "X"), false, noFix},
		"a fix of a status of BYTE":           {2, raw(gpsStatus, typByte, 2, []byte("A\x00")), false, noFix},
		"no status":                           {2, ent{tag: gpsStatus}, true, func(m *Metadata) {}},
		"no latitude's hemisphere":            {2, ent{tag: gpsLatitudeRef}, true, noPlace},
		"a latitude east":                     {2, asc(gpsLatitudeRef, "E"), false, noPlace},
		"a longitude north":                   {2, asc(gpsLongitudeRef, "N"), false, noPlace},
		"a latitude of two":                   {2, rats(gpsLatitude, 35, 1, 10, 1), false, noPlace},
		"a latitude over 0":                   {2, rats(gpsLatitude, 35, 1, 10, 0, 20, 1), false, noPlace},
		"a latitude past a pole":              {2, rats(gpsLatitude, 90, 1, 0, 1, 1, 1), false, noPlace},
		"a longitude past 180":                {2, rats(gpsLongitude, 180, 1, 1, 1, 0, 1), false, noPlace},
		"minutes and seconds of 0/0":          {2, rats(gpsLatitude, 35, 1, 1050, 100, 0, 0), false, func(m *Metadata) { m.Place.Latitude = 35 + 10.5/60 }},
		"seconds of 0/0":                      {2, rats(gpsLatitude, 35, 1, 10, 1, 0, 0), false, func(m *Metadata) { m.Place.Latitude = 35 + 10.0/60 }},
		"degrees of decimals":                 {2, rats(gpsLatitude, 351750, 10000, 0, 0, 0, 0), false, func(m *Metadata) { m.Place.Latitude = 35.175 }},
		"degrees of 0/0":                      {2, rats(gpsLatitude, 0, 0, 10, 1, 20, 1), false, noPlace},
		"seconds of 5/0":                      {2, rats(gpsLatitude, 35, 1, 10, 1, 5, 0), false, noPlace},
		"60 minutes":                          {2, rats(gpsLatitude, 35, 1, 60, 1, 0, 1), false, noPlace},
		"60 seconds":                          {2, rats(gpsLatitude, 35, 1, 10, 1, 60, 1), false, noPlace},
		"no longitude":                        {2, ent{tag: gpsLongitude}, true, noPlace},
		"a pole":                              {2, rats(gpsLatitude, 90, 1, 0, 1, 0, 1), false, func(m *Metadata) { m.Place.Latitude = 90 }},
		"no altitude's reference":             {2, ent{tag: gpsAltitudeRef}, true, func(m *Metadata) {}},
		"below sea level":                     {2, raw(gpsAltitudeRef, typByte, 1, []byte{1}), false, func(m *Metadata) { m.Place.Altitude = ptr(-15.05) }},
		"an altitude's reference of 2":        {2, raw(gpsAltitudeRef, typByte, 1, []byte{2}), false, func(m *Metadata) {}},
		"an altitude's reference of 3":        {2, raw(gpsAltitudeRef, typByte, 1, []byte{3}), false, func(m *Metadata) { m.Place.Altitude = ptr(-15.05) }},
		"an altitude's reference of 4":        {2, raw(gpsAltitudeRef, typByte, 1, []byte{4}), false, func(m *Metadata) { m.Place.Altitude = nil }},
		"an altitude's reference of a SHORT":  {2, shorts(gpsAltitudeRef, 1), false, func(m *Metadata) { m.Place.Altitude = ptr(-15.05) }},
		"an altitude's reference of an ASCII": {2, asc(gpsAltitudeRef, "1"), false, func(m *Metadata) { m.Place.Altitude = nil }},
		"an altitude's reference twice":       {2, raw(gpsAltitudeRef, typByte, 1, []byte{1}), false, func(m *Metadata) { m.Place.Altitude = nil }},
		"an altitude over 0":                  {2, rats(gpsAltitude, 1505, 0), false, func(m *Metadata) { m.Place.Altitude = nil }},
		"a direction of 360":                  {2, rats(gpsImgDirection, 360, 1), false, func(m *Metadata) { m.Place.Direction.Degrees = 0 }},
		"a direction past 360":                {2, rats(gpsImgDirection, 361, 1), false, func(m *Metadata) { m.Place.Direction = nil }},
		"a direction of no reference":         {2, ent{tag: gpsImgDirectionRef}, true, func(m *Metadata) { m.Place.Direction.Magnetic = false }},
		"a direction's reference twice":       {2, asc(gpsImgDirectionRef, "T"), false, func(m *Metadata) { m.Place.Direction = nil }},
		"a direction's reference twice alike": {2, asc(gpsImgDirectionRef, "M"), false, func(m *Metadata) {}},
		"a direction's reference of BYTE":     {2, raw(gpsImgDirectionRef, typByte, 2, []byte("M\x00")), false, func(m *Metadata) { m.Place.Direction = nil }},
		"a direction true":                    {2, asc(gpsImgDirectionRef, "T"), false, func(m *Metadata) { m.Place.Direction.Magnetic = false }},
		"a direction of another reference":    {2, asc(gpsImgDirectionRef, "X"), false, func(m *Metadata) { m.Place.Direction = nil }},
		"no accuracy":                         {2, ent{tag: gpsHPositioningErr}, true, func(m *Metadata) { m.Place.Accuracy = nil }},

		"a GPS date of zeros":   {2, asc(gpsDateStamp, "0000:00:00"), false, func(m *Metadata) { m.GPSTime = nil }},
		"a GPS time of two":     {2, rats(gpsTimeStamp, 16, 1, 30, 1), false, func(m *Metadata) { m.GPSTime = nil }},
		"a GPS hour and a half": {2, rats(gpsTimeStamp, 33, 2, 30, 1, 0, 1), false, func(m *Metadata) { m.GPSTime = nil }},
		"a GPS 24th hour":       {2, rats(gpsTimeStamp, 24, 1, 0, 1, 0, 1), false, func(m *Metadata) { m.GPSTime = nil }},
		"a GPS 60th second":     {2, rats(gpsTimeStamp, 16, 1, 30, 1, 60, 1), false, func(m *Metadata) { m.GPSTime = nil }},
		"no GPS date":           {2, ent{tag: gpsDateStamp}, true, func(m *Metadata) { m.GPSTime = nil }},
	}
	for name, c := range cases {
		for _, o := range orders {
			ifds := [3][]ent{}
			ifds[0], ifds[1], ifds[2] = aPhoto()
			es := ifds[c.in]
			i := 0
			for i < len(es) && es[i].tag != c.e.tag {
				i++
			}
			switch {
			case c.drop && i < len(es):
				es = append(es[:i:i], es[i+1:]...)
			case c.drop:
				t.Fatalf("%s: no tag %#x to drop", name, c.e.tag)
			case strings.Contains(name, "twice"):
				es = append(es, c.e) // a second of the tag
			case i < len(es):
				es[i] = c.e
			default:
				es = append(es, c.e)
			}
			ifds[c.in] = es
			// An Exif IFD's pointer of the case's own is in place of the one
			// file writes.
			if c.in == 0 && c.e.tag == tagExifIFD {
				ifds[1] = nil
			}
			got, err := Read(file(o, ifds[0], ifds[1], ifds[2]))
			if err != nil {
				t.Fatalf("%s, %v: %v", name, o, err)
			}
			want, err := Read(photoFile(o))
			if err != nil {
				t.Fatal(err)
			}
			c.want(want)
			same(t, name+", "+o.String(), got, want)
		}
	}
}

// photoFile is aPhoto's TIFF structure.
func photoFile(o binary.AppendByteOrder) []byte {
	ifd0, exifIFD, gps := aPhoto()
	return file(o, ifd0, exifIFD, gps)
}

// An IFD pointed at as both the Exif IFD and the GPS IFD is read once, as
// the Exif IFD, which is looked for first; its tags are not of both.
func TestAnIFDIsReadOnce(t *testing.T) {
	for _, o := range orders {
		_, exifIFD, gps := aPhoto()
		// file writes the Exif IFD first, just after the header, at 8.
		got, err := Read(file(o, []ent{long(tagGPSIFD, 8)}, append(exifIFD, gps...), nil))
		if err != nil {
			t.Fatal(err)
		}
		if got.ISO != 400 || got.Place != nil || got.GPSTime != nil {
			t.Errorf("%v: ISO %d, place %s, GPS time %v; want 400, none, none", o, got.ISO, show(got.Place), got.GPSTime)
		}
		// IFD0, at 8 if there is no Exif IFD, pointed at by the GPS pointer,
		// is not read again as the GPS IFD.
		got, err = Read(file(o, []ent{long(tagGPSIFD, 8), asc(gpsLatitudeRef, "N")}, nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		if got.Place != nil {
			t.Fatalf("%v: %s, %v", o, show(got.Place), err)
		}
		// Pointed at by the GPS pointer alone, the IFD above is a place: its
		// pointer, made the GPS pointer.
		b := file(o, nil, append(exifIFD, gps...), nil)
		b = []byte(strings.Replace(string(b), string(o.AppendUint16(nil, tagExifIFD)), string(o.AppendUint16(nil, tagGPSIFD)), 1))
		got, err = Read(b)
		if err != nil {
			t.Fatal(err)
		}
		if got.Place == nil || got.ISO != 0 {
			t.Errorf("%v: as the GPS IFD alone, place %s, ISO %d, %v", o, show(got.Place), got.ISO, err)
		}
	}
}

// A fix of exactly 0, 0 is taken as none, which a camera with no fix
// writes; a second of arc from it is a place.
func TestNoFixAtZero(t *testing.T) {
	for _, o := range orders {
		for name, c := range map[string]struct {
			lat, lon []uint32
			want     bool
		}{
			"0, 0":           {[]uint32{0, 1, 0, 1, 0, 1}, []uint32{0, 1, 0, 1, 0, 1}, false},
			"0, 0 over 2":    {[]uint32{0, 2, 0, 2, 0, 2}, []uint32{0, 1, 0, 1, 0, 1}, false},
			"a second north": {[]uint32{0, 1, 0, 1, 1, 1}, []uint32{0, 1, 0, 1, 0, 1}, true},
			"a second east":  {[]uint32{0, 1, 0, 1, 0, 1}, []uint32{0, 1, 0, 1, 1, 1}, true},
		} {
			m, err := Read(file(o, nil, nil, []ent{
				asc(gpsLatitudeRef, "N"), rats(gpsLatitude, c.lat...),
				asc(gpsLongitudeRef, "E"), rats(gpsLongitude, c.lon...),
			}))
			if err != nil {
				t.Fatal(err)
			}
			if (m.Place != nil) != c.want {
				t.Errorf("%v, %s: place %s, %v", o, name, show(m.Place), err)
			}
		}
	}
}

// A comment in Unicode is UTF-16 in the TIFF's byte order, or the other
// by its byte-order mark.
func TestUserCommentInUnicode(t *testing.T) {
	// A family, of three emoji and two zero-width joiners (written so, not
	// as the characters, which are invisible in source).
	family := "Us " + string([]rune{0x1f468, 0x200d, 0x1f469, 0x200d, 0x1f467})
	enc := func(o binary.AppendByteOrder, bom bool, s string) []byte {
		b := []byte("UNICODE\x00")
		if bom {
			b = o.AppendUint16(b, 0xfeff)
		}
		for _, u := range utf16.Encode([]rune(s)) {
			b = o.AppendUint16(b, u)
		}
		return b
	}
	for _, o := range orders {
		other := binary.AppendByteOrder(binary.BigEndian)
		if o == binary.BigEndian {
			other = binary.LittleEndian
		}
		for name, c := range map[string]struct {
			b    []byte
			want string
		}{
			"in the TIFF's order":                    {enc(o, false, " Søen 🌊 "), "Søen 🌊"},
			"in it, marked":                          {enc(o, true, "Søen"), "Søen"},
			"in the other, marked":                   {enc(other, true, "Søen 🌊"), "Søen 🌊"},
			"to a NUL":                               {append(enc(o, false, "Søen"), 0, 0, 'x', 0), "Søen"},
			"of an odd number of bytes":              {append(enc(o, false, "Søen"), 0), ""},
			"in the other, unmarked":                 {enc(other, false, "On a hill, Søen"), "On a hill, Søen"},
			"in the other, to a NUL":                 {append(enc(other, false, "On a hill"), 0, 0, 'x', 'y'), "On a hill"},
			"in its own, not Latin":                  {enc(o, false, "東京"), ""},
			"in its own, one U+xx00":                 {enc(o, false, "一"), ""},
			"in the other, with ’":                   {enc(other, false, "Ann’s birthday"), "Ann’s birthday"},
			"in the other, with – Ł":                 {enc(other, false, "Kraków – Łódź"), "Kraków – Łódź"},
			"in the other, with €":                   {enc(other, false, "Price: 5 €"), "Price: 5 €"},
			"in the other, not all Latin":            {enc(other, false, "Tokyo 東京"), ""},
			"in the other, not Latin, marked":        {enc(other, true, "東京"), "東京"},
			"in the other, with a mark":              {enc(other, true, "On a hill"), "On a hill"},
			"in its own, one U+xx00 of more":         {enc(o, false, "一 is one"), ""},
			"in its own, two U+xx00 of more":         {enc(o, false, "一伀 and more text"), ""},
			"in its own, of fewer scripts":           {enc(o, false, "一一一中"), ""},
			"Han either way, in its own":             {enc(o, false, "也也"), ""},
			"two U+xx00 alone":                       {enc(o, false, "一一"), "NN"},
			"Cyrillic, in its own":                   {enc(o, false, "Москва"), "Москва"},
			"Cyrillic, in the other":                 {enc(other, false, "Москва"), "Москва"},
			"Greek, in the other":                    {enc(other, false, "Αθήνα"), "Αθήνα"},
			"Japanese, in its own":                   {enc(o, false, "東京タワー"), ""},
			"Japanese, in the other":                 {enc(other, false, "東京タワー"), ""},
			"Polish, in the other":                   {enc(other, false, "Łódź"), "Łódź"},
			"an emoji joined, in the other":          {enc(other, false, family), family},
			"Han of printable bytes":                 {enc(o, false, "也也也也"), ""},
			"Common either way, as many low":         {enc(o, false, "‰‰"), "‰‰"},
			"zeros and spaces, in the other":         {enc(other, false, "00 0"), "00 0"},
			"one letter, in the other":               {enc(other, false, "A"), ""},
			"one letter, in its own":                 {enc(o, false, "A"), "A"},
			"a soft hyphen, in its own":              {enc(o, false, "Mom's party\u00ad"), "Mom's party\u00ad"},
			"a direction mark, in the other":         {enc(other, false, "Summer \u200eholiday"), "Summer \u200eholiday"},
			"a word joiner, in the other":            {enc(other, false, "Hello\u2060World"), "Hello\u2060World"},
			"ASCII and a NUL, called Unicode":        {[]byte("UNICODE\x00Hello world\x00"), ""},
			"kana and an ellipsis":                   {enc(o, false, "そうか…"), ""},
			"padded with two spaces":                 {append(enc(o, false, "On a hill"), ' ', ' '), "On a hill"},
			"two spaces alone":                       {[]byte("UNICODE\x00  "), ""},
			"Han of low bytes 00-02, let through":    {enc(o, false, "一丁"), "NŎ"},
			"Han of low bytes 00-02, the other":      {enc(other, false, "一丁"), "NŎ"},
			"Hangul of low bytes 00-02, let through": {enc(o, false, "가각"), "¬Ƭ"},
			"Hangul, in its own":                     {enc(o, false, "한국"), ""},
			"Hangul, in the other":                   {enc(other, false, "한국"), ""},
			"capitals, in its own":                   {enc(o, false, "ХОР ТОРТ СССР"), "ХОР ТОРТ СССР"},
			"capitals, in the other":                 {enc(other, false, "ХОР ТОРТ СССР"), "ХОР ТОРТ СССР"},
			"Greek in Latin, in its own":             {enc(o, false, "Shot on α7, 10 kΩ"), "Shot on α7, 10 kΩ"},
			"Greek in Latin, in the other":           {enc(other, false, "Shot on α7, 10 kΩ"), "Shot on α7, 10 kΩ"},
			"digits called Unicode":                  {[]byte("UNICODE\x002003 02 03"), ""},
			"a year called Unicode":                  {[]byte("UNICODE\x002005"), ""},
			"U+xx00 alone, read as Latin":            {enc(o, false, "────"), "%%%%"},
			"ASCII called Unicode":                   {[]byte("UNICODE\x00On a hill!"), ""},
			"of private use either way":              {append([]byte("UNICODE\x00"), 0xf8, 0xf8, 0xf8, 0xf8), ""},
			"ending in a dagger":                     {enc(o, false, "Died 1944 †"), "Died 1944"},
			"ending in a dagger, the other":          {enc(other, false, "Farfar †"), "Farfar"},
			"in its own, half U+xx00":                {enc(o, false, "一伀ab"), ""},
			"in the other, to a NUL, then more":      {append(append(enc(other, false, "Hi there"), 0, 0), enc(o, false, "abcdefghijklmnopqrstuvwxyz")[8:]...), "Hi there"},
			"padded with spaces":                     {append(enc(o, false, "On a hill"), ' ', ' ', ' ', ' '), "On a hill"},
			"padded with three spaces":               {append(enc(o, false, "On a hill"), ' ', ' ', ' '), "On a hill"},
			"its last a space, padded":               {append(enc(o, false, "On a hill "), ' ', ' ', ' '), "On a hill"},
			"in the other, padded":                   {append(enc(other, false, "On a hill"), ' ', ' ', ' ', ' '), "On a hill"},
			"in its own, after a NUL":                {append(enc(o, false, "Søen"), 0, 0, 'x', 0), "Søen"},
			"its code padded":                        {append([]byte("UNICODE "), enc(o, false, "Søen")[8:]...), "Søen"},
			"padded after its NUL":                   {append(enc(o, false, "Søen"), 0, 0, ' ', ' ', ' '), "Søen"},
		} {
			b := file(o, nil, []ent{raw(tagUserComment, typUndefined, uint32(len(c.b)), c.b)}, nil)
			m, err := Read(b)
			if err != nil {
				t.Fatal(err)
			}
			if m.UserComment != c.want {
				t.Errorf("%v, %s: %q, %v; want %q", o, name, m.UserComment, err, c.want)
			}
		}
	}
}

// plain takes a reading for plain text if every character is of the
// blocks of plainText, or an emoji, and there is at least one.
func TestPlain(t *testing.T) {
	u16 := func(units ...uint16) []byte {
		var b []byte
		for _, u := range units {
			b = binary.BigEndian.AppendUint16(b, u)
		}
		return b
	}
	of := func(s string) []byte { return u16(utf16.Encode([]rune(s))...) }
	for name, c := range map[string]struct {
		v    []byte
		want bool
	}{
		"ASCII":                  {of("On a hill"), true},
		"Latin past Latin-1":     {of("Łódź – Ann’s €5"), true},
		"Greek in Latin":         {of("Shot on α7, 10 kΩ"), true},
		"Cyrillic":               {of("Москва"), true},
		"tab and lines":          {u16('a', '\t', '\n', '\r'), true},
		"joiners and marks":      {u16('a', 0x200d, 0x200e, 0x2060, 'b'), true},
		"an emoji, shown as one": {of("a\U0001F600\ufe0f"), true},
		"nothing":                {nil, false},
		"a control":              {u16('a', 0x0007), false},
		"DEL":                    {u16('a', 0x007f), false},
		"a C1 control":           {u16('a', 0x0085), false},
		"Han":                    {u16('a', 0x6100), false},
		"kana":                   {of("と"), false},
		"CJK symbols":            {u16(0x3230, 0x3033), false},
		"of private use":         {u16('a', 0xe000), false},
		"a pair not a symbol":    {of("a\U00020000"), false},
		"a high surrogate last":  {u16('a', 0xd83d), false},
		"a high, then no low":    {u16(0xd83d, 'a'), false},
		"a low first":            {u16(0xde00, 'a'), false},
		"each block's ends":      {u16(0x20, 0x7e, 0xa0, 0x24f, 0x370, 0x4ff, 0x2000, 0x206f, 0x20a0, 0x20cf), true},
	} {
		if got := plain(c.v, binary.BigEndian); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	for _, u := range []uint16{0x1f, 0x7f, 0x9f, 0x250, 0x36f, 0x500, 0x1fff, 0x2070, 0x209f, 0x20d0, 0xfe0e} {
		if plain(u16(u), binary.BigEndian) {
			t.Errorf("%U: plain", u)
		}
	}
}

// Past 65535, which EXIF 2.3 has PhotographicSensitivity be for any speed
// from it on, the speed is ISOSpeed's, with no SensitivityType given; or
// none, 65535 being a floor, not a speed -- unless ISOSpeed says it is.
func TestISOPast65535(t *testing.T) {
	for _, o := range orders {
		for name, c := range map[string]struct {
			es   []ent
			want int
		}{
			"ISOSpeed's":                           {[]ent{shorts(tagISO, 65535), long(tagISOSpeed, 102400)}, 102400},
			"no ISOSpeed":                          {[]ent{shorts(tagISO, 65535)}, 0},
			"an ISOSpeed below it":                 {[]ent{shorts(tagISO, 65535), long(tagISOSpeed, 400)}, 0},
			"an ISOSpeed of 65535":                 {[]ent{shorts(tagISO, 65535), long(tagISOSpeed, 65535)}, 65535},
			"an ISOSpeed unasked":                  {[]ent{shorts(tagISO, 6400), long(tagISOSpeed, 102400)}, 6400},
			"an ISOSpeed of SHORT below the floor": {[]ent{shorts(tagISO, 65535), shorts(tagISOSpeed, 1)}, 0},
			"an ISOSpeed of SHORT 65535":           {[]ent{shorts(tagISO, 65535), shorts(tagISOSpeed, 65535)}, 65535},
			"an ISOSpeed past an int of 32 bits":   {[]ent{shorts(tagISO, 65535), long(tagISOSpeed, 1<<31)}, 0},
			"an ISOSpeed of RATIONAL":              {[]ent{shorts(tagISO, 65535), rats(tagISOSpeed, 102400, 1)}, 0},
		} {
			m, err := Read(file(o, nil, c.es, nil))
			if err != nil {
				t.Fatal(err)
			}
			if m.ISO != c.want {
				t.Errorf("%v, %s: %d, %v; want %d", o, name, m.ISO, err, c.want)
			}
		}
	}
}

// A TIFF file's XMP and IPTC, in IFD0, are given as they are, copied.
func TestBlocks(t *testing.T) {
	for _, o := range orders {
		xmp := []byte("<x:xmpmeta>...</x:xmpmeta>")
		iptc := []byte{0x1c, 2, 5, 0, 4, 'T', 'i', 't', 'l'}
		iptc = append(iptc, make([]byte, 3)...) // as LONGs: a multiple of four
		b := file(o, []ent{
			raw(tagXMP, typByte, uint32(len(xmp)), xmp),
			raw(tagIPTC, typLong, uint32(len(iptc)/4), iptc),
		}, nil, nil)
		m, err := Read(b)
		if err != nil {
			t.Fatal(err)
		}
		if string(m.XMP) != string(xmp) || string(m.IPTC) != string(iptc) {
			t.Fatalf("%v: %q, %q, %v", o, m.XMP, m.IPTC, err)
		}
		// Of the other types of bytes, as writers use.
		for _, typs := range [][2]uint16{{typUndefined, typByte}, {typLong, typUndefined}} {
			xmp4 := []byte("<x:xmpmeta/>")
			m, err := Read(file(o, []ent{
				raw(tagXMP, typs[0], uint32(len(xmp4)/typeSize[typs[0]]), xmp4),
				raw(tagIPTC, typs[1], uint32(len(iptc)), iptc),
			}, nil, nil))
			if err != nil {
				t.Fatal(err)
			}
			if string(m.XMP) != string(xmp4) || string(m.IPTC) != string(iptc) {
				t.Errorf("%v, types %v: %q, %q, %v", o, typs, m.XMP, m.IPTC, err)
			}
		}
		for i := range b {
			b[i] = 0
		}
		if string(m.XMP) != string(xmp) || string(m.IPTC) != string(iptc) {
			t.Errorf("%v: the blocks are of the bytes given, not copies", o)
		}
		for name, e := range map[string]ent{
			"XMP of ASCII":   asc(tagXMP, "<x/>"),
			"IPTC of SHORTs": shorts(tagIPTC, 0x1c02, 5),
		} {
			m, err := Read(file(o, []ent{e}, nil, nil))
			if err != nil {
				t.Fatal(err)
			}
			if m.XMP != nil || m.IPTC != nil {
				t.Errorf("%v, %s: %q, %q, %v", o, name, m.XMP, m.IPTC, err)
			}
		}
	}
}

func TestReadRefuses(t *testing.T) {
	good := file(binary.LittleEndian, []ent{asc(tagMake, "Maker")}, nil, nil)
	for name, tiff := range map[string][]byte{
		"nothing":            nil,
		"short":              good[:7:7],
		"no byte order":      append([]byte("XX"), good[2:]...),
		"no 42":              append(append([]byte{}, good[:2]...), append([]byte{43, 0}, good[4:]...)...),
		"IFD0 past the end":  func() []byte { b := append([]byte{}, good...); b[4] = 200; return b }(),
		"IFD0 in the header": func() []byte { b := append([]byte{}, good...); b[4] = 4; return b }(),
	} {
		if m, err := Read(tiff); err == nil {
			t.Errorf("%s: %+v, want refused", name, m)
		}
	}
}

// An IFD whose entries run past the bytes -- cut short, or miscounted --
// is read for those within them.
func TestReadIFDsCutShort(t *testing.T) {
	put := func(o binary.AppendByteOrder, b []byte, v uint16) {
		if o == binary.LittleEndian {
			binary.LittleEndian.PutUint16(b, v)
		} else {
			binary.BigEndian.PutUint16(b, v)
		}
	}
	for _, o := range orders {
		// IFD0 last, of Make then Model, their values inline: cut into
		// Model's entry, Make's is whole.
		b := file(o, []ent{asc(tagMake, "Mak"), asc(tagModel, "Mod")}, nil, nil)
		ifd0 := len(b) - (2 + 2*12 + 4)
		m, err := Read(b[: ifd0+2+12+6 : ifd0+2+12+6])
		if err != nil {
			t.Fatal(err)
		}
		if m.Make != "Mak" || m.Model != "" || !m.CutShort {
			t.Errorf("%v: IFD0 cut short: %q, %q, %v", o, m.Make, m.Model, err)
		}
		// An Exif IFD, at 8, counted one entry more than it has: what
		// follows it is read as its last, which is no tag read here.
		b = file(o, nil, []ent{shorts(tagISO, 400), asc(tagLensModel, "Lens 2")}, nil)
		put(o, b[8:], 3)
		m, err = Read(b)
		if err != nil {
			t.Fatal(err)
		}
		if m.ISO != 400 || m.LensModel != "Lens 2" || m.CutShort {
			t.Errorf("%v: Exif IFD miscounted, within the bytes: %d, %q, cut %v", o, m.ISO, m.LensModel, m.CutShort)
		}
		// Counted past the end of the bytes.
		put(o, b[8:], 0xffff)
		m, err = Read(b)
		if err != nil {
			t.Fatal(err)
		}
		if m.ISO != 400 || m.LensModel != "Lens 2" || !m.CutShort {
			t.Errorf("%v: Exif IFD counted past the end: %d, %q, cut %v", o, m.ISO, m.LensModel, m.CutShort)
		}
	}
}

// A pointer to an IFD, or a count, of any unsigned type is read: TIFF has
// a reader take BYTE, SHORT and LONG alike.
func TestUnsignedOfAnyType(t *testing.T) {
	for _, o := range orders {
		b := file(o, nil, []ent{shorts(tagISO, 400), raw(tagFocalLength35mm, typByte, 1, []byte{26})}, nil)
		// The Exif pointer, made a SHORT: its type and value both, the value
		// in the first two of its four bytes.
		ptr := strings.Index(string(b), string(o.AppendUint16(o.AppendUint16(nil, tagExifIFD), typLong)))
		if ptr < 0 {
			t.Fatal("no Exif pointer")
		}
		for _, typ := range []uint16{typShort, typIFD} {
			c := append([]byte{}, b...)
			copy(c[ptr+2:], o.AppendUint16(nil, typ))
			if typ == typShort {
				copy(c[ptr+8:], o.AppendUint16(o.AppendUint16(nil, 8), 0))
			}
			m, err := Read(c)
			if err != nil {
				t.Fatal(err)
			}
			if m.ISO != 400 || m.FocalLength35mm != 26 {
				t.Errorf("%v, a pointer of type %d: ISO %d, 35 mm %d; want 400, 26", o, typ, m.ISO, m.FocalLength35mm)
			}
		}
	}
}

// A sensitivity past 65535 is the one SensitivityType names.
func TestISOBySensitivityType(t *testing.T) {
	sos, rei, speed := long(tagSOS, 100000), long(tagREI, 200000), long(tagISOSpeed, 300000)
	for _, o := range orders {
		for name, c := range map[string]struct {
			es   []ent
			want int
		}{
			"SOS":                 {[]ent{shorts(tagSensitivityType, 1), sos, rei, speed}, 100000},
			"REI":                 {[]ent{shorts(tagSensitivityType, 2), sos, rei, speed}, 200000},
			"ISO speed":           {[]ent{shorts(tagSensitivityType, 3), sos, rei, speed}, 300000},
			"SOS and REI":         {[]ent{shorts(tagSensitivityType, 4), sos, rei, speed}, 100000},
			"SOS and REI, no SOS": {[]ent{shorts(tagSensitivityType, 4), rei, speed}, 0},
			"SOS and ISO speed":   {[]ent{shorts(tagSensitivityType, 5), sos, rei, speed}, 100000},
			"SOS and ISO, no SOS": {[]ent{shorts(tagSensitivityType, 5), rei, speed}, 0},
			"REI and ISO speed":   {[]ent{shorts(tagSensitivityType, 6), sos, rei, speed}, 200000},
			"all three":           {[]ent{shorts(tagSensitivityType, 7), sos, rei, speed}, 100000},
			"all three, but SOS":  {[]ent{shorts(tagSensitivityType, 7), rei, speed}, 0},
			"no type":             {[]ent{sos, rei, speed}, 300000},
			"unknown":             {[]ent{shorts(tagSensitivityType, 0), sos, rei, speed}, 0},
			"REI, not given":      {[]ent{shorts(tagSensitivityType, 2), sos, speed}, 0},
			"a type of 8":         {[]ent{shorts(tagSensitivityType, 8), sos, rei, speed}, 0},
			"a type of a LONG":    {[]ent{long(tagSensitivityType, 2), sos, rei, speed}, 200000},
			"a type of RATIONAL":  {[]ent{rats(tagSensitivityType, 2, 1), sos, rei, speed}, 0},
			"a type twice":        {[]ent{shorts(tagSensitivityType, 2), shorts(tagSensitivityType, 1), sos, rei, speed}, 0},
		} {
			m, err := Read(file(o, nil, append([]ent{shorts(tagISO, 65535)}, c.es...), nil))
			if err != nil {
				t.Fatal(err)
			}
			if m.ISO != c.want {
				t.Errorf("%v, %s: %d, %v; want %d", o, name, m.ISO, err, c.want)
			}
		}
	}
}

// A value not given is 0, not NaN.
func TestFloatOfNone(t *testing.T) {
	if f := (Rational{}).Float(); f != 0 {
		t.Errorf("Rational{}: %v", f)
	}
	if f := (SRational{}).Float(); f != 0 {
		t.Errorf("SRational{}: %v", f)
	}
	if f := (SRational{-1, 3}).Float(); math.Abs(f+1.0/3) > 1e-15 {
		t.Errorf("-1/3: %v", f)
	}
}

func FuzzRead(f *testing.F) {
	for _, o := range orders {
		ifd0, exifIFD, gps := aPhoto()
		f.Add(file(o, ifd0, exifIFD, gps))
	}
	f.Add([]byte("MM\x00\x2a\x00\x00\x00\x08\x00\x01\x87\x69\x00\x04\x00\x00\x00\x01\x00\x00\x00\x08\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, tiff []byte) {
		m, err := Read(tiff)
		if err != nil {
			return
		}
		for _, s := range append([]string{m.ImageDescription, m.Artist, m.Copyright, m.CopyrightEditor, m.UserComment, m.XPTitle, m.XPComment, m.XPSubject,
			m.Make, m.Model, m.LensMake, m.LensModel}, m.XPKeywords...) {
			if !utf8.ValidString(s) || s != strings.TrimSpace(s) {
				t.Errorf("%q: not UTF-8, or not trimmed", s)
			}
		}
		for _, q := range []Rational{m.ExposureTime, m.FNumber, m.FocalLength} {
			if (q.Den == 0) != (q.Num == 0) {
				t.Errorf("a measure of %d/%d", q.Num, q.Den)
			}
		}
		if p := m.Place; p != nil {
			if math.Abs(p.Latitude) > 90 || math.Abs(p.Longitude) > 180 || p.Latitude == 0 && p.Longitude == 0 {
				t.Errorf("a place of %v, %v", p.Latitude, p.Longitude)
			}
			if p.Direction != nil && (p.Direction.Degrees < 0 || p.Direction.Degrees >= 360) {
				t.Errorf("a direction of %v", p.Direction.Degrees)
			}
		}
	})
}
