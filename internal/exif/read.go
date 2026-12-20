package exif

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Metadata is what a TIFF structure says of a photo, by the classes of
// docs/plan.md ("Metadata, and who may see it"): its description, the
// camera, the time it was taken, and the place. Each field is as its tag
// is, named after it; which of several saying alike is to be shown is
// not decided here, nor whether one is worth showing at all: early
// cameras fill ImageDescription with their own name ("OLYMPUS DIGITAL
// CAMERA"), which is the caller's to leave out.
//
// EXIF from cameras of 1999 on is often malformed, and the plan has the
// parser lenient ("A collection that starts in 1999"): what a writer
// plainly meant is taken -- an IFD that runs past the bytes for the
// entries within them, 0/0 for minutes or seconds not used, a pad byte
// after a terminating NUL -- and one bad field does not cost the others.
// But what is not plain is not guessed at: a field the photo does not
// give, or gives otherwise than the format says -- of another type, twice
// and differently, past the bytes, not UTF-8 -- is its zero value, and so
// is one whose meaning hangs on another given so (a reference, a status).
type Metadata struct {
	// Description: IFD0's, and the Exif IFD's comment.
	ImageDescription string
	Artist           string
	Copyright        string // the photographer's
	CopyrightEditor  string // the editor's, which the tag may hold after it
	UserComment      string
	// Windows's own, in IFD0, as Explorer writes them (UTF-16). Keywords
	// are XPKeywords' parts, between semicolons.
	XPTitle    string
	XPComment  string
	XPSubject  string
	XPKeywords []string

	// Camera.
	Make, Model         string
	LensMake, LensModel string
	ExposureTime        Rational // seconds
	FNumber             Rational
	FocalLength         Rational  // millimetres
	FocalLength35mm     int       // in 35 mm film's terms; 0 if not given
	ISO                 int       // 0 if not given
	ExposureBias        SRational // stops; Den 0 if not given
	Flash               *Flash

	// Time: DateTimeOriginal, with its fraction of a second and its
	// offset from UTC if they are given; and when the GPS fixed the place,
	// by the satellites' clock (UTC), which is of the time class too --
	// the time taken, to the second -- though Read gives it only with a
	// place.
	Taken   *Time
	GPSTime *time.Time

	// Location.
	Place *Place

	// CutShort: something pointed at was not within the bytes -- an IFD,
	// some of an IFD's entries, an entry's values -- as of EXIF cut short,
	// or written with offsets wrong; a field missing may have been in what
	// was cut off.
	CutShort bool

	// What IFD0 may hold of other formats, as it holds it: a TIFF file's
	// XMP packet and IPTC-IIM records, which a JPEG has as segments of its
	// own instead. Copies, not of the bytes given.
	XMP, IPTC []byte
}

// Rational is a RATIONAL, exactly as written. Its zero value is "not
// given": none read has a denominator of zero.
type Rational struct{ Num, Den uint32 }

// Float is r's value; 0 if it is not given.
func (r Rational) Float() float64 {
	if r.Den == 0 {
		return 0
	}
	return float64(r.Num) / float64(r.Den)
}

// SRational is an SRATIONAL, exactly as written; as Rational, its zero
// value is "not given".
type SRational struct{ Num, Den int32 }

// Float is r's value; 0 if it is not given.
func (r SRational) Float() float64 {
	if r.Den == 0 {
		return 0
	}
	return float64(r.Num) / float64(r.Den)
}

// Flash is what the Flash tag says: whether the flash fired, and whether
// the camera has one at all (NoFlash: it has none, so it did not fire).
type Flash struct {
	Fired, NoFlash bool
}

// Time is a time a photo was taken. Zoned: At is in its offset from UTC.
// If not, At is in UTC only as a carrier: its clock is the camera's, in a
// zone not known.
type Time struct {
	At    time.Time
	Zoned bool
}

// Place is where a photo was taken, in degrees, north and east positive.
type Place struct {
	Latitude, Longitude float64
	// Metres above sea level -- or, where EXIF 3.0's reference of 0 or 1
	// says so, above the ellipsoid, which differs from it by up to about
	// 100 m: the two are not told apart here.
	Altitude  *float64
	Direction *Direction
	Accuracy  *float64 // metres
}

// Direction is the way the camera faced, in degrees clockwise from north:
// true north, or magnetic.
type Direction struct {
	Degrees  float64
	Magnetic bool
}

