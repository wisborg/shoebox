// Package xmp reads what a photo's XMP packet says of it: its title,
// caption, keywords, creators, rights and rating, when it was made, and
// where -- the properties of Dublin Core, Photoshop's, XMP's own, IPTC
// Core's and EXIF's that Lightroom, Photos and others write, in a JPEG's
// APP1 segment (jpegseg), a TIFF file's tag (exif.Metadata), or a sidecar
// file of its own.
//
// A packet is XML, read with encoding/xml, which expands no entity but
// XML's own and reads no DTD; it is RDF, of the forms XMP writes it in
// (XMP's specification, part 1, chapter 7): a property as an attribute of
// an rdf:Description, or as an element of one, of text, or of an rdf:Bag,
// rdf:Seq or rdf:Alt of rdf:li. Of the properties read, what is not as XMP
// writes it -- a structure where text was meant, a property given twice
// and differently, a date not of the calendar -- is left out, as which of
// two was meant is not plain, and one does not cost the others; but a
// packet that is not XML, or has no RDF, is refused whole, as XML is.
package xmp

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/when"
)

// Metadata is what a packet says of a photo, by the classes of
// docs/plan.md ("Metadata, and who may see it"). Each field is as its
// property is, named after it; which of XMP, IPTC and EXIF to show where
// they differ, and which of a text's languages, is for the step that
// chooses what to show.
//
// Text is given as it was written, decoded to UTF-8, but for White_Space
// at either end, and what XML cannot hold (legal); XML has made each CR
// and CRLF written as itself a line feed, but not one written as a
// reference (&#xD;). What of it a page should show is for that step too
// (docs/plan.md, "metadata text as read").
type Metadata struct {
	// Description.
	Title       []LangText // dc:title
	Description []LangText // dc:description, the caption
	Subject     []string   // dc:subject, the keywords
	Creator     []string   // dc:creator
	Rights      []LangText // dc:rights
	Headline    string     // photoshop:Headline
	Credit      string     // photoshop:Credit
	Rating      *float64   // xmp:Rating: -1, rejected, or 0 to 5

	// Time: when what is shown was made, as IPTC has it; when the photo
	// was taken, as EXIF has it; and when the file was made, which a
	// scanner writes as when the print was scanned.
	DateCreated      *when.Time // photoshop:DateCreated
	DateTimeOriginal *when.Time // exif:DateTimeOriginal
	CreateDate       *when.Time // xmp:CreateDate

	// Location: where, by EXIF's GPS properties -- with the accuracy of
	// EXIF 2.31's GPSHPositioningError, which writers put in XMP's EXIF
	// namespace too, though it is of EXIF 2.2 -- and the names of the
	// place shown.
	Place       *exif.Place
	Sublocation string // Iptc4xmpCore:Location
	City        string // photoshop:City
	State       string // photoshop:State
	Country     string // photoshop:Country
	CountryCode string // Iptc4xmpCore:CountryCode

	// Lost is whether a title or description is given of which nothing could
	// be read, or, where there is no title, a headline: not that there is
	// none.
	Lost bool
}

// LangText is a text in a language, as an rdf:Alt gives each; Lang is its
// xml:lang as written ("x-default" for the default), or "" if it has
// none.
type LangText struct {
	Lang, Text string
}

// Namespaces.
const (
	nsRDF       = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	nsXML       = "http://www.w3.org/XML/1998/namespace"
	nsDC        = "http://purl.org/dc/elements/1.1/"
	nsPhotoshop = "http://ns.adobe.com/photoshop/1.0/"
	nsXMP       = "http://ns.adobe.com/xap/1.0/"
	nsEXIF      = "http://ns.adobe.com/exif/1.0/"
	nsIPTCCore  = "http://iptc.org/std/Iptc4xmpCore/1.0/xmlns/"
)

// Properties read.
var (
	dcTitle       = xml.Name{Space: nsDC, Local: "title"}
	dcDescription = xml.Name{Space: nsDC, Local: "description"}
	dcSubject     = xml.Name{Space: nsDC, Local: "subject"}
	dcCreator     = xml.Name{Space: nsDC, Local: "creator"}
	dcRights      = xml.Name{Space: nsDC, Local: "rights"}
	psHeadline    = xml.Name{Space: nsPhotoshop, Local: "Headline"}
	psCredit      = xml.Name{Space: nsPhotoshop, Local: "Credit"}
	psDateCreated = xml.Name{Space: nsPhotoshop, Local: "DateCreated"}
	psCity        = xml.Name{Space: nsPhotoshop, Local: "City"}
	psState       = xml.Name{Space: nsPhotoshop, Local: "State"}
	psCountry     = xml.Name{Space: nsPhotoshop, Local: "Country"}
	xmpRating     = xml.Name{Space: nsXMP, Local: "Rating"}
	xmpCreateDate = xml.Name{Space: nsXMP, Local: "CreateDate"}
	exDateTimeOrg = xml.Name{Space: nsEXIF, Local: "DateTimeOriginal"}
	exLatitude    = xml.Name{Space: nsEXIF, Local: "GPSLatitude"}
	exLongitude   = xml.Name{Space: nsEXIF, Local: "GPSLongitude"}
	exAltitude    = xml.Name{Space: nsEXIF, Local: "GPSAltitude"}
	exAltitudeRef = xml.Name{Space: nsEXIF, Local: "GPSAltitudeRef"}
	exDirection   = xml.Name{Space: nsEXIF, Local: "GPSImgDirection"}
	exDirRef      = xml.Name{Space: nsEXIF, Local: "GPSImgDirectionRef"}
	exStatus      = xml.Name{Space: nsEXIF, Local: "GPSStatus"}
	exLatitudeRef = xml.Name{Space: nsEXIF, Local: "GPSLatitudeRef"}
	exLongRef     = xml.Name{Space: nsEXIF, Local: "GPSLongitudeRef"}
	exAccuracy    = xml.Name{Space: nsEXIF, Local: "GPSHPositioningError"}
	coreLocation  = xml.Name{Space: nsIPTCCore, Local: "Location"}
	coreCountry   = xml.Name{Space: nsIPTCCore, Local: "CountryCode"}
)

