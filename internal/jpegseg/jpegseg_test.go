package jpegseg

import (
	"bytes"
	"image"
	"image/jpeg"
	"runtime"
	"testing"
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
	f.Fuzz(func(t *testing.T, b []byte) {
		Segments(b)
		Exif(b)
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
// read from (APP1, APP2) are kept.
func TestReadKeepsOnlyWhatItReads(t *testing.T) {
	b := []byte{0xff, 0xd8}
	for range 500_000 {
		b = append(b, 0xff, 0xe0, 0, 2) // an empty APP0
	}
	b = append(b, 0xff, 0xda, 0, 2)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	j, err := Read(b)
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