// Tags read.
const (
	tagImageDescription = 0x010e
	tagMake             = 0x010f
	tagModel            = 0x0110
	tagArtist           = 0x013b
	tagXMP              = 0x02bc
	tagCopyright        = 0x8298
	tagIPTC             = 0x83bb
	tagExifIFD          = 0x8769
	tagGPSIFD           = 0x8825
	tagXPTitle          = 0x9c9b
	tagXPComment        = 0x9c9c
	tagXPKeywords       = 0x9c9e
	tagXPSubject        = 0x9c9f

	tagExposureTime       = 0x829a
	tagFNumber            = 0x829d
	tagISO                = 0x8827
	tagSensitivityType    = 0x8830
	tagSOS                = 0x8831
	tagREI                = 0x8832
	tagISOSpeed           = 0x8833
	tagDateTimeOriginal   = 0x9003
	tagOffsetTimeOriginal = 0x9011
	tagExposureBias       = 0x9204
	tagFlash              = 0x9209
	tagFocalLength        = 0x920a
	tagUserComment        = 0x9286
	tagSubSecTimeOriginal = 0x9291
	tagFocalLength35mm    = 0xa405
	tagLensMake           = 0xa433
	tagLensModel          = 0xa434

	gpsLatitudeRef     = 0x01
	gpsLatitude        = 0x02
	gpsLongitudeRef    = 0x03
	gpsLongitude       = 0x04
	gpsAltitudeRef     = 0x05
	gpsAltitude        = 0x06
	gpsTimeStamp       = 0x07
	gpsStatus          = 0x09
	gpsImgDirectionRef = 0x10
	gpsImgDirection    = 0x11
	gpsDateStamp       = 0x1d
	gpsHPositioningErr = 0x1f
)

// Types, by TIFF's numbers.
const (
	typByte      = 1
	typASCII     = 2
	typShort     = 3
	typLong      = 4
	typRational  = 5
	typUndefined = 7
	typSRational = 10
	typIFD       = 13
	typUTF8      = 129 // EXIF 3.0's
)

// typeSize is the size in bytes of one value of each type TIFF and EXIF
// name; 0 for a type of no such number.
var typeSize = [...]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 6: 1, 7: 1, 8: 2, 9: 4, 10: 8, 11: 4, 12: 8, 13: 4, typUTF8: 1}

// entry is one entry of an IFD: its type, its count, and its values'
// bytes -- nil if its type is not one of TIFF's, or they are not within
// the bytes given. dup: its tag is in the IFD more than once, and not
// alike, which TIFF does not allow, and which of them is meant is not
// guessed at.
type entry struct {
	typ   uint16
	count uint32
	value []byte
	dup   bool
}

// ifd is an IFD's entries, by tag. A nil ifd has none.
type ifd map[uint16]*entry

// get is the entry of tag, if it is there once and its values are read;
// else nil -- whether it is not there or not readable, which given tells
// apart.
func (d ifd) get(tag uint16) *entry {
	e := d[tag]
	if e == nil || e.dup || e.value == nil {
		return nil
	}
	return e
}

// given reports whether tag is in d at all, read or not.
func (d ifd) given(tag uint16) bool { return d[tag] != nil }

type reader struct {
	b     []byte
	order binary.ByteOrder
	// cut is set by readIFD if an IFD runs past b.
	cut *bool
}

// readIFD reads the IFD at off. One not within the bytes is an error; one
// whose entries run past them is read for those within them, as a
// structure cut short or miscounted is. An entry whose values are not
// within them, or are of a type of no number, is kept with no values, so
// that a second of its tag is still seen as one.
func (r reader) readIFD(off uint64) (ifd, error) {
	n, whole, err := entries(r.b, r.order, off)
	if err != nil {
		return nil, err
	}
	if !whole && r.cut != nil {
		*r.cut = true
	}
	d := make(ifd, n)
	for i := range n {
		raw := r.b[off+2+i*12:][:12]
		tag := r.order.Uint16(raw)
		e := r.entry(raw)
		// A tag again, of the same type, count and values, says nothing
		// the first did not; of others, which is meant is not known.
		if first, ok := d[tag]; ok {
			if e.typ != first.typ || e.count != first.count || !bytes.Equal(e.value, first.value) {
				first.dup = true
			}
			continue
		}
		d[tag] = e
	}
	return d, nil
}

// entry reads an IFD's entry of twelve bytes, its values where they are.
func (r reader) entry(raw []byte) *entry {
	e := &entry{typ: r.order.Uint16(raw[2:]), count: r.order.Uint32(raw[4:])}
	if int(e.typ) < len(typeSize) && typeSize[e.typ] > 0 {
		switch size := uint64(typeSize[e.typ]) * uint64(e.count); {
		case size <= 4:
			e.value = raw[8 : 8+size]
		default:
			if at := uint64(r.order.Uint32(raw[8:])); at+size <= uint64(len(r.b)) {
				e.value = r.b[at : at+size]
			} else if r.cut != nil {
				*r.cut = true
			}
		}
	}
	return e
}