var wanted = map[xml.Name]bool{
	dcTitle: true, dcDescription: true, dcSubject: true, dcCreator: true, dcRights: true,
	psHeadline: true, psCredit: true, psDateCreated: true, psCity: true, psState: true, psCountry: true,
	xmpRating: true, xmpCreateDate: true,
	exDateTimeOrg: true, exLatitude: true, exLongitude: true, exAltitude: true, exAltitudeRef: true,
	exDirection: true, exDirRef: true, exStatus: true,
	exLatitudeRef: true, exLongRef: true, exAccuracy: true,
	coreLocation: true, coreCountry: true,
}

var (
	rdfRDF         = xml.Name{Space: nsRDF, Local: "RDF"}
	rdfDescription = xml.Name{Space: nsRDF, Local: "Description"}
	rdfLi          = xml.Name{Space: nsRDF, Local: "li"}
	xmlLang        = xml.Name{Space: nsXML, Local: "lang"}
)

// MaxSize is the most of a packet read, in bytes. A JPEG holds at most
// 64 KiB of one; a sidecar of Lightroom's, with its edits, some hundreds.
const MaxSize = 16 << 20

// maxDepth is the deepest elements are nested in a packet read. XMP's own
// are some ten deep; this is far from that, and from a stack too deep.
const maxDepth = 100

// Read reads an XMP packet: in UTF-8, UTF-16 or UTF-32, as its first
// bytes say (XML 1.0's appendix F: a byte-order mark, or the NULs of its
// first character). What follows its RDF -- the packet's trailer, padding
// of spaces or NULs -- is not read as XML. A byte not of the encoding
// costs the property it is in (broken), or, in an xml:lang, the texts in
// that language of properties whose language is stored (unknown) -- and,
// as such a text cannot be read, the whole property, if it is given
// twice. It refuses a packet larger than MaxSize, not XML up to the end
// of its RDF, or with none.
func Read(packet []byte) (*Metadata, error) {
	text, err := decoded(packet)
	if err != nil {
		return nil, err
	}
	p := &parser{props: map[xml.Name][]value{}}
	if err := p.parse(text); err != nil {
		return nil, err
	}
	return p.metadata(), nil
}

// decoded is a packet decoded (decode), and of what XML cannot hold made
// as the caption step would make it (legal), if it is not larger than
// MaxSize.
func decoded(packet []byte) ([]byte, error) {
	if len(packet) > MaxSize {
		return nil, fmt.Errorf("xmp: a packet of %d bytes, more than %d", len(packet), MaxSize)
	}
	return legal(decode(packet)), nil
}

// parse reads a packet's properties into p's, beside those of packets
// read before it (ReadCopies). text is the packet as decoded gives it, and
// nothing else: parse does not hold it to MaxSize, nor decode it.
func (p *parser) parse(text []byte) error {
	enc := declared(text)
	if enc != "" && !unicodeNames[canonical(enc)] {
		// Of another encoding, what is not ASCII may be the writer's in
		// it, of bytes that are UTF-8 only by chance: it is not read, and
		// ASCII, which reads alike in every encoding a packet is in, is.
		text = asciiAlone(text)
	}
	d := xml.NewDecoder(bytes.NewReader(text))
	d.Strict = true
	d.CharsetReader = func(label string, r io.Reader) (io.Reader, error) {
		// The text is UTF-8 already, read as its bytes say, which a
		// declaration of a Unicode encoding cannot gainsay: whichever it
		// names, the bytes are not of another (encoding/xml reads one of
		// UTF-8 itself). One of another encoding is read as ASCII alone,
		// above, if it is the one declared found.
		if unicodeNames[canonical(label)] || canonical(label) == canonical(enc) {
			return r, nil
		}
		return nil, fmt.Errorf("xmp: a packet that says it is in %q", label)
	}
	p.d, p.depth = d, 0
	return p.packet()
}

// canonical is an encoding's name without hyphens, in capitals.
func canonical(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", ""))
}

// declared is the encoding an XML declaration at the start of text names,
// or "" if it has none.
func declared(text []byte) string {
	// "<?xml" and White_Space: not "<?xml-stylesheet".
	if len(text) < 6 || !bytes.HasPrefix(text, []byte("<?xml")) || !strings.ContainsRune(" \t\r\n", rune(text[5])) {
		return ""
	}
	end := bytes.Index(text, []byte("?>"))
	if end < 0 {
		return ""
	}
	decl := string(text[len("<?xml"):end])
	_, rest, ok := strings.Cut(decl, "encoding")
	if !ok {
		return ""
	}
	rest = strings.TrimLeft(rest, " \t\r\n")
	rest, ok = strings.CutPrefix(rest, "=")
	if !ok {
		return ""
	}
	rest = strings.TrimLeft(rest, " \t\r\n")
	if rest == "" || (rest[0] != '"' && rest[0] != '\'') {
		return ""
	}
	name, _, ok := strings.Cut(rest[1:], rest[:1])
	if !ok {
		return ""
	}
	return name
}

// asciiAlone is text with each character not of ASCII broken.
func asciiAlone(text []byte) []byte {
	out := make([]byte, 0, len(text))
	for _, r := range string(text) {
		if r >= utf8.RuneSelf {
			r = broken
		}
		out = utf8.AppendRune(out, r)
	}
	return out
}

