// Package jpegseg reads the segments of a JPEG file's header -- where its
// EXIF, XMP, IPTC and colour profile are -- and writes a colour profile into a
// JPEG Shoebox encoded. Only the bytes given are read, and a file that is
// not as the format says is refused.
package jpegseg

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
)

// Markers.
const (
	soi   = 0xd8
	eoi   = 0xd9
	sos   = 0xda
	app0  = 0xe0
	app1  = 0xe1
	app2  = 0xe2
	app13 = 0xed
	app14 = 0xee
	app15 = 0xef
	com   = 0xfe
)

// Segment is one marker segment: its marker, and its payload (after the
// two bytes of its length).
type Segment struct {
	Marker byte
	Data   []byte
}

// Segments returns the marker segments of a JPEG, from just after its
// start-of-image marker to its first start-of-scan, which it includes;
// what follows is image data.
func Segments(jpeg []byte) ([]Segment, error) {
	var segs []Segment
	err := Walk(jpeg, func(s Segment) bool {
		segs = append(segs, s)
		return true
	})
	if err != nil {
		return nil, err
	}
	return segs, nil
}

// Walk hands fn the marker segments of a JPEG in their order, as Segments
// returns them, without keeping them: a header of many empty segments
// costs nothing held. fn returning false stops the walk there, with no
// error, whatever comes after.
func Walk(jpeg []byte, fn func(Segment) bool) error {
	return walk(jpeg, func(s Segment, _ int) bool { return fn(s) })
}

// ImageData is where a JPEG's image data begins: just past its first
// start-of-scan segment. What is before it is its header, which may hold
// a JPEG of its own (an EXIF thumbnail, its markers and all).
func ImageData(jpeg []byte) (int, error) {
	start := 0
	err := walk(jpeg, func(s Segment, end int) bool {
		start = end
		return true
	})
	return start, err
}

// walk is Walk's, handing fn too where each segment ends.
func walk(jpeg []byte, fn func(Segment, int) bool) error {
	if len(jpeg) < 2 || jpeg[0] != 0xff || jpeg[1] != soi {
		return errors.New("jpegseg: not a JPEG (no start-of-image marker)")
	}
	for at := 2; ; {
		// Stray bytes between segments, as some cameras and editors leave,
		// are passed over, as decoders and browsers pass over them; then
		// any number of 0xff fill bytes may come before a marker.
		if next := bytes.IndexByte(jpeg[min(at, len(jpeg)):], 0xff); next < 0 {
			return fmt.Errorf("jpegseg: no marker after byte %d", at)
		} else {
			at += next
		}
		for at < len(jpeg) && jpeg[at] == 0xff {
			at++
		}
		if at >= len(jpeg) {
			return errors.New("jpegseg: ends in fill bytes")
		}
		marker := jpeg[at]
		at++
		switch {
		case marker == 0x00 || (marker >= 0xd0 && marker <= 0xd7):
			// An escaped 0xff, or a restart marker: no segment, and out of
			// place before the image data, but passed over, as Go's
			// decoder and libjpeg pass over them.
			continue
		case marker == soi || marker == eoi || marker == 0x01:
			return fmt.Errorf("jpegseg: marker 0x%02x before the image data", marker)
		}
		if at+2 > len(jpeg) {
			return fmt.Errorf("jpegseg: marker 0x%02x has no length", marker)
		}
		n := int(jpeg[at])<<8 | int(jpeg[at+1])
		if n < 2 || at+n > len(jpeg) {
			return fmt.Errorf("jpegseg: marker 0x%02x's %d bytes run past the end", marker, n)
		}
		if !fn(Segment{marker, jpeg[at+2 : at+n]}, at+n) {
			return nil
		}
		at += n
		if marker == sos {
			return nil
		}
	}
}

// afterExif is what follows EXIF's header in an APP1 segment that begins
// with it: "Exif", a NUL, and a byte that is a NUL too, but of some old
// Kodaks, and is not looked at, as ExifTool does not.
func afterExif(app1 []byte) ([]byte, bool) {
	rest, ok := bytes.CutPrefix(app1, []byte("Exif\x00"))
	if !ok || len(rest) == 0 {
		return nil, false
	}
	return rest[1:], true
}

// JPEG is a JPEG's segments, read once, for its metadata and its profile;
// and each one's place among all of the JPEG's, so that one may tell
// segments that are next to each other.
type JPEG struct {
	segs []Segment
	at   []int
}

// Read reads a JPEG's segments (Segments), keeping only those its metadata
// and its profile are in (APP1, APP2, APP13).
func Read(jpeg []byte) (*JPEG, error) {
	j := &JPEG{}
	n := 0
	err := Walk(jpeg, func(s Segment) bool {
		if s.Marker == app1 || s.Marker == app2 || s.Marker == app13 {
			j.segs, j.at = append(j.segs, s), append(j.at, n)
		}
		n++
		return true
	})
	if err != nil {
		return nil, err
	}
	return j, nil
}