// first is the first value of an entry of unsigned integers -- BYTE, SHORT
// or LONG, which TIFF has a reader take alike for any such field -- of
// count values at least one; and whether it is one. Not of TIFF's IFD
// type, which is an offset, not a number (pointer).
func (r reader) first(e *entry) (uint32, bool) {
	if e == nil || e.count < 1 {
		return 0, false
	}
	switch e.typ {
	case typByte:
		return uint32(e.value[0]), true
	case typShort:
		return uint32(r.order.Uint16(e.value)), true
	case typLong:
		return r.order.Uint32(e.value), true
	}
	return 0, false
}

// pointer is an IFD pointer's offset: one unsigned integer, or one of
// TIFF's IFD type.
func (r reader) pointer(e *entry) (uint32, bool) {
	if e != nil && e.typ == typIFD && e.count == 1 {
		return r.order.Uint32(e.value), true
	}
	return r.unsigned(e)
}

// unsigned is the value of an entry of one unsigned integer (first).
func (r reader) unsigned(e *entry) (uint32, bool) {
	if e == nil || e.count != 1 {
		return 0, false
	}
	return r.first(e)
}

// Read returns what tiff, a TIFF structure as EXIF holds one (or a TIFF
// file), says of the photo: IFD0's fields, and those of its Exif and GPS
// IFDs. A header not TIFF's, or an IFD0 not within the bytes given, is an
// error; an Exif or GPS IFD that is not there to be read is taken as none.
func Read(tiff []byte) (*Metadata, error) {
	order, off, err := header(tiff)
	if err != nil {
		return nil, err
	}
	var cut bool
	r := reader{tiff, order, &cut}
	ifd0, err := r.readIFD(off)
	if err != nil {
		return nil, err
	}
	// An IFD pointed at twice, or IFD0 pointed at, is read once: its tags
	// are of one IFD, not of each that points at it.
	seen := map[uint64]bool{off: true}
	sub := func(tag uint16) ifd {
		v, ok := r.pointer(ifd0.get(tag))
		at := uint64(v)
		if !ok || seen[at] {
			return nil
		}
		seen[at] = true
		// A pointer of 0, or into the header, is how some writers say
		// "none"; one past the bytes was cut off.
		if at < 8 {
			return nil
		}
		d, err := r.readIFD(at)
		if err != nil {
			cut = true
			return nil
		}
		return d
	}
	exifIFD, gps := sub(tagExifIFD), sub(tagGPSIFD)

	m := &Metadata{
		ImageDescription: ascii(ifd0.get(tagImageDescription)),
		Artist:           ascii(ifd0.get(tagArtist)),
		Copyright:        copyright(ifd0.get(tagCopyright), 0),
		CopyrightEditor:  copyright(ifd0.get(tagCopyright), 1),
		UserComment:      r.userComment(exifIFD.get(tagUserComment)),
		XPTitle:          xp(ifd0.get(tagXPTitle)),
		XPComment:        xp(ifd0.get(tagXPComment)),
		XPSubject:        xp(ifd0.get(tagXPSubject)),
		XPKeywords:       keywords(xp(ifd0.get(tagXPKeywords))),

		Make:            ascii(ifd0.get(tagMake)),
		Model:           ascii(ifd0.get(tagModel)),
		LensMake:        ascii(exifIFD.get(tagLensMake)),
		LensModel:       ascii(exifIFD.get(tagLensModel)),
		ExposureTime:    r.measure(exifIFD.get(tagExposureTime)),
		FNumber:         r.measure(exifIFD.get(tagFNumber)),
		FocalLength:     r.measure(exifIFD.get(tagFocalLength)),
		FocalLength35mm: r.count(exifIFD.get(tagFocalLength35mm)),
		ISO:             r.iso(exifIFD),
		ExposureBias:    r.bias(exifIFD.get(tagExposureBias)),
		Flash:           r.flash(exifIFD.get(tagFlash)),

		Taken: r.taken(exifIFD),

		// Of any type of bytes: TIFF has XMP be BYTE, IPTC-NAA LONG, and
		// writers use either, or UNDEFINED, for both.
		XMP:  block(ifd0.get(tagXMP), typByte, typUndefined, typLong),
		IPTC: block(ifd0.get(tagIPTC), typByte, typUndefined, typLong),
	}
	// A void fix, or one whose status cannot be read, is neither a place
	// nor a time of a fix; nor is one that gives no place, or 0, 0 (place).
	if fixed(gps) {
		if m.Place = r.place(gps); m.Place != nil {
			m.GPSTime = r.gpsTime(gps)
		}
	}
	m.CutShort = cut
	return m, nil
}