// legal is text with what XML 1.0 cannot hold -- C0 controls but tab, LF
// and CR; U+FFFE and U+FFFF -- whether written as itself or as a
// character reference (&#xB;), made as the step that chooses what to
// show would make it (docs/plan.md, "metadata text as read"): VT and FF,
// Word's soft line break and page break, a line feed, and the rest
// nothing. Left as it is, one such character makes a packet not XML, and
// costs every property in it. (encoding/xml keeps a line feed in an
// attribute one, as XML's normalization of attributes would not.)
//
// It is done of the text alone, not knowing where in the XML it is: a
// reference written within CDATA, where it is text, is made so too, and
// one in a comment or an instruction, which are not read, does not
// matter, but that what it was between is not joined by its going.
// Knowing would take a lexer of XML's own, which is encoding/xml's to be.
// The text is read once, whatever it holds.
func legal(text []byte) []byte {
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); {
		r, n, ok := reference(text[i:])
		if !ok {
			r, n = utf8.DecodeRune(text[i:])
		}
		switch {
		case xmlChar(r):
			out = append(out, text[i:i+n]...)
		case r == '\v' || r == '\f':
			out = append(out, '\n')
		case len(out) > 0 && i+n < len(text) && joins(out[len(out)-1], text[i+n]):
			// Dropped, it would join what is either side of it into what
			// ends a comment, CDATA or an instruction, or is not allowed
			// in a comment: a space keeps them apart.
			out = append(out, ' ')
		}
		i += n
	}
	return out
}

// joins reports whether a and b, side by side, are of what ends a
// comment ("--", "->" of "-->"), CDATA ("]]", "]>" of "]]>") or an
// instruction ("?>").
func joins(a, b byte) bool {
	switch string([]byte{a, b}) {
	case "--", "->", "]]", "]>", "?>":
		return true
	}
	return false
}

// reference is the character a character reference that b begins with
// refers to, and its length; not ok if b does not begin with one, of
// XML's forms (&#11; or &#xB;: the x lowercase, the digits any case). One
// past Unicode refers to -1, which is not a character. Only its digits are
// looked at, so that text of many "&#" costs no more than other text.
func reference(b []byte) (r rune, n int, ok bool) {
	if len(b) < 3 || b[0] != '&' || b[1] != '#' {
		return 0, 0, false
	}
	i, base := 2, rune(10)
	if b[2] == 'x' {
		i, base = 3, 16
	}
	start := i
	for ; i < len(b); i++ {
		d := digit(b[i], base)
		if d < 0 {
			break
		}
		// Past Unicode it grows no more, and so does not overflow.
		if r <= utf8.MaxRune {
			r = r*base + d
		}
	}
	if i == start || i == len(b) || b[i] != ';' {
		return 0, 0, false
	}
	if r > utf8.MaxRune {
		r = -1
	}
	return r, i + 1, true
}

// digit is c's value as a digit of base 10 or 16; -1 if it is not one.
func digit(c byte, base rune) rune {
	switch {
	case '0' <= c && c <= '9':
		return rune(c - '0')
	case base == 16 && 'a' <= c && c <= 'f':
		return rune(c-'a') + 10
	case base == 16 && 'A' <= c && c <= 'F':
		return rune(c-'A') + 10
	}
	return -1
}

// xmlChar reports whether r is a character XML 1.0 holds (its Char).
func xmlChar(r rune) bool {
	switch {
	case r == '\t' || r == '\n' || r == '\r':
		return true
	case r < 0x20, r == 0xfffe, r == 0xffff, 0xd800 <= r && r <= 0xdfff:
		return false
	}
	return true
}

// Blank reports whether a packet is of nothing, as one blanked where it was
// is, and ReadCopies passes over: White_Space alone, after the byte-order
// mark that decode drops and the controls that legal drops; or bytes of
// ASCII's White_Space and NULs in any mix, which may decode as other than
// they are.
func Blank(packet []byte) bool {
	text, err := decoded(packet)
	return err == nil && blank(packet, text)
}

// blank is Blank's, of a packet and what it decodes to.
func blank(packet, text []byte) bool {
	return len(bytes.Trim(packet, " \t\r\n\x00")) == 0 || len(bytes.TrimFunc(text, unicode.IsSpace)) == 0
}

// ReadCopies reads the XMP packets a JPEG gives (jpegseg), of which there
// should be one: none, nil. Of more, each one's properties are copies of
// the others', read as a property given twice in one packet is (copies):
// as if all were one packet, so that the rule for copies is the one rule.
// A packet of nothing (Blank) is none; one
// refused, or larger than MaxSize, refuses them all, as what it gives is
// not known.
func ReadCopies(packets [][]byte) (*Metadata, error) {
	p := &parser{props: map[xml.Name][]value{}}
	read := false
	for _, packet := range packets {
		text, err := decoded(packet)
		if err != nil {
			return nil, err
		}
		if blank(packet, text) {
			continue
		}
		if err := p.parse(text); err != nil {
			return nil, err
		}
		read = true
	}
	if !read {
		return nil, nil
	}
	return p.metadata(), nil
}

// unicodeNames are the names of Unicode's encodings, without hyphens, in
// capitals.
var unicodeNames = map[string]bool{
	"UTF8": true, "UTF16": true, "UTF16BE": true, "UTF16LE": true,
	"UTF32": true, "UTF32BE": true, "UTF32LE": true,
	// UCS-2 and UCS-4, as XML's appendix F names them, which decode reads
	// as UTF-16 and UTF-32 are read.
	"UCS2": true, "UCS4": true, "ISO10646UCS2": true, "ISO10646UCS4": true,
}

