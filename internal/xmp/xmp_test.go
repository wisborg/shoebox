package xmp

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/when"
)

const head = `<?xpacket begin="` + "\ufeff" + `" id="W5M0MpCehiHzreSzNTczkc9d"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/">
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
`

const tail = `
</rdf:RDF>
</x:xmpmeta>
<?xpacket end="w"?>`

const decls = `xmlns:dc="http://purl.org/dc/elements/1.1/"
 xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/"
 xmlns:xmp="http://ns.adobe.com/xap/1.0/"
 xmlns:exif="http://ns.adobe.com/exif/1.0/"
 xmlns:Iptc4xmpCore="http://iptc.org/std/Iptc4xmpCore/1.0/xmlns/"`

// packet is a packet of the given rdf:Descriptions' insides: each the
// attributes, a ">", and the elements.
func packet(descriptions ...string) []byte {
	var b strings.Builder
	b.WriteString(head)
	for _, d := range descriptions {
		if !strings.Contains(d, ">") {
			d += ">"
		}
		b.WriteString(`<rdf:Description rdf:about="" ` + decls + " " + d + "</rdf:Description>\n")
	}
	b.WriteString(tail)
	return []byte(b.String())
}

func read(t *testing.T, p []byte) *Metadata {
	t.Helper()
	m, err := Read(p)
	if err != nil {
		t.Fatalf("%v\n%s", err, p)
	}
	return m
}

func ptrTo(f float64) *float64 { return &f }

func TestRead(t *testing.T) {
	// Attributes in one rdf:Description, elements in another, as
	// Lightroom writes them; a place out at sea.
	m := read(t, packet(
		`photoshop:Headline="Headline" photoshop:Credit="Credit" xmp:Rating="4"
		 photoshop:City="Town" photoshop:State="Region" photoshop:Country="Country"
		 Iptc4xmpCore:Location="Harbour" Iptc4xmpCore:CountryCode="XY"
		 photoshop:DateCreated="2023-05-01T12:34:56.25+02:00"
		 xmp:CreateDate="2023-05-02"
		 exif:DateTimeOriginal="2023-05-01T12:34:56"
		 exif:GPSLatitude="30,15.5N" exif:GPSLongitude="40,30,36W"
		 exif:GPSAltitude="1234/10" exif:GPSAltitudeRef="1"
		 exif:GPSImgDirection="90/1" exif:GPSImgDirectionRef="M"`,
		`><dc:title><rdf:Alt><rdf:li xml:lang="x-default">Title</rdf:li><rdf:li xml:lang="da">Titel</rdf:li></rdf:Alt></dc:title>
		 <dc:description><rdf:Alt><rdf:li xml:lang="x-default"> A caption,
of two lines </rdf:li></rdf:Alt></dc:description>
		 <dc:subject><rdf:Bag><rdf:li>sea</rdf:li><rdf:li>sky</rdf:li></rdf:Bag></dc:subject>
		 <dc:creator><rdf:Seq><rdf:li>One</rdf:li><rdf:li>Two</rdf:li></rdf:Seq></dc:creator>
		 <dc:rights><rdf:Alt><rdf:li xml:lang="x-default">`+"\u00a9"+` Someone</rdf:li></rdf:Alt></dc:rights>
		 <photoshop:History>not read</photoshop:History>`,
	))
	want := &Metadata{
		Title:            []LangText{{"x-default", "Title"}, {"da", "Titel"}},
		Description:      []LangText{{"x-default", "A caption,\nof two lines"}},
		Subject:          []string{"sea", "sky"},
		Creator:          []string{"One", "Two"},
		Rights:           []LangText{{"x-default", "\u00a9 Someone"}},
		Headline:         "Headline",
		Credit:           "Credit",
		Rating:           ptrTo(4),
		DateCreated:      &when.Time{At: time.Date(2023, 5, 1, 12, 34, 56, 25e7, time.FixedZone("", 2*3600)), Precision: when.Second, Zoned: true},
		DateTimeOriginal: &when.Time{At: time.Date(2023, 5, 1, 12, 34, 56, 0, time.UTC), Precision: when.Second},
		CreateDate:       &when.Time{At: time.Date(2023, 5, 2, 0, 0, 0, 0, time.UTC), Precision: when.Day},
		Place: &exif.Place{
			Latitude: 30 + 15.5/60, Longitude: -(40 + 30.0/60 + 36.0/3600),
			Altitude:  ptrTo(-123.4),
			Direction: &exif.Direction{Degrees: 90, Magnetic: true},
		},
		Sublocation: "Harbour",
		City:        "Town",
		State:       "Region",
		Country:     "Country",
		CountryCode: "XY",
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("\n got %+v\nwant %+v", m, want)
	}
}

// in encodes s in UTF-16 or UTF-32 of an order, with a byte-order mark or
// not.
func in(s string, size int, order binary.AppendByteOrder, mark bool) []byte {
	if mark {
		s = "\ufeff" + s
	}
	var b []byte
	if size == 2 {
		for _, u := range utf16.Encode([]rune(s)) {
			b = order.AppendUint16(b, u)
		}
		return b
	}
	for _, r := range s {
		b = order.AppendUint32(b, uint32(r))
	}
	return b
}

func TestEncodings(t *testing.T) {
	p := string(packet(`dc:title="T` + "\u00e5\U0001F30A" + `"`))
	decl := func(enc string) string { return `<?xml version="1.0" encoding="` + enc + `"?>` + p }
	for name, b := range map[string][]byte{
		"UTF-8":                 []byte(p),
		"UTF-8, marked":         []byte("\ufeff" + p),
		"UTF-8, padded":         []byte(p + "\x00\x00\x00"),
		"UTF-8, declared":       []byte(decl("UTF-8")),
		"UTF-8, declared so":    []byte(decl("utf8")),
		"UTF-16LE":              in(p, 2, binary.LittleEndian, false),
		"UTF-16BE":              in(p, 2, binary.BigEndian, false),
		"UTF-16LE, marked":      in(p, 2, binary.LittleEndian, true),
		"UTF-16BE, marked":      in(p, 2, binary.BigEndian, true),
		"UTF-16BE, padded":      append(in(p, 2, binary.BigEndian, true), 0, 0, 0, 0),
		"UTF-16, declared":      in(decl("UTF-16"), 2, binary.BigEndian, true),
		"UTF-16LE, declared so": in(decl("utf-16le"), 2, binary.LittleEndian, false),
		"UTF-32LE":              in(p, 4, binary.LittleEndian, false),
		"UTF-32BE, marked":      in(p, 4, binary.BigEndian, true),
		"UTF-32LE, marked":      in(p, 4, binary.LittleEndian, true),
		"UTF-32BE, declared":    in(decl("UTF-32"), 4, binary.BigEndian, false),
		// The bytes say which, a declaration of another of Unicode's not.
		"UTF-16, declared UTF-8":   in(decl("UTF-8"), 2, binary.BigEndian, true),
		"UTF-16, declared -32":     in(decl("UTF-32"), 2, binary.BigEndian, true),
		"UTF-16LE, declared BE":    in(decl("UTF-16BE"), 2, binary.LittleEndian, true),
		"leading White_Space, -16": in("  \n"+p, 2, binary.LittleEndian, false),
	} {
		m, err := Read(b)
		if err != nil || len(m.Title) != 1 || m.Title[0].Text != "T\u00e5\U0001F30A" {
			t.Errorf("%s: %+v, %v", name, m, err)
		}
	}
	// Declared another, what is not ASCII is not read (TestDeclaredOtherwise).
	for name, b := range map[string][]byte{
		"UTF-8, declared otherwise":  []byte(decl("ISO-8859-1")),
		"UTF-16, declared otherwise": in(decl("windows-1252"), 2, binary.BigEndian, true),
	} {
		if m, err := Read(b); err != nil || len(m.Title) != 0 {
			t.Errorf("%s: %+v, %v", name, m, err)
		}
	}
}

func TestDeclaredOtherwise(t *testing.T) {
	// Of another encoding than Unicode's, ASCII reads alike in all of them,
	// and is read; what is not ASCII may be the writer's in it, and is not.
	p := `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description ` + decls + ` dc:title="T" photoshop:City="c"/></rdf:RDF>`
	for _, decl := range []string{
		`<?xml version="1.0" encoding="US-ASCII"?>`,
		`<?xml version="1.0" encoding="ISO-8859-1"?>`,
		`<?xml version="1.0" encoding = 'windows-1252' ?>`,
		"<?xml version=\"1.0\"\nencoding=\"latin1\"?>",
	} {
		if m, err := Read([]byte(decl + p)); err != nil || len(m.Title) != 1 || m.City != "c" {
			t.Errorf("%s: %+v, %v", decl, m, err)
		}
		for _, r := range []string{"\u00e5", "\u0080"} {
			b := []byte(decl + strings.Replace(p, `"T"`, `"T`+r+`"`, 1))
			if m, err := Read(b); err != nil || len(m.Title) != 0 || m.City != "c" {
				t.Errorf("%s, %q: %+v, %v", decl, r, m, err)
			}
		}
	}
	// One of Unicode's is read as the bytes are, of UCS's names too.
	for _, enc := range []string{"ISO-10646-UCS-2", "UCS-4", "UTF-8"} {
		b := []byte(`<?xml version="1.0" encoding="` + enc + `"?>` + strings.Replace(p, `"T"`, `"T`+"\u00e5"+`"`, 1))
		if m, err := Read(b); err != nil || len(m.Title) != 1 {
			t.Errorf("%s: %+v, %v", enc, m, err)
		}
	}
	b := []byte(`<?xml version="1.0" encoding="utf-16"?>` + strings.Replace(p, `"T"`, `"T`+"\u00e5"+`"`, 1))
	if m, err := Read(b); err != nil || len(m.Title) != 1 {
		t.Errorf("Unicode's: %+v, %v", m, err)
	}
	// Not a declaration: not at the start.
	b = []byte(` <?xml version="1.0" encoding="latin1"?>` + p)
	if m, err := Read(b); err == nil {
		t.Errorf("a declaration not at the start: %+v", m)
	}
}

