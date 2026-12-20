package exif

import (
	"encoding/binary"
	"errors"
	"testing"
)

// Build writes a TIFF structure, in the byte order given, whose IFD0 holds
// the entries given: tag, type, count and the four bytes of the value.
func build(order binary.AppendByteOrder, entries ...[4]uint32) []byte {
	b := []byte("MM")
	if order == binary.LittleEndian {
		b = []byte("II")
	}
	b = order.AppendUint16(b, 42)
	b = order.AppendUint32(b, 8)
	b = order.AppendUint16(b, uint16(len(entries)))
	for _, e := range entries {
		b = order.AppendUint16(b, uint16(e[0]))
		b = order.AppendUint16(b, uint16(e[1]))
		b = order.AppendUint32(b, e[2])
		// A SHORT is held in the first two of the value's four bytes.
		b = order.AppendUint16(b, uint16(e[3]))
		b = append(b, 0, 0)
	}
	return order.AppendUint32(b, 0) // no next IFD
}

func TestOrientation(t *testing.T) {
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		for want := 1; want <= 8; want++ {
			// Among other tags, in either order.
			tiff := build(order, [4]uint32{0x010f, 2, 6, 0}, [4]uint32{tagOrientation, 3, 1, uint32(want)}, [4]uint32{0x0131, 2, 4, 0})
			if got, err := Orientation(tiff); err != nil || got != want {
				t.Errorf("%v %d: %d, %v", order, want, got, err)
			}
		}
	}
}

func TestNoOrientation(t *testing.T) {
	if _, err := Orientation(build(binary.BigEndian, [4]uint32{0x010f, 2, 6, 0})); !errors.Is(err, ErrNoOrientation) {
		t.Errorf("err = %v, want ErrNoOrientation", err)
	}
}

func TestOrientationRefuses(t *testing.T) {
	good := build(binary.LittleEndian, [4]uint32{tagOrientation, 3, 1, 6})
	for name, tiff := range map[string][]byte{
		"nothing":              nil,
		"short":                good[:7:7],
		"no byte order":        append([]byte("XX"), good[2:]...),
		"no 42":                append(append([]byte{}, good[:2]...), append([]byte{43, 0}, good[4:]...)...),
		"IFD past the end":     func() []byte { b := append([]byte{}, good...); b[4] = 200; return b }(),
		"entries past the end": good[: len(good)-10 : len(good)-10], // so none is read
		"a RATIONAL":           build(binary.LittleEndian, [4]uint32{tagOrientation, 5, 1, 6}),
		"an IFD":               build(binary.LittleEndian, [4]uint32{tagOrientation, 13, 1, 6}),
		"an ASCII":             build(binary.LittleEndian, [4]uint32{tagOrientation, 2, 1, 6}),
		"two of them":          build(binary.LittleEndian, [4]uint32{tagOrientation, 3, 2, 6}),
		"nine":                 build(binary.LittleEndian, [4]uint32{tagOrientation, 3, 1, 9}),
		"none":                 build(binary.LittleEndian, [4]uint32{tagOrientation, 3, 1, 0}),
	} {
		if v, err := Orientation(tiff); err == nil {
			t.Errorf("%s: %d, want refused", name, v)
		}
	}
}

func FuzzOrientation(f *testing.F) {
	f.Add(build(binary.LittleEndian, [4]uint32{tagOrientation, 3, 1, 6}))
	f.Add(build(binary.BigEndian, [4]uint32{0x010f, 2, 6, 0}, [4]uint32{tagOrientation, 3, 1, 8}))
	f.Add([]byte("MM\x00\x2a\xff\xff\xff\xff"))
	f.Fuzz(func(t *testing.T, tiff []byte) {
		v, err := Orientation(tiff)
		if err == nil && (v < 1 || v > 8) {
			t.Errorf("orientation %d, and no error", v)
		}
	})
}

// Two orientations, which TIFF does not allow, are refused if they differ:
// which is meant is not guessed at. Alike, of whatever type, they say one
// thing, as software that writes a tag again unchanged leaves them.
func TestTwoOrientations(t *testing.T) {
	for name, c := range map[string]struct {
		second [4]uint32
		want   int
	}{
		"differing":          {[4]uint32{tagOrientation, 3, 1, 3}, 0},
		"alike":              {[4]uint32{tagOrientation, 3, 1, 6}, 6},
		"alike, as a BYTE":   {[4]uint32{tagOrientation, 1, 1, 0x0600}, 6},
		"the second not 1-8": {[4]uint32{tagOrientation, 3, 1, 9}, 0},
	} {
		tiff := build(binary.BigEndian, [4]uint32{tagOrientation, 3, 1, 6}, c.second)
		got, err := Orientation(tiff)
		if c.want == 0 && err == nil || c.want != 0 && (err != nil || got != c.want) {
			t.Errorf("%s: %d, %v; want %d", name, got, err, c.want)
		}
	}
}