// broken stands, in a packet decoded, for a byte, or a code unit, not of
// its encoding (decode). A property's text that holds one is not read, as
// the EXIF reader does not read text not of UTF-8, and the rest of the
// packet is: one byte does not cost the others. In markup, it makes the
// packet not XML, as it is not of XML's names. It is a noncharacter,
// which Unicode keeps for a program's own use, as here; one written in a
// packet is read as broken too.
const broken = '\ufdd0'

// decode is a packet in UTF-8, from the encoding its first bytes say,
// without its byte-order mark, and with each byte or code unit not of
// that encoding broken. A final byte of a ragged length, of no code unit,
// is dropped: it is past the RDF, which is all that is read, or the
// packet is cut short of it, and refused.
func decode(b []byte) []byte {
	var order string
	var size int
	switch {
	case bytes.HasPrefix(b, []byte{0xef, 0xbb, 0xbf}):
		b = b[3:]
	case bytes.HasPrefix(b, []byte{0, 0, 0xfe, 0xff}):
		order, size, b = "BE", 4, b[4:]
	case bytes.HasPrefix(b, []byte{0xff, 0xfe, 0, 0}):
		order, size, b = "LE", 4, b[4:]
	case bytes.HasPrefix(b, []byte{0xfe, 0xff}):
		order, size, b = "BE", 2, b[2:]
	case bytes.HasPrefix(b, []byte{0xff, 0xfe}):
		order, size, b = "LE", 2, b[2:]
	// No mark: XML's first character is ASCII, so its NULs say which.
	case len(b) >= 4 && b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] != 0:
		order, size = "BE", 4
	case len(b) >= 4 && b[0] != 0 && b[1] == 0 && b[2] == 0 && b[3] == 0:
		order, size = "LE", 4
	case len(b) >= 2 && b[0] == 0 && b[1] != 0:
		order, size = "BE", 2
	case len(b) >= 2 && b[0] != 0 && b[1] == 0:
		order, size = "LE", 2
	}
	out := make([]byte, 0, len(b))
	if size == 0 {
		for len(b) > 0 {
			r, n := utf8.DecodeRune(b)
			if r == utf8.RuneError && n == 1 {
				r = broken
			}
			out, b = utf8.AppendRune(out, r), b[n:]
		}
		return out
	}
	units := make([]uint32, len(b)/size)
	for i := range units {
		u := b[i*size : (i+1)*size]
		for j := range size {
			k := j
			if order == "LE" {
				k = size - 1 - j
			}
			units[i] = units[i]<<8 | uint32(u[k])
		}
	}
	for i := 0; i < len(units); i++ {
		r := rune(units[i])
		switch {
		case units[i] > utf8.MaxRune:
			r = broken
		case size == 2 && utf16.IsSurrogate(r):
			// A pair, or a surrogate on its own, which is broken, and
			// leaves what follows it to be read as itself.
			if i+1 < len(units) {
				if pair := utf16.DecodeRune(r, rune(units[i+1])); pair != utf8.RuneError {
					r, i = pair, i+1
					break
				}
			}
			r = broken
		case utf16.IsSurrogate(r):
			r = broken
		}
		out = utf8.AppendRune(out, r)
	}
	return out
}

// value is a property as written: text, an array of items, or something
// else (a structure, a resource, a literal), which is not read.
type value struct {
	kind  kind
	text  string // of text
	lang  string // of text, its xml:lang
	items []item // of an array
}

type kind int

const (
	text kind = iota
	array
	other
)

// item is an rdf:li: text, with its xml:lang or the one it is within;
// or, bad, something else -- a structure, a resource, text with a byte
// not of the packet's encoding -- which is not read. (Of a language not
// known, it is bad where its language is stored: list.)
type item struct {
	text, lang string
	bad        bool
}

// parser reads a packet's tokens, keeping the properties read.
type parser struct {
	d     *xml.Decoder
	depth int
	props map[xml.Name][]value
}

// errEnd is of a packet that ends before its RDF does.
var errEnd = errors.New("xmp: a packet that ends before its RDF does")

// next is the next token, with the depth of elements kept, and refused
// past maxDepth. The end of the text before the RDF ends is errEnd.
func (p *parser) next() (xml.Token, error) {
	t, err := p.d.Token()
	if err == io.EOF {
		return nil, errEnd
	}
	if err != nil {
		return nil, fmt.Errorf("xmp: %w", err)
	}
	switch t := t.(type) {
	case xml.StartElement:
		if p.depth++; p.depth > maxDepth {
			return nil, fmt.Errorf("xmp: elements nested more than %d deep", maxDepth)
		}
	case xml.EndElement:
		p.depth--
	case xml.CharData:
		return t.Copy(), nil
	}
	return t, nil
}

// skip reads to the end of the element just begun, as Decoder.Skip does,
// but by p.next, with its depth kept.
func (p *parser) skip() error {
	for depth := p.depth; p.depth >= depth; {
		if _, err := p.next(); err != nil {
			return err
		}
	}
	return nil
}

// packet reads the packet's tokens up to its first rdf:RDF, wherever it
// is (in an x:xmpmeta, or not), and its rdf:Descriptions; what follows the
// RDF is not read.
func (p *parser) packet() error {
	// The xml:lang of each element the RDF may be within, as it inherits.
	langs := []string{""}
	for {
		t, err := p.next()
		if err == errEnd {
			return errors.New("xmp: a packet with no RDF")
		}
		if err != nil {
			return err
		}
		switch t := t.(type) {
		case xml.StartElement:
			lang := langOf(t, langs[len(langs)-1])
			if t.Name == rdfRDF {
				return p.rdf(lang)
			}
			langs = append(langs, lang)
		case xml.EndElement:
			langs = langs[:len(langs)-1]
		}
	}
}