// Placed is a segment, and its place among all of the JPEG's.
type Placed struct {
	At int
	Segment
}

// Metadata hands fn the segments a JPEG's metadata may be in, whatever is
// in them, for keeping: every APP segment and comment but those known to
// hold none (noMetadata). EXIF and XMP are in APP1 and IPTC in APP13, but
// cameras before them, and some since, wrote theirs in others, as APP12 or
// APP3, and what no reader here knows yet, one may later. It keeps none, as
// a file may have millions.
func Metadata(jpeg []byte, fn func(Placed)) error {
	n := 0
	return Walk(jpeg, func(s Segment) bool {
		if (s.Marker == com || app0 <= s.Marker && s.Marker <= app15) && !noMetadata(s) {
			fn(Placed{n, s})
		}
		n++
		return true
	})
}

// noMetadata reports whether a segment is of how the JPEG is to be shown:
// its density and thumbnail (JFIF), its profile, where its other pictures
// are (MPF), its colour transform (Adobe).
func noMetadata(s Segment) bool {
	for _, k := range []struct {
		marker byte
		prefix string
	}{{app0, "JFIF\x00"}, {app0, "JFXX\x00"}, {app2, "ICC_PROFILE\x00"}, {app2, "MPF\x00"}, {app14, "Adobe"}} {
		if s.Marker == k.marker && bytes.HasPrefix(s.Data, []byte(k.prefix)) {
			return true
		}
	}
	return false
}

// OfMetadata is the JPEG whose Metadata segs are, in their order, for
// reading that: it has no profile.
func OfMetadata(segs []Placed) *JPEG {
	j := &JPEG{}
	for _, s := range segs {
		j.segs, j.at = append(j.segs, s.Segment), append(j.at, s.At)
	}
	return j
}

// Exif returns the TIFF structure of a JPEG's EXIF: the first APP1
// segment that begins as EXIF's does and holds the head of one -- or, if
// none does, the first that begins so, for its reader to refuse -- with those next to it that go on
// with it, put together, as ExifTool writes and reads EXIF too long for one
// segment: each begins as EXIF's does, but what follows is not the head of
// a TIFF structure, which would be another EXIF. nil if it has none.
func Exif(jpeg []byte) ([]byte, error) {
	j, err := Read(jpeg)
	if err != nil {
		return nil, err
	}
	return j.Exif(), nil
}

// Exif is Exif's, of segments read.
func (j *JPEG) Exif() []byte {
	var exif []byte
	last := -1    // the place of the last segment of it; -1 before the first
	head := false // whether it begins as a TIFF structure does
	for i, s := range j.segs {
		data, ok := afterExif(s.Data)
		if s.Marker != app1 || !ok {
			continue
		}
		tiff := bytes.HasPrefix(data, []byte("II*\x00")) || bytes.HasPrefix(data, []byte("MM\x00*"))
		if last < 0 || tiff && !head {
			// Capped, so that what is put after it is not written over the JPEG.
			exif, last, head = data[:len(data):len(data)], j.at[i], tiff
			continue
		}
		if !head {
			continue
		}
		if j.at[i] != last+1 || tiff {
			break
		}
		exif, last = append(exif, data...), j.at[i]
	}
	return exif
}

var xmpHeader = []byte("http://ns.adobe.com/xap/1.0/\x00")

// XMP returns a JPEG's XMP packets: of each APP1 segment that begins as
// XMP's does, the rest, but of one alike to one before it. A JPEG has one
// at most, as XMP has it; of two that differ, xmp.ReadCopies reads them as
// one packet of them both. nil if it has none. Extended XMP -- what did
// not fit in the one segment, in APP1 segments of another header -- is
// not read: Adobe's writers move to it the largest properties first
// (thumbnails, edit histories, depth maps), and none of those Shoebox
// reads.
func (j *JPEG) XMP() [][]byte {
	var packets [][]byte
	seen := map[string]bool{}
	for _, s := range j.segs {
		if s.Marker != app1 || !bytes.HasPrefix(s.Data, xmpHeader) {
			continue
		}
		p := s.Data[len(xmpHeader):]
		if !seen[string(p)] {
			seen[string(p)] = true
			packets = append(packets, p)
		}
	}
	return packets
}

// photoshopHeaders are how Photoshop's APP13 segments begin, and how far
// in their resources begin: of 3.0 on, just after; of 2.5, eight bytes
// after, as ExifTool reads both.
var photoshopHeaders = []struct {
	prefix string
	length int
}{
	{"Photoshop 3.0\x00", 14},
	{"Adobe_Photoshop2.5:", 27},
}

