package jpegseg

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"
)

// encoded is a small JPEG as Go's encoder writes one: no APP segments.
func encoded(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// withSegment puts a segment of the given marker and payload after SOI.
func withSegment(j []byte, marker byte, data []byte) []byte {
	n := len(data) + 2
	seg := append([]byte{0xff, marker, byte(n >> 8), byte(n)}, data...)
	return append(append(append([]byte{}, j[:2]...), seg...), j[2:]...)
}

func TestICCRoundTrips(t *testing.T) {
	j := encoded(t)
	for _, size := range []int{1, 1000, chunk, chunk + 1, 3*chunk + 7} {
		profile := bytes.Repeat([]byte{0xab}, size)
		profile[0], profile[size-1] = 1, 2
		with, err := WithICC(j, profile)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ICC(with)
		if err != nil || !bytes.Equal(got, profile) {
			t.Errorf("%d bytes: back %d bytes, %v", size, len(got), err)
		}
		// Still a JPEG Go decodes, the same image.
		if _, err := jpeg.Decode(bytes.NewReader(with)); err != nil {
			t.Errorf("%d bytes: %v", size, err)
		}
		if _, err := WithICC(with, profile); err == nil {
			t.Errorf("%d bytes: a second profile written", size)
		}
	}
}

func TestICCInAnyOrder(t *testing.T) {
	j := encoded(t)
	j = withSegment(j, app2, append(append([]byte{}, iccHeader...), 2, 2, 'b'))
	j = withSegment(j, app2, append(append([]byte{}, iccHeader...), 1, 2, 'a'))
	if got, err := ICC(j); err != nil || string(got) != "ab" {
		t.Errorf("%q, %v", got, err)
	}
}

func TestICCRefusesBrokenChunks(t *testing.T) {
	for name, chunks := range map[string][][2]byte{
		"a chunk missing":    {{1, 2}},
		"a chunk twice":      {{1, 2}, {1, 2}, {2, 2}},
		"counts that differ": {{1, 2}, {2, 3}},
		"chunk 0":            {{0, 1}},
		"past the count":     {{2, 1}},
		"of no chunks":       {{1, 0}},
	} {
		j := encoded(t)
		for _, c := range chunks {
			j = withSegment(j, app2, append(append([]byte{}, iccHeader...), c[0], c[1], 'x'))
		}
		if p, err := ICC(j); err == nil {
			t.Errorf("%s: %q taken", name, p)
		}
	}
}

func TestExif(t *testing.T) {
	j := encoded(t)
	if got, err := Exif(j); err != nil || got != nil {
		t.Errorf("none: %q, %v", got, err)
	}
	// An XMP APP1 first, then EXIF's.
	j = withSegment(j, app1, []byte("Exif\x00\x00MM\x00\x2a"))
	j = withSegment(j, app1, []byte("http://ns.adobe.com/xap/1.0/\x00<x/>"))
	if got, err := Exif(j); err != nil || string(got) != "MM\x00\x2a" {
		t.Errorf("%q, %v", got, err)
	}
}

// EXIF too long for a segment goes on in those next to it, and no others.
func TestExifAcrossSegments(t *testing.T) {
	const head, first = "Exif\x00\x00", "II*\x00one"
	for name, c := range map[string]struct {
		segs []string // of APP1; "" for one of another marker
		want string
	}{
		"a Kodak's":              {[]string{"Exif\x00\xff" + first}, first},
		"after what is none":     {[]string{"Exif\x00\x01junk", head + "junk", head + first, head + "two"}, first + "two"},
		"after it, apart":        {[]string{head + "junk", "", head + "MM\x00*"}, "MM\x00*"},
		"none with a head":       {[]string{head + "junk", head + "more"}, "junk"},
		"a header cut short":     {[]string{"Exif\x00"}, ""},
		"in three":               {[]string{head + first, head + "two", head + "three"}, first + "twothree"},
		"another EXIF":           {[]string{head + first, head + "II*\x00two"}, first},
		"another, of Motorola's": {[]string{head + first, head + "MM\x00*two", head + "three"}, first},
		"apart":                  {[]string{head + first, "", head + "two"}, first},
		"apart by XMP":           {[]string{head + first, "http://ns.adobe.com/xap/1.0/\x00", head + "two"}, first},
	} {
		j := encoded(t)
		for i := len(c.segs) - 1; i >= 0; i-- {
			if c.segs[i] == "" {
				j = withSegment(j, 0xfe, []byte("x"))
			} else {
				j = withSegment(j, app1, []byte(c.segs[i]))
			}
		}
		was := bytes.Clone(j)
		if got, err := Exif(j); err != nil || string(got) != c.want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, c.want)
		}
		if !bytes.Equal(j, was) {
			t.Errorf("%s: the JPEG was written over", name)
		}
	}
}