// An IFD0 cut short or miscounted has its orientation read of the entries
// within the bytes, as Read reads the rest -- if they are all in the order
// of their tags, and the orientation is not the last of them, so that no
// second orientation was cut off.
func TestOrientationOfIFDCutShort(t *testing.T) {
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		put := func(b []byte, v uint16) {
			if order == binary.LittleEndian {
				binary.LittleEndian.PutUint16(b, v)
			} else {
				binary.BigEndian.PutUint16(b, v)
			}
		}
		// In the order of their tags: Make, Orientation, XResolution.
		sorted := build(order, [4]uint32{0x010f, 2, 3, 0}, [4]uint32{tagOrientation, 3, 1, 6}, [4]uint32{0x011a, 3, 1, 72})
		miscounted := append([]byte{}, sorted...)
		put(miscounted[8:], 5)
		if got, err := Orientation(miscounted); err != nil || got != 6 {
			t.Errorf("%v, miscounted: %d, %v", order, got, err)
		}
		// Cut into the third entry, five bytes in, and ten: the second, the
		// orientation, is followed by none within the bytes.
		for _, into := range []int{5, 10} {
			end := 8 + 2 + 2*12 + into
			if got, err := Orientation(sorted[:end:end]); !errors.Is(err, ErrCutShort) {
				t.Errorf("%v, the orientation last, cut %d bytes into the third: %d, %v; want ErrCutShort", order, into, got, err)
			}
		}
		// With a fourth, cut into: the third, of a later tag, follows it.
		four := build(order, [4]uint32{0x010f, 2, 3, 0}, [4]uint32{tagOrientation, 3, 1, 6}, [4]uint32{0x011a, 3, 1, 72}, [4]uint32{0x011b, 3, 1, 72})
		end := 8 + 2 + 3*12 + 5
		if got, err := Orientation(four[:end:end]); err != nil || got != 6 {
			t.Errorf("%v, followed by a later tag, cut short: %d, %v", order, got, err)
		}
		// Not in the order of their tags, as early writers leave them: the
		// entry after the orientation, of an earlier tag, says nothing of
		// what was cut off -- here, a second orientation.
		unsorted := build(order, [4]uint32{tagOrientation, 3, 1, 6}, [4]uint32{0x010f, 2, 3, 0}, [4]uint32{tagOrientation, 3, 1, 3}, [4]uint32{0x0110, 2, 3, 0})
		if _, err := Orientation(unsorted); err == nil {
			t.Errorf("%v, two orientations, whole: not refused", order)
		}
		end = 8 + 2 + 2*12 + 6
		if got, err := Orientation(unsorted[:end:end]); !errors.Is(err, ErrCutShort) {
			t.Errorf("%v, unsorted, cut before the second orientation: %d, %v; want ErrCutShort", order, got, err)
		}
		// Out of order before the orientation, or after it, though the entry
		// just after it is of a later tag.
		for name, es := range map[string][][4]uint32{
			"out of order before":         {{0x011b, 3, 1, 72}, {tagOrientation, 3, 1, 6}, {0x011a, 3, 1, 72}, {tagOrientation, 3, 1, 3}},
			"an orientation twice, alike": {{0x010f, 2, 3, 0}, {tagOrientation, 3, 1, 6}, {tagOrientation, 3, 1, 6}, {0x011a, 3, 1, 72}, {0x011b, 3, 1, 72}},
			"out of order after":          {{tagOrientation, 3, 1, 6}, {0x011a, 3, 1, 72}, {0x010f, 2, 3, 0}, {tagOrientation, 3, 1, 3}},
		} {
			b := build(order, es...)
			end := 8 + 2 + (len(es)-1)*12 + 6
			if got, err := Orientation(b[:end:end]); !errors.Is(err, ErrCutShort) {
				t.Errorf("%v, %s, cut short: %d, %v; want ErrCutShort", order, name, got, err)
			}
		}
	}
}

// An orientation of any unsigned type, BYTE, SHORT or LONG, is read, as
// TIFF has a reader take one.
func TestOrientationOfAnyUnsignedType(t *testing.T) {
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		for typ, value := range map[uint16][]byte{
			1: {6, 0, 0, 0},
			3: order.AppendUint16([]byte{}, 6),
			4: order.AppendUint32([]byte{}, 6),
		} {
			tiff := build(order, [4]uint32{tagOrientation, uint32(typ), 1, 0})
			copy(tiff[8+2+8:], append(value, 0, 0, 0, 0)[:4])
			if got, err := Orientation(tiff); err != nil || got != 6 {
				t.Errorf("%v, type %d: %d, %v", order, typ, got, err)
			}
		}
	}
}

// An IFD0 cut short with no orientation in what there is of it is not
// taken to have none: the orientation may have been cut off.
func TestOrientationCutOff(t *testing.T) {
	tiff := build(binary.LittleEndian, [4]uint32{0x010f, 2, 3, 0}, [4]uint32{tagOrientation, 3, 1, 6})
	cut := tiff[: 8+2+12+6 : 8+2+12+6]
	if _, err := Orientation(cut); !errors.Is(err, ErrCutShort) {
		t.Errorf("cut short: %v, want ErrCutShort", err)
	}
	whole := build(binary.LittleEndian, [4]uint32{0x010f, 2, 3, 0})
	if _, err := Orientation(whole); !errors.Is(err, ErrNoOrientation) {
		t.Errorf("whole: %v, want ErrNoOrientation", err)
	}
}
