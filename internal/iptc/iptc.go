// Package iptc reads what a photo's IPTC-IIM records say of it: its title,
// caption, keywords, credit and copyright, when it was made, and the names
// of the place -- the IIM's Application Record (2), in the encoding its
// Envelope Record (1) names. A JPEG holds the records in a Photoshop image
// resource (Photoshop); a TIFF file in a tag of its own (exif.Metadata).
//
// As the EXIF reader is, it is lenient where a writer's meaning is plain
// -- the datasets before one cut short are read, a NUL ending a text is
// its end, padding of NULs after the last dataset is none -- and does not
// guess where it is not: a dataset given twice and differently, a date
// not of the calendar, text not of its encoding, is left out.
package iptc

import (
	"bytes"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/when"
)

// Metadata is what the records say of a photo, by the classes of
// docs/plan.md ("Metadata, and who may see it"). Each field is as its
// dataset is, named after it; which of IPTC, XMP and EXIF to show where
// they differ is for the step that chooses what to show.
//
// Text is given as it was written, decoded to UTF-8 (Encoding), but for
// UTF-8's byte-order mark and White_Space at either end: what of it a page
// should show is for that step too (docs/plan.md, "metadata text as
// read").
type Metadata struct {
	// Description.
	ObjectName string   // 2:05, a title
	Headline   string   // 2:105
	Caption    string   // 2:120, Caption/Abstract
	Keywords   []string // 2:25, each its own dataset
	Byline     []string // 2:80, the creators
	Credit     string   // 2:110
	Copyright  string   // 2:116, Copyright Notice

	// Time: Date Created (2:55), with Time Created (2:60) if it is given
	// and as the format says: to a year, a month, a day or a second, as
	// IIM writes "00" for a month or a day not known, as of a print whose
	// year alone is.
	Created *when.Time

	// Location: the names of the place shown.
	Sublocation string // 2:92
	City        string // 2:90
	State       string // 2:95, Province/State
	Country     string // 2:101, Country/Primary Location Name
	CountryCode string // 2:100, ISO 3166's, of two or three letters

	// Encoding is how the text was read.
	Encoding Encoding

	// CutShort: reading stopped before the end -- a dataset ran past the
	// bytes, or what followed one was not a dataset, nor NULs padding the
	// records out -- so a field missing may have been in what was not
	// read.
	CutShort bool
}

// Encoding is how a record's text is read, by its Coded Character Set
// (1:90): UTF-8, as that dataset names it; or, if no encoding is named,
// UTF-8 where all of the text is valid UTF-8 and Windows-1252 otherwise
// (decided with the user, 2026-12-26: the writers of old that named none
// wrote Windows-1252 on a PC, and Mac Roman on a Mac, which is read
// wrongly so, but the one cannot be told from the other); or, if another
// is named, none: such text is not read.
type Encoding int

const (
	UTF8        Encoding = iota + 1 // named so
	Unnamed                         // none named, and all valid UTF-8
	Windows1252                     // none named, and not all UTF-8
	NotRead                         // another named, which is not read
)

// Records and datasets read.
const (
	envelope    = 1
	application = 2

	codedCharacterSet = 90

	objectName  = 5
	keywords    = 25
	dateCreated = 55
	timeCreated = 60
	byline      = 80
	city        = 90
	sublocation = 92
	state       = 95
	countryCode = 100
	country     = 101
	headline    = 105
	credit      = 110
	copyright   = 116
	caption     = 120
)

// utf8Named is 1:90's value naming UTF-8: ISO 2022's escape sequence for
// it, ESC % G.
var utf8Named = []byte("\x1b%G")

// dataset is a record and a dataset number.
type dataset struct{ record, number byte }

