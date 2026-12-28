// Package pngchunk reads what Shoebox needs of a PNG besides its pixels:
// its colour profile (iCCP) and its EXIF (eXIf), as macOS's sips writes
// them when it decodes a photo for Shoebox -- and, of a PNG damaged
// outside its image, whether its image is whole (ImageOf, Check), without
// decoding it; and the metadata of a photo that is a PNG (MetadataChunks, Metadata). Only
// the bytes given are read. Read checks the CRC of each
// chunk it keeps, and leaves the image data's to the image decoder; ImageOf
// and Check check those of the image's own chunks, and pass over the
// others, damaged or not -- but a second IHDR, which the system does not
// read past (ErrSecondIHDR). A file that is not as the format says is
// refused.
package pngchunk

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"slices"
	"strings"
)

var signature = []byte("\x89PNG\r\n\x1a\n")

// ErrCutShort is a PNG that ends before its IEND, or in a chunk -- or one
// a chunk's length, damaged, runs past the end of (but for one past what
// any chunk may be, which is damaged, not cut short).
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

// MetadataChunks hands fn each chunk a PNG's metadata may be in (eXIf, and
// text: tEXt, zTXt, iTXt), whatever is in it, with its place among all of
// the PNG's, for keeping: what Metadata does not read yet, it may later. A
// chunk failing its CRC is given as damaged, which is not for Metadata, and
// is an error, as chunks cut short are, past which there may have been more. (A PNG lacking only its IEND lacks no metadata.)
//
// Apart from Read, which refuses a PNG for any chunk it keeps being
// damaged, as it is asked for the colour the photo is shown in.
func MetadataChunks(png []byte, fn func(at int, c Chunk, damaged bool)) error {
	if !bytes.HasPrefix(png, signature) {
		return errors.New("pngchunk: not a PNG (no signature)")
	}
	var damaged error // the first: a file may have millions
	for at, n := len(signature), 0; at < len(png); n++ {
		typ, data, end, err := chunkAt(png, at)
		if err != nil {
			return errors.Join(damaged, err)
		}
		switch typ {
		case "IEND":
			return damaged
		case "eXIf", "tEXt", "zTXt", "iTXt":
			err := checked(png, at)
			if damaged == nil {
				damaged = err
			}
			fn(n, Chunk{typ, data}, err != nil)
		}
		at = end
	}
	return damaged
}

// Metadata reads the chunks of MetadataChunks, in their order: the PNG's
// EXIF, a TIFF structure, from its first eXIf chunk, and its XMP packets,
// from its iTXt chunks of XMP's keyword, but one alike to one before it;
// nil for what it has none of. If one of its XMP chunks is not as the
// format says, it gives none, and an error, as which of its packets is
// meant is not known without it. The packets come to no more than limit
// bytes, those compressed as inflated, and to no more than maxPackets: more
// are none, and an error.
//
// Metadata written as hexadecimal text, in a text chunk named "Raw profile
// type" and its kind, as ImageMagick writes it, and ExifTool a PNG's IPTC,
// is not read (docs/plan.md, "Decided"); that there is some is an error.
func Metadata(chunks []Chunk, limit int) (exif []byte, xmp [][]byte, err error) {
	var errs []error
	total, bad, raw := 0, false, false
	for _, c := range chunks {
		switch {
		case c.Type == "eXIf" && exif == nil:
			exif = c.Data
		case c.Type == "iTXt" && !bad && bytes.HasPrefix(c.Data, xmpKeyword):
			packet, err := internationalText(c.Data[len(xmpKeyword):], limit-total)
			total += len(packet)
			if err == nil && (len(packet) == 0 || slices.ContainsFunc(xmp, func(p []byte) bool { return bytes.Equal(p, packet) })) {
				break
			}
			if err == nil && len(xmp) == maxPackets {
				err = fmt.Errorf("pngchunk: more than %d XMP packets", maxPackets)
			}
			if err != nil {
				xmp, bad = nil, true
				errs = append(errs, err)
				break
			}
			xmp = append(xmp, packet)
		case !raw && rawProfile(c.Data):
			raw = true
			errs = append(errs, errors.New("pngchunk: metadata in a \"Raw profile type\" text chunk, which is not read"))
		}
	}
	return exif, xmp, errors.Join(errs...)
}

