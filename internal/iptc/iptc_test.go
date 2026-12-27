package iptc

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wisborg/shoebox/internal/when"
)

// ds is a dataset of record r, number n.
func ds(r, n byte, data string) []byte {
	return append([]byte{0x1c, r, n, byte(len(data) >> 8), byte(len(data))}, data...)
}

// app is an application-record dataset.
func app(n byte, data string) []byte { return ds(application, n, data) }

func records(sets ...[]byte) []byte { return bytes.Join(sets, nil) }

var namedUTF8 = ds(envelope, codedCharacterSet, "\x1b%G")

func read(t *testing.T, iim []byte) *Metadata {
	t.Helper()
	m, err := Read(iim)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRead(t *testing.T) {
	m := read(t, records(
		namedUTF8,
		app(0, "\x00\x04"), // Record Version
		app(objectName, "Title"),
		app(headline, "Headline"),
		app(caption, "A caption,\nof two lines"),
		app(keywords, "sea"),
		app(keywords, "sky"),
		app(byline, "One"),
		app(byline, "Two"),
		app(credit, "Credit"),
		app(copyright, "\u00a9 Someone"),
		app(dateCreated, "20230501"),
		app(timeCreated, "123456+0200"),
		app(sublocation, "Harbour"),
		app(city, "Town"),
		app(state, "Region"),
		app(country, "Country"),
		app(countryCode, "XYZ"),
	))
	want := &Metadata{
		ObjectName:  "Title",
		Headline:    "Headline",
		Caption:     "A caption,\nof two lines",
		Keywords:    []string{"sea", "sky"},
		Byline:      []string{"One", "Two"},
		Credit:      "Credit",
		Copyright:   "\u00a9 Someone",
		Created:     &when.Time{At: time.Date(2023, 5, 1, 12, 34, 56, 0, time.FixedZone("", 2*3600)), Precision: when.Second, Zoned: true},
		Sublocation: "Harbour",
		City:        "Town",
		State:       "Region",
		Country:     "Country",
		CountryCode: "XYZ",
		Encoding:    UTF8,
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("\n got %+v\nwant %+v", m, want)
	}
}

func TestEncoding(t *testing.T) {
	for _, c := range []struct {
		name    string
		iim     []byte
		want    Encoding
		caption string
		title   string
	}{
		{"none named, ASCII", records(app(caption, "plain")), Unnamed, "plain", ""},
		{"none named, UTF-8", records(app(caption, "\u00e5")), Unnamed, "\u00e5", ""},
		{"none named, Latin", records(app(caption, "\xe5"), app(objectName, "\xc3\xa9")), Windows1252, "\u00e5", "\u00c3\u00a9"},
		{"none named, Windows's own", records(app(caption, "\x80\x8a\x9f")), Windows1252, "\u20ac\u0160\u0178", ""},
		{"none named, bytes Windows has nothing for", records(app(caption, "a\x81\x8d\x8f\x90\x9db")), Windows1252, "a\ufffd\ufffd\ufffd\ufffd\ufffdb", ""},
		{"none named, after a NUL", records(app(caption, "a\x00\xe5")), Unnamed, "a", ""},
		{"none named, not text", records(app(200, "\xff\xfe"), app(caption, "\u00e5")), Unnamed, "\u00e5", ""},
		{"UTF-8 named, one field not", records(namedUTF8, app(caption, "\xe5"), app(objectName, "ok")), UTF8, "", "ok"},
		{"another named", records(ds(envelope, codedCharacterSet, "\x1b-A"), app(caption, "plain")), NotRead, "", ""},
		{"UTF-8 named twice, alike", records(namedUTF8, namedUTF8, app(caption, "plain")), UTF8, "plain", ""},
		{"named twice, unalike", records(namedUTF8, ds(envelope, codedCharacterSet, "\x1b-A"), app(caption, "plain")), NotRead, "", ""},
		{"UTF-8 named, padded", records(ds(envelope, codedCharacterSet, "\x1b%G "), app(caption, "plain")), NotRead, "", ""},
		{"named as nothing", records(ds(envelope, codedCharacterSet, ""), app(caption, "\xe5")), Windows1252, "\u00e5", ""},
		{"named as nothing, twice", records(ds(envelope, codedCharacterSet, ""), ds(envelope, codedCharacterSet, ""), app(caption, "plain")), Unnamed, "plain", ""},
		{"UTF-8 named, and a NUL", records(ds(envelope, codedCharacterSet, "\x1b%G\x00"), app(caption, "plain")), UTF8, "plain", ""},
		{"named as a NUL", records(ds(envelope, codedCharacterSet, "\x00"), app(caption, "plain")), Unnamed, "plain", ""},
		{"named as nothing, and UTF-8", records(ds(envelope, codedCharacterSet, ""), namedUTF8, app(caption, "plain")), UTF8, "plain", ""},
	} {
		m := read(t, c.iim)
		if m.Encoding != c.want || m.Caption != c.caption || m.ObjectName != c.title {
			t.Errorf("%s: %v, %q, %q", c.name, m.Encoding, m.Caption, m.ObjectName)
		}
	}
}

func TestEachTextJudged(t *testing.T) {
	// Not UTF-8 in any one dataset of text read makes the record
	// Windows-1252.
	for _, n := range []byte{
		objectName, keywords, byline, city, sublocation, state, countryCode,
		country, headline, credit, copyright, caption,
	} {
		m := read(t, records(app(caption+1, "\xe5"), app(n, "\xe5"), app(caption+1, "x")))
		if m.Encoding != Windows1252 {
			t.Errorf("2:%d: %v", n, m.Encoding)
		}
	}
	if m := read(t, records(app(caption+1, "\xe5"))); m.Encoding != Unnamed {
		t.Errorf("a dataset not read: %v", m.Encoding)
	}
}

func TestCutAtTheMost(t *testing.T) {
	long := strings.Repeat("k", 63)
	for _, c := range []struct {
		name    string
		iim     []byte
		want    Encoding
		keyword string
	}{
		// A character cut short at a dataset's most bytes is UTF-8 cut.
		{"of two bytes, cut", records(app(caption, "\u00c5lesund"), app(keywords, long+"\xc3")), Unnamed, long},
		{"of three, cut after two", records(app(caption, "\u00c5"), app(keywords, long[:62]+"\xe2\x82")), Unnamed, long[:62]},
		{"of four, cut after three", records(app(caption, "\u00c5"), app(keywords, long[:61]+"\xf0\x9f\x8c")), Unnamed, long[:61]},
		{"of three, cut after one", records(app(caption, "\u00c5"), app(keywords, long+"\xe2")), Unnamed, long},
		{"cut, UTF-8 named", records(namedUTF8, app(keywords, long+"\xc3")), UTF8, long},
		{"cut, and a NUL after", records(app(caption, "\u00c5"), app(keywords, long+"\xc3\x00")), Unnamed, long},
		// Short of the most, it is Windows-1252's letter.
		{"not at the most", records(app(caption, "\u00c5"), app(keywords, "p\xe5")), Windows1252, "p\u00e5"},
		{"past the most", records(app(caption, "\u00c5"), app(keywords, long+"k\xc3")), Windows1252, long + "k\u00c3"},
		// At the most, not UTF-8 but at the end.
		{"bad within", records(app(caption, "\u00c5"), app(keywords, "\xe5"+long[:62]+"\xc3")), Windows1252, "\u00e5" + long[:62] + "\u00c3"},
		{"bad at the end", records(app(caption, "\u00c5"), app(keywords, long[:62]+"\xc3\x28")), Windows1252, long[:62] + "\u00c3("},
		{"a byte not first", records(app(caption, "\u00c5"), app(keywords, long+"\x80")), Windows1252, long + "\u20ac"},
	} {
		m := read(t, c.iim)
		if m.Encoding != c.want || len(m.Keywords) != 1 || m.Keywords[0] != c.keyword {
			t.Errorf("%s: %v, %q", c.name, m.Encoding, m.Keywords)
		}
		if m.Encoding == Unnamed && m.Caption != "\u00c5lesund" && m.Caption != "\u00c5" {
			t.Errorf("%s: caption %q", c.name, m.Caption)
		}
	}
	// A city's most is 32.
	m := read(t, records(app(caption, "\u00c5"), app(city, strings.Repeat("c", 31)+"\xc3")))
	if m.Encoding != Unnamed || m.City != strings.Repeat("c", 31) {
		t.Errorf("city: %v, %q", m.Encoding, m.City)
	}
}

func TestText(t *testing.T) {
	for name, c := range map[string]struct{ data, want string }{
		"as written":            {"a  b", "a  b"},
		"White_Space trimmed":   {" \t\u00a0a\u3000\n", "a"},
		"cut at a NUL":          {"a\x00b", "a"},
		"a byte-order mark":     {"\ufeffa", "a"},
		"a mark, then a space":  {"\ufeff a", "a"},
		"a mark within":         {"a\ufeffb", "a\ufeffb"},
		"of blanks":             {"   ", ""},
		"controls, as written":  {"a\x01\x7fb", "a\x01\x7fb"},
		"line ends, as written": {"a\r\nb", "a\r\nb"},
	} {
		if got := read(t, records(namedUTF8, app(caption, c.data))).Caption; got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestRepeats(t *testing.T) {
	m := read(t, records(
		namedUTF8,
		app(objectName, "one"), app(objectName, "two"),
		app(caption, "same"), app(caption, "same"),
		app(keywords, "a"), app(keywords, " "), app(keywords, "b"), app(keywords, "a"),
		// One not of its encoding beside one that is: a difference.
		app(credit, "\xe5"), app(credit, "good"),
		// Alike as read: after a NUL, and White_Space at an end, nothing.
		app(headline, "h"), app(headline, " h\x00x"),
		app(city, "c"), app(city, "d\x00"),
		// One of nothing beside one of text is as if not given.
		app(state, ""), app(state, "s"), app(state, " \x00"),
	))
	if m.ObjectName != "" || m.Caption != "same" || !reflect.DeepEqual(m.Keywords, []string{"a", "b", "a"}) {
		t.Errorf("%q, %q, %q", m.ObjectName, m.Caption, m.Keywords)
	}
	if m.Headline != "h" || m.City != "" || m.State != "s" || m.Credit != "" {
		t.Errorf("%q, %q, %q, %q", m.Headline, m.City, m.State, m.Credit)
	}
}

func TestExtendedLength(t *testing.T) {
	long := bytes.Repeat([]byte("x"), 70000)
	set := append([]byte{0x1c, application, caption, 0x80, 0x04}, binary.BigEndian.AppendUint32(nil, uint32(len(long)))...)
	set = append(set, long...)
	m := read(t, records(set, app(objectName, "after")))
	if m.Caption != string(long) || m.ObjectName != "after" || m.CutShort {
		t.Errorf("%d bytes, %q, %v", len(m.Caption), m.ObjectName, m.CutShort)
	}
	for name, set := range map[string][]byte{
		"of no bytes":    {0x1c, application, caption, 0x80, 0x00},
		"of five":        {0x1c, application, caption, 0x80, 0x05, 0, 0, 0, 0, 1, 'x'},
		"past the end":   {0x1c, application, caption, 0x80, 0x02, 0},
		"longer than is": {0x1c, application, caption, 0x80, 0x02, 0, 2, 'x'},
		// Past what an int of 32 bits holds, which must not wrap.
		"of its top bit": {0x1c, application, caption, 0x80, 0x04, 0x80, 0, 0, 0, 'x'},
		"of every bit":   {0x1c, application, caption, 0x80, 0x04, 0xff, 0xff, 0xff, 0xff, 'x'},
	} {
		m := read(t, records(app(objectName, "before"), set))
		if m.ObjectName != "before" || m.Caption != "" || !m.CutShort {
			t.Errorf("%s: %q, %q, %v", name, m.ObjectName, m.Caption, m.CutShort)
		}
	}
}

func TestCutShort(t *testing.T) {
	before := app(objectName, "before")
	for name, c := range map[string]struct {
		rest string
		cut  bool
	}{
		"nothing after":           {"", false},
		"NULs after":              {"\x00\x00\x00", false},
		"a dataset cut":           {"\x1c\x02\x78\x00\x05abc", true},
		"a dataset's head cut":    {"\x1c\x02\x78\x00", true},
		"a marker alone":          {"\x1c", true},
		"something else":          {"xyz", true},
		"NULs, then a dataset":    {"\x00\x00" + string(app(caption, "c")), true},
		"something, after a NUL ": {"\x00x", true},
	} {
		m := read(t, append(append([]byte{}, before...), c.rest...))
		if m.ObjectName != "before" || m.Caption != "" || m.CutShort != c.cut {
			t.Errorf("%s: %q, %q, %v", name, m.ObjectName, m.Caption, m.CutShort)
		}
	}
}

func TestReadRefuses(t *testing.T) {
	for name, iim := range map[string][]byte{
		"nothing":     nil,
		"no marker":   []byte("\x02\x05\x00\x01a"),
		"a NUL first": append([]byte{0}, app(caption, "c")...),
		"Photoshop's": []byte("8BIM\x04\x04"),
	} {
		if m, err := Read(iim); err == nil {
			t.Errorf("%s: %+v", name, m)
		}
	}
}

func TestCreated(t *testing.T) {
	plus2 := time.FixedZone("", 2*3600)
	minus330 := time.FixedZone("", -(3*3600 + 30*60))
	for _, c := range []struct {
		date, clock string
		want        *when.Time
	}{
		{"20230501", "", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "123456", &when.Time{At: time.Date(2023, 5, 1, 12, 34, 56, 0, time.UTC), Precision: when.Second}},
		{"20230501", "123456+0200", &when.Time{At: time.Date(2023, 5, 1, 12, 34, 56, 0, plus2), Precision: when.Second, Zoned: true}},
		{"20230501", "000000-0330", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, minus330), Precision: when.Second, Zoned: true}},
		{"19870700", "", &when.Time{At: time.Date(1987, 7, 1, 0, 0, 0, 0, time.UTC), Precision: when.Month}},
		{"19870000", "", &when.Time{At: time.Date(1987, 1, 1, 0, 0, 0, 0, time.UTC), Precision: when.Year}},
		{"19870015", "", &when.Time{At: time.Date(1987, 1, 1, 0, 0, 0, 0, time.UTC), Precision: when.Year}},
		{"19870700", "123456", &when.Time{At: time.Date(1987, 7, 1, 0, 0, 0, 0, time.UTC), Precision: when.Month}},
		{"20240229", "", &when.Time{At: time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		// A time not as the format says costs only itself.
		{"20230501", "123456 0200", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "1234", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "240000", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "126000", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "123460", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "123456+2400", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "123456+0260", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "12345a+0200", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"20230501", "123456+02a0", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{"00000501", "", nil},
		{"20230230", "", nil},
		{"20231301", "", nil},
		{"20230532", "", nil},
		{"2023051", "", nil},
		{"202305011", "", nil},
		{"2023-5-1", "", nil},
		{"", "123456", nil},
		// Cut at a NUL and trimmed, as text is.
		{"20230501\x00", "", &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}},
		{" 20230501 ", "123456+0200\x00x", &when.Time{At: time.Date(2023, 5, 1, 12, 34, 56, 0, plus2), Precision: when.Second, Zoned: true}},
	} {
		m := read(t, records(app(dateCreated, c.date), app(timeCreated, c.clock)))
		if !reflect.DeepEqual(m.Created, c.want) {
			t.Errorf("%q %q: %+v", c.date, c.clock, m.Created)
		}
	}
}

// res is a Photoshop image resource, its data padded to an even
// length unless unpadded.
func res(id uint16, name string, data []byte, unpadded bool) []byte {
	r := append([]byte("8BIM"), byte(id>>8), byte(id), byte(len(name)))
	r = append(r, name...)
	if (1+len(name))%2 == 1 {
		r = append(r, 0)
	}
	r = binary.BigEndian.AppendUint32(r, uint32(len(data)))
	r = append(r, data...)
	if len(data)%2 == 1 && !unpadded {
		r = append(r, 0)
	}
	return r
}

func TestCreatedTwice(t *testing.T) {
	m := read(t, records(app(dateCreated, "20230501"), app(dateCreated, "20230501\x00"), app(timeCreated, "123456"), app(timeCreated, "123457")))
	want := &when.Time{At: time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC), Precision: when.Day}
	if !reflect.DeepEqual(m.Created, want) {
		t.Errorf("alike as read: %+v", m.Created)
	}
	if m := read(t, records(app(dateCreated, ""), app(dateCreated, "20230501"), app(dateCreated, "\x00"))); !reflect.DeepEqual(m.Created, want) {
		t.Errorf("beside nothing: %+v", m.Created)
	}
	if m := read(t, records(app(dateCreated, "20230501"), app(dateCreated, "20230502"))); m.Created != nil {
		t.Errorf("unalike: %+v", m.Created)
	}
}

func TestPhotoshopLeavesTheRecordsWhole(t *testing.T) {
	// NULs at the end of a resource's data may be the last dataset's own.
	for _, last := range [][]byte{app(caption, "Hello\x00"), app(caption, ""), app(caption, "\x00\x00")} {
		rec := records(namedUTF8, app(objectName, "T"), last)
		got, err := Photoshop(res(resourceIPTC, "", rec, false))
		if err != nil || !bytes.Equal(got, rec) {
			t.Errorf("%q: %q, %v", last, got, err)
			continue
		}
		if m := read(t, got); m.CutShort || m.ObjectName != "T" {
			t.Errorf("%q: %+v", last, m)
		}
	}
}

func TestManyPhotoshopResources(t *testing.T) {
	// Many resources the same, after a first padded long: in their length,
	// not its square.
	rec := app(caption, "c")
	first := append(append([]byte{}, rec...), make([]byte, 1<<20)...)
	runs := [][]byte{res(resourceIPTC, "", first, false)}
	for range 100_000 {
		runs = append(runs, res(resourceIPTC, "", rec, false))
	}
	start := time.Now()
	if got, err := Photoshop(runs...); err != nil || !bytes.Equal(got, first) {
		t.Errorf("%d bytes, %v", len(got), err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("%v", d)
	}
}

func TestPhotoshopRuns(t *testing.T) {
	iim, odd := app(caption, "c"), app(caption, "cc")
	pad := append(res(0x0400, "", []byte{1, 2}, false), 0, 0)
	for _, c := range []struct {
		name string
		runs [][]byte
		want []byte
		bad  bool
	}{
		{"in the second, after padding in the first", [][]byte{pad, res(resourceIPTC, "", iim, false)}, iim, false},
		{"in both, alike", [][]byte{res(resourceIPTC, "", iim, false), res(resourceIPTC, "", iim, false)}, iim, false},
		{"in both, unalike", [][]byte{res(resourceIPTC, "", iim, false), res(resourceIPTC, "", odd, false)}, nil, true},
		{"in neither", [][]byte{pad, nil}, nil, false},
		{"in both, one padded", [][]byte{res(resourceIPTC, "", iim, false), res(resourceIPTC, "", append(append([]byte{}, iim...), 0, 0), false)}, append(append([]byte{}, iim...), 0, 0), false},
		{"in both, the first padded", [][]byte{res(resourceIPTC, "", append(append([]byte{}, iim...), 0, 0), false), res(resourceIPTC, "", iim, false)}, append(append([]byte{}, iim...), 0, 0), false},
		// The longest, of which a shorter may be cut short in its NULs.
		{"in both, one cut in its NULs", [][]byte{res(resourceIPTC, "", []byte("\x1c\x02\x78\x00\x03ab"), false), res(resourceIPTC, "", []byte("\x1c\x02\x78\x00\x03ab\x00"), false)}, []byte("\x1c\x02\x78\x00\x03ab\x00"), false},
		{"in both, one cut in its NULs, after", [][]byte{res(resourceIPTC, "", []byte("\x1c\x02\x78\x00\x03ab\x00"), false), res(resourceIPTC, "", []byte("\x1c\x02\x78\x00\x03ab"), false)}, []byte("\x1c\x02\x78\x00\x03ab\x00"), false},
		{"in both, one of NULs", [][]byte{res(resourceIPTC, "", []byte{0, 0, 0, 0}, false), res(resourceIPTC, "", iim, false)}, iim, false},
		// Two that are not the same but for padding: neither (Photoshop).
		{"in both, in two orders", [][]byte{res(resourceIPTC, "", records(app(city, "c"), iim), false), res(resourceIPTC, "", records(iim, app(city, "c")), false)}, nil, true},
		{"in both, keywords in two orders", [][]byte{res(resourceIPTC, "", records(app(keywords, "a"), app(keywords, "b")), false), res(resourceIPTC, "", records(app(keywords, "b"), app(keywords, "a")), false)}, nil, true},
		{"in both, by-lines in two orders", [][]byte{res(resourceIPTC, "", records(app(byline, "a"), app(byline, "b")), false), res(resourceIPTC, "", records(app(byline, "b"), app(byline, "a")), false)}, nil, true},
		{"in both, one named UTF-8", [][]byte{res(resourceIPTC, "", records(namedUTF8, iim), false), res(resourceIPTC, "", iim, false)}, nil, true},
		{"in both, one stopped short", [][]byte{res(resourceIPTC, "", records(iim, []byte("xx")), false), res(resourceIPTC, "", iim, false)}, nil, true},
		// Nor of nothing read, beside one of something, nor any other two
		// not the same but for padding.
		{"of nothing read, then a caption", [][]byte{res(resourceIPTC, "", records(namedUTF8, app(0, "\x00\x04")), false), res(resourceIPTC, "", records(namedUTF8, iim), false)}, nil, true},
		{"a caption, then of nothing read", [][]byte{res(resourceIPTC, "", records(namedUTF8, iim), false), res(resourceIPTC, "", records(app(0, "\x00\x04")), false)}, nil, true},
		{"of datasets of NULs and spaces, then a caption", [][]byte{res(resourceIPTC, "", records(app(caption, "\x00x"), app(city, " ")), false), res(resourceIPTC, "", iim, false)}, nil, true},
		{"of another encoding, then a caption", [][]byte{res(resourceIPTC, "", records(ds(envelope, codedCharacterSet, "\x1b-A"), app(caption, "other")), false), res(resourceIPTC, "", iim, false)}, nil, true},
		{"a caption, then of another encoding", [][]byte{res(resourceIPTC, "", iim, false), res(resourceIPTC, "", records(ds(envelope, codedCharacterSet, "\x1b-A"), app(caption, "other")), false)}, nil, true},
		{"not of its encoding, then a caption", [][]byte{res(resourceIPTC, "", records(namedUTF8, app(caption, "\xe5")), false), res(resourceIPTC, "", iim, false)}, nil, true},
		{"twice unalike, then a caption", [][]byte{res(resourceIPTC, "", records(app(caption, "a"), app(caption, "b")), false), res(resourceIPTC, "", iim, false)}, nil, true},
		{"of a date not of the calendar, then a caption", [][]byte{res(resourceIPTC, "", app(dateCreated, "20230230"), false), res(resourceIPTC, "", iim, false)}, nil, true},
		{"of nothing read, twice", [][]byte{res(resourceIPTC, "", app(0, "\x00\x04"), false), res(resourceIPTC, "", app(0, "\x00\x02"), false)}, nil, true},
		{"in both, one not IIM", [][]byte{res(resourceIPTC, "", []byte("junk"), false), res(resourceIPTC, "", iim, false)}, nil, true},
		{"no runs", nil, nil, false},
	} {
		got, err := Photoshop(c.runs...)
		if (err != nil) != c.bad || !bytes.Equal(got, c.want) {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
}

// signedAs is a resource with another signature than Photoshop's.
func signedAs(sig string, r []byte) []byte {
	return append([]byte(sig), r[4:]...)
}

func TestPhotoshop(t *testing.T) {
	iim := app(caption, "c") // of an odd length, 6 bytes; and 7:
	odd := app(caption, "cc")
	other := res(0x0425, "", make([]byte, 16), false)
	for _, c := range []struct {
		name string
		irb  []byte
		want []byte
		bad  bool
	}{
		{"none", nil, nil, false},
		{"alone", res(resourceIPTC, "", iim, false), iim, false},
		{"after another", records(other, res(resourceIPTC, "", iim, false)), iim, false},
		{"after one of an odd size", records(res(0x0400, "", []byte{1}, false), res(resourceIPTC, "", iim, false)), iim, false},
		{"after one unpadded", records(res(0x0400, "", []byte{1}, true), res(resourceIPTC, "", iim, false)), iim, false},
		{"of an odd size", records(res(resourceIPTC, "", odd, false), other), odd, false},
		{"of an odd size, unpadded", records(res(resourceIPTC, "", odd, true), other), odd, false},
		{"named", res(resourceIPTC, "IPTC", iim, false), iim, false},
		{"named oddly", res(resourceIPTC, "IPT", iim, false), iim, false},
		{"twice, alike", records(res(resourceIPTC, "", iim, false), res(resourceIPTC, "", iim, false)), iim, false},
		{"twice, unalike", records(res(resourceIPTC, "", iim, false), res(resourceIPTC, "", odd, false)), nil, true},
		{"empty, then", records(res(resourceIPTC, "", nil, false), res(resourceIPTC, "", iim, false)), iim, false},
		{"after something else", records([]byte("8BIX"), res(resourceIPTC, "", iim, false)), nil, false},
		{"after others' resources", records(signedAs("MeSa", res(0x0400, "", []byte{1}, true)), signedAs("PHUT", other), signedAs("AgHg", other), signedAs("DCSR", other), res(resourceIPTC, "", iim, false)), iim, false},
		{"of another's signature", signedAs("MeSa", res(resourceIPTC, "", iim, false)), nil, false},
		{"cut before its data", res(resourceIPTC, "", iim, false)[:12], nil, false},
		{"cut in its data", res(resourceIPTC, "", iim, false)[:15], iim[:3], false},
		{"its size cut", res(resourceIPTC, "", iim, false)[:9], nil, false},
		{"its name cut", res(resourceIPTC, "IPTC", iim, false)[:8], nil, false},
		{"its number alone", []byte("8BIM\x04\x04"), nil, false},
	} {
		got, err := Photoshop(c.irb)
		if (err != nil) != c.bad || !bytes.Equal(got, c.want) {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
	// Cut anywhere: what is whole is read, and of the IPTC resource cut in
	// its data, what of its data there is, which Read reads up to the cut
	// (CutShort); nothing past the end.
	before := res(0x0400, "ab", []byte{1, 2, 3}, false)
	full := records(before, res(resourceIPTC, "IPTC", iim, false))
	data := len(before) + 4 + 2 + 6 + 4 // signature, number, name, size
	for i := range len(full) {
		got, err := Photoshop(full[:i])
		want := []byte(nil)
		if i > data {
			want = iim[:i-data]
		}
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("cut at %d: %q, %v", i, got, err)
		}
	}
	// Read so, the caption whole before a cut is read.
	rec := records(app(caption, "Hello"), app(city, "Oslo"))
	r := res(resourceIPTC, "", rec, false)
	got, _ := Photoshop(r[:len(r)-3])
	if m := read(t, got); m.Caption != "Hello" || !m.CutShort {
		t.Errorf("cut short: %+v", m)
	}
	// An append to what is given copies.
	two := records(res(resourceIPTC, "", iim, false), res(0x0400, "", []byte{7}, false))
	was := bytes.Clone(two)
	got, _ = Photoshop(two)
	_ = append(got, 0xee)
	if !bytes.Equal(two, was) {
		t.Errorf("appended over: %q", two)
	}
	// A size of more than an int: past the end, not a crash.
	huge := append([]byte("8BIM\x04\x04\x00\x00"), 0xff, 0xff, 0xff, 0xff)
	if got, err := Photoshop(huge); got != nil || err != nil {
		t.Errorf("huge: %q, %v", got, err)
	}
}

func FuzzRead(f *testing.F) {
	f.Add(records(namedUTF8, app(caption, "c"), app(dateCreated, "20230501"), app(timeCreated, "123456+0200")))
	f.Add(records(app(caption, "\xe5"), app(keywords, "k")))
	f.Add([]byte{0x1c, application, caption, 0x80, 0x02, 0, 1, 'x'})
	f.Fuzz(func(t *testing.T, iim []byte) {
		m, err := Read(iim)
		if err != nil {
			return
		}
		for _, k := range m.Keywords {
			if k == "" {
				t.Error("an empty keyword")
			}
		}
	})
}

func FuzzPhotoshop(f *testing.F) {
	f.Add(res(resourceIPTC, "", app(caption, "c"), false))
	f.Add(records(res(0x0400, "x", []byte{1}, true), res(resourceIPTC, "", app(caption, "cc"), true)))
	f.Fuzz(func(t *testing.T, irb []byte) {
		got, err := Photoshop(irb)
		if err == nil && got != nil && !bytes.Contains(irb, got) {
			t.Error("records not of the resources")
		}
	})
}