func TestDeclared(t *testing.T) {
	for decl, want := range map[string]string{
		`<?xml version="1.0" encoding="a"?>`:  "a",
		`<?xml encoding='b' version="1.0"?>`:  "b",
		"<?xml encoding\t=\n\"c\"?>":          "c",
		`<?xml version="1.0"?>`:               "",
		`<?xml encoding="d?>`:                 "",
		`<?xml encoding="e'?>`:                "",
		`<?xml encoding=f?>`:                  "",
		`<?xml encoding "g"?>`:                "",
		`<?xml encoding=`:                     "",
		`<?xml encoding="h"`:                  "",
		`<?xml version="1.0" encoding=""?>`:   "",
		` <?xml version="1.0" encoding="i"?>`: "",
		`<?pi encoding="j"?>`:                 "",
		`<?xml-stylesheet encoding="k"?>`:     "",
		`<?xml`:                               "",
	} {
		if got := declared([]byte(decl)); got != want {
			t.Errorf("%q: %q", decl, got)
		}
	}
}

func TestReadRefuses(t *testing.T) {
	// The packet's x:xmpmeta and rdf:RDF are two deep.
	deep := head + strings.Repeat("<a>", maxDepth-1) + strings.Repeat("</a>", maxDepth-1) + tail
	for name, p := range map[string]string{
		"nothing":           "",
		"not XML":           "XMP",
		"no RDF":            `<x:xmpmeta xmlns:x="adobe:ns:meta/"></x:xmpmeta>`,
		"RDF unended":       head + `<rdf:Description rdf:about=""/>`,
		"RDF of another ns": `<rdf:RDF xmlns:rdf="urn:other"></rdf:RDF>`,
		"an entity":         string(packet(`dc:title="&nbsp;"`)),
		"a DTD's entity":    `<!DOCTYPE x [<!ENTITY e "x">]>` + string(packet(`dc:title="&e;"`)),
		"unmatched":         head + `<rdf:Description></rdf:li>` + tail,
		"too deep":          deep,
	} {
		if m, err := Read([]byte(p)); err == nil {
			t.Errorf("%s: %+v", name, m)
		}
	}
	at := func(size int) []byte {
		p := packet(`dc:title="T"`)
		return append(p, bytes.Repeat([]byte(" "), size-len(p))...)
	}
	if _, err := Read(at(MaxSize + 1)); err == nil {
		t.Error("a packet past MaxSize taken")
	}
	if _, err := Read(at(MaxSize)); err != nil {
		t.Errorf("a packet of MaxSize: %v", err)
	}
	// Elements one less deep than the most are read.
	ok := head + strings.Repeat("<a>", maxDepth-2) + strings.Repeat("</a>", maxDepth-2) + tail
	if _, err := Read([]byte(ok)); err != nil {
		t.Errorf("%d deep: %v", maxDepth, err)
	}
}

func TestBytesNotOfTheEncoding(t *testing.T) {
	// A byte or code unit not of the packet's encoding costs the property
	// it is in, not the others; after the RDF, nothing.
	p := string(packet(`dc:title="T" photoshop:City="c"`))
	at := strings.Index(p, `T"`)
	before, after := p[:at], p[at:]
	be, le := binary.BigEndian, binary.LittleEndian
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	for name, c := range map[string]struct {
		b     []byte
		title bool
	}{
		"UTF-8, a byte":              {[]byte(before + "\xe5" + after), false},
		"UTF-8, a byte cut short":    {[]byte(before + "\xc3" + after), false},
		"UTF-8, a surrogate":         {[]byte(before + "\xed\xa0\x80" + after), false},
		"UTF-8, U+FDD0 written":      {[]byte(before + "\ufdd0" + after), false},
		"UTF-8, U+FDD0 referred to":  {[]byte(before + "&#xFDD0;" + after), false},
		"UTF-8, U+FFFD written":      {[]byte(before + "\ufffd" + after), true},
		"UTF-8, after the RDF":       {[]byte(p + "\xff\xfe\x80"), true},
		"UTF-16, a surrogate alone":  {cat(in(before, 2, be, true), []byte{0xd8, 0}, in(after, 2, be, false)), false},
		"UTF-16, a low one first":    {cat(in(before, 2, le, true), []byte{0, 0xdc}, in(after, 2, le, false)), false},
		"UTF-16, two high ones":      {cat(in(before, 2, be, true), []byte{0xd8, 0, 0xd8, 0}, in(after, 2, be, false)), false},
		"UTF-16, a surrogate last":   {cat(in(p, 2, be, true), []byte{0xd8, 0}), true},
		"UTF-16, of an odd length":   {cat(in(p, 2, be, true), []byte{0}), true},
		"UTF-32, past Unicode":       {cat(in(before, 4, be, true), []byte{0, 0x11, 0, 0}, in(after, 4, be, false)), false},
		"UTF-32, past 31 bits":       {cat(in(before, 4, le, true), []byte{0, 0, 0, 0x80}, in(after, 4, le, false)), false},
		"UTF-32, a surrogate":        {cat(in(before, 4, be, true), []byte{0, 0, 0xd8, 0}, in(after, 4, be, false)), false},
		"UTF-32, of a ragged length": {cat(in(p, 4, be, true), []byte{0, 0}), true},
	} {
		m, err := Read(c.b)
		if err != nil || m.City != "c" || (len(m.Title) == 1) != c.title {
			t.Errorf("%s: %+v, %v", name, m, err)
		}
	}
	// In markup, the packet is not XML.
	if m, err := Read([]byte(strings.Replace(p, "rdf:Description", "rdf:Desc\xffription", 1))); err == nil {
		t.Errorf("in a name: %+v", m)
	}
	// In an item, the item alone.
	m := read(t, packet(`><dc:subject><rdf:Bag><rdf:li>a</rdf:li><rdf:li>b`+"\xe5"+`</rdf:li><rdf:li>c</rdf:li></rdf:Bag></dc:subject>`))
	if !reflect.DeepEqual(m.Subject, []string{"a", "c"}) {
		t.Errorf("%q", m.Subject)
	}
}