// text is v as a string, its spaces at either end trimmed, if it is UTF-8;
// else "". EXIF's ASCII is often UTF-8 in practice, and other text than
// that -- Latin-1, Shift JIS -- is not told apart by its bytes, so it is
// not guessed at.
func text(v []byte) string {
	if !utf8.Valid(v) {
		return ""
	}
	return strings.TrimSpace(string(v))
}

// ascii is an ASCII entry's text, up to its first NUL; or a UTF8
// entry's, EXIF 3.0's type for the same tags.
func ascii(e *entry) string {
	if e == nil || (e.typ != typASCII && e.typ != typUTF8) {
		return ""
	}
	v := e.value
	if i := bytes.IndexByte(v, 0); i >= 0 {
		v = v[:i]
	}
	return text(v)
}

// copyright is the part-th of Copyright's two: the photographer's, then,
// after a NUL, the editor's, ended by a NUL of its own -- bytes after the
// first NUL that no NUL ends are what was in the writer's buffer, not a
// second copyright. The format has a copyright of the editor's alone
// begin with a space for the photographer's, which is trimmed to none.
func copyright(e *entry, part int) string {
	if e == nil || (e.typ != typASCII && e.typ != typUTF8) {
		return ""
	}
	parts := bytes.SplitN(e.value, []byte{0}, 3)
	if part == 1 && len(parts) < 3 {
		return ""
	}
	return text(parts[part])
}

// xp is a Windows XP tag's text: UTF-16, little-endian whatever the TIFF's
// byte order, of BYTEs, up to its first NUL.
func xp(e *entry) string {
	if e == nil || e.typ != typByte {
		return ""
	}
	return utf16Text(e.value, binary.LittleEndian)
}

// keywords is s's parts between semicolons, each trimmed, none empty.
func keywords(s string) []string {
	var out []string
	for k := range strings.SplitSeq(s, ";") {
		if k = strings.TrimSpace(k); k != "" {
			out = append(out, k)
		}
	}
	return out
}

// userComment is UserComment's text, if its character code is ASCII or
// Unicode -- the code's name padded to eight bytes with NULs, as the
// format has it, or spaces, as many cameras write it. Unicode is UTF-16:
// in the byte order of a byte-order mark it begins with, else in the
// TIFF's, as most writers have it, unless it is plainly Latin text in the
// other order (swapped), as some writers (Windows's own) have it whatever
// the TIFF's. JIS, and a code of eight NULs ("undefined"), are not read.
func (r reader) userComment(e *entry) string {
	if e == nil || e.typ != typUndefined || len(e.value) < 8 {
		return ""
	}
	code, v := e.value[:8], e.value[8:]
	switch {
	case codeIs(code, "ASCII"):
		if i := bytes.IndexByte(v, 0); i >= 0 {
			v = v[:i]
		}
		return text(v)
	case codeIs(code, "UNICODE"):
		v = unpadded(v)
		order, ok := commentOrder(v, r.order)
		if !ok {
			return ""
		}
		return utf16Text(v, order)
	}
	return ""
}

// commentOrder is the byte order of a Unicode UserComment v, in a TIFF of
// order, and whether it can be told. A byte-order mark says it. Without
// one, the format leaves it open, and writers differ -- most write the
// TIFF's, Windows little-endian whatever the TIFF's -- so v is read both
// ways round (fit): a reading with a code point not assigned, of private
// use, or an invisible control or format character is not text anyone
// wrote; of two that are, the one of fewer scripts is, as the wrong order
// scatters text of one alphabet over several ("Москва" read the wrong way
// round is of Lepcha and Han). Of two of as many, the other order is
// taken if the TIFF's reads as swapped Latin (swapped), else the TIFF's:
// "On a hill" read either way is of one script, Latin or Han. Of none,
// it is not told; nor of bytes plainly ASCII text (printable), called
// Unicode, not UTF-16.
func commentOrder(v []byte, order binary.ByteOrder) (binary.ByteOrder, bool) {
	v = toNUL(v)
	if len(v) >= 2 && (order.Uint16(v) == 0xfeff || order.Uint16(v) == 0xfffe) {
		return order, true // utf16Text reads it by its mark
	}
	if printable(v) {
		return nil, false
	}
	o := other(order)
	in, fitIn := scripts(v, order)
	out, fitOut := scripts(v, o)
	switch {
	case fitIn && !fitOut:
		return order, true
	case fitOut && !fitIn:
		return o, true
	case !fitIn:
		return nil, false
	case in < out:
		return order, true
	case out < in:
		return o, true
	case swapped(v, order):
		return o, true
	}
	return order, true
}