func (p *parser) rdf(lang string) error {
	for {
		t, err := p.next()
		if err != nil {
			return err
		}
		switch t := t.(type) {
		case xml.EndElement:
			return nil
		case xml.StartElement:
			if t.Name != rdfDescription {
				// A typed node, which XMP does not write.
				if err := p.skip(); err != nil {
					return err
				}
				continue
			}
			if err := p.description(t, langOf(t, lang)); err != nil {
				return err
			}
		}
	}
}

// langOf is an element's xml:lang, or, as XML has it, the one it is
// within, as written (unknown).
func langOf(s xml.StartElement, within string) string {
	for _, a := range s.Attr {
		if a.Name == xmlLang {
			return a.Value
		}
	}
	return within
}

// textOf is text as read, trimmed; not ok if it holds a byte that was not
// of the packet's encoding (decode). Its language is judged where it is
// stored (list), and nowhere else.
func textOf(s string) (string, bool) {
	return strings.TrimSpace(s), !strings.ContainsRune(s, broken)
}

// unknown reports whether a language holds a byte that was not of the
// packet's encoding: a language not known, in which a text whose
// language is stored is not read (list), not as the default's, which none
// would be.
func unknown(lang string) bool { return strings.ContainsRune(lang, broken) }

// description reads an rdf:Description's properties: its attributes but
// RDF's, XML's and the namespaces', each of text, and its elements.
func (p *parser) description(s xml.StartElement, lang string) error {
	for _, a := range s.Attr {
		if wanted[a.Name] {
			v := value{kind: other}
			if t, ok := textOf(a.Value); ok {
				v = value{kind: text, text: t, lang: lang}
			}
			p.props[a.Name] = append(p.props[a.Name], v)
		}
	}
	for {
		t, err := p.next()
		if err != nil {
			return err
		}
		switch t := t.(type) {
		case xml.EndElement:
			return nil
		case xml.StartElement:
			if !wanted[t.Name] {
				if err := p.skip(); err != nil {
					return err
				}
				continue
			}
			v, err := p.property(t, langOf(t, lang))
			if err != nil {
				return err
			}
			p.props[t.Name] = append(p.props[t.Name], v)
		}
	}
}

// property reads a property's element, in lang: of text; of an rdf:Bag,
// rdf:Seq or rdf:Alt alone; or of something else -- a resource, a
// structure, qualifiers, text and elements both -- which is other.
func (p *parser) property(s xml.StartElement, lang string) (value, error) {
	v := value{kind: text, lang: lang}
	for _, a := range s.Attr {
		if a.Name != xmlLang && !namespace(a) {
			// rdf:resource, rdf:parseType, a structure's fields or
			// qualifiers written as attributes.
			v.kind = other
		}
	}
	var chars strings.Builder
	elements := 0
	for {
		t, err := p.next()
		if err != nil {
			return value{}, err
		}
		switch t := t.(type) {
		case xml.CharData:
			chars.Write(t)
		case xml.EndElement:
			switch {
			case v.kind == text:
				var ok bool
				if v.text, ok = textOf(chars.String()); !ok {
					v = value{kind: other}
				}
			case elements == 1 && v.kind == array && strings.TrimSpace(chars.String()) == "":
			default:
				v = value{kind: other}
			}
			return v, nil
		case xml.StartElement:
			elements++
			if v.kind == text && elements == 1 && t.Name.Space == nsRDF &&
				(t.Name.Local == "Bag" || t.Name.Local == "Seq" || t.Name.Local == "Alt") && langOrNamespaces(t.Attr) {
				items, err := p.items(langOf(t, lang))
				if err != nil {
					return value{}, err
				}
				if items == nil {
					// Not as XMP writes an array: given, and not read.
					v.kind = other
					continue
				}
				v.kind, v.items = array, items
				continue
			}
			v.kind = other
			if err := p.skip(); err != nil {
				return value{}, err
			}
		}
	}
}

// items reads an array's rdf:li (item), in lang. Anything else in it
// makes it not as XMP writes an array: items of nil, which property reads
// as other than an array, where one written empty is of no items.
func (p *parser) items(lang string) ([]item, error) {
	items := []item{}
	bad := false
	for {
		t, err := p.next()
		if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 {
				bad = true
			}
		case xml.EndElement:
			if bad {
				return nil, nil
			}
			return items, nil
		case xml.StartElement:
			if t.Name != rdfLi {
				// Not an item: the array is not as XMP writes one.
				bad = true
				if err := p.skip(); err != nil {
					return nil, err
				}
				continue
			}
			it, err := p.item(t, langOf(t, lang))
			if err != nil {
				return nil, err
			}
			items = append(items, it)
		}
	}
}

func (p *parser) item(s xml.StartElement, lang string) (item, error) {
	// rdf:parseType, rdf:resource, qualifiers: not text.
	ok := langOrNamespaces(s.Attr)
	var chars strings.Builder
	for {
		t, err := p.next()
		if err != nil {
			return item{}, err
		}
		switch t := t.(type) {
		case xml.CharData:
			chars.Write(t)
		case xml.EndElement:
			it := item{lang: lang}
			if t, read := textOf(chars.String()); ok && read {
				it.text = t
			} else {
				it.bad = true
			}
			return it, nil
		case xml.StartElement:
			ok = false
			if err := p.skip(); err != nil {
				return item{}, err
			}
		}
	}
}

// namespace reports whether a is a namespace's declaration.
func namespace(a xml.Attr) bool {
	return a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns")
}

// langOrNamespaces reports whether attrs are all namespaces' declarations,
// or an xml:lang.
func langOrNamespaces(attrs []xml.Attr) bool {
	for _, a := range attrs {
		if a.Name != xmlLang && !namespace(a) {
			return false
		}
	}
	return true
}

