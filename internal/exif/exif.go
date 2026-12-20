// Package exif reads what Shoebox needs of a photo's EXIF: the
// orientation its pixels are to be turned to (Orientation), and what it
// says of the photo's description, camera, time and place (Read). EXIF is
// a TIFF structure; what is read here is bounded by the bytes given. What
// a writer plainly meant is taken, as from a structure cut short or
// miscounted; what is not plain is not guessed at, but refused -- the
// orientation whole, since a photo shown wrong is worse than one shown as
// stored, and Read's fields each on its own (Metadata).
package exif

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrNoOrientation is a TIFF structure with no orientation tag: the
// pixels are as they are to be shown (orientation 1).
var ErrNoOrientation = errors.New("exif: no orientation tag")

// ErrCutShort is an IFD0 that runs past the bytes, of whose entries within
// them none is the orientation, or not all in the order of their tags, or
// the orientation is the last: it, or a second, may have been in those cut
// off, so how the pixels are to be shown is not known.
var ErrCutShort = errors.New("exif: IFD0 cut short, and an orientation may be in what was cut off")

// tagOrientation is TIFF's Orientation tag, in IFD0.
const tagOrientation = 0x0112

// Orientation returns the Orientation tag of IFD0 of tiff, a TIFF
// structure as EXIF holds one: 1 to 8, as TIFF 6.0 numbers them, of one
// unsigned integer of any type (BYTE, SHORT or LONG), as TIFF has a reader
// take one.
func Orientation(tiff []byte) (int, error) {
	order, off, err := header(tiff)
	if err != nil {
		return 0, err
	}
	n, whole, err := entries(tiff, order, off)
	if err != nil {
		return 0, err
	}
	r := reader{b: tiff, order: order}
	// Every entry looked at: a second orientation, which TIFF does not
	// allow, may say otherwise than the first, and which is meant is not
	// guessed at. One of the same value, of whatever unsigned type --
	// software that writes a tag again, unchanged -- says nothing the first
	// did not. (Read, for its fields of every type, asks of a tag twice the
	// same type, count and bytes; an orientation is a number, and is asked
	// only that.)
	found, at, sorted, last := 0, uint64(0), true, uint16(0)
	for i := range n {
		raw := tiff[off+2+i*12:][:12]
		tag := order.Uint16(raw)
		if i > 0 && tag <= last {
			sorted = false
		}
		last = tag
		if tag != tagOrientation {
			continue
		}
		v, ok := r.unsigned(r.entry(raw))
		if !ok {
			return 0, fmt.Errorf("exif: an orientation of type %d and count %d, not one unsigned integer", order.Uint16(raw[2:]), order.Uint32(raw[4:]))
		}
		if v < 1 || v > 8 {
			return 0, fmt.Errorf("exif: orientation %d, not 1 to 8", v)
		}
		if found != 0 && int(v) != found {
			return 0, errors.New("exif: two orientations, which differ")
		}
		found, at = int(v), i
	}
	// Of an IFD0 cut short, an orientation may have a second after it, cut
	// off -- unless every entry within the bytes is of a later tag than the
	// one before it, as TIFF has them, and the orientation is not the last
	// of them: in an IFD0 that keeps that order, a second would follow the
	// first. Not in one that does not, as many early writers leave it.
	switch {
	case !whole && (found == 0 || !sorted || at == n-1):
		return 0, ErrCutShort
	case found == 0:
		return 0, ErrNoOrientation
	}
	return found, nil
}

// header reads a TIFF header: its byte order, and where IFD0 is.
func header(tiff []byte) (binary.ByteOrder, uint64, error) {
	if len(tiff) < 8 {
		return nil, 0, errors.New("exif: shorter than a TIFF header")
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return nil, 0, fmt.Errorf("exif: byte order %q is neither II nor MM", tiff[:2])
	}
	if order.Uint16(tiff[2:]) != 42 {
		return nil, 0, errors.New("exif: not a TIFF structure (no 42)")
	}
	return order, uint64(order.Uint32(tiff[4:])), nil
}

// entries is the number of entries of the IFD at off that are within the
// bytes: all it says it has, or, of one cut short or miscounted, those
// that fit; whole reports which. An IFD not within the bytes at all is an
// error.
func entries(tiff []byte, order binary.ByteOrder, off uint64) (n uint64, whole bool, err error) {
	if off < 8 || off+2 > uint64(len(tiff)) {
		return 0, false, fmt.Errorf("exif: an IFD at %d, outside the %d bytes", off, len(tiff))
	}
	said, fit := uint64(order.Uint16(tiff[off:])), (uint64(len(tiff))-off-2)/12
	return min(said, fit), said <= fit, nil
}