// toNUL is UTF-16 v up to its first NUL code unit, which is two zero bytes
// at an even offset either way round.
func toNUL(v []byte) []byte {
	for i := 0; i+1 < len(v); i += 2 {
		if v[i] == 0 && v[i+1] == 0 {
			return v[:i]
		}
	}
	return v
}

// printable reports whether v reads plainly as ASCII text: eight bytes
// or more, all printable ASCII, a space among them. CJK read as UTF-16 is
// often of printable bytes too -- 也 is "N_" -- but seldom four
// characters of them with a byte of 0x20, which is rare in CJK and in
// every sentence of ASCII. A single word of ASCII called Unicode is not
// told from CJK.
func printable(v []byte) bool {
	for _, c := range v {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return len(v) >= 8 && bytes.IndexByte(v, ' ') >= 0
}

// maxJudged is how many characters of a comment are looked at to tell its
// byte order: enough to tell, and no more, whatever its length.
const maxJudged = 256

// scripts is the number of scripts the characters of UTF-16 v, read in
// order, are of (but Common's and Inherited's, which all scripts share),
// and whether every one is fit for text: assigned, not of private use,
// not a surrogate unpaired, and not a control or format character other
// than tab, line breaks and the joiners emoji and some scripts use.
func scripts(v []byte, order binary.ByteOrder) (int, bool) {
	seen := map[*unicode.RangeTable]bool{}
	for i, n := 0, 0; i+1 < len(v) && n < maxJudged; i, n = i+2, n+1 {
		r := rune(order.Uint16(v[i:]))
		if utf16.IsSurrogate(r) {
			if i+3 >= len(v) {
				return 0, false
			}
			if r = utf16.DecodeRune(r, rune(order.Uint16(v[i+2:]))); r == utf8.RuneError {
				return 0, false
			}
			i += 2
		}
		switch {
		case r == '\t' || r == '\n' || r == '\r' || r == 0x200c || r == 0x200d:
			continue
		case !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Zs):
			return 0, false // unassigned, private use, a control, a format character
		}
		if t := script(r); t != nil {
			seen[t] = true
		}
	}
	return len(seen), true
}

// script is the script r is of, or nil if Common or Inherited, or none.
func script(r rune) *unicode.RangeTable {
	if unicode.Is(unicode.Common, r) || unicode.Is(unicode.Inherited, r) {
		return nil
	}
	for _, t := range unicode.Scripts {
		if unicode.Is(t, r) {
			return t
		}
	}
	return nil
}

// codeIs reports whether code, UserComment's eight bytes, is name padded
// with NULs or spaces.
func codeIs(code []byte, name string) bool {
	rest, ok := bytes.CutPrefix(code, []byte(name))
	return ok && len(bytes.Trim(rest, "\x00 ")) == 0
}

// unpadded is UTF-16 v without the spaces a writer padded the field with
// as bytes, not code units -- read as UTF-16, two of them are U+2020, a
// dagger. Trimmed to an odd length, the first of them was of the last code
// unit, a space, in the order that ends with its byte, and is kept. Of the
// rest, two alone are a dagger, as in "Farfar \u2020", and are kept: no
// one pads with exactly two, as often as a caption ends with a dagger.
func unpadded(v []byte) []byte {
	t := bytes.TrimRight(v, " ")
	run := len(v) - len(t)
	if run > 0 && len(t)%2 != 0 {
		t, run = v[:len(t)+1], run-1
	}
	if run == 2 {
		return v
	}
	return t
}

// swapped reports whether UTF-16 v, of no NUL (toNUL), reads, in order,
// as Latin text in the other: whether more than half its code units, and
// at least two, are U+xx00 (xx not 0). Latin letters, digits, spaces and
// Latin-1's accented letters are each such a unit the other way round, so
// text mostly of them -- with its punctuation, its other letters, a word
// of another script -- is; in order, they are U+00xx, never U+xx00. Text
// of another script in order is not taken for it from three characters
// on: in CJK, a code point of U+xx00 is one in 256. One character, or two,
// of U+xx00 are not told apart from Latin the other way round ("一一",
// U+4E00 twice, or "NN"): two are read as Latin (commentOrder asks this
// only of readings of as many scripts), one in order.
func swapped(v []byte, order binary.ByteOrder) bool {
	n, high := 0, 0
	for i := 0; i+1 < len(v); i += 2 {
		u := order.Uint16(v[i:])
		n++
		if u&0xff == 0 {
			high++
		}
	}
	return high >= 2 && 2*high > n
}