// rawProfile reports whether a chunk of MetadataChunks is a text chunk of
// metadata as hexadecimal text (Metadata); one of a colour profile is not.
func rawProfile(data []byte) bool {
	name, ok := bytes.CutPrefix(data, []byte("Raw profile type "))
	name, _, ended := bytes.Cut(name, []byte{0})
	if !ok || !ended {
		return false
	}
	switch strings.ToLower(string(name)) {
	case "exif", "app1", "xmp", "iptc", "8bim":
		return true
	}
	return false
}

// maxPackets is the most XMP packets read of a PNG, which should have one:
// each is compared with those before it, so that without a limit a small
// file of many would take hours.
const maxPackets = 100

// xmpKeyword begins an iTXt chunk that holds an XMP packet (XMP's
// specification, part 3), with the NUL that ends it.
var xmpKeyword = []byte("XML:com.adobe.xmp\x00")

// internationalText is the text of an iTXt chunk, data being what follows
// its keyword: whether the text is compressed, how (0: zlib), a language
// and a translated keyword, each ended by a NUL, and the text; of at most
// limit bytes.
func internationalText(data []byte, limit int) ([]byte, error) {
	bad := errors.New("pngchunk: an iTXt chunk not as the format says")
	if len(data) < 2 || data[0] > 1 || data[0] == 1 && data[1] != 0 {
		return nil, bad
	}
	compressed, text := data[0] == 1, data[2:]
	for range 2 {
		_, rest, ok := bytes.Cut(text, []byte{0})
		if !ok {
			return nil, bad
		}
		text = rest
	}
	if compressed {
		z, err := zlib.NewReader(bytes.NewReader(text))
		if err == nil {
			text, err = io.ReadAll(io.LimitReader(z, int64(limit)+1))
		}
		if err != nil {
			return nil, fmt.Errorf("pngchunk: iTXt: %w", err)
		}
	}
	if len(text) > limit {
		return nil, fmt.Errorf("pngchunk: XMP of more than the %d bytes it may be", limit)
	}
	return text, nil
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
	// Of one byte, a rendering intent of 0 to 3, as libpng takes it: one
	// not, libpng drops, and the photo's gAMA and cHRM speak.
	if d := p.colourChunk("sRGB"); len(d) == 1 && d[0] <= 3 {
		c.SRGB = true
	}
	return c
}

// ErrSecondIHDR is a PNG of two IHDRs: two images, or one damaged, which
// neither Go nor the system reads.
var ErrSecondIHDR = errors.New("pngchunk: a second IHDR")

// Image is what a PNG's image is made of, by its own chunks: its IHDR's
// size and coding, and where its image data begins. It is read without
// decoding the image (Check), so that whether a damaged PNG's image is
// whole costs no more than a row of it held, whatever its size.
type Image struct {
	Width, Height                int
	depth, colourType, interlace byte
	png                          []byte
	idat                         int // where its first IDAT chunk begins
}