// copies is a property's values but the empty ones -- text of nothing,
// an array of no items read -- which are as if not given, beside one of
// text.
//
// A property given more than once, which XMP does not allow but writers
// do, is read only if every copy is alike as it would be stored, and
// otherwise not at all, as which copy is meant is not plain (decided with
// the user, 2026-12-26): one copy that cannot be read is a difference;
// how a copy was written -- as an attribute or an element, as text or an
// array, in what order, in which language when the language is not
// stored -- is not.
func (p *parser) copies(n xml.Name) []value {
	var out []value
	for _, v := range p.props[n] {
		if (v.kind == text && v.text == "") || (v.kind == array && len(listOf(v)) == 0 && !hasBad(v)) {
			continue
		}
		out = append(out, v)
	}
	return out
}

// hasBad reports whether an array has an item not read (item).
func hasBad(v value) bool {
	return slices.ContainsFunc(v.items, func(it item) bool { return it.bad })
}

// by is a property of text (copies), its copies told alike by key: as
// they would be stored -- a date as its time, a number as its value --
// not as they are written. The first is given.
func (p *parser) by(n xml.Name, key func(string) any) string {
	vs := p.copies(n)
	if len(vs) == 0 || vs[0].kind != text {
		return ""
	}
	k := key(vs[0].text)
	for _, v := range vs[1:] {
		if v.kind != text || key(v.text) != k {
			return ""
		}
	}
	return vs[0].text
}

// asText is text's key (by): itself.
func asText(s string) any { return s }

// asDate is a date's key (by): its time, of its zone's offset, not of how
// the zone is written (Z, +00:00), with its precision; or, of one not
// read, its text. Of numbers alone, not a time.Time, whose zone is a
// pointer, which == would compare.
func asDate(s string) any {
	t := date(s)
	if t == nil {
		return s
	}
	_, off := t.At.Zone()
	return dateKey{t.At.Unix(), t.At.Nanosecond(), off, t.Precision, t.Zoned}
}

type dateKey struct {
	unix      int64
	nano, off int
	precision when.Precision
	zoned     bool
}

// asNumber is a rational's or a decimal's key (by): its value; or, of one
// not read, its text.
func asNumber(s string) any {
	if v, ok := rational(s); ok {
		return v
	}
	return s
}

// asCoordinate is a latitude's or longitude's key (by): its degrees and
// its hemisphere, of its letter, of a sign, or, of neither, of the
// packet's reference, ref, as it would be stored -- not a signed number,
// for -0 is 0, of the other hemisphere; or, of one not read, its text.
func asCoordinate(pos, neg byte, limit float64, ref string) func(string) any {
	type key struct {
		degrees    float64
		hemisphere byte
	}
	return func(s string) any {
		var hemisphere byte
		digits := s
		switch {
		case s == "":
			return s
		case s[len(s)-1] == pos || s[len(s)-1] == neg:
			hemisphere, digits = s[len(s)-1], s[:len(s)-1]
		case strings.HasPrefix(s, "-"):
			hemisphere, digits = neg, s[1:]
		case ref == string(pos) || ref == string(neg):
			hemisphere = ref[0]
		default:
			return s
		}
		v, ok := coordinate(digits+string(pos), pos, neg, limit)
		if !ok {
			return s
		}
		return key{v, hemisphere}
	}
}

// simple is a property of text (copies), its copies told alike as text.
func (p *parser) simple(n xml.Name) string { return p.by(n, asText) }

// list is an array's items of text, but the empty ones; or, of a property
// of text where an array was meant, as some writers write one keyword,
// that text. An item not of text is left out, and not the rest; an array
// not as XMP writes one is read as none. Of copies, the first is given,
// if each is of the same items in any order, as a set of them is stored:
// of the same texts in the same languages if langs, the default's
// ("x-default") and none being one, or of the same texts.
func (p *parser) list(n xml.Name, langs bool) []LangText {
	vs := p.copies(n)
	if len(vs) == 0 {
		return nil
	}
	if langs {
		// Where its language is stored, a text of one not known is not
		// read: an item of it is bad, a copy of text of it cannot be read.
		vs = slices.Clone(vs)
		for i, v := range vs {
			if v.kind == text && unknown(v.lang) {
				vs[i] = value{kind: other}
			}
			if v.kind == array {
				v.items = slices.Clone(v.items)
				for j, it := range v.items {
					if it.text != "" && unknown(it.lang) {
						v.items[j] = item{bad: true}
					}
				}
				vs[i] = v
			}
		}
	}
	first := listOf(vs[0])
	if len(vs) == 1 {
		return first
	}
	if hasBad(vs[0]) {
		return nil
	}
	want := stored(first, langs)
	for _, v := range vs[1:] {
		if hasBad(v) || !slices.Equal(stored(listOf(v), langs), want) {
			return nil
		}
	}
	return first
}

func listOf(v value) []LangText {
	var out []LangText
	switch v.kind {
	case text:
		if v.text != "" {
			out = append(out, LangText{Lang: v.lang, Text: v.text})
		}
	case array:
		for _, it := range v.items {
			if it.text != "" {
				out = append(out, LangText{Lang: it.lang, Text: it.text})
			}
		}
	}
	return out
}

// stored is l as a set of it is stored, to be compared: each once, in an
// order of its own, with its languages, of none as of the default, and in
// one case, if langs, and without them if not.
func stored(l []LangText, langs bool) []LangText {
	out := make([]LangText, len(l))
	for i, t := range l {
		switch {
		case !langs:
			t.Lang = ""
		case t.Lang == "":
			t.Lang = "x-default"
		default:
			t.Lang = strings.ToLower(t.Lang)
		}
		out[i] = t
	}
	slices.SortFunc(out, func(x, y LangText) int {
		if c := strings.Compare(x.Lang, y.Lang); c != 0 {
			return c
		}
		return strings.Compare(x.Text, y.Text)
	})
	// A set: of each once.
	return slices.Compact(out)
}