// Photoshop returns a JPEG's Photoshop image resources, where its IPTC is
// (iptc.Photoshop): of each run of APP13 segments next to each other that
// begin as Photoshop's do, alike, their resources put together in their
// order, as a writer splits resources too long for one segment across
// several. Runs apart are each their own, as ExifTool reads them; a run of
// no resources, of headers alone, is none. nil if it has none. What
// follows a header is taken to be resources, which iptc.Photoshop reads
// only if it is.
func (j *JPEG) Photoshop() [][]byte {
	var runs [][]byte
	last, lastHeader := -2, -1
	for i, s := range j.segs {
		if s.Marker != app13 {
			continue
		}
		for h, header := range photoshopHeaders {
			if !bytes.HasPrefix(s.Data, []byte(header.prefix)) || len(s.Data) < header.length {
				continue
			}
			if j.at[i] != last+1 || h != lastHeader {
				runs = append(runs, nil)
			}
			runs[len(runs)-1] = append(runs[len(runs)-1], s.Data[header.length:]...)
			last, lastHeader = j.at[i], h
		}
	}
	runs = slices.DeleteFunc(runs, func(r []byte) bool { return len(r) == 0 })
	if len(runs) == 0 {
		return nil
	}
	return runs
}

var iccHeader = []byte("ICC_PROFILE\x00")

// chunk is the most of a profile one APP2 segment holds: 65535 less the
// length's two bytes, the header's twelve and the chunk's number and count.
const chunk = 65535 - 2 - 12 - 2

// ICC returns a JPEG's colour profile, from its APP2 ICC_PROFILE segments
// put together in their order. nil if it has none; an error if those it
// has are not each of 1 to n, once, all saying n.
func ICC(jpeg []byte) ([]byte, error) {
	j, err := Read(jpeg)
	if err != nil {
		return nil, err
	}
	return j.ICC()
}

// ICC is ICC's, of segments read.
func (j *JPEG) ICC() ([]byte, error) {
	var parts [][]byte
	count := 0
	for _, s := range j.segs {
		if s.Marker != app2 || !bytes.HasPrefix(s.Data, iccHeader) {
			continue
		}
		d := s.Data[len(iccHeader):]
		if len(d) < 2 {
			return nil, errors.New("jpegseg: an ICC_PROFILE segment without its number")
		}
		seq, n := int(d[0]), int(d[1])
		if parts == nil {
			if n == 0 {
				return nil, errors.New("jpegseg: an ICC profile of no chunks")
			}
			count, parts = n, make([][]byte, n)
		}
		if n != count || seq < 1 || seq > count || parts[seq-1] != nil {
			return nil, fmt.Errorf("jpegseg: ICC_PROFILE chunk %d of %d, among chunks of %d", seq, n, count)
		}
		parts[seq-1] = d[2:]
	}
	for i, p := range parts {
		if p == nil {
			return nil, fmt.Errorf("jpegseg: ICC_PROFILE chunk %d of %d is missing", i+1, count)
		}
	}
	if parts == nil {
		return nil, nil
	}
	profile := bytes.Join(parts, nil)
	if len(profile) == 0 {
		// Segments of nothing: a profile that is there, and empty, which is
		// not the same as none.
		return nil, errors.New("jpegseg: an ICC profile of no bytes")
	}
	return profile, nil
}

// WithICC returns jpeg, which must have no ICC profile of its own, with
// profile written into it in APP2 segments, just after its start-of-image
// marker. The rest of it is as it was.
func WithICC(jpeg, profile []byte) ([]byte, error) {
	old, err := ICC(jpeg)
	if err != nil {
		return nil, err
	}
	if old != nil {
		return nil, errors.New("jpegseg: a JPEG with a profile of its own already")
	}
	if len(profile) == 0 {
		return nil, errors.New("jpegseg: an empty profile")
	}
	n := (len(profile) + chunk - 1) / chunk
	if n > 255 {
		return nil, fmt.Errorf("jpegseg: a profile of %d bytes, more than 255 segments hold", len(profile))
	}
	out := make([]byte, 0, len(jpeg)+len(profile)+n*18)
	out = append(out, jpeg[:2]...)
	for i := range n {
		part := profile[i*chunk : min((i+1)*chunk, len(profile))]
		size := 2 + len(iccHeader) + 2 + len(part)
		out = append(out, 0xff, app2, byte(size>>8), byte(size))
		out = append(out, iccHeader...)
		out = append(out, byte(i+1), byte(n))
		out = append(out, part...)
	}
	return append(out, jpeg[2:]...), nil
}
