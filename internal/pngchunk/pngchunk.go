// Package pngchunk reads what Shoebox needs of a PNG besides its pixels:
// its colour profile (iCCP) and its EXIF (eXIf), as macOS's sips writes
// them when it decodes a photo for Shoebox. Only the bytes given are read;
// each chunk's CRC is checked but the image data's, which is the image
// decoder's to read and check; a file that is not as the format says is
// refused.
package pngchunk

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

var signature = []byte("\x89PNG\r\n\x1a\n")

// ErrCutShort is a PNG that ends before its IEND, or in a chunk.
var ErrCutShort = errors.New("pngchunk: cut short")

// MaxProfile is the most an iCCP chunk's profile may come to, inflated:
// far past any real profile, and short of letting a small chunk inflate
// into a large allocation.
const MaxProfile = 4 << 20

// Chunk is one chunk: its type and its data.
type Chunk struct {
	Type string
	Data []byte
}

// Chunks returns a PNG's chunks, up to and including IEND. The CRCs of
// IDAT chunks are not checked: they are most of a PNG, and the image
// decoder, which reads them, checks them as it reads.
func Chunks(png []byte) ([]Chunk, error) {
	var chunks []Chunk
	err := walk(png, func([]byte) bool { return true }, func(typ, data []byte) bool {
		chunks = append(chunks, Chunk{string(typ), data})
		return true
	})
	if err != nil {
		return nil, err
	}
	return chunks, nil
}

// walk hands fn each of a PNG's chunks, its type and its data, in their
// order, up to and including IEND, and keeps none of them; fn returning
// false stops it there, with no error. The CRC of each chunk checked says
// it is wanted is checked, but for IDAT's (Chunks).
func walk(png []byte, checked func(typ []byte) bool, fn func(typ, data []byte) bool) error {
	if !bytes.HasPrefix(png, signature) {
		return errors.New("pngchunk: not a PNG (no signature)")
	}
	for at := len(signature); ; {
		if at+12 > len(png) {
			return fmt.Errorf("%w: it ends before IEND", ErrCutShort)
		}
		n := uint64(binary.BigEndian.Uint32(png[at:]))
		if n > 1<<31-1 {
			return fmt.Errorf("pngchunk: a chunk of %d bytes, more than a chunk may be", n)
		}
		if uint64(at)+12+n > uint64(len(png)) {
			return fmt.Errorf("%w: a chunk of %d bytes runs past the end", ErrCutShort, n)
		}
		typ := png[at+4 : at+8]
		data := png[at+8 : at+8+int(n)]
		crc := binary.BigEndian.Uint32(png[at+8+int(n):])
		if string(typ) != "IDAT" && checked(typ) && crc32.Update(crc32.ChecksumIEEE(typ), crc32.IEEETable, data) != crc {
			return fmt.Errorf("pngchunk: chunk %q fails its CRC", typ)
		}
		if !fn(typ, data) {
			return nil
		}
		at += 12 + int(n)
		if string(typ) == "IEND" {
			return nil
		}
	}
}

// kept reports whether Read keeps chunks of this type, and checks them.
func kept(typ []byte) bool {
	switch string(typ) {
	case "iCCP", "cICP", "gAMA", "cHRM", "sRGB", "eXIf", "PLTE":
		return true
	}
	return false
}

// PNG is a PNG's chunks, read and checked once.
type PNG struct {
	chunks []Chunk
}

// Read reads a PNG's chunks, keeping only those it is asked for: the
// colour chunks, eXIf, and the first PLTE and IDAT, where colour chunks
// stop counting (colourChunk). A PNG of many other chunks costs nothing
// held. The CRCs of those it keeps are checked; of the others, which it
// does not read, they are the image decoder's to check, so that one of
// them failing does not lose what these say (as the photo's colour, when
// the system is to decode it).
func Read(png []byte) (*PNG, error) {
	var chunks []Chunk
	plte, idat := false, false
	err := walk(png, kept, func(typ, data []byte) bool {
		switch string(typ) {
		case "iCCP", "cICP", "gAMA", "cHRM", "sRGB", "eXIf":
		case "PLTE":
			if plte {
				return true
			}
			plte = true
		case "IDAT":
			if idat {
				return true
			}
			idat = true
		default:
			return true
		}
		chunks = append(chunks, Chunk{string(typ), data})
		return true
	})
	if err != nil {
		return nil, err
	}
	return &PNG{chunks}, nil
}