// texts is list's texts, without their languages, which are not stored.
func (p *parser) texts(n xml.Name) []string {
	var out []string
	for _, t := range p.list(n, false) {
		out = append(out, t.Text)
	}
	return out
}

// holds reports whether a property is given with something in it, read or
// not.
func (p *parser) holds(n xml.Name) bool {
	return slices.ContainsFunc(p.copies(n), func(v value) bool {
		return v.kind == other || hasBad(v) || len(listOf(v)) > 0
	})
}

func (p *parser) metadata() *Metadata {
	m := &Metadata{
		Title:            p.list(dcTitle, true),
		Description:      p.list(dcDescription, true),
		Subject:          p.texts(dcSubject),
		Creator:          p.texts(dcCreator),
		Rights:           p.list(dcRights, true),
		Headline:         p.simple(psHeadline),
		Credit:           p.simple(psCredit),
		DateCreated:      date(p.by(psDateCreated, asDate)),
		DateTimeOriginal: date(p.by(exDateTimeOrg, asDate)),
		CreateDate:       date(p.by(xmpCreateDate, asDate)),
		Place:            p.place(),
		Sublocation:      p.simple(coreLocation),
		City:             p.simple(psCity),
		State:            p.simple(psState),
		Country:          p.simple(psCountry),
		CountryCode:      p.simple(coreCountry),
	}
	m.Lost = m.Title == nil && p.holds(dcTitle) || m.Description == nil && p.holds(dcDescription) || m.Title == nil && m.Headline == "" && p.holds(psHeadline)
	// -1, rejected, of any decimal digits; or 0 to 5.
	if r, minus := strings.CutPrefix(p.by(xmpRating, asRating), "-"); minus {
		if v, ok := decimal(r); ok && v == 1 {
			m.Rating = ptr(-1)
		}
	} else if v, ok := decimal(r); ok && v <= 5 {
		m.Rating = &v
	}
	return m
}

// asRating is a rating's key (by): its value, of a minus sign too; or,
// of one not read, its text.
func asRating(s string) any {
	if r, minus := strings.CutPrefix(s, "-"); minus {
		// Of a sign, only -1 is a rating; -0 is none, not 0.
		if v, ok := decimal(r); ok && v == 1 {
			return -1.0
		}
	} else if v, ok := decimal(s); ok {
		return v
	}
	return s
}