// ImageOf reads a PNG's IHDR, and finds its PLTE, if it has one, and its
// first IDAT, as a decoder of it would; chunks other than those, whatever
// is damaged in them, are passed over. Its IHDR's and PLTE's CRCs are
// checked; before its image data, a second IHDR or PLTE, a PLTE of more
// entries than its bit depth can index, or one in a grey PNG, is refused,
// as Go's decoder refuses it.
func ImageOf(png []byte) (*Image, error) {
	if !bytes.HasPrefix(png, signature) {
		return nil, errors.New("pngchunk: not a PNG (no signature)")
	}
	var im *Image
	plte := false
	for at := len(signature); ; {
		typ, data, end, err := chunkAt(png, at)
		if err != nil {
			return nil, err
		}
		switch typ {
		case "IHDR":
			if im != nil {
				return nil, ErrSecondIHDR
			}
			if len(data) != 13 {
				return nil, errors.New("pngchunk: an IHDR not of 13 bytes")
			}
			if err := checked(png, at); err != nil {
				return nil, err
			}
			w, h := binary.BigEndian.Uint32(data), binary.BigEndian.Uint32(data[4:])
			if w > 1<<31-1 || h > 1<<31-1 {
				return nil, errors.New("pngchunk: a size past what the format allows")
			}
			im = &Image{Width: int(w), Height: int(h), depth: data[8], colourType: data[9], interlace: data[12], png: png}
			if data[10] != 0 || data[11] != 0 || data[12] > 1 || im.bitsPerPixel() == 0 {
				return nil, fmt.Errorf("pngchunk: an IHDR of a coding the format has not (%d bits, colour type %d, methods %d/%d/%d)", data[8], data[9], data[10], data[11], data[12])
			}
		case "PLTE":
			if im == nil || plte {
				return nil, errors.New("pngchunk: a PLTE out of place")
			}
			if err := checked(png, at); err != nil {
				return nil, err
			}
			// Of whole entries, and no more than its bit depth can index (as
			// Go has it, of every colour type); a grey photo has none.
			if len(data)%3 != 0 || len(data) == 0 || len(data) > 3*min(256, 1<<im.depth) {
				return nil, fmt.Errorf("pngchunk: a PLTE of %d bytes", len(data))
			}
			if im.colourType == 0 || im.colourType == 4 {
				return nil, errors.New("pngchunk: a PLTE in a grey PNG")
			}
			plte = true
		case "IDAT":
			if im == nil {
				return nil, errors.New("pngchunk: an IDAT before IHDR")
			}
			if im.colourType == 3 && !plte {
				return nil, errors.New("pngchunk: a paletted PNG with no PLTE before its IDAT")
			}
			im.idat = at
			return im, nil
		case "IEND":
			return nil, errors.New("pngchunk: no IDAT")
		}
		at = end
	}
}

// ColourType is a PNG's colour type, by its IHDR, wherever that is among
// its chunks -- a chunk before it, which the format does not allow, Go's
// decoder passes over -- and whether it has one, whole.
func ColourType(png []byte) (byte, bool) {
	if !bytes.HasPrefix(png, signature) {
		return 0, false
	}
	for at := len(signature); ; {
		typ, data, end, err := chunkAt(png, at)
		if err != nil || typ == "IDAT" || typ == "IEND" {
			return 0, false
		}
		if typ == "IHDR" {
			if len(data) != 13 {
				return 0, false
			}
			return data[9], true
		}
		at = end
	}
}

// chunkAt is the chunk at at: its type, its data, and where it ends.
func chunkAt(png []byte, at int) (string, []byte, int, error) {
	if at+12 > len(png) {
		return "", nil, 0, fmt.Errorf("%w: it ends before IEND", ErrCutShort)
	}
	n := uint64(binary.BigEndian.Uint32(png[at:]))
	if n > 1<<31-1 {
		// Not cut short: its length damaged, past what any chunk may be.
		return "", nil, 0, fmt.Errorf("pngchunk: a chunk of %d bytes, more than a chunk may be", n)
	}
	if uint64(at)+12+n > uint64(len(png)) {
		return "", nil, 0, fmt.Errorf("%w: a chunk of %d bytes runs past the end", ErrCutShort, n)
	}
	return string(png[at+4 : at+8]), png[at+8 : at+8+int(n)], at + 12 + int(n), nil
}

// checked refuses the chunk at at, which is whole, if it fails its CRC.
func checked(png []byte, at int) error {
	n := int(binary.BigEndian.Uint32(png[at:]))
	if crc32.ChecksumIEEE(png[at+4:at+8+n]) != binary.BigEndian.Uint32(png[at+8+n:]) {
		return fmt.Errorf("pngchunk: chunk %q fails its CRC", png[at+4:at+8])
	}
	return nil
}

// bitsPerPixel is how many bits a pixel of the image is coded in; 0 for a
// bit depth and colour type the format does not have together.
func (im *Image) bitsPerPixel() int {
	depths, channels := "", 0
	switch im.colourType {
	case 0:
		depths, channels = "\x01\x02\x04\x08\x10", 1
	case 2:
		depths, channels = "\x08\x10", 3
	case 3:
		depths, channels = "\x01\x02\x04\x08", 1
	case 4:
		depths, channels = "\x08\x10", 2
	case 6:
		depths, channels = "\x08\x10", 4
	}
	if im.depth == 0 || !strings.ContainsRune(depths, rune(im.depth)) {
		return 0
	}
	return int(im.depth) * channels
}

