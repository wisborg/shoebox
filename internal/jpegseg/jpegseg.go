// Package jpegseg reads the segments of a JPEG file's header -- where its
// EXIF and its colour profile are -- and writes a colour profile into a
// JPEG Shoebox encoded. Only the bytes given are read, and a file that is
// not as the format says is refused.
package jpegseg

import (
	"bytes"
	"errors"
	"fmt"
)

// Markers.
const (
	soi  = 0xd8
	eoi  = 0xd9
	sos  = 0xda
	app1 = 0xe1
	app2 = 0xe2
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

var exifHeader = []byte("Exif\x00\x00")

// JPEG is a JPEG's segments, read once, for its EXIF and its profile.
type JPEG struct {
	segs []Segment
}

// Read reads a JPEG's segments (Segments), keeping only those its EXIF and
// its profile are in (APP1, APP2).
func Read(jpeg []byte) (*JPEG, error) {
	var segs []Segment
	err := Walk(jpeg, func(s Segment) bool {
		if s.Marker == app1 || s.Marker == app2 {
			segs = append(segs, s)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return &JPEG{segs}, nil
}

// Exif returns the TIFF structure of a JPEG's EXIF: the first APP1
// segment that begins as EXIF's does. nil if it has none.
func Exif(jpeg []byte) ([]byte, error) {
	j, err := Read(jpeg)
	if err != nil {
		return nil, err
	}
	return j.Exif(), nil
}

// Exif is Exif's, of segments read.
func (j *JPEG) Exif() []byte {
	for _, s := range j.segs {
		if s.Marker == app1 && bytes.HasPrefix(s.Data, exifHeader) {
			return s.Data[len(exifHeader):]
		}
	}
	return nil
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