// decimal is s's value, if it is digits, with a fraction after a point or
// not: not a sign, an exponent, or a name (Inf, NaN), all of which
// strconv reads.
func decimal(s string) (float64, bool) {
	whole, frac, point := strings.Cut(s, ".")
	if !allDigits(whole) || (point && !allDigits(frac)) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// rational is XMP's Rational, "n/d" of digits, not of a denominator of
// 0; or, as some writers write one, a decimal.
func rational(s string) (float64, bool) {
	n, d, slash := strings.Cut(s, "/")
	if !slash {
		return decimal(s)
	}
	// In base 10, ParseUint reads digits alone: no sign, no underscores.
	num, errN := strconv.ParseUint(n, 10, 64)
	den, errD := strconv.ParseUint(d, 10, 64)
	if errN != nil || errD != nil || den == 0 {
		return 0, false
	}
	return float64(num) / float64(den), true
}

// date is XMP's Date (W3C's date and time formats, as XMP's specification
// has them): YYYY, YYYY-MM, YYYY-MM-DD, or that and Thh:mm, Thh:mm:ss or
// Thh:mm:ss and a fraction, then Z, +hh:mm or -hh:mm -- or, of a time, no
// zone, which XMP allows of a time whose zone is not known. nil if it is
// not that, or not of the calendar.
func date(s string) *when.Time {
	day, clock, timed := strings.Cut(s, "T")
	parts := strings.Split(day, "-")
	if len(parts) > 3 || (timed && len(parts) != 3) {
		return nil
	}
	ymd := [3]int{0, 1, 1}
	for i, part := range parts {
		width := 2
		if i == 0 {
			width = 4
		}
		n, ok := fixed(part, width)
		if !ok {
			return nil
		}
		ymd[i] = n
	}
	t := &when.Time{Precision: [...]when.Precision{when.Year, when.Month, when.Day}[len(parts)-1]}
	at := time.Date(ymd[0], time.Month(ymd[1]), ymd[2], 0, 0, 0, 0, time.UTC)
	if ymd[0] == 0 || at.Year() != ymd[0] || int(at.Month()) != ymd[1] || at.Day() != ymd[2] {
		return nil
	}
	t.At = at
	if !timed {
		return t
	}
	zone := time.UTC
	switch i := strings.LastIndexAny(clock, "Z+-"); {
	case i < 0:
	case clock[i:] == "Z":
		t.Zoned, clock = true, clock[:i]
	case clock[i] == 'Z':
		// A Z not at the end.
		return nil
	default:
		h, okH := fixed(clock[i+1:min(i+3, len(clock))], 2)
		m, okM := fixed(clock[min(i+4, len(clock)):], 2)
		if len(clock) != i+6 || clock[i+3] != ':' || !okH || !okM || h > 23 || m > 59 {
			return nil
		}
		secs := h*3600 + m*60
		if clock[i] == '-' {
			secs = -secs
		}
		zone, t.Zoned, clock = time.FixedZone("", secs), true, clock[:i]
	}
	hms := strings.Split(clock, ":")
	if len(hms) < 2 || len(hms) > 3 {
		return nil
	}
	h, okH := fixed(hms[0], 2)
	mi, okM := fixed(hms[1], 2)
	if !okH || !okM || h > 23 || mi > 59 {
		return nil
	}
	sec, ns := 0, 0
	t.Precision = when.Minute
	if len(hms) == 3 {
		whole, frac, point := strings.Cut(hms[2], ".")
		s, ok := fixed(whole, 2)
		if !ok || s > 59 || (point && !allDigits(frac)) {
			return nil
		}
		if point {
			ns, _ = strconv.Atoi((frac + "000000000")[:9])
		}
		sec, t.Precision = s, when.Second
	}
	t.At = time.Date(ymd[0], time.Month(ymd[1]), ymd[2], h, mi, sec, ns, zone)
	return t
}

// fixed is s's value, if it is n digits.
func fixed(s string, n int) (int, bool) {
	if len(s) != n || !allDigits(s) {
		return 0, false
	}
	v, _ := strconv.Atoi(s)
	return v, true
}

// place is where EXIF's GPS properties say, as the EXIF reader reads the
// same in EXIF's own (exif.Read): not if the status says the fix is void,
// nor at exactly 0, 0; the altitude's and the direction's references, if
// not given, as the format's defaults have them, and one given but not
// readable leaves its field out.
func (p *parser) place() *exif.Place {
	if p.given(exStatus) && p.simple(exStatus) != "A" {
		return nil
	}
	lat, okLat := p.coordinate(exLatitude, exLatitudeRef, 'N', 'S', 90)
	lon, okLon := p.coordinate(exLongitude, exLongRef, 'E', 'W', 180)
	if !okLat || !okLon || (lat == 0 && lon == 0) {
		return nil
	}
	pl := &exif.Place{Latitude: lat, Longitude: lon}
	if a, ok := rational(p.by(exAltitude, asNumber)); ok {
		switch ref := p.simple(exAltitudeRef); {
		case !p.given(exAltitudeRef), ref == "0", ref == "2":
			pl.Altitude = &a
		case ref == "1", ref == "3":
			pl.Altitude = ptr(-a)
		}
	}
	if q, ok := rational(p.by(exDirection, asNumber)); ok && q <= 360 {
		if q == 360 {
			q = 0
		}
		switch ref := p.simple(exDirRef); {
		case !p.given(exDirRef), ref == "T":
			pl.Direction = &exif.Direction{Degrees: q}
		case ref == "M":
			pl.Direction = &exif.Direction{Degrees: q, Magnetic: true}
		}
	}
	if q, ok := rational(p.by(exAccuracy, asNumber)); ok {
		pl.Accuracy = &q
	}
	return pl
}

// given reports whether a property is given at all, readable or not, of
// nothing too: a GPS status or reference of nothing is given and not
// readable, as the EXIF reader reads an ASCII entry of nothing, which
// leaves out what hangs on it, rather than taking the format's default.
// Beside a copy that can be read, it is as if not given (copies).
func (p *parser) given(n xml.Name) bool { return len(p.props[n]) > 0 }

func ptr(f float64) *float64 { return &f }

// coordinate is a latitude's or longitude's property, as coordinate reads
// it, with its hemisphere from the end of its value; or, as Apple Photos
// writes it, from a reference of its own (GPSLatitudeRef), as EXIF has
// it; or, of a value with a minus sign before it and no letter, as some
// writers write one and ExifTool reads it, the negative hemisphere. Given
// more than one way, they must agree.
func (p *parser) coordinate(n, refName xml.Name, pos, neg byte, limit float64) (float64, bool) {
	ref := p.simple(refName)
	s := p.by(n, asCoordinate(pos, neg, limit, ref))
	if s != "" && (s[len(s)-1] == pos || s[len(s)-1] == neg) {
		if p.given(refName) && ref != s[len(s)-1:] {
			return 0, false
		}
		return coordinate(s, pos, neg, limit)
	}
	if rest, minus := strings.CutPrefix(s, "-"); minus {
		if p.given(refName) && ref != string(neg) {
			return 0, false
		}
		return coordinate(rest+string(neg), pos, neg, limit)
	}
	if ref != string(pos) && ref != string(neg) {
		return 0, false
	}
	// The reference's letter at the end, where coordinate looks for it.
	return coordinate(s+ref, pos, neg, limit)
}

// coordinate is XMP's GPSCoordinate: "DDD,MM,SSk" or "DDD,MM.mmk", whole
// degrees and minutes, the seconds or the minutes of a fraction or not,
// and k the hemisphere, pos or neg; or, as some writers write one, decimal
// degrees and the hemisphere. Minutes and seconds each under 60, and all
// of it at most limit.
func coordinate(s string, pos, neg byte, limit float64) (float64, bool) {
	if s == "" {
		return 0, false
	}
	k := s[len(s)-1]
	if k != pos && k != neg {
		return 0, false
	}
	parts := strings.Split(s[:len(s)-1], ",")
	var v float64
	switch len(parts) {
	case 1:
		d, ok := decimal(parts[0])
		if !ok {
			return 0, false
		}
		v = d
	case 2, 3:
		if !allDigits(parts[0]) || (len(parts) == 3 && !allDigits(parts[1])) {
			return 0, false
		}
		d, _ := decimal(parts[0])
		m, okM := decimal(parts[1])
		sec := 0.0
		okS := true
		if len(parts) == 3 {
			sec, okS = decimal(parts[2])
		}
		if !okM || !okS || m >= 60 || sec >= 60 {
			return 0, false
		}
		v = d + m/60 + sec/3600
	default:
		return 0, false
	}
	if v > limit {
		return 0, false
	}
	if k == neg {
		v = -v
	}
	return v, true
}
