// Package pngchunk reads what Shoebox needs of a PNG besides its pixels:
// its colour profile (iCCP) and its EXIF (eXIf), as macOS's sips writes
// them when it decodes a photo for Shoebox. Only the bytes given are read;
// each chunk's CRC is checked; a file that is not as the format says is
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

// MaxProfile is the most an iCCP chunk's profile may come to, inflated:
// far past any real profile, and short of letting a small chunk inflate
// into a large allocation.
const MaxProfile = 4 << 20

// Chunk is one chunk: its type and its data.
type Chunk struct {
	Type string
	Data []byte
}

// Chunks returns a PNG's chunks, up to and including IEND.
func Chunks(png []byte) ([]Chunk, error) {
	if !bytes.HasPrefix(png, signature) {
		return nil, errors.New("pngchunk: not a PNG (no signature)")
	}
	var chunks []Chunk
	for at := len(signature); ; {
		if at+12 > len(png) {
			return nil, errors.New("pngchunk: ends before IEND")
		}
		n := uint64(binary.BigEndian.Uint32(png[at:]))
		if n > 1<<31-1 || uint64(at)+12+n > uint64(len(png)) {
			return nil, fmt.Errorf("pngchunk: a chunk of %d bytes runs past the end", n)
		}
		typ := png[at+4 : at+8]
		data := png[at+8 : at+8+int(n)]
		crc := binary.BigEndian.Uint32(png[at+8+int(n):])
		if crc32.Update(crc32.ChecksumIEEE(typ), crc32.IEEETable, data) != crc {
			return nil, fmt.Errorf("pngchunk: chunk %q fails its CRC", typ)
		}
		chunks = append(chunks, Chunk{string(typ), data})
		at += 12 + int(n)
		if string(typ) == "IEND" {
			return chunks, nil
		}
	}
}

// ICC returns a PNG's colour profile, from its iCCP chunk: nil if it has
// none.
func ICC(png []byte) ([]byte, error) {
	chunks, err := Chunks(png)
	if err != nil {
		return nil, err
	}
	for _, c := range chunks {
		if c.Type != "iCCP" {
			continue
		}
		// A name of 1 to 79 bytes, a NUL, the method (0: zlib), the profile.
		name, rest, ok := bytes.Cut(c.Data, []byte{0})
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
		return profile, nil
	}
	return nil, nil
}

// Exif returns a PNG's EXIF, from its eXIf chunk -- a TIFF structure, as
// in a JPEG's EXIF but without its header: nil if it has none.
func Exif(png []byte) ([]byte, error) {
	chunks, err := Chunks(png)
	if err != nil {
		return nil, err
	}
	for _, c := range chunks {
		if c.Type == "eXIf" {
			return c.Data, nil
		}
	}
	return nil, nil
}

// Colour says which of the chunks that give a PNG's colour, other than
// iCCP, it has: cICP (which takes precedence over iCCP), gAMA and cHRM
// (which iCCP and sRGB take precedence over), and sRGB.
func Colour(png []byte) (cicp, gama, chrm, srgb bool, err error) {
	chunks, err := Chunks(png)
	if err != nil {
		return false, false, false, false, err
	}
	for _, c := range chunks {
		switch c.Type {
		case "cICP":
			cicp = true
		case "gAMA":
			gama = true
		case "cHRM":
			chrm = true
		case "sRGB":
			srgb = true
		}
	}
	return cicp, gama, chrm, srgb, nil
}
