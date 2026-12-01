// Package exif reads what Shoebox needs of a photo's EXIF: for now, the
// orientation its pixels are to be turned to. EXIF is a TIFF structure;
// what is read here is bounded by the bytes given, and anything that is
// not as the format says is refused, never guessed at.
package exif

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrNoOrientation is a TIFF structure with no orientation tag: the
// pixels are as they are to be shown (orientation 1).
var ErrNoOrientation = errors.New("exif: no orientation tag")

// tagOrientation is TIFF's Orientation tag, in IFD0.
const tagOrientation = 0x0112

// Orientation returns the Orientation tag of IFD0 of tiff, a TIFF
// structure as EXIF holds one: 1 to 8, as TIFF 6.0 numbers them.
func Orientation(tiff []byte) (int, error) {
	if len(tiff) < 8 {
		return 0, errors.New("exif: shorter than a TIFF header")
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0, fmt.Errorf("exif: byte order %q is neither II nor MM", tiff[:2])
	}
	if order.Uint16(tiff[2:]) != 42 {
		return 0, errors.New("exif: not a TIFF structure (no 42)")
	}
	ifd := uint64(order.Uint32(tiff[4:]))
	if ifd < 8 || ifd+2 > uint64(len(tiff)) {
		return 0, fmt.Errorf("exif: IFD0 at %d, outside the %d bytes", ifd, len(tiff))
	}
	n := uint64(order.Uint16(tiff[ifd:]))
	if ifd+2+n*12 > uint64(len(tiff)) {
		return 0, fmt.Errorf("exif: IFD0's %d entries run past the %d bytes", n, len(tiff))
	}
	// Every entry looked at: a second orientation, which TIFF does not
	// allow, may say otherwise than the first, and which is meant is not
	// guessed at.
	found := 0
	for i := range n {
		entry := tiff[ifd+2+i*12:][:12]
		if order.Uint16(entry) != tagOrientation {
			continue
		}
		if found != 0 {
			return 0, errors.New("exif: two orientations")
		}
		// SHORT (3), one of them, held in the entry itself.
		if typ, count := order.Uint16(entry[2:]), order.Uint32(entry[4:]); typ != 3 || count != 1 {
			return 0, fmt.Errorf("exif: an orientation of type %d and count %d, not one SHORT", typ, count)
		}
		v := int(order.Uint16(entry[8:]))
		if v < 1 || v > 8 {
			return 0, fmt.Errorf("exif: orientation %d, not 1 to 8", v)
		}
		found = v
	}
	if found == 0 {
		return 0, ErrNoOrientation
	}
	return found, nil
}