// Check reports whether the image's data is whole: its IDAT chunks, one
// after another from the first, inflate, as zlib makes them, checksum and
// all, to exactly the rows its IHDR says it has -- of each pass, if it is
// interlaced -- each of a filter the format has; those its zlib stream is
// read from pass their CRCs.
// IDATs after another chunk are passed over, as Go's decoder and sips
// pass over them; what follows the image data is let be, damaged, cut
// short or whole, as sips reads past it, but for a second IHDR
// (ErrSecondIHDR), which it does not.
// No more than a row is held. The caller holds the size to its limits
// first: a row is as long as the IHDR says.
func (im *Image) Check() error {
	r := &idatReader{png: im.png, next: im.idat}
	z, err := zlib.NewReader(r)
	if err != nil {
		return fmt.Errorf("pngchunk: its image data: %w", err)
	}
	bpp := im.bitsPerPixel()
	row := []byte(nil)
	rows := func(w, h int) error {
		if w == 0 || h == 0 {
			return nil
		}
		n := 1 + (w*bpp+7)/8
		if cap(row) < n {
			row = make([]byte, n)
		}
		for range h {
			if _, err := io.ReadFull(z, row[:n]); err != nil {
				return fmt.Errorf("pngchunk: not enough image data: %w", err)
			}
			if row[0] > 4 {
				return fmt.Errorf("pngchunk: a row of filter %d, which the format has not", row[0])
			}
		}
		return nil
	}
	if im.interlace == 0 {
		err = rows(im.Width, im.Height)
	} else {
		// Adam7's passes: where each begins, and how far apart its pixels are.
		for _, p := range [7][4]int{{0, 0, 8, 8}, {4, 0, 8, 8}, {0, 4, 4, 8}, {2, 0, 4, 4}, {0, 2, 2, 4}, {1, 0, 2, 2}, {0, 1, 1, 2}} {
			if err = rows((im.Width-p[0]+p[2]-1)/p[2], (im.Height-p[1]+p[3]-1)/p[3]); err != nil {
				break
			}
		}
	}
	if err != nil {
		return err
	}
	// Its end: zlib's checksum read, and no more image data after it.
	if n, err := z.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		if n != 0 {
			return errors.New("pngchunk: more image data than its rows")
		}
		return fmt.Errorf("pngchunk: its image data: %w", err)
	}
	// Bytes past its zlib stream, in its last IDAT, are let be: they are
	// not of the image, and sips reads past them. (Go's decoder refuses
	// more of them than it reads ahead, 4 KB.)
	if r.err != nil {
		return r.err
	}
	// What follows: no second IHDR, which sips does not read past. What
	// else is there, damaged, cut short or whole, it reads past, as it is
	// not of the image: so far as the chunks are whole, IEND or not.
	for at := r.next; ; {
		typ, _, end, err := chunkAt(im.png, at)
		switch {
		case err != nil || typ == "IEND":
			return nil
		case typ == "IHDR":
			return ErrSecondIHDR
		}
		at = end
	}
}

// idatReader reads the data of a run of IDAT chunks, one after another,
// checking each one's CRC as it comes to it; past the run, next is where
// the chunk after it begins.
type idatReader struct {
	png  []byte
	next int    // the next chunk
	data []byte // what is left of the current IDAT's data
	err  error
	done bool
}

func (r *idatReader) Read(p []byte) (int, error) {
	for len(r.data) == 0 {
		if r.done || r.err != nil {
			return 0, cmp.Or(r.err, io.EOF)
		}
		typ, data, end, err := chunkAt(r.png, r.next)
		if err == nil && typ == "IDAT" {
			err = checked(r.png, r.next)
		}
		if err != nil {
			r.err = err
			return 0, err
		}
		if typ != "IDAT" {
			r.done = true
			continue
		}
		r.data, r.next = data, end
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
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