// Stray bytes between segments, as some cameras leave after a table, are
// passed over, as Go's decoder passes over them.
func TestSegmentsPassOverStrayBytes(t *testing.T) {
	j := encoded(t)
	with, _ := WithICC(j, []byte("p"))
	// After the profile's segment: two zero bytes.
	at := 2 + 4 + len(iccHeader) + 2 + 1
	stray := append(append(append([]byte{}, with[:at]...), 0, 0), with[at:]...)
	if got, err := ICC(stray); err != nil || string(got) != "p" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(stray)); err != nil {
		t.Errorf("Go's decoder refuses it too: %v", err)
	}
}

// A profile of no bytes is refused, not taken for none (which would let a
// second be written beside it).
func TestICCOfNoBytes(t *testing.T) {
	j := withSegment(encoded(t), app2, append(append([]byte{}, iccHeader...), 1, 1))
	if p, err := ICC(j); err == nil {
		t.Errorf("%q, taken", p)
	}
}

// An escaped 0xff and a restart marker before the image data are passed
// over, as Go's decoder passes over them.
func TestSegmentsPassOverEscapesAndRestarts(t *testing.T) {
	j, _ := WithICC(encoded(t), []byte("p"))
	at := 2 + 4 + len(iccHeader) + 2 + 1
	for _, extra := range [][]byte{{0xff, 0x00}, {0xff, 0xd3}} {
		b := append(append(append([]byte{}, j[:at]...), extra...), j[at:]...)
		if got, err := ICC(b); err != nil || string(got) != "p" {
			t.Errorf("% x: %q, %v", extra, got, err)
		}
	}
}