// ReadColour reads a damaged PNG's colour chunks: those before its first
// PLTE or IDAT, which the format puts them before, as far as the header
// of that, and no further -- what is past it, cut short or failing its
// CRC, does not change what they say. A colour chunk failing its CRC is
// passed over, and named among those that did (failed), so that what the
// others say is still read: whether it matters is the caller's to judge.
// False if it cannot be read as far as its palette or its image data.
func ReadColour(png []byte) (p *PNG, failed []string, ok bool) {
	if !bytes.HasPrefix(png, signature) {
		return nil, nil, false
	}
	var chunks []Chunk
	for at := len(signature); at+8 <= len(png); {
		n := uint64(binary.BigEndian.Uint32(png[at:]))
		typ := string(png[at+4 : at+8])
		if typ == "PLTE" || typ == "IDAT" {
			// Reached: what it holds, there or not, is not read.
			return &PNG{append(chunks, Chunk{typ, nil})}, failed, true
		}
		if n > 1<<31-1 || uint64(at)+12+n > uint64(len(png)) {
			return nil, nil, false
		}
		data := png[at+8 : at+8+int(n)]
		switch typ {
		case "iCCP", "cICP", "gAMA", "cHRM", "sRGB":
			crc := binary.BigEndian.Uint32(png[at+8+int(n):])
			if crc32.Update(crc32.ChecksumIEEE([]byte(typ)), crc32.IEEETable, data) != crc {
				failed = append(failed, typ)
			} else {
				chunks = append(chunks, Chunk{typ, data})
			}
		}
		at += 12 + int(n)
	}
	return nil, nil, false
}

func (p *PNG) chunk(typ string) []byte {
	for _, c := range p.chunks {
		if c.Type == typ {
			return c.Data
		}
	}
	return nil
}

// colourChunk is a chunk that says what the PNG's colour is, which the
// format places before its palette and its image data: one after either
// is out of place, and passed over, as libpng and browsers pass over it.
func (p *PNG) colourChunk(typ string) []byte {
	for _, c := range p.chunks {
		if c.Type == "IDAT" || c.Type == "PLTE" {
			return nil
		}
		if c.Type == typ {
			return c.Data
		}
	}
	return nil
}

// ICC returns the PNG's colour profile, from its iCCP chunk: nil if it has
// none.
func (p *PNG) ICC() ([]byte, error) {
	data := p.colourChunk("iCCP")
	if data == nil {
		return nil, nil
	}
	// A name of 1 to 79 bytes, a NUL, the method (0: zlib), the profile.
	name, rest, ok := bytes.Cut(data, []byte{0})
	if !ok || len(name) < 1 || len(name) > 79 || len(rest) < 1 || rest[0] != 0 {
		return nil, errors.New("pngchunk: an iCCP chunk not as the format says")
	}
	z, err := zlib.NewReader(bytes.NewReader(rest[1:]))
	if err != nil {
		return nil, fmt.Errorf("pngchunk: iCCP: %w", err)
	}
	profile, err := io.ReadAll(io.LimitReader(z, MaxProfile+1))
	if err != nil {
		return nil, fmt.Errorf("pngchunk: iCCP: %w", err)
	}
	if len(profile) > MaxProfile {
		return nil, fmt.Errorf("pngchunk: an iCCP profile of more than %d bytes", MaxProfile)
	}
	if len(profile) == 0 {
		return nil, errors.New("pngchunk: an iCCP profile of no bytes")
	}
	return profile, nil
}

// Exif returns the PNG's EXIF, from its eXIf chunk -- a TIFF structure,
// as in a JPEG's EXIF but without its header: nil if it has none.
func (p *PNG) Exif() []byte {
	return p.chunk("eXIf")
}