// Read reads IPTC-IIM records: datasets, each a tag marker (0x1C), its
// record and dataset numbers, its length (in two bytes, or, with the top
// bit set, the number of bytes of a longer length that follows), and its
// data. It refuses bytes that do not begin with a dataset.
func Read(iim []byte) (*Metadata, error) {
	if len(iim) == 0 || iim[0] != 0x1c {
		return nil, errors.New("iptc: not IPTC-IIM (no tag marker)")
	}
	m := &Metadata{}
	sets := map[dataset][][]byte{}
	for at := 0; at < len(iim); {
		if iim[at] != 0x1c {
			// NULs to the end pad the records out, as writers pad them to
			// an even or a fourfold length; anything else is not read.
			if len(bytes.Trim(iim[at:], "\x00")) > 0 {
				m.CutShort = true
			}
			break
		}
		data, next, ok := datasetAt(iim, at)
		if !ok {
			m.CutShort = true
			break
		}
		d := dataset{iim[at+1], iim[at+2]}
		sets[d] = append(sets[d], data)
		at = next
	}

	m.Encoding = encoding(sets)
	str := func(n byte) string {
		// Given more than once, alike as stored: a NUL, or White_Space at
		// an end, is not a difference; one of no text is as if not given,
		// beside one of text; one not of its encoding is a difference
		// (decided with the user, 2026-12-26).
		t := ""
		for _, v := range sets[dataset{application, n}] {
			switch s, ok := m.text(v, n); {
			case !ok:
				return ""
			case s == "":
			case t == "":
				t = s
			case s != t:
				return ""
			}
		}
		return t
	}
	all := func(n byte) []string {
		var out []string
		for _, v := range sets[dataset{application, n}] {
			if t, ok := m.text(v, n); ok && t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	m.ObjectName = str(objectName)
	m.Headline = str(headline)
	m.Caption = str(caption)
	m.Keywords = all(keywords)
	m.Byline = all(byline)
	m.Credit = str(credit)
	m.Copyright = str(copyright)
	m.Created = created(asRead(sets, dateCreated), asRead(sets, timeCreated))
	m.Sublocation = str(sublocation)
	m.City = str(city)
	m.State = str(state)
	m.Country = str(country)
	m.CountryCode = str(countryCode)
	return m, nil
}

// datasetAt is the data of the dataset at iim[at], which begins with its
// tag marker, and where the next begins; not ok if it runs past the end,
// or its length is of more than four bytes.
func datasetAt(iim []byte, at int) (data []byte, next int, ok bool) {
	if at+5 > len(iim) {
		return nil, 0, false
	}
	n := uint64(iim[at+3])<<8 | uint64(iim[at+4])
	at += 5
	if n&0x8000 != 0 {
		// An extended length: n's other bits are the number of bytes of
		// it, big-endian. Four are the most of any record this reads; in
		// a uint64, they do not wrap, as an int of 32 bits would.
		size := int(n &^ 0x8000)
		if size < 1 || size > 4 || at+size > len(iim) {
			return nil, 0, false
		}
		n = 0
		for _, b := range iim[at : at+size] {
			n = n<<8 | uint64(b)
		}
		at += size
	}
	if n > uint64(len(iim)-at) {
		return nil, 0, false
	}
	return iim[at : at+int(n)], at + int(n), true
}

// asRead is a dataset of the application record's digits, cut at a NUL
// and trimmed of White_Space, as text is (text), if it is given once,
// or more than once alike so; one of nothing is as if not given.
// (White_Space, as bytes.TrimSpace has it: ASCII's, and a no-break space
// of UTF-8 too.)
func asRead(sets map[dataset][][]byte, n byte) []byte {
	var first []byte
	for _, v := range sets[dataset{application, n}] {
		switch v = bytes.TrimSpace(cut(v)); {
		case len(v) == 0:
		case first == nil:
			first = v
		case !bytes.Equal(v, first):
			return nil
		}
	}
	return first
}

// one is a dataset's data, if it is given once, or more than once alike:
// a dataset that may not repeat, given twice and differently, is not read,
// as which of the two was meant is not plain.
func one(vs [][]byte) []byte {
	if len(vs) == 0 {
		return nil
	}
	for _, v := range vs[1:] {
		if !bytes.Equal(v, vs[0]) {
			return nil
		}
	}
	return vs[0]
}

// encoding is how the records' text is to be read (Encoding). Whether it
// is all UTF-8 is judged of all the datasets of text read at once, as a
// writer writes them all in one encoding: text that is valid UTF-8, and
// is Windows-1252 too, of records that are not all UTF-8, is the writer's
// Windows-1252. Datasets not read are not judged, as some of them are
// not text (a preview's bytes) and would make any record Windows-1252.
func encoding(sets map[dataset][][]byte) Encoding {
	// A dataset of no bytes names none, beside one that names one or not;
	// a NUL ends it, as it ends text.
	var named [][]byte
	for _, v := range sets[dataset{envelope, codedCharacterSet}] {
		if v = cut(v); len(v) > 0 {
			named = append(named, v)
		}
	}
	if len(named) > 0 {
		if bytes.Equal(one(named), utf8Named) {
			return UTF8
		}
		return NotRead
	}
	for _, n := range texts {
		for _, v := range sets[dataset{application, n}] {
			if _, ok := uncut(cut(v), n); !ok {
				return Windows1252
			}
		}
	}
	return Unnamed
}

// texts are the datasets of text read.
var texts = []byte{
	objectName, keywords, byline, city, sublocation, state, countryCode,
	country, headline, credit, copyright, caption,
}

// cut is v up to a NUL, which ends a text as some writers end it.
func cut(v []byte) []byte {
	if i := bytes.IndexByte(v, 0); i >= 0 {
		return v[:i]
	}
	return v
}

// most is the most bytes IIM 4.2 has each dataset of text read hold.
var most = map[byte]int{
	objectName: 64, keywords: 64, byline: 32, city: 32, sublocation: 32,
	state: 32, countryCode: 3, country: 64, headline: 256, credit: 32,
	copyright: 128, caption: 2000,
}

// uncut is v, dataset n's text that is to be UTF-8, without a character
// cut short at its very end, as writers cut text at a dataset's most
// bytes (64 of a keyword, 32 of a city) within a character; not ok if it
// is not UTF-8 otherwise (decided with the user, 2026-12-26). Only of
// text of just those bytes: Windows-1252's letters of 0xC2 to 0xF4 are
// UTF-8's first bytes too, and text in it ends in them often ("p\xe5"),
// but seldom at the most bytes a dataset holds.
func uncut(v []byte, n byte) ([]byte, bool) {
	if utf8.Valid(v) {
		return v, true
	}
	if len(v) != most[n] {
		return nil, false
	}
	// The last character's first byte: at most three bytes from the end.
	i := len(v) - 1
	for i > 0 && i > len(v)-4 && !utf8.RuneStart(v[i]) {
		i--
	}
	if i >= 0 && !utf8.FullRune(v[i:]) && utf8.Valid(v[:i]) {
		return v[:i], true
	}
	return nil, false
}

// text is a dataset's text, decoded, cut at a NUL, and with UTF-8's
// byte-order mark and White_Space at either end trimmed; not ok if it is
// not of its encoding, or of one not read.
func (m *Metadata) text(v []byte, n byte) (string, bool) {
	v = cut(v)
	var s string
	switch m.Encoding {
	case UTF8, Unnamed:
		u, ok := uncut(v, n)
		if !ok {
			return "", false
		}
		s = string(bytes.TrimPrefix(u, []byte("\xef\xbb\xbf")))
	case Windows1252:
		s = windows1252(v)
	default:
		return "", false
	}
	return strings.TrimSpace(s), true
}

// cp1252 is what Windows-1252 has of 0x80 to 0x9F, where it is not
// Latin-1. The five bytes it has nothing for are U+FFFD, Unicode's
// character for one that is not known, so that a caption does not carry
// a C1 control that no writer meant.
var cp1252 = [32]rune{
	'\u20ac', '\ufffd', '\u201a', '\u0192', '\u201e', '\u2026', '\u2020', '\u2021',
	'\u02c6', '\u2030', '\u0160', '\u2039', '\u0152', '\ufffd', '\u017d', '\ufffd',
	'\ufffd', '\u2018', '\u2019', '\u201c', '\u201d', '\u2022', '\u2013', '\u2014',
	'\u02dc', '\u2122', '\u0161', '\u203a', '\u0153', '\ufffd', '\u017e', '\u0178',
}

// windows1252 is v decoded as Windows-1252: ASCII as it is, 0x80 to 0x9F
// by cp1252, and the rest as Latin-1, whose code points they are.
func windows1252(v []byte) string {
	var b strings.Builder
	for _, c := range v {
		switch {
		case c < 0x80:
			b.WriteByte(c)
		case c < 0xa0:
			b.WriteRune(cp1252[c-0x80])
		default:
			b.WriteRune(rune(c))
		}
	}
	return b.String()
}

// created is Date Created's CCYYMMDD, with Time Created's HHMMSS and,
// after it, its offset from UTC, +HHMM or -HHMM, if they are given and as the
// format says. A month or a day of 00 is not known, and so neither is
// what is after it; a year of 0000 is no date. A time that is not as the
// format says does not cost the date.
func created(date, clock []byte) *when.Time {
	if len(date) != 8 {
		return nil
	}
	y, okY := digits(date[:4])
	mo, okM := digits(date[4:6])
	d, okD := digits(date[6:])
	if !okY || !okM || !okD || y == 0 {
		return nil
	}
	t := &when.Time{Precision: when.Year}
	switch {
	case mo == 0:
		d = 0
	case d == 0:
		t.Precision = when.Month
	default:
		t.Precision = when.Day
	}
	at := time.Date(y, time.Month(max(mo, 1)), max(d, 1), 0, 0, 0, 0, time.UTC)
	if at.Year() != y || at.Month() != time.Month(max(mo, 1)) || at.Day() != max(d, 1) {
		return nil
	}
	t.At = at
	if t.Precision != when.Day || (len(clock) != 6 && len(clock) != 11) {
		return t
	}
	h, okH := digits(clock[:2])
	mi, okMi := digits(clock[2:4])
	s, okS := digits(clock[4:6])
	if !okH || !okMi || !okS || h > 23 || mi > 59 || s > 59 {
		return t
	}
	zone := time.UTC
	if len(clock) == 11 {
		oh, okOH := digits(clock[7:9])
		om, okOM := digits(clock[9:])
		if (clock[6] != '+' && clock[6] != '-') || !okOH || !okOM || oh > 23 || om > 59 {
			return t
		}
		secs := oh*3600 + om*60
		if clock[6] == '-' {
			secs = -secs
		}
		zone, t.Zoned = time.FixedZone("", secs), true
	}
	t.At = time.Date(y, time.Month(mo), d, h, mi, s, 0, zone)
	t.Precision = when.Second
	return t
}

// digits is v's value, if it is all decimal digits (and not empty).
func digits(v []byte) (int, bool) {
	if len(v) == 0 {
		return 0, false
	}
	n := 0
	for _, c := range v {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}