func TestWhatXMLCannotHold(t *testing.T) {
	// Made as the caption step would make it, rather than costing the
	// packet: VT and FF a line feed, the rest nothing.
	for _, c := range []struct{ desc, want string }{
		{`dc:title="a&#xB;b"`, "a\nb"},
		{`dc:title="a&#11;b"`, "a\nb"},
		{`dc:title="a&#xc;b"`, "a\nb"},
		{`dc:title="a` + "\v" + `b"`, "a\nb"},
		{"><dc:title>a\vb\fc</dc:title>", "a\nb\nc"},
		{`><dc:title>a&#xB;b</dc:title>`, "a\nb"},
		{`dc:title="a&#x1;b"`, "ab"},
		{`dc:title="a&#0;b"`, "ab"},
		{`dc:title="a&#x0000;b"`, "ab"},
		{`dc:title="a&#xFFFE;b&#xffff;c"`, "abc"},
		{`dc:title="a&#xD800;b"`, "ab"},
		{`dc:title="a&#x110000;b"`, "ab"},
		{`dc:title="a&#x100000000;b"`, "ab"},
		{`dc:title="a&#99999999999999999999;b"`, "ab"},
		{`dc:title="a` + "\x01\x1f\ufffe\uffff" + `b"`, "ab"},
		// What XML holds is left as it is: as itself, or a reference.
		{`dc:title="a&#x9;b&#xA;c&#xD;d&#x20;e&#xFFFD;f&#x10FFFF;g"`, "a\tb\nc\rd e\ufffdf\U0010ffffg"},
		{`dc:title="a&amp;#xB;b"`, "a&#xB;b"},
		{`dc:title="a&#xB b"`, ""},
		{`dc:title="a&#XB;b"`, ""},
		{`dc:title="a&1;b"`, ""},
		{`dc:title="a&Z11;b"`, ""},
		{`dc:title="a&#1A;b"`, ""},
		{`dc:title="a&#1a;b"`, ""},
		{`dc:title="a&#4294967361;b"`, "ab"},
		{`dc:title="a&#x100000041;b"`, "ab"},
		{`dc:title="a&#x-1;b"`, ""},
		{`dc:title="a&#;b"`, ""},
		// Within CDATA, a reference is made so too: legal does not know
		// where in the XML it is.
		{`><dc:title><![CDATA[a&#xB;b]]></dc:title>`, "a\nb"},
		{`><dc:title><![CDATA[a&#x41;b]]></dc:title>`, "a&#x41;b"},
		// Nor does one dropped join what is either side of it.
		{`><!-- a-&#x1;-b --><dc:title>t</dc:title>`, "t"},
		{`><!-- -&#x1;-> <dc:title>hidden</dc:title> --><dc:title>t</dc:title>`, "t"},
		{"><!-- a-\x01-b --><dc:title>t</dc:title>", "t"},
		{`><dc:title><![CDATA[a]]&#x1;>b]]></dc:title>`, "a]] >b"},
		{`><dc:title><![CDATA[a]&#x1;]>b]]></dc:title>`, "a] ]>b"},
		{`><?pi ?&#x1;> <dc:title>hidden</dc:title> ?><dc:title>t</dc:title>`, "t"},
		{`dc:title="a-&#x1;b"`, "a-b"},
		// Only where it would join into "--", "->", "]]", "]>" or "?>".
		{`dc:title="1?&#x1;-2"`, "1?-2"},
		{`dc:title="a]&#x1;-b"`, "a]-b"},
		{`dc:title="a-&#x1;]b"`, "a-]b"},
		{`dc:title="a?&#x1;?b"`, "a??b"},
		{`dc:title="a-&#x1;-b"`, "a- -b"},
		{`dc:title="a]&#x1;]b"`, "a] ]b"},
		// "&gt;" is not a ">" to join with.
		{`dc:title="a]&#x1;&gt;b"`, "a]>b"},
		{`dc:title="a-&#x1;&gt;b"`, "a->b"},
		// Nor ends a comment early, so that what it hides is read: "-- >"
		// is not allowed in one, and the packet is refused.
		{`><!-- --&#x1;> <dc:title>hidden</dc:title> --><dc:title>t</dc:title>`, ""},
		{`><!-- a -&#x1;> <dc:title>hidden</dc:title> --><dc:title>t</dc:title>`, "t"},
		{`dc:title="a&#x1;-b"`, "a-b"},
		// Nor in a comment, where CDATA does not begin.
		{`><!-- <![CDATA[ --><dc:title>a&#xB;b</dc:title>`, "a\nb"},
		{"><dc:title><![CDATA[a\vb\x01c]]></dc:title>", "a\nbc"},
		{`><dc:title><![CDATA[x]]>a&#xB;b</dc:title>`, "xa\nb"},
		// Nor in a comment or an instruction, which are not read.
		{"><!-- &#xB; \x01 --><?pi &#xB; \x01?><dc:title>t</dc:title>", "t"},
	} {
		m, err := Read(packet(c.desc))
		got := ""
		if err == nil && len(m.Title) == 1 {
			got = m.Title[0].Text
		}
		if got != c.want {
			t.Errorf("%q: %q, %v", c.desc, got, err)
		}
	}
	// Keywords and the rest as well, not only the field with one.
	m := read(t, packet(`dc:title="a&#xB;b" photoshop:City="c"`, `><dc:subject><rdf:Bag><rdf:li>k&#x1;</rdf:li></rdf:Bag></dc:subject>`))
	if m.City != "c" || !reflect.DeepEqual(m.Subject, []string{"k"}) {
		t.Errorf("%+v", m)
	}
}

func TestBlank(t *testing.T) {
	for packet, want := range map[string]bool{
		"":                             true,
		" \t\r\n\x00\x01":              true,
		"\xef\xbb\xbf  ":               true,
		"\xff\xfe \x00 \x00":           true,
		"\xc2\xa0":                     true,
		"\x00   ":                      true,
		" \x00  ":                      true,
		"\x00\x00\x00  ":               true,
		"<x/>":                         false,
		"\xff":                         false,
		strings.Repeat(" ", MaxSize+1): false,
	} {
		if got := Blank([]byte(packet)); got != want {
			t.Errorf("%.20q: %v", packet, got)
		}
		// ReadCopies passes over the same: beside another, it costs nothing.
		if m, err := ReadCopies([][]byte{[]byte(packet)}); want && (m != nil || err != nil) {
			t.Errorf("%.20q read: %v, %v", packet, m, err)
		}
	}
}

func TestLanguageOfTheRDF(t *testing.T) {
	p := head + `<rdf:Description ` + decls + ` dc:title="T"/>` + tail
	for name, q := range map[string]string{
		"of the RDF":      strings.Replace(p, `<rdf:RDF `, `<rdf:RDF xml:lang="da" `, 1),
		"of the xmpmeta":  strings.Replace(p, `<x:xmpmeta `, `<x:xmpmeta xml:lang="da" `, 1),
		"of one before":   strings.Replace(p, `<x:xmpmeta `, `<a xml:lang="sv"/><x:xmpmeta xml:lang="da" `, 1),
		"of one ended":    `<a xml:lang="da"><b xml:lang="sv"></b>` + strings.Replace(p, `<?xpacket end="w"?>`, ``, 1) + `</a>`,
		"of an outer one": `<a xml:lang="da"><b>` + strings.Replace(p, `<?xpacket end="w"?>`, ``, 1) + `</b></a>`,
	} {
		if m := read(t, []byte(q)); !reflect.DeepEqual(m.Title, []LangText{{"da", "T"}}) {
			t.Errorf("%s: %q", name, m.Title)
		}
	}
	// A text in a language of a byte not of the encoding, not known, is
	// not read: not as the default's, which an Alt has already.
	m := read(t, packet(`><dc:title><rdf:Alt><rdf:li xml:lang="x-default">Hello</rdf:li><rdf:li xml:lang="d`+"\xff"+`e">Hallo</rdf:li></rdf:Alt></dc:title>`))
	if !reflect.DeepEqual(m.Title, []LangText{{"x-default", "Hello"}}) {
		t.Errorf("broken: %q", m.Title)
	}
	// What is of a language not stored is read in it.
	m = read(t, packet(`xml:lang="d`+"\xff"+`e" photoshop:Headline="H" photoshop:City="C" xmp:Rating="3" exif:GPSLatitude="30N" exif:GPSLongitude="40W" photoshop:DateCreated="2023"`,
		`xml:lang="d`+"\xff"+`e"><dc:subject><rdf:Bag><rdf:li>k</rdf:li></rdf:Bag></dc:subject>`))
	if m.Headline != "H" || m.City != "C" || m.Rating == nil || m.Place == nil || m.DateCreated == nil || !reflect.DeepEqual(m.Subject, []string{"k"}) {
		t.Errorf("of a language not stored: %+v", m)
	}
	// A copy of nothing in it is as if not given.
	m = read(t, packet(`dc:title="T"`, `><dc:title xml:lang="d`+"\xff"+`e"> </dc:title>`, `><dc:title><rdf:Alt><rdf:li xml:lang="d`+"\xff"+`e"></rdf:li></rdf:Alt></dc:title>`))
	if !reflect.DeepEqual(m.Title, []LangText{{"", "T"}}) {
		t.Errorf("of nothing in it: %q", m.Title)
	}
	// An item of nothing in it, beside one of text, is as if not given.
	m = read(t, packet(`><dc:title><rdf:Alt><rdf:li xml:lang="x-default">T</rdf:li><rdf:li xml:lang="d`+"\xff"+`e"> </rdf:li></rdf:Alt></dc:title>`, `dc:title="T"`))
	if !reflect.DeepEqual(m.Title, []LangText{{"x-default", "T"}}) {
		t.Errorf("an item of nothing in it: %q", m.Title)
	}
	// Keywords alike but for an item in it: alike, their languages not
	// stored.
	m = read(t, packet(`><dc:subject><rdf:Bag><rdf:li xml:lang="d`+"\xff"+`e">k</rdf:li></rdf:Bag></dc:subject>`, `><dc:subject><rdf:Bag><rdf:li>k</rdf:li></rdf:Bag></dc:subject>`))
	if !reflect.DeepEqual(m.Subject, []string{"k"}) {
		t.Errorf("keywords in it: %q", m.Subject)
	}
	for _, desc := range []string{
		`xml:lang="d` + "\xff" + `e" dc:title="T"`,
		`><dc:title xml:lang="d` + "\xff" + `e">T</dc:title>`,
		`><dc:title><rdf:Alt xml:lang="d` + "\xff" + `e"><rdf:li>T</rdf:li></rdf:Alt></dc:title>`,
	} {
		if m := read(t, packet(desc)); m.Title != nil {
			t.Errorf("%q: %q", desc, m.Title)
		}
	}
}

func TestCarriageReturns(t *testing.T) {
	// As itself, XML makes it a line feed; as a reference, it is kept.
	m := read(t, packet(`dc:title="a&#xD;b"`, "><dc:subject><rdf:Bag><rdf:li>a\r\nb</rdf:li><rdf:li>a&#13;&#10;b</rdf:li></rdf:Bag></dc:subject>"))
	if !reflect.DeepEqual(m.Title, []LangText{{"", "a\rb"}}) || !reflect.DeepEqual(m.Subject, []string{"a\nb", "a\r\nb"}) {
		t.Errorf("%q, %q", m.Title, m.Subject)
	}
}