// Colour is what a PNG says of its colour besides its profile.
type Colour struct {
	// CICP holds its cICP chunk's colour primaries, transfer function,
	// matrix and range, if it has one; cICP comes before iCCP.
	CICP *[4]byte
	// Gamma is its gAMA chunk's gamma, times 100000 (0 for none), and
	// Chromaticities its cHRM chunk's white point and primaries, times
	// 100000 (nil for none): iCCP and sRGB come before both.
	Gamma          uint32
	Chromaticities []uint32
	// SRGB: it has an sRGB chunk.
	SRGB bool
}

// Colour returns what the PNG says of its colour besides its profile.
func (p *PNG) Colour() Colour {
	var c Colour
	if d := p.colourChunk("cICP"); len(d) == 4 {
		c.CICP = &[4]byte{d[0], d[1], d[2], d[3]}
	}
	if d := p.colourChunk("gAMA"); len(d) == 4 {
		c.Gamma = binary.BigEndian.Uint32(d)
	}
	if d := p.colourChunk("cHRM"); len(d) == 32 {
		for i := range 8 {
			c.Chromaticities = append(c.Chromaticities, binary.BigEndian.Uint32(d[4*i:]))
		}
	}
	c.SRGB = p.colourChunk("sRGB") != nil
	return c
}

// ErrIDATApart is a PNG whose IDAT chunks have another between them:
// its image data, which the format has in consecutive IDATs, ends at the
// first of them for a decoder, which fills the rows after it with black
// (as sips does) or refuses it (as Go does).
var ErrIDATApart = errors.New("pngchunk: its IDAT chunks have another chunk between them")

// ImageOnly is a PNG with only the chunks its image is made of -- IHDR,
// PLTE, IDAT and IEND -- for a decoder to read, and check: whether its
// image is whole, whatever is damaged outside it. Of the PNG's own bytes,
// not copied. Refused if its chunks are not whole up to its IEND, or its
// IDATs are apart (ErrIDATApart): left out, a chunk between them would
// join what a decoder of the PNG itself does not.
func ImageOnly(png []byte) (io.Reader, error) {
	if !bytes.HasPrefix(png, signature) {
		return nil, errors.New("pngchunk: not a PNG (no signature)")
	}
	var parts []io.Reader
	run := 0                   // where the bytes kept since the last chunk left out begin
	idat, past := false, false // an IDAT seen; a chunk past the IDATs seen
	for at := len(signature); ; {
		if at+12 > len(png) {
			return nil, fmt.Errorf("%w: it ends before IEND", ErrCutShort)
		}
		n := uint64(binary.BigEndian.Uint32(png[at:]))
		if n > 1<<31-1 || uint64(at)+12+n > uint64(len(png)) {
			return nil, fmt.Errorf("%w: a chunk of %d bytes runs past the end", ErrCutShort, n)
		}
		typ := string(png[at+4 : at+8])
		end := at + 12 + int(n)
		switch {
		case typ == "IDAT" && past:
			return nil, ErrIDATApart
		case typ == "IDAT":
			idat = true
		case idat:
			past = true
		}
		switch typ {
		case "IHDR", "PLTE", "IDAT", "IEND":
		default:
			if at > run {
				parts = append(parts, bytes.NewReader(png[run:at]))
			}
			run = end
		}
		at = end
		if typ == "IEND" {
			return io.MultiReader(append(parts, bytes.NewReader(png[run:at]))...), nil
		}
	}
}

// EndsWithoutIEND reports whether a PNG's chunks are each whole, and end
// at the end of its bytes, with no IEND: a PNG lacking only that.
func EndsWithoutIEND(png []byte) bool {
	if !bytes.HasPrefix(png, signature) {
		return false
	}
	at := len(signature)
	for at+12 <= len(png) {
		n := uint64(binary.BigEndian.Uint32(png[at:]))
		if n > 1<<31-1 || uint64(at)+12+n > uint64(len(png)) {
			return false
		}
		if string(png[at+4:at+8]) == "IEND" {
			return false
		}
		at += 12 + int(n)
	}
	return at == len(png) && at > len(signature)
}