func TestSegmentsRefuses(t *testing.T) {
	j := encoded(t)
	for name, b := range map[string][]byte{
		"nothing":               nil,
		"no SOI":                j[2:],
		"cut in a length":       j[:5],
		"a length past the end": append([]byte{0xff, soi, 0xff, 0xe0, 0x10, 0x00}, 1, 2),
		"a length of one":       []byte{0xff, soi, 0xff, 0xe0, 0x00, 0x01},
		"a second SOI":          []byte{0xff, soi, 0xff, soi},
		"no SOS":                []byte{0xff, soi, 0xff, 0xe0, 0x00, 0x02},
		"not a marker":          []byte{0xff, soi, 0x00},
	} {
		if _, err := Segments(b); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func FuzzJPEG(f *testing.F) {
	j := encoded(f)
	with, _ := WithICC(j, []byte("profile"))
	f.Add(j)
	f.Add(with)
	f.Add(withSegment(j, app1, []byte("Exif\x00\x00II\x2a\x00")))
	f.Add(withSegment(withSegment(j, app13, []byte("Photoshop 3.0\x008BIM\x04\x04\x00\x00\x00\x00\x00\x00")), app1, append(append([]byte{}, xmpHeader...), "<x/>"...)))
	f.Fuzz(func(t *testing.T, b []byte) {
		Segments(b)
		Exif(b)
		if r, err := Read(b); err == nil {
			// Of the bytes given, each one, and no empty run.
			for _, p := range r.XMP() {
				if !bytes.Contains(b, p) {
					t.Errorf("an XMP packet not of the bytes: %q", p)
				}
			}
			for _, run := range r.Photoshop() {
				if len(run) == 0 {
					t.Error("an empty run")
				}
			}
		}
		if at, err := ImageData(b); err == nil && (at < 4 || at > len(b)) {
			t.Errorf("image data at %d of %d bytes", at, len(b))
		}
		if p, err := ICC(b); err == nil && p == nil {
			// No profile: one can be written, and read back.
			if w, err := WithICC(b, []byte("p")); err == nil {
				if got, err := ICC(w); err != nil || string(got) != "p" {
					t.Errorf("written, read back %q, %v", got, err)
				}
			}
		}
	})
}

// A header of a great many empty segments costs nothing held: only those
// read from (APP1, APP2, APP13) are kept, each with its place.
func TestReadKeepsOnlyWhatItReads(t *testing.T) {
	b := []byte{0xff, 0xd8}
	for range 500_000 {
		b = append(b, 0xff, 0xe0, 0, 2, 0xff, 0xfe, 0, 2) // an empty APP0, and comment
	}
	b = append(b, 0xff, 0xda, 0, 2)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	j, err := Read(b)
	Metadata(b, func(Placed) {})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Errorf("reading half a million empty segments allocated %d bytes", got)
	}
	if j.Exif() != nil {
		t.Error("EXIF where there is none")
	}
}

// What a JPEG's metadata is in is given whole, whatever it is, each with
// its place, and read from that as from the JPEG.
func TestMetadata(t *testing.T) {
	j := []byte{0xff, soi}
	for _, s := range []Segment{{app1, []byte("Exif\x00\x00II*\x00one")}, {app1, []byte("Exif\x00\x00two")}, {0xe0, []byte("JFIF\x00")},
		{app1, []byte("anything")}, {app2, []byte("ICC_PROFILE\x00\x01\x01p")}, {app13, []byte("Photoshop 3.0\x00a")},
		{app13, []byte("Photoshop 3.0\x00b")}, {com, []byte("hello")}, {app13, []byte("Photoshop 3.0\x00c")},
		{app0, []byte("JFXX\x00")}, {app2, []byte("MPF\x00")}, {app14, []byte("Adobe\x00")}, {0xdb, []byte("a table")},
		{app0, []byte("II\x1a")}, {app2, []byte("FPXR\x00")}, {0xec, []byte("old")}, {app14, []byte("x")}, {app15, []byte("JFIF\x00")}, {sos, []byte("x")}} {
		j = append(append(j, 0xff, s.Marker, 0, byte(len(s.Data)+2)), s.Data...)
	}
	var kept []Placed
	if err := Metadata(j, func(s Placed) { kept = append(kept, s) }); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range kept {
		got = append(got, fmt.Sprintf("%d %x %d", s.At, s.Marker, len(s.Data)))
	}
	if want := []string{"0 e1 13", "1 e1 9", "3 e1 8", "5 ed 15", "6 ed 15", "7 fe 5", "8 ed 15", "13 e0 3", "14 e2 5", "15 ec 3", "16 ee 1", "17 ef 5"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	again := OfMetadata(kept)
	if e := again.Exif(); string(e) != "II*\x00onetwo" {
		t.Errorf("EXIF %q", e)
	}
	if p := again.Photoshop(); len(p) != 2 || string(p[0]) != "ab" || string(p[1]) != "c" {
		t.Errorf("Photoshop %q", p)
	}
	// By their places in the JPEG, not among those kept; and a comment that
	// begins as EXIF does is none.
	apart := OfMetadata([]Placed{{0, Segment{com, []byte("Exif\x00\x00MM")}}, {1, Segment{app1, []byte("Exif\x00\x00II")}}, {3, Segment{app1, []byte("Exif\x00\x00two")}}})
	if e := apart.Exif(); string(e) != "II" {
		t.Errorf("EXIF apart %q", e)
	}
}

// The image data begins past the first start-of-scan segment of the
// header, not at a start-of-scan marker in a segment before it, as of an
// EXIF thumbnail.
func TestImageData(t *testing.T) {
	thumb := []byte("Exif\x00\x00\xff\xd8\xff\xda\x00\x02\x00\xff\xd9")
	b := []byte{0xff, 0xd8}
	b = append(b, withSegment(b, app1, thumb)[2:]...)
	b = append(b, 0xff, 0xda, 0, 3, 1)
	at, err := ImageData(append(b, 0x12, 0x34))
	if err != nil || at != len(b) {
		t.Errorf("image data at %d (%v), not %d", at, err, len(b))
	}
	if _, err := ImageData(b[:len(b)-1]); err == nil {
		t.Error("a start-of-scan segment cut short taken")
	}
}

func TestXMP(t *testing.T) {
	packet := []byte("<x:xmpmeta/>")
	seg := append(append([]byte{}, xmpHeader...), packet...)
	other := append(append([]byte{}, xmpHeader...), 'x')
	for name, c := range map[string]struct {
		segs [][]byte
		want [][]byte
	}{
		"none":            {},
		"one":             {segs: [][]byte{seg}, want: [][]byte{packet}},
		"twice, alike":    {segs: [][]byte{seg, seg}, want: [][]byte{packet}},
		"twice, unalike":  {segs: [][]byte{other, seg}, want: [][]byte{packet, []byte("x")}},
		"thrice":          {segs: [][]byte{seg, other, seg}, want: [][]byte{packet, []byte("x")}},
		"extended alone":  {segs: [][]byte{[]byte("http://ns.adobe.com/xmp/extension/\x00" + "rest")}},
		"header unended":  {segs: [][]byte{[]byte("http://ns.adobe.com/xap/1.0/<x:xmpmeta/>")}},
		"EXIF, not XMP":   {segs: [][]byte{append([]byte("Exif\x00\x00"), packet...)}},
		"of no bytes, as": {segs: [][]byte{xmpHeader}, want: [][]byte{{}}},
	} {
		j := encoded(t)
		for _, s := range c.segs {
			j = withSegment(j, app1, s)
		}
		r, err := Read(j)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.XMP(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestManyXMPSegments(t *testing.T) {
	// Packets told apart once each, not each against all before it.
	j := encoded(t)
	head := []byte{0xff, 0xd8}
	for i := range 200_000 {
		p := append(append([]byte{}, xmpHeader...), byte(i>>16), byte(i>>8), byte(i))
		n := len(p) + 2
		head = append(append(head, 0xff, app1, byte(n>>8), byte(n)), p...)
	}
	b := append(head, j[2:]...)
	start := time.Now()
	r, err := Read(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(r.XMP()); got != 200_000 {
		t.Errorf("%d packets", got)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("%v", d)
	}
}

func TestPhotoshop(t *testing.T) {
	j := encoded(t)
	if r, _ := Read(j); r.Photoshop() != nil {
		t.Errorf("one of none")
	}
	// withSegment puts each before those put before it: in the file, they
	// are in the order of this list's end to its start.
	for _, seg := range []string{
		"Photoshop 3.0\x00gh",
		"Adobe_Photoshop2.5:\x00\x00\x00\x00\x00\x00\x00\x00ef", // 2.5's, eight bytes in
		"Adobe_Photoshop2.5:short",                              // shorter than its header
		"Photoshop 3.0\x00cd",
		"Adobe_CM\x00xx", // another APP13, between two runs
		"Photoshop 3.0\x00b",
		"Photoshop 3.0\x00a",
	} {
		j = withSegment(j, app13, []byte(seg))
	}
	r, err := Read(j)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]byte{[]byte("ab"), []byte("cd"), []byte("ef"), []byte("gh")}
	if got := r.Photoshop(); !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	// A run of no resources, apart from the rest by another segment (an
	// APP4), is none.
	j = withSegment(withSegment(j, 0xe4, nil), app13, []byte("Photoshop 3.0\x00"))
	if r, _ := Read(j); !reflect.DeepEqual(r.Photoshop(), want) {
		t.Errorf("of a run of nothing: %q", r.Photoshop())
	}
	// Of headers alone, none.
	if r, _ := Read(withSegment(withSegment(encoded(t), app13, []byte("Photoshop 3.0\x00")), app13, []byte("Adobe_Photoshop2.5:\x00\x00\x00\x00\x00\x00\x00\x00"))); r.Photoshop() != nil {
		t.Errorf("headers alone: %q", r.Photoshop())
	}
	// A segment of another marker between two makes them two runs too.
	j = withSegment(withSegment(withSegment(encoded(t), app13, []byte("Photoshop 3.0\x00b")), 0xe4, nil), app13, []byte("Photoshop 3.0\x00a"))
	if r, _ := Read(j); !reflect.DeepEqual(r.Photoshop(), [][]byte{[]byte("a"), []byte("b")}) {
		t.Errorf("%q", r.Photoshop())
	}
}