func TestReadOnce(t *testing.T) {
	// Text of many "&#", with no ";" after them or one at the very end,
	// is read once: in its length, not its square.
	for _, junk := range []string{"&#", "&#1", "&#x", "&#xA"} {
		body := strings.Repeat(junk, (MaxSize-2048)/len(junk))
		p := packet(`><dc:title>T</dc:title><!-- ` + body + `; -->`)
		start := time.Now()
		if _, err := Read(p); err != nil {
			t.Fatalf("%q: %v", junk, err)
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("%q: %v", junk, d)
		}
	}
}

func TestReadCopies(t *testing.T) {
	a := packet(`dc:title="T"`)
	if m, err := ReadCopies(nil); m != nil || err != nil {
		t.Errorf("none: %+v, %v", m, err)
	}
	if m, err := ReadCopies([][]byte{a}); err != nil || len(m.Title) != 1 {
		t.Errorf("one: %+v, %v", m, err)
	}
	place := `exif:GPSLatitude="30,15N" exif:GPSLongitude="40,30W"`
	// Each packet's properties are copies of the others', as in one packet:
	// what ReadCopies gives is what Read gives of one packet of them all.
	for _, c := range [][2]string{
		{`dc:title="T"`, `><dc:title><rdf:Alt><rdf:li xml:lang="x-default"> T </rdf:li></rdf:Alt></dc:title>`},
		{`dc:title="T"`, `dc:title="U"`},
		{`dc:title="T" ` + place, `dc:title="U"`},
		{place + ` exif:GPSStatus="V"`, place},
		{place, `exif:GPSStatus=""`},
		{place, `exif:GPSLatitudeRef=""`},
		{place + ` exif:GPSAltitude="1"`, `exif:GPSAltitudeRef=""`},
		{place, `exif:GPSStatus="A"`},
		{`dc:title="T"`, `dc:title="T` + "\xe5" + `"`},
		{`dc:title="T"`, `photoshop:History="not read"`},
		{`dc:title="T"`, `dc:title="" photoshop:City=" "`},
		{`photoshop:DateCreated="2023-05-01T10:00:00Z"`, `photoshop:DateCreated="2023-05-01T10:00:00+00:00"`},
		{`><dc:subject><rdf:Bag><rdf:li>k</rdf:li><rdf:li>k</rdf:li></rdf:Bag></dc:subject>`, `><dc:subject><rdf:Seq><rdf:li>k</rdf:li></rdf:Seq></dc:subject>`},
	} {
		for _, two := range [][2]string{c, {c[1], c[0]}} {
			got, err := ReadCopies([][]byte{packet(two[0]), packet(two[1])})
			want := read(t, packet(two[0], two[1]))
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%q: %+v, %v; one packet: %+v", two, got, err, want)
			}
		}
	}
	// A packet of nothing is none: White_Space, NULs, a byte-order mark.
	for _, none := range [][]byte{{}, []byte(" \n\x00"), {0xef, 0xbb, 0xbf}, []byte("\xef\xbb\xbf  \n"), {0xff, 0xfe, ' ', 0, ' ', 0}} {
		if m, err := ReadCopies([][]byte{none, a}); err != nil || len(m.Title) != 1 {
			t.Errorf("%q: %+v, %v", none, m, err)
		}
		if m, err := ReadCopies([][]byte{none}); m != nil || err != nil {
			t.Errorf("%q alone: %+v, %v", none, m, err)
		}
	}
	// Each packet is as deep as it is, not as deep as those before it.
	deep := []byte(head + strings.Repeat("<a>", maxDepth-2) + strings.Repeat("</a>", maxDepth-2) + `<rdf:Description ` + decls + ` dc:title="T"/>` + tail)
	if m, err := ReadCopies([][]byte{deep, deep}); err != nil || len(m.Title) != 1 {
		t.Errorf("deep twice: %+v, %v", m, err)
	}
	// Larger than MaxSize, though of spaces: refused, as Read refuses it.
	if m, err := ReadCopies([][]byte{a, bytes.Repeat([]byte(" "), MaxSize+1)}); err == nil {
		t.Errorf("past MaxSize: %+v", m)
	}
	// Of controls alone, which legal drops, as of NULs: none.
	for _, none := range [][]byte{[]byte("\x01\x02"), []byte("\x00\x00"), []byte(" &#x1; ")} {
		if m, err := ReadCopies([][]byte{a, none}); err != nil || len(m.Title) != 1 {
			t.Errorf("%q: %+v, %v", none, m, err)
		}
	}
	// One refused refuses them all: what it gives is not known.
	if m, err := ReadCopies([][]byte{a, []byte("junk")}); err == nil {
		t.Errorf("one refused: %+v", m)
	}
}

func TestCommentNotEndedEarly(t *testing.T) {
	// A control dropped from "--&#x1;>" in a comment does not make "-->",
	// ending it where its writer did not, and reading what it hides.
	for _, c := range []string{"--&#x1;>", "-&#x1;->", "-\x01->", "--\x01>"} {
		m, err := Read(packet(`><!-- ` + c + ` <photoshop:City>hidden</photoshop:City> -->`))
		if err == nil && m.City != "" {
			t.Errorf("%q: %q", c, m.City)
		}
	}
}

func TestAfterTheRDF(t *testing.T) {
	// What follows the RDF is not read, broken or not.
	p := string(packet(`dc:title="T"`))
	p = strings.Replace(p, "</x:xmpmeta>", "</x:xmpmeta><broken", 1)
	if m := read(t, []byte(p)); len(m.Title) != 1 {
		t.Errorf("%+v", m)
	}
	// Nor a second RDF.
	q := head + `<rdf:Description rdf:about="" ` + decls + ` dc:title="first"/></rdf:RDF>` +
		`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about="" ` +
		decls + ` dc:title="second"/>` + tail
	if m := read(t, []byte(q)); len(m.Title) != 1 || m.Title[0].Text != "first" {
		t.Errorf("%+v", m)
	}
	// An RDF with no x:xmpmeta about it, as a sidecar may have.
	r := `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description ` + decls + ` dc:title="bare"/></rdf:RDF>`
	if m := read(t, []byte(r)); len(m.Title) != 1 || m.Title[0].Text != "bare" {
		t.Errorf("%+v", m)
	}
}

