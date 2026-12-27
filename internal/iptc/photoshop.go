package iptc

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// resourceIPTC is the Photoshop image resource that holds IPTC-IIM records.
const resourceIPTC = 0x0404

var photoshop = []byte("8BIM")

// signed reports whether b begins with a resource's signature: Photoshop's,
// or one of those other programs gave theirs, in resources of the same
// form among Photoshop's -- ImageReady's MeSa, PhotoDeluxe's PHUT, and
// AgHg and DCSR -- as ExifTool reads them.
func signed(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	switch string(b[:4]) {
	case "8BIM", "MeSa", "PHUT", "AgHg", "DCSR":
		return true
	}
	return false
}

// Photoshop returns the IPTC-IIM records of Photoshop image resources, as
// a JPEG's APP13 segments hold them (jpegseg), in runs read each on its
// own: resources, each a signature ("8BIM" for Photoshop's own, signed),
// its number, its name (a Pascal string, padded to an even length), the
// size of its data, and the data, padded to an even length. nil if there
// are none. Resources are read up to one that is not as the format says,
// but for a pad byte left out, which writers leave out: the next resource
// is looked for where it would be without it too.
//
// A JPEG has one IPTC resource, as a writer writes it. Of two, the same
// but for the NULs that pad them out, the longest is given, as NULs at
// the end may be the last dataset's own, and a shorter copy cut short in
// them (Read); of two that differ otherwise, neither, and an error: which
// is meant is not plain, and no writer is known to write two. (One of
// nothing, or of NULs alone, is none.) They are not told alike as read,
// as a property's copies are: each such rule tried found new ways to be
// wrong, and of two whole records there is no need of one.
func Photoshop(runs ...[]byte) ([]byte, error) {
	// found's records, and them without the NULs at their end, trimmed
	// once.
	var found, trimmed []byte
	for _, irb := range runs {
		for at := 0; at < len(irb) && signed(irb[at:]); {
			data, next, ok := resource(irb, at)
			if !ok {
				break
			}
			if bytes.HasPrefix(irb[at:], photoshop) && binary.BigEndian.Uint16(irb[at+4:]) == resourceIPTC {
				switch t := bytes.TrimRight(data, "\x00"); {
				case len(t) == 0:
				case found == nil:
					found, trimmed = data, t
				case !bytes.Equal(t, trimmed):
					return nil, errors.New("iptc: two IPTC resources, which differ")
				case len(data) > len(found):
					found = data
				}
			}
			at = next
		}
	}
	// Of a full slice, so that an append to it copies, and does not write
	// over the resources after it in the caller's bytes.
	return found[:len(found):len(found)], nil
}

// resource is the data of the resource at irb[at], which begins with its
// signature, and where the next begins: of one cut short, what of its
// data there is; not ok if its head, before its data, is cut.
func resource(irb []byte, at int) (data []byte, next int, ok bool) {
	at += 6
	if at >= len(irb) {
		return nil, 0, false
	}
	name := 1 + int(irb[at])
	at += name + name%2
	if at+4 > len(irb) {
		return nil, 0, false
	}
	n := binary.BigEndian.Uint32(irb[at:])
	at += 4
	if uint64(n) > uint64(len(irb)-at) {
		// Cut short: what of it there is, as the last; Read reads the
		// datasets before the cut, and says it was cut (CutShort).
		return irb[at:], len(irb), true
	}
	end := at + int(n)
	next = end + int(n%2)
	if n%2 == 1 && signed(irb[end:]) {
		// Not padded: the next resource is just after it.
		next = end
	}
	return irb[at:end], next, true
}