// other is the byte order that is not order.
func other(order binary.ByteOrder) binary.ByteOrder {
	if order == binary.ByteOrder(binary.LittleEndian) {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

// utf16Text is v as UTF-16 in order (or the other, by a byte-order mark it
// begins with), up to its first NUL, trimmed; "" if it is not UTF-16:
// with a surrogate unpaired, or of an odd number of bytes before a NUL (a
// byte after one is padding).
func utf16Text(v []byte, order binary.ByteOrder) string {
	if len(v) >= 2 {
		switch order.Uint16(v) {
		case 0xfeff:
			v = v[2:]
		case 0xfffe:
			v, order = v[2:], other(order)
		}
	}
	var b strings.Builder
	for i := 0; i+1 < len(v); i += 2 {
		u := order.Uint16(v[i:])
		switch {
		case u == 0:
			return strings.TrimSpace(b.String())
		case utf16.IsSurrogate(rune(u)):
			// A low surrogate first, or a high one not followed by a low,
			// DecodeRune gives as RuneError.
			if i+3 >= len(v) {
				return ""
			}
			lo := order.Uint16(v[i+2:])
			r := utf16.DecodeRune(rune(u), rune(lo))
			if r == utf8.RuneError {
				return ""
			}
			b.WriteRune(r)
			i += 2
		default:
			b.WriteRune(rune(u))
		}
	}
	if len(v)%2 != 0 {
		return ""
	}
	return strings.TrimSpace(b.String())
}

// rational is the i-th value of a RATIONAL entry of count values, and
// whether its denominator is not zero.
func (r reader) rational(e *entry, count uint32, i int) (Rational, bool) {
	if e == nil || e.typ != typRational || e.count != count {
		return Rational{}, false
	}
	v := e.value[i*8:]
	q := Rational{r.order.Uint32(v), r.order.Uint32(v[4:])}
	return q, q.Den != 0
}

// measure is a single RATIONAL that measures something -- an exposure, an
// aperture, a focal length -- of which zero is none.
func (r reader) measure(e *entry) Rational {
	if q, ok := r.rational(e, 1, 0); ok && q.Num != 0 {
		return q
	}
	return Rational{}
}

// count is a single unsigned integer (unsigned); 0 if there is none, or
// if it is past what an int of 32 bits holds, which no count of a camera's
// is.
func (r reader) count(e *entry) int {
	return bounded(r.unsigned(e))
}

// bounded is v, if ok and it is within an int of 32 bits; else 0.
func bounded(v uint32, ok bool) int {
	if !ok || v > math.MaxInt32 {
		return 0
	}
	return int(v)
}

// sensitivity is, by SensitivityType, the tag whose value
// PhotographicSensitivity is: standard output sensitivity, recommended
// exposure index or ISO speed, or, for a type naming two or three, the
// first of them, as CIPA lists them. With no type given, ISO speed, the
// one tag of the three that is the ISO speed by its name; a type of 0 is
// "unknown".
var sensitivity = [...]uint16{
	0: tagISOSpeed,
	1: tagSOS,
	2: tagREI,
	3: tagISOSpeed,
	4: tagSOS,
	5: tagSOS,
	6: tagREI,
	7: tagSOS,
}

// iso is the photo's ISO speed: PhotographicSensitivity's first value
// (its count is any), or, where it is 65535 -- which EXIF 2.3 has it be
// for any speed from it on -- the speed of the tag SensitivityType names
// (sensitivity), if that is given and is 65535 or more. Else none: 65535
// is then a floor, not the speed, and another of the three tags measures
// another thing.
func (r reader) iso(d ifd) int {
	v, ok := r.first(d.get(tagISO))
	if v != 0xffff {
		return bounded(v, ok)
	}
	kind := uint32(0)
	if d.given(tagSensitivityType) {
		// Not readable, it is 0 too.
		if kind, _ = r.unsigned(d.get(tagSensitivityType)); kind < 1 || kind >= uint32(len(sensitivity)) {
			return 0
		}
	}
	if speed, ok := r.unsigned(d.get(sensitivity[kind])); ok && speed >= 0xffff {
		return bounded(speed, ok)
	}
	return 0
}

// bias is a single SRATIONAL, of which zero is a value (no bias), not none.
func (r reader) bias(e *entry) SRational {
	if e == nil || e.typ != typSRational || e.count != 1 {
		return SRational{}
	}
	q := SRational{int32(r.order.Uint32(e.value)), int32(r.order.Uint32(e.value[4:]))}
	if q.Den == 0 {
		return SRational{}
	}
	return q
}

// flash is the Flash tag's: bit 0, fired; bit 5, no flash function.
func (r reader) flash(e *entry) *Flash {
	v, ok := r.unsigned(e)
	if !ok {
		return nil
	}
	return &Flash{Fired: v&1 != 0, NoFlash: v&0x20 != 0}
}

// taken is DateTimeOriginal, with SubSecTimeOriginal's fraction and
// OffsetTimeOriginal's offset if each is given and as the format says.
// Only the original: DateTimeDigitized is when a print was scanned, and
// IFD0's DateTime when the file was last changed.
func (r reader) taken(d ifd) *Time {
	at, ok := dateTime(ascii(d.get(tagDateTimeOriginal)))
	if !ok {
		return nil
	}
	if ns, ok := fraction(ascii(d.get(tagSubSecTimeOriginal))); ok {
		at = at.Add(time.Duration(ns))
	}
	t := &Time{At: at}
	if zone, ok := offset(ascii(d.get(tagOffsetTimeOriginal))); ok {
		y, mo, day := at.Date()
		h, mi, s := at.Clock()
		t.At, t.Zoned = time.Date(y, mo, day, h, mi, s, at.Nanosecond(), zone), true
	}
	return t
}

// digits is s's value, if it is all decimal digits (and not empty).
func digits(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

// date is "YYYY:MM:DD" read, if it is a date of the calendar: not one of
// blanks or zeros, which cameras write when they know none -- a year of
// 0000 is one, of a clock not set -- nor a 30th of February.
func date(s string) (y, mo, d int, ok bool) {
	if len(s) != 10 || s[4] != ':' || s[7] != ':' {
		return 0, 0, 0, false
	}
	y, okY := digits(s[:4])
	mo, okM := digits(s[5:7])
	d, okD := digits(s[8:])
	if !okY || !okM || !okD {
		return 0, 0, 0, false
	}
	t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
	if y == 0 || t.Year() != y || int(t.Month()) != mo || t.Day() != d {
		return 0, 0, 0, false
	}
	return y, mo, d, true
}

// dateTime is EXIF's "YYYY:MM:DD HH:MM:SS" read, in UTC as a carrier.
func dateTime(s string) (time.Time, bool) {
	if len(s) != 19 || s[10] != ' ' || s[13] != ':' || s[16] != ':' {
		return time.Time{}, false
	}
	y, mo, d, ok := date(s[:10])
	h, okH := digits(s[11:13])
	mi, okM := digits(s[14:16])
	sec, okS := digits(s[17:])
	if !ok || !okH || !okM || !okS || h > 23 || mi > 59 || sec > 59 {
		return time.Time{}, false
	}
	return time.Date(y, time.Month(mo), d, h, mi, sec, 0, time.UTC), true
}

// fraction is a SubSecTime's digits as nanoseconds: they are the decimal
// fraction of a second, of whatever number of digits; past nine, of
// nothing a nanosecond holds.
func fraction(s string) (int, bool) {
	if _, ok := digits(s); !ok {
		return 0, false
	}
	s = (s + "000000000")[:9]
	ns, _ := digits(s)
	return ns, true
}

// offset is an OffsetTime's "+HH:MM" or "-HH:MM", as a zone.
func offset(s string) (*time.Location, bool) {
	if len(s) != 6 || (s[0] != '+' && s[0] != '-') || s[3] != ':' {
		return nil, false
	}
	h, okH := digits(s[1:3])
	m, okM := digits(s[4:])
	if !okH || !okM || h > 23 || m > 59 {
		return nil, false
	}
	secs := h*3600 + m*60
	if s[0] == '-' {
		secs = -secs
	}
	return time.FixedZone("", secs), true
}

// fixed reports whether the GPS IFD's status is not that of a fix not
// made: no status, or A. V is void; and one of another value, or not
// readable, is not taken to be a fix.
func fixed(g ifd) bool {
	return !g.given(gpsStatus) || ascii(g.get(gpsStatus)) == "A"
}

// place is where the GPS IFD says the photo was taken, if it gives a
// latitude and a longitude, each with its hemisphere. Not if it is exactly
// 0, 0: a camera that has no fix writes zeros, and a photo taken just
// there, at sea off Africa, is less likely than one with no fix at all.
// The hemispheres must be given; the altitude's and the direction's
// references, if not given, are as the format's defaults have them, and
// one given but not readable leaves its field out.
func (r reader) place(g ifd) *Place {
	lat, okLat := r.coordinate(g.get(gpsLatitude), ascii(g.get(gpsLatitudeRef)), "N", "S", 90)
	lon, okLon := r.coordinate(g.get(gpsLongitude), ascii(g.get(gpsLongitudeRef)), "E", "W", 180)
	if !okLat || !okLon || (lat == 0 && lon == 0) {
		return nil
	}
	p := &Place{Latitude: lat, Longitude: lon}
	if a, ok := r.rational(g.get(gpsAltitude), 1, 0); ok {
		// Above, unless the reference says below: 1, or EXIF 3.0's 3 (of
		// sea level; its 0 and 1 are of the ellipsoid). One that says
		// neither, or is not readable, leaves the altitude out. The
		// reference's default, as the format has it, is above.
		ref, ok := r.unsigned(g.get(gpsAltitudeRef))
		switch {
		case !g.given(gpsAltitudeRef):
			p.Altitude = ptr(a.Float())
		case !ok:
		case ref == 0 || ref == 2:
			p.Altitude = ptr(a.Float())
		case ref == 1 || ref == 3:
			p.Altitude = ptr(-a.Float())
		}
	}
	if q, ok := r.rational(g.get(gpsImgDirection), 1, 0); ok && q.Float() <= 360 {
		deg := q.Float()
		if deg == 360 {
			deg = 0
		}
		// True north, unless magnetic is said; the format's default is
		// true north.
		switch ref := ascii(g.get(gpsImgDirectionRef)); {
		case !g.given(gpsImgDirectionRef), ref == "T":
			p.Direction = &Direction{Degrees: deg}
		case ref == "M":
			p.Direction = &Direction{Degrees: deg, Magnetic: true}
		}
	}
	if q, ok := r.rational(g.get(gpsHPositioningErr), 1, 0); ok {
		p.Accuracy = ptr(q.Float())
	}
	return p
}

func ptr(f float64) *float64 { return &f }

// coordinate is a latitude or longitude: three RATIONALs, of degrees,
// minutes and seconds (minutes and seconds each under 60, all of them at
// most limit), positive in the hemisphere of ref pos, negative in neg's.
// Minutes or seconds of 0/0 are none: writers that give degrees and
// decimal minutes, or decimal degrees, write the parts they do not use so.
func (r reader) coordinate(e *entry, ref, pos, neg string, limit float64) (float64, bool) {
	var dms [3]float64
	for i := range dms {
		q, ok := r.rational(e, 3, i)
		// Not of such an entry, the degrees, first, are refused.
		if !ok && !(i > 0 && q == Rational{}) {
			return 0, false
		}
		dms[i] = q.Float()
	}
	if dms[1] >= 60 || dms[2] >= 60 {
		return 0, false
	}
	v := dms[0] + dms[1]/60 + dms[2]/3600
	if v > limit {
		return 0, false
	}
	switch ref {
	case pos:
		return v, true
	case neg:
		return -v, true
	}
	return 0, false
}

// gpsTime is when the GPS fix was made, in UTC: GPSDateStamp's date and
// GPSTimeStamp's hours, minutes and seconds -- whole hours and minutes,
// the seconds of any fraction, which is read exactly, to the nanosecond.
func (r reader) gpsTime(g ifd) *time.Time {
	y, mo, d, ok := date(ascii(g.get(gpsDateStamp)))
	if !ok {
		return nil
	}
	var hms [3]Rational
	for i := range hms {
		if hms[i], ok = r.rational(g.get(gpsTimeStamp), 3, i); !ok {
			return nil
		}
	}
	if hms[0].Num%hms[0].Den != 0 || hms[1].Num%hms[1].Den != 0 {
		return nil
	}
	h, m, s := hms[0].Num/hms[0].Den, hms[1].Num/hms[1].Den, hms[2].Num/hms[2].Den
	if h > 23 || m > 59 || s > 59 {
		return nil
	}
	ns := uint64(hms[2].Num%hms[2].Den) * 1e9 / uint64(hms[2].Den)
	t := time.Date(y, time.Month(mo), d, int(h), int(m), int(s), int(ns), time.UTC)
	return &t
}

// block is a copy of an entry's bytes, if it is of one of the types.
func block(e *entry, types ...uint16) []byte {
	if e == nil {
		return nil
	}
	for _, t := range types {
		if e.typ == t && len(e.value) > 0 {
			return bytes.Clone(e.value)
		}
	}
	return nil
}