func TestProperties(t *testing.T) {
	alt := func(lis string) string { return `><dc:title><rdf:Alt>` + lis + `</rdf:Alt></dc:title>` }
	for _, c := range []struct {
		name  string
		descs []string
		title []LangText
	}{
		{"as an attribute", []string{`dc:title="T"`}, []LangText{{"", "T"}}},
		{"of text", []string{`><dc:title>T</dc:title>`}, []LangText{{"", "T"}}},
		{"of text, in a language", []string{`><dc:title xml:lang="da">T</dc:title>`}, []LangText{{"da", "T"}}},
		{"in two, alike", []string{`dc:title="T"`, `dc:title="T"`}, []LangText{{"", "T"}}},
		{"in two, unalike", []string{`dc:title="T"`, `dc:title="U"`}, nil},
		{"in two, alike as read", []string{`dc:title="T"`, `><dc:title> T </dc:title>`}, []LangText{{"", "T"}}},
		{"as text and as an Alt's default, alike", []string{`dc:title="T"`, alt(`<rdf:li xml:lang="x-default">T</rdf:li>`)}, []LangText{{"", "T"}}},
		{"in two Alts, of languages in two cases", []string{alt(`<rdf:li xml:lang="da">T</rdf:li>`), alt(`<rdf:li xml:lang="DA">T</rdf:li>`)}, []LangText{{"da", "T"}}},
		{"in two Alts, of two languages", []string{alt(`<rdf:li xml:lang="da">T</rdf:li>`), alt(`<rdf:li xml:lang="sv">T</rdf:li>`)}, nil},
		{"in two Alts, one longer", []string{alt(`<rdf:li>T</rdf:li>`), alt(`<rdf:li>T</rdf:li><rdf:li xml:lang="da">U</rdf:li>`)}, nil},
		{"text and a structure", []string{`dc:title="T"`, `><dc:title rdf:parseType="Resource"/>`}, nil},
		// A language inherits, as XML has it.
		{"a language of the property", []string{`><dc:title xml:lang="da"><rdf:Alt><rdf:li>T</rdf:li></rdf:Alt></dc:title>`}, []LangText{{"da", "T"}}},
		{"a language of the Alt", []string{`><dc:title><rdf:Alt xml:lang="da"><rdf:li>T</rdf:li><rdf:li xml:lang="sv">U</rdf:li></rdf:Alt></dc:title>`}, []LangText{{"da", "T"}, {"sv", "U"}}},
		{"a language of the Description", []string{`xml:lang="da"><dc:title>T</dc:title>`}, []LangText{{"da", "T"}}},
		{"a language of the Description's attribute", []string{`xml:lang="da" dc:title="T"`}, []LangText{{"da", "T"}}},
		{"in two Alts, alike as read", []string{alt(`<rdf:li> T</rdf:li>`), alt(`<rdf:li>T </rdf:li>`)}, []LangText{{"", "T"}}},
		{"as an attribute and an element, alike", []string{`dc:title="T"`, `><dc:title>T</dc:title>`}, []LangText{{"", "T"}}},
		{"in an Alt", []string{alt(`<rdf:li xml:lang="x-default">T</rdf:li>`)}, []LangText{{"x-default", "T"}}},
		{"in an Alt, with space", []string{"><dc:title>\n  <rdf:Alt>\n <rdf:li>T</rdf:li>\n </rdf:Alt>\n</dc:title>"}, []LangText{{"", "T"}}},
		{"in a Bag", []string{`><dc:title><rdf:Bag><rdf:li>T</rdf:li></rdf:Bag></dc:title>`}, []LangText{{"", "T"}}},
		{"an empty Alt", []string{alt(``)}, nil},
		{"an empty item", []string{alt(`<rdf:li xml:lang="x-default"> </rdf:li><rdf:li xml:lang="da">T</rdf:li>`)}, []LangText{{"da", "T"}}},
		{"an item of a structure", []string{alt(`<rdf:li><rdf:Description><rdf:value>U</rdf:value></rdf:Description></rdf:li><rdf:li>T</rdf:li>`)}, []LangText{{"", "T"}}},
		{"an item of a resource", []string{alt(`<rdf:li rdf:parseType="Resource">U</rdf:li><rdf:li>T</rdf:li>`)}, []LangText{{"", "T"}}},
		{"an item of qualifiers", []string{alt(`<rdf:li xmp:q="1">U</rdf:li><rdf:li>T</rdf:li>`)}, []LangText{{"", "T"}}},
		{"an item of text and elements", []string{alt(`<rdf:li>U<dc:x/>V</rdf:li><rdf:li>T</rdf:li>`)}, []LangText{{"", "T"}}},
		{"declaring a namespace", []string{`><dc:title xmlns:z="urn:z">T</dc:title>`}, []LangText{{"", "T"}}},
		{"an item declaring a namespace", []string{alt(`<rdf:li xmlns:z="urn:z">T</rdf:li>`)}, []LangText{{"", "T"}}},
		{"an Alt with something else in it", []string{alt(`<rdf:li>T</rdf:li><dc:x>U</dc:x>`)}, nil},
		{"an Alt with text in it", []string{alt(`<rdf:li>T</rdf:li>U`)}, nil},
		{"an Alt with attributes", []string{`><dc:title><rdf:Alt rdf:about="x"><rdf:li>T</rdf:li></rdf:Alt></dc:title>`}, nil},
		{"an Alt declaring a namespace", []string{`><dc:title><rdf:Alt xmlns:z="urn:z"><rdf:li>T</rdf:li></rdf:Alt></dc:title>`}, []LangText{{"", "T"}}},
		{"two Alts", []string{`><dc:title><rdf:Alt><rdf:li>T</rdf:li></rdf:Alt><rdf:Alt><rdf:li>U</rdf:li></rdf:Alt></dc:title>`}, nil},
		{"an Alt and text", []string{`><dc:title>U<rdf:Alt><rdf:li>T</rdf:li></rdf:Alt></dc:title>`}, nil},
		{"a structure", []string{`><dc:title rdf:parseType="Resource"><rdf:value>T</rdf:value></dc:title>`}, nil},
		{"a resource", []string{`><dc:title rdf:resource="urn:t"/>`}, nil},
		{"a Description", []string{`><dc:title><rdf:Description><rdf:value>T</rdf:value></rdf:Description></dc:title>`}, nil},
		{"of another namespace", []string{`><dc:title xmlns:dc="urn:other">T</dc:title>`}, nil},
		{"of a prefix not declared", []string{`><dcx:title>T</dcx:title>`}, nil},
		{"in a typed node", []string{`><dc:x><dc:title>U</dc:title></dc:x><dc:title>T</dc:title>`}, []LangText{{"", "T"}}},
		{"after a comment", []string{`><!-- c --><dc:title>T<!-- c --></dc:title>`}, []LangText{{"", "T"}}},
		{"with a line end", []string{"><dc:title>a\r\nb\rc</dc:title>"}, []LangText{{"", "a\nb\nc"}}},
		{"in CDATA", []string{`><dc:title><![CDATA[<T>]]></dc:title>`}, []LangText{{"", "<T>"}}},
	} {
		m := read(t, packet(c.descs...))
		if !reflect.DeepEqual(m.Title, c.title) {
			t.Errorf("%s: %q", c.name, m.Title)
		}
	}
	// A typed node in the RDF, which XMP does not write, is passed over.
	p := head + `<dc:Thing xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>U</dc:title></dc:Thing>` +
		`<rdf:Description ` + decls + ` dc:title="T"/>` + tail
	if m := read(t, []byte(p)); len(m.Title) != 1 || m.Title[0].Text != "T" {
		t.Errorf("typed node: %q", m.Title)
	}
}

func TestSimpleTwice(t *testing.T) {
	for _, c := range []struct {
		descs []string
		want  string
	}{
		{[]string{`photoshop:City=""`, `photoshop:City="c"`}, "c"},
		{[]string{`photoshop:City="c"`, `><photoshop:City> </photoshop:City>`}, "c"},
		{[]string{`photoshop:City="c"`, `><photoshop:City rdf:parseType="Resource"/>`}, ""},
		{[]string{`photoshop:City="c"`, `photoshop:City="c"`}, "c"},
		{[]string{`photoshop:City="c"`, `><photoshop:City> c </photoshop:City>`}, "c"},
		{[]string{`photoshop:City="c"`, `photoshop:City="d"`}, ""},
		{[]string{`photoshop:City="c"`, `><photoshop:City><rdf:Bag><rdf:li>c</rdf:li></rdf:Bag></photoshop:City>`}, ""},
	} {
		if got := read(t, packet(c.descs...)).City; got != c.want {
			t.Errorf("%q: %q", c.descs, got)
		}
	}
}

func TestListTwice(t *testing.T) {
	bag := func(lis string) string { return `><dc:subject><rdf:Bag>` + lis + `</rdf:Bag></dc:subject>` }
	seq := func(lis string) string { return `><dc:subject><rdf:Seq>` + lis + `</rdf:Seq></dc:subject>` }
	for _, c := range []struct {
		name  string
		descs []string
		want  []string
	}{
		{"Bags in two orders", []string{bag(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`), bag(`<rdf:li>b</rdf:li><rdf:li>a</rdf:li>`)}, []string{"a", "b"}},
		// Sets: of one twice and of it once, alike.
		{"Bags of one twice and once", []string{bag(`<rdf:li>a</rdf:li><rdf:li>a</rdf:li>`), bag(`<rdf:li>a</rdf:li>`)}, []string{"a", "a"}},
		// An item not read is a difference, however the copy was written.
		{"a Bag of one not read, and one", []string{bag(`<rdf:li>b` + "\xe5" + `</rdf:li>`), bag(`<rdf:li>b</rdf:li>`)}, nil},
		{"a Bag of one read and one not, and one", []string{bag(`<rdf:li>a</rdf:li><rdf:li>b` + "\xe5" + `</rdf:li>`), bag(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`)}, nil},
		{"one not read first, else alike", []string{bag(`<rdf:li>a</rdf:li><rdf:li>x` + "\xe5" + `</rdf:li>`), bag(`<rdf:li>a</rdf:li>`)}, nil},
		{"one not read second, else alike", []string{bag(`<rdf:li>a</rdf:li>`), bag(`<rdf:li>a</rdf:li><rdf:li rdf:parseType="Resource"/>`)}, nil},
		{"one, and a Bag of a structure", []string{bag(`<rdf:li>a</rdf:li>`), bag(`<rdf:li rdf:parseType="Resource"/>`)}, nil},
		// Alone, an item not read is left out, and not the rest.
		{"alone, of one not read", []string{bag(`<rdf:li>a</rdf:li><rdf:li>b` + "\xe5" + `</rdf:li>`)}, []string{"a"}},
		{"a Bag and a Seq in two orders", []string{bag(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`), seq(`<rdf:li>b</rdf:li><rdf:li>a</rdf:li>`)}, []string{"a", "b"}},
		{"a Seq and a Bag in two orders", []string{seq(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`), bag(`<rdf:li>b</rdf:li><rdf:li>a</rdf:li>`)}, []string{"a", "b"}},
		{"Bags of one text in two languages", []string{bag(`<rdf:li xml:lang="da">a</rdf:li><rdf:li xml:lang="sv">a</rdf:li>`), bag(`<rdf:li xml:lang="sv">a</rdf:li><rdf:li xml:lang="da">a</rdf:li>`)}, []string{"a", "a"}},
		// As stored, a set: of any order (decided with the user).
		{"Seqs in two orders", []string{seq(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`), seq(`<rdf:li>b</rdf:li><rdf:li>a</rdf:li>`)}, []string{"a", "b"}},
		{"three in orders, a Bag last", []string{seq(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`), seq(`<rdf:li>b</rdf:li><rdf:li>a</rdf:li>`), bag(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`)}, []string{"a", "b"}},
		{"three in orders, a Bag first", []string{bag(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`), seq(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`), seq(`<rdf:li>b</rdf:li><rdf:li>a</rdf:li>`)}, []string{"a", "b"}},
		// Keywords' languages are not stored, and so are no difference.
		{"in two languages inherited", []string{`xml:lang="en"` + bag(`<rdf:li>a</rdf:li>`), bag(`<rdf:li>a</rdf:li>`)}, []string{"a"}},
		{"in two languages of their own", []string{bag(`<rdf:li xml:lang="en">a</rdf:li>`), bag(`<rdf:li xml:lang="da">a</rdf:li>`)}, []string{"a"}},
		{"unalike in a third", []string{bag(`<rdf:li>a</rdf:li>`), bag(`<rdf:li>a</rdf:li>`), bag(`<rdf:li>b</rdf:li>`)}, nil},
		{"one not read, in a third", []string{bag(`<rdf:li>a</rdf:li>`), bag(`<rdf:li>a</rdf:li>`), `><dc:subject rdf:resource="urn:x"/>`}, nil},
		{"Seqs in one order", []string{seq(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`), seq(`<rdf:li>a</rdf:li><rdf:li>b</rdf:li>`)}, []string{"a", "b"}},
		{"an empty Bag and one", []string{bag(``), bag(`<rdf:li>a</rdf:li>`)}, []string{"a"}},
		{"a Bag of blanks and one", []string{bag(`<rdf:li> </rdf:li>`), bag(`<rdf:li>a</rdf:li>`)}, []string{"a"}},
		{"empty text and a Bag", []string{`dc:subject=""`, bag(`<rdf:li>a</rdf:li>`)}, []string{"a"}},
		{"a broken Bag and one", []string{bag(`<rdf:li>a</rdf:li><dc:x/>`), bag(`<rdf:li>a</rdf:li>`)}, nil},
		{"a broken Bag and an empty one", []string{bag(`<rdf:li>a</rdf:li><dc:x/>`), bag(``)}, nil},
	} {
		if m := read(t, packet(c.descs...)); !reflect.DeepEqual(m.Subject, c.want) {
			t.Errorf("%s: %q", c.name, m.Subject)
		}
	}
	// Alts are ordered: their first item is the default where none is said.
	alt := func(lis string) string { return `><dc:title><rdf:Alt>` + lis + `</rdf:Alt></dc:title>` }
	m := read(t, packet(alt(`<rdf:li xml:lang="da">a</rdf:li><rdf:li xml:lang="sv">b</rdf:li>`), alt(`<rdf:li xml:lang="sv">b</rdf:li><rdf:li xml:lang="da">a</rdf:li>`)))
	if !reflect.DeepEqual(m.Title, []LangText{{"da", "a"}, {"sv", "b"}}) {
		t.Errorf("Alts in two orders: %q", m.Title)
	}
	// An Alt of an item not read beside text: a difference.
	m = read(t, packet(alt(`<rdf:li xml:lang="x-default">T`+"\xe5"+`</rdf:li>`), `dc:title="U"`))
	if m.Title != nil {
		t.Errorf("an Alt not read, and text: %q", m.Title)
	}
	// Of one text in two languages, in two orders: alike.
	m = read(t, packet(alt(`<rdf:li xml:lang="da">a</rdf:li><rdf:li xml:lang="sv">a</rdf:li>`), alt(`<rdf:li xml:lang="sv">a</rdf:li><rdf:li xml:lang="da">a</rdf:li>`)))
	if !reflect.DeepEqual(m.Title, []LangText{{"da", "a"}, {"sv", "a"}}) {
		t.Errorf("one text in two languages: %q", m.Title)
	}
	// A title's languages are stored, and so are a difference.
	m = read(t, packet(alt(`<rdf:li xml:lang="da">a</rdf:li>`), alt(`<rdf:li xml:lang="sv">a</rdf:li>`)))
	if m.Title != nil {
		t.Errorf("Alts of two languages: %q", m.Title)
	}
	// Creators are a set as stored too.
	m = read(t, packet(`><dc:creator><rdf:Seq><rdf:li>x</rdf:li><rdf:li>y</rdf:li></rdf:Seq></dc:creator>`, `><dc:creator><rdf:Seq><rdf:li>y</rdf:li><rdf:li>x</rdf:li></rdf:Seq></dc:creator>`))
	if !reflect.DeepEqual(m.Creator, []string{"x", "y"}) {
		t.Errorf("creators: %q", m.Creator)
	}
}

func TestTwiceAsStored(t *testing.T) {
	// Copies alike as they would be stored, not as written.
	m := read(t, packet(
		`photoshop:DateCreated="2023-05-01T10:00:00Z" xmp:Rating="4" exif:GPSLatitude="30,15N" exif:GPSLongitude="40.5W" exif:GPSAltitude="100/1" exif:GPSImgDirection="90/1" exif:GPSHPositioningError="5/1"`,
		`photoshop:DateCreated="2023-05-01T10:00:00+00:00" xmp:Rating="4.0" exif:GPSLatitude="30.25N" exif:GPSLongitude="40,30W" exif:GPSAltitude="100" exif:GPSImgDirection="90" exif:GPSHPositioningError="5.0"`,
	))
	if m.DateCreated == nil || m.Rating == nil || *m.Rating != 4 || m.Place == nil || m.Place.Latitude != 30.25 || m.Place.Longitude != -40.5 || m.Place.Altitude == nil || *m.Place.Altitude != 100 ||
		m.Place.Direction == nil || m.Place.Direction.Degrees != 90 || m.Place.Accuracy == nil || *m.Place.Accuracy != 5 {
		t.Errorf("%+v %+v", m, m.Place)
	}
	// Unalike as stored.
	m = read(t, packet(
		`photoshop:DateCreated="2023-05-01T10:00:00Z" xmp:Rating="4" exif:GPSAltitude="100" exif:GPSLatitude="30N" exif:GPSLongitude="40W"`,
		`photoshop:DateCreated="2023-05-01T10:00:00" xmp:Rating="3" exif:GPSAltitude="101"`,
	))
	if m.DateCreated != nil || m.Rating != nil || m.Place == nil || m.Place.Altitude != nil {
		t.Errorf("unalike: %+v %+v", m, m.Place)
	}
	// Of the same instant in two zones: unalike, as the zone is stored.
	m = read(t, packet(`photoshop:DateCreated="2023-05-01T10:00:00Z"`, `photoshop:DateCreated="2023-05-01T12:00:00+02:00"`))
	if m.DateCreated != nil {
		t.Errorf("two zones: %+v", m.DateCreated)
	}
	// Of fractions, or precisions, that differ: unalike, as both are stored.
	for _, two := range [][2]string{{"2023-05-01T12:34:56.1Z", "2023-05-01T12:34:56.2Z"}, {"2023-05-01T12:34Z", "2023-05-01T12:34:00Z"}} {
		m = read(t, packet(`photoshop:DateCreated="`+two[0]+`"`, `photoshop:DateCreated="`+two[1]+`"`))
		if m.DateCreated != nil {
			t.Errorf("%q: %+v", two, m.DateCreated)
		}
	}
	// Of 0 and -0, in either order: unalike, -0 being no rating.
	for _, two := range [][2]string{{"0", "-0"}, {"-0", "0"}} {
		if m := read(t, packet(`xmp:Rating="`+two[0]+`"`, `xmp:Rating="`+two[1]+`"`)); m.Rating != nil {
			t.Errorf("%q: %v", two, *m.Rating)
		}
	}
	// Of degrees with no letter, by their values too, and the hemisphere
	// each would be stored in: of its letter, its sign, or the reference.
	for _, c := range []struct {
		ref, a, b string
		want      *float64
	}{
		{"N", "30.25", "30.250", ptrTo(30.25)},
		{"", "-30.25", "-30.250", ptrTo(-30.25)},
		{"S", "-30.25", "30.25S", ptrTo(-30.25)},
		{"N", "30.25", "30.25N", ptrTo(30.25)},
		{"N", "30.25N", "30.25", ptrTo(30.25)},
		{"S", "30.25", "-30.25", ptrTo(-30.25)},
		// Of 0, in the two hemispheres: unalike, whichever is first.
		{"N", "0N", "-0", nil},
		{"N", "-0", "0N", nil},
		{"", "0N", "0S", nil},
		{"", "0S", "0N", nil},
		{"S", "0", "0N", nil},
	} {
		ref := ""
		if c.ref != "" {
			ref = ` exif:GPSLatitudeRef="` + c.ref + `"`
		}
		m := read(t, packet(`exif:GPSLatitude="`+c.a+`"`+ref+` exif:GPSLongitude="40W"`, `exif:GPSLatitude="`+c.b+`"`))
		switch {
		case c.want == nil && m.Place != nil, c.want != nil && (m.Place == nil || m.Place.Latitude != *c.want):
			t.Errorf("%q, %q, of %q: %+v", c.a, c.b, c.ref, m.Place)
		}
	}
	// Of a rating of -1 written two ways: alike.
	m = read(t, packet(`xmp:Rating="-1"`, `xmp:Rating="-1.0"`))
	if m.Rating == nil || *m.Rating != -1 {
		t.Errorf("rejected: %v", m.Rating)
	}
}

func TestDatesOfAnyOffset(t *testing.T) {
	// Of offsets not of whole hours too, whose zones Go makes anew each
	// time, given once or twice.
	for _, off := range []string{"+05:30", "+05:45", "-03:30", "+09:30", "+02:00", "Z", "+14:00", "-12:00"} {
		d := "2023-05-01T12:34:56" + off
		if m := read(t, packet(`photoshop:DateCreated="`+d+`"`)); m.DateCreated == nil {
			t.Errorf("%s: none", d)
		}
		if m := read(t, packet(`photoshop:DateCreated="`+d+`"`, `photoshop:DateCreated="`+d+`"`)); m.DateCreated == nil {
			t.Errorf("%s, twice: none", d)
		}
		if m, err := ReadCopies([][]byte{packet(`xmp:CreateDate="` + d + `"`), packet(`xmp:CreateDate="` + d + `"`)}); err != nil || m.CreateDate == nil {
			t.Errorf("%s, in two packets: %+v, %v", d, m, err)
		}
	}
}

func TestCopiesReadOnce(t *testing.T) {
	// One large copy and many small ones alike: in their length, not its
	// square.
	k := 100_000
	big := `><dc:subject><rdf:Bag>` + strings.Repeat(`<rdf:li>a</rdf:li>`, k) + `</rdf:Bag></dc:subject>`
	small := strings.Repeat(`<dc:subject>a</dc:subject>`, k)
	start := time.Now()
	m := read(t, packet(big+small))
	if len(m.Subject) != k {
		t.Errorf("%d keywords", len(m.Subject))
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("%v", d)
	}
}

func TestKeywords(t *testing.T) {
	for _, c := range []struct {
		desc string
		want []string
	}{
		{`dc:subject="one"`, []string{"one"}},
		{`dc:subject=" "`, nil},
		{`><dc:subject><rdf:Bag><rdf:li>a</rdf:li><rdf:li></rdf:li><rdf:li> b </rdf:li><rdf:li>a</rdf:li></rdf:Bag></dc:subject>`, []string{"a", "b", "a"}},
		{`><dc:subject><rdf:Seq><rdf:li>a</rdf:li></rdf:Seq></dc:subject>`, []string{"a"}},
	} {
		if m := read(t, packet(c.desc)); !reflect.DeepEqual(m.Subject, c.want) {
			t.Errorf("%s: %q", c.desc, m.Subject)
		}
	}
}

func TestRating(t *testing.T) {
	for r, want := range map[string]*float64{
		"-1": ptrTo(-1), "-1.0": ptrTo(-1), "-01": ptrTo(-1), "-1.5": nil, "--1": nil, "-": nil, "0": ptrTo(0), "5": ptrTo(5), "2.5": ptrTo(2.5), " 3 ": ptrTo(3),
		"6": nil, "-2": nil, "+1": nil, "1e0": nil, "NaN": nil, "Inf": nil, "": nil, "1.": nil, ".5": nil,
	} {
		m := read(t, packet(`xmp:Rating="`+r+`"`))
		if !reflect.DeepEqual(m.Rating, want) {
			t.Errorf("%q: %v", r, m.Rating)
		}
	}
}

func TestDate(t *testing.T) {
	utc := func(y, mo, d, h, mi, s, ns int) time.Time {
		return time.Date(y, time.Month(mo), d, h, mi, s, ns, time.UTC)
	}
	minus := time.FixedZone("", -(5*3600 + 30*60))
	for s, want := range map[string]*when.Time{
		"1987":                              {At: utc(1987, 1, 1, 0, 0, 0, 0), Precision: when.Year},
		"1987-07":                           {At: utc(1987, 7, 1, 0, 0, 0, 0), Precision: when.Month},
		"1987-07-15":                        {At: utc(1987, 7, 15, 0, 0, 0, 0), Precision: when.Day},
		"2024-02-29":                        {At: utc(2024, 2, 29, 0, 0, 0, 0), Precision: when.Day},
		"2023-05-01T12:34":                  {At: utc(2023, 5, 1, 12, 34, 0, 0), Precision: when.Minute},
		"2023-05-01T12:34Z":                 {At: utc(2023, 5, 1, 12, 34, 0, 0), Precision: when.Minute, Zoned: true},
		"2023-05-01T12:34:56Z":              {At: utc(2023, 5, 1, 12, 34, 56, 0), Precision: when.Second, Zoned: true},
		"2023-05-01T12:34:56-05:30":         {At: time.Date(2023, 5, 1, 12, 34, 56, 0, minus), Precision: when.Second, Zoned: true},
		"2023-05-01T12:34-05:30":            {At: time.Date(2023, 5, 1, 12, 34, 0, 0, minus), Precision: when.Minute, Zoned: true},
		"2023-05-01T12:34:56.5":             {At: utc(2023, 5, 1, 12, 34, 56, 5e8), Precision: when.Second},
		"2023-05-01T12:34:56.123456789123Z": {At: utc(2023, 5, 1, 12, 34, 56, 123456789), Precision: when.Second, Zoned: true},
		"0000":                              nil,
		"87":                                nil,
		"1987-7":                            nil,
		"1987-13":                           nil,
		"1987-00":                           nil,
		"2023-02-29":                        nil,
		"2023-05-01T":                       nil,
		"2023-05-01T12":                     nil,
		"2023-05T12:34":                     nil,
		"2023-05-01T24:00":                  nil,
		"2023-05-01T12:60":                  nil,
		"2023-05-01T12:34:60":               nil,
		"2023-05-01T12:34:56.":              nil,
		"2023-05-01T12:34:56.x":             nil,
		"2023-05-01T12:34:56+0200":          nil,
		"2023-05-01T12:34:56+02":            nil,
		"2023-05-01T12:34:56+02.00":         nil,
		"2023-05-01T12:34:56+24:00":         nil,
		"2023-05-01T12:34:56+02:60":         nil,
		"2023-05-01T12:34:56z":              nil,
		"2023-05-01T12:34Z00:00":            nil,
		"2023-05-01T12:34:56Z+02:00":        nil,
		"2023-05-01 12:34:56":               nil,
		"2023:05:01 12:34:56":               nil,
		"2023-05-01T12:34:56:00":            nil,
		"+2023":                             nil,
		"2023-05-01-01":                     nil,
		"":                                  nil,
	} {
		if got := date(s); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v", s, got)
		}
	}
}

func TestPlace(t *testing.T) {
	at := func(more string) string {
		return `exif:GPSLatitude="30,15N" exif:GPSLongitude="40,30W" ` + more
	}
	lat, lon := 30.25, -40.5
	for _, c := range []struct {
		desc string
		want *exif.Place
	}{
		{at(``), &exif.Place{Latitude: lat, Longitude: lon}},
		{at(`exif:GPSStatus="A"`), &exif.Place{Latitude: lat, Longitude: lon}},
		{at(`exif:GPSStatus="V"`), nil},
		{at(`exif:GPSStatus="x"`), nil},
		// Of nothing, given and not readable, as the EXIF reader has it.
		{at(`exif:GPSStatus=""`), nil},
		{`exif:GPSLatitude="0,0N" exif:GPSLongitude="0,0E"`, nil},
		{`exif:GPSLatitude="30,15N"`, nil},
		{`exif:GPSLatitude="30,15E" exif:GPSLongitude="40,30W"`, nil},
		{`exif:GPSLatitude="30.25N" exif:GPSLongitude="40.5W"`, &exif.Place{Latitude: lat, Longitude: lon}},
		{`exif:GPSLatitude="30,15,0S" exif:GPSLongitude="40,30,0.0E"`, &exif.Place{Latitude: -lat, Longitude: -lon}},
		{at(`exif:GPSAltitude="100/1"`), &exif.Place{Latitude: lat, Longitude: lon, Altitude: ptrTo(100)}},
		{at(`exif:GPSAltitude="100" exif:GPSAltitudeRef="0"`), &exif.Place{Latitude: lat, Longitude: lon, Altitude: ptrTo(100)}},
		{at(`exif:GPSAltitude="100.5" exif:GPSAltitudeRef="1"`), &exif.Place{Latitude: lat, Longitude: lon, Altitude: ptrTo(-100.5)}},
		{at(`exif:GPSAltitude="100/1" exif:GPSAltitudeRef="2"`), &exif.Place{Latitude: lat, Longitude: lon, Altitude: ptrTo(100)}},
		{at(`exif:GPSAltitude="100/1" exif:GPSAltitudeRef="3"`), &exif.Place{Latitude: lat, Longitude: lon, Altitude: ptrTo(-100)}},
		{at(`exif:GPSAltitude="100/1" exif:GPSAltitudeRef="4"`), &exif.Place{Latitude: lat, Longitude: lon}},
		{at(`exif:GPSAltitude="100/1" exif:GPSAltitudeRef=""`), &exif.Place{Latitude: lat, Longitude: lon}},
		{at(`exif:GPSImgDirection="45/1" exif:GPSImgDirectionRef=""`), &exif.Place{Latitude: lat, Longitude: lon}},
		{at(`exif:GPSAltitude="100/0"`), &exif.Place{Latitude: lat, Longitude: lon}},
		{at(`exif:GPSAltitude="-100/1"`), &exif.Place{Latitude: lat, Longitude: lon}},
		{at(`exif:GPSImgDirection="45/1"`), &exif.Place{Latitude: lat, Longitude: lon, Direction: &exif.Direction{Degrees: 45}}},
		{at(`exif:GPSImgDirection="360/1" exif:GPSImgDirectionRef="T"`), &exif.Place{Latitude: lat, Longitude: lon, Direction: &exif.Direction{Degrees: 0}}},
		{at(`exif:GPSImgDirection="45/1" exif:GPSImgDirectionRef="M"`), &exif.Place{Latitude: lat, Longitude: lon, Direction: &exif.Direction{Degrees: 45, Magnetic: true}}},
		{at(`exif:GPSImgDirection="45/1" exif:GPSImgDirectionRef="X"`), &exif.Place{Latitude: lat, Longitude: lon}},
		{at(`exif:GPSImgDirection="361/1"`), &exif.Place{Latitude: lat, Longitude: lon}},
		// The hemisphere by a reference of its own, as Apple Photos writes it.
		{`exif:GPSLatitude="30.25" exif:GPSLatitudeRef="N" exif:GPSLongitude="40.5" exif:GPSLongitudeRef="W"`, &exif.Place{Latitude: lat, Longitude: lon}},
		{`exif:GPSLatitude="30,15" exif:GPSLatitudeRef="S" exif:GPSLongitude="40,30,0" exif:GPSLongitudeRef="E"`, &exif.Place{Latitude: -lat, Longitude: -lon}},
		{`exif:GPSLatitude="30,15N" exif:GPSLatitudeRef="N" exif:GPSLongitude="40,30W" exif:GPSLongitudeRef="W"`, &exif.Place{Latitude: lat, Longitude: lon}},
		{`exif:GPSLatitude="30,15N" exif:GPSLatitudeRef="S" exif:GPSLongitude="40,30W"`, nil},
		{`exif:GPSLatitude="30,15N" exif:GPSLatitudeRef="" exif:GPSLongitude="40,30W"`, nil},
		{`exif:GPSLatitude="30.25" exif:GPSLatitudeRef="" exif:GPSLongitude="40,30W"`, nil},
		{`exif:GPSLatitude="30.25" exif:GPSLongitude="40.5" exif:GPSLongitudeRef="W"`, nil},
		{`exif:GPSLatitude="30.25" exif:GPSLatitudeRef="n" exif:GPSLongitude="40.5" exif:GPSLongitudeRef="W"`, nil},
		{`exif:GPSLatitude="30.25" exif:GPSLatitudeRef="E" exif:GPSLongitude="40.5" exif:GPSLongitudeRef="W"`, nil},
		{`exif:GPSLatitude="30.25" exif:GPSLatitudeRef="N" exif:GPSLongitude="40.5" exif:GPSLongitudeRef="N"`, nil},
		{`exif:GPSLatitudeRef="N" exif:GPSLongitude="40.5" exif:GPSLongitudeRef="W"`, nil},
		// A reference of anything but the one letter is none.
		{`exif:GPSLatitude="5" exif:GPSLatitudeRef="1N" exif:GPSLongitude="40.5W"`, nil},
		{`exif:GPSLatitude="30" exif:GPSLatitudeRef=",15N" exif:GPSLongitude="40.5W"`, nil},
		{`exif:GPSLatitude="30.25" exif:GPSLatitudeRef="NN" exif:GPSLongitude="40.5W"`, nil},
		// Of a minus sign, the negative hemisphere.
		{`exif:GPSLatitude="-30.25" exif:GPSLongitude="-40.5"`, &exif.Place{Latitude: -lat, Longitude: lon}},
		{`exif:GPSLatitude="-30,15" exif:GPSLatitudeRef="S" exif:GPSLongitude="40.5" exif:GPSLongitudeRef="W"`, &exif.Place{Latitude: -lat, Longitude: lon}},
		{`exif:GPSLatitude="-30.25" exif:GPSLatitudeRef="N" exif:GPSLongitude="40.5W"`, nil},
		{`exif:GPSLatitude="-30.25S" exif:GPSLongitude="40.5W"`, nil},
		{`exif:GPSLatitude="--30.25" exif:GPSLongitude="40.5W"`, nil},
		{`exif:GPSLatitude="+30.25" exif:GPSLongitude="40.5W"`, nil},
		{at(`exif:GPSHPositioningError="47/10"`), &exif.Place{Latitude: lat, Longitude: lon, Accuracy: ptrTo(4.7)}},
		{at(`exif:GPSHPositioningError="5"`), &exif.Place{Latitude: lat, Longitude: lon, Accuracy: ptrTo(5)}},
		{at(`exif:GPSHPositioningError="x"`), &exif.Place{Latitude: lat, Longitude: lon}},
	} {
		if got := read(t, packet(c.desc)).Place; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v", c.desc, got)
		}
	}
}

func TestStatusTwice(t *testing.T) {
	// Of nothing, beside a copy that can be read, in another
	// rdf:Description: as if not given.
	m := read(t, packet(`exif:GPSLatitude="30,15N" exif:GPSLongitude="40,30W" exif:GPSStatus=""`, `exif:GPSStatus="A"`))
	if m.Place == nil {
		t.Error("none")
	}
	m = read(t, packet(`exif:GPSLatitude="30,15N" exif:GPSLongitude="40,30W" exif:GPSStatus="V"`, `exif:GPSStatus="A"`))
	if m.Place != nil {
		t.Errorf("void and a fix: %+v", m.Place)
	}
}

func TestCoordinate(t *testing.T) {
	for s, want := range map[string]float64{
		"30,15N": 30.25, "30,15.5N": 30 + 15.5/60, "30,15,30N": 30 + 15.0/60 + 30.0/3600,
		"30,15,30.5S": -(30 + 15.0/60 + 30.5/3600), "30.25N": 30.25, "90,0N": 90, "0,0,0N": 0,
	} {
		if got, ok := coordinate(s, 'N', 'S', 90); !ok || got != want {
			t.Errorf("%q: %v, %v", s, got, ok)
		}
	}
	for _, s := range []string{
		"", "N", "30N ", "30,15n", "30,15E", "90,1N", "91N", "30,60N", "30,15,60N", "30.5,15N",
		"30,15.5,10N", "30,15,10,5N", "-30,15N", "30,-15N", "30,,N", ",15N", "30,15", "1e1N", "Inf,0N",
	} {
		if got, ok := coordinate(s, 'N', 'S', 90); ok {
			t.Errorf("%q: %v", s, got)
		}
	}
}

func TestRational(t *testing.T) {
	for s, want := range map[string]float64{"1/2": 0.5, "3": 3, "2.5": 2.5, "0/1": 0} {
		if got, ok := rational(s); !ok || got != want {
			t.Errorf("%q: %v, %v", s, got, ok)
		}
	}
	for _, s := range []string{"", "1/0", "/2", "1/", "-1/2", "1/-2", "1/2/3", "a/b", "1e2", "99999999999999999999/1"} {
		if got, ok := rational(s); ok {
			t.Errorf("%q: %v", s, got)
		}
	}
}

func FuzzRead(f *testing.F) {
	f.Add(packet(`dc:title="T" exif:GPSLatitude="30,15N" exif:GPSLongitude="40,30W" photoshop:DateCreated="2023-05-01T12:34:56Z"`))
	f.Add(packet(`><dc:subject><rdf:Bag><rdf:li>a</rdf:li></rdf:Bag></dc:subject>`))
	f.Add(in(string(packet(`dc:title="T"`)), 2, binary.LittleEndian, true))
	f.Fuzz(func(t *testing.T, p []byte) {
		m, err := Read(p)
		if err != nil {
			return
		}
		for _, k := range m.Subject {
			if k == "" || k != strings.TrimSpace(k) {
				t.Errorf("keyword %q", k)
			}
		}
		if m.Place != nil && (m.Place.Latitude < -90 || m.Place.Latitude > 90 || m.Place.Longitude < -180 || m.Place.Longitude > 180) {
			t.Errorf("place %+v", m.Place)
		}
	})
}

// A title, description or headline given that cannot be read is said to be
// lost: not one that is none, nor one read in part.
func TestLost(t *testing.T) {
	const dc, ps = `xmlns:dc="http://purl.org/dc/elements/1.1/" `, `xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/" `
	for props, want := range map[string]bool{
		dc + `>`:                    false,
		dc + `dc:title="">`:         false,
		dc + `dc:title="a">`:        false,
		dc + "dc:title=\"a\xf8\">":  true,
		dc + "dc:rights=\"a\xf8\">": false,
		dc + `dc:description="a"><dc:description>b</dc:description>`:                            true,
		dc + `dc:description="a"><dc:description>a</dc:description>`:                            false,
		ps + "photoshop:Headline=\"\xf8\">":                                                     true,
		dc + ps + "dc:title=\"a\" photoshop:Headline=\"\xf8\">":                                 false,
		dc + `><dc:title><rdf:Alt><rdf:li></rdf:li></rdf:Alt></dc:title>`:                       false,
		dc + "><dc:title><rdf:Alt><rdf:li>\xf8</rdf:li></rdf:Alt></dc:title>":                   true,
		dc + "><dc:title><rdf:Alt><rdf:li>a</rdf:li><rdf:li>\xf8</rdf:li></rdf:Alt></dc:title>": false,
	} {
		m, err := Read([]byte(`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description ` + props + `</rdf:Description></rdf:RDF>`))
		if err != nil || m.Lost != want {
			t.Errorf("%q: %+v, %v; want lost %v", props, m, err, want)
		}
	}
}
