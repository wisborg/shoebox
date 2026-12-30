// Package metadata gets a photo's metadata out of the files it is in: the
// photo's own (Of), and the XMP file beside it (Sidecar). What it gives is
// as the files have it, for package store to keep.
//
// Of a photo's own, every part of the file that metadata is in is kept,
// whatever it holds, and what it holds is found from what was kept (Read),
// not from the file. The other way about, keeping only what was found, was
// tried: each way a file may hold metadata that was not thought of (EXIF
// under a header a little wrong, XMP too long for its segment) was lost
// with the file, and nothing said so. Kept so, it can be read once Read
// knows how.
package metadata

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/heif"
	"github.com/wisborg/shoebox/internal/iptc"
	"github.com/wisborg/shoebox/internal/jpegseg"
	"github.com/wisborg/shoebox/internal/media"
	"github.com/wisborg/shoebox/internal/pngchunk"
	"github.com/wisborg/shoebox/internal/xmp"
)

// Version numbers what Of keeps. It is raised when Of keeps, of a file,
// what it did not before (another format, another part of one), so that a
// file gathered by an older one is gathered again when it is next imported.
// Not when Read finds more in what is kept.
const Version = 1

// MaxSize and MaxBlocks are the most kept of a photo's own metadata, in
// bytes and in blocks: as much as is read of an XMP packet, and far past any
// EXIF or IPTC. A file may hold 300 MB of what says it is metadata.
const (
	MaxSize   = xmp.MaxSize
	MaxBlocks = 1000
)

// Block is one part of a file that metadata is in: which kind of part (the
// constants), its place among the file's, and its bytes.
type Block struct {
	Kind string
	N    int
	Data []byte
}

// The kinds of block: a JPEG's segments and a PNG's chunks, as they are in
// the file, and a HEIC photo's items, as heif gives them. They are kept in
// the database: one is never given another meaning.
const (
	jpegAPP     = "jpeg:app" // and which, 0 to 15
	jpegComment = "jpeg:com"
	png         = "png:"         // and the chunk's type
	pngDamaged  = "png-damaged:" // and its type, of one failing its CRC
	heifExif    = "heif:exif"
	heifXMP     = "heif:xmp"
	heifMeta    = "heif:meta"  // of one with items not among those, its index,
	heifItem    = "heif:item:" // and each such item, and its id (heif.File.Unread)
)

// jpegKind is the kind of a JPEG's segment of a marker.
func jpegKind(marker byte) string {
	if marker == 0xfe {
		return jpegComment
	}
	return jpegAPP + strconv.Itoa(int(marker-0xe0))
}

// readable reports whether a block is one Read reads, by how it begins.
func readable(kind string, data []byte) bool {
	begins := func(with string) bool { return bytes.HasPrefix(data, []byte(with)) }
	switch kind {
	case jpegAPP + "1":
		return begins("Exif\x00") || begins("http://ns.adobe.com/xap/1.0/\x00")
	case png + "iTXt":
		return begins("XML:com.adobe.xmp\x00")
	case jpegAPP + "13", png + "eXIf", heifExif, heifXMP:
		return true
	}
	return false
}

// Of returns the blocks of the photo whose file's bytes are photo, in their
// order, in bytes of their own, so that keeping them does not keep the
// file. What can be got at is given, with an error that says what could
// not. Of more than MaxSize or MaxBlocks, those that fit are given: what
// Read reads (readable) before what it does not, as a depth map in XMP's
// extension is not to cost a caption after it, and the first first.
func Of(photo []byte) ([]Block, error) {
	parts, err := partsOf(photo)
	if parts == nil {
		return nil, err
	}
	var blocks []Block
	size, over := 0, 0
	for _, first := range []bool{true, false} {
		perr := parts(func(kind string, n int, data []byte) {
			switch {
			case len(data) == 0 || readable(kind, data) != first:
			case len(blocks) == MaxBlocks || len(data) > MaxSize-size:
				over++
			default:
				size += len(data)
				blocks = append(blocks, Block{kind, n, bytes.Clone(data)})
			}
		})
		if first {
			err = errors.Join(err, perr) // the same of both
		}
	}
	slices.SortFunc(blocks, func(a, b Block) int { return a.N - b.N })
	if over > 0 {
		err = errors.Join(err, fmt.Errorf("%d parts of it not kept, past the %d bytes, in %d parts, that are", over, MaxSize, MaxBlocks))
	}
	return blocks, err
}

// partsOf returns what hands its argument each part of a photo's file that
// metadata may be in, its kind, place and bytes, the same each time it is
// called; nil if there is no getting at any.
func partsOf(photo []byte) (func(fn func(kind string, n int, data []byte)) error, error) {
	switch media.Kind(photo) {
	case "jpeg":
		return func(fn func(string, int, []byte)) error {
			return jpegseg.Metadata(photo, func(s jpegseg.Placed) { fn(jpegKind(s.Marker), s.At, s.Data) })
		}, nil
	case "png":
		return func(fn func(string, int, []byte)) error {
			return pngchunk.MetadataChunks(photo, func(at int, c pngchunk.Chunk, damaged bool) {
				kind := png
				if damaged {
					kind = pngDamaged
				}
				fn(kind+c.Type, at, c.Data)
			})
		}, nil
	case "heic":
		f, err := heif.Read(photo)
		if err != nil {
			return nil, err
		}
		exif, eerr := f.Exif()
		packets, xerr := f.XMP()
		meta, items := f.Unread()
		return func(fn func(string, int, []byte)) error {
			fn(heifExif, 0, exif)
			n := 1
			for _, p := range packets {
				fn(heifXMP, n, p)
				n++
			}
			fn(heifMeta, n, meta)
			for i, it := range items {
				fn(heifItem+strconv.FormatUint(it.ID, 10), n+1+i, it.Data)
			}
			return nil
		}, errors.Join(named("EXIF", eerr), named("XMP", xerr))
	}
	return nil, media.ErrNotPhoto
}

// named is err, if it is one, of the kind of metadata named.
func named(kind string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", kind, err)
}

// Own is a photo file's own metadata: nil for what it has none of.
type Own struct {
	Exif []byte   // a TIFF structure, for exif.Read
	XMP  [][]byte // packets, for xmp.ReadCopies
	IPTC []byte   // IPTC-IIM records, for iptc.Read
}

// Read finds the metadata in a photo's blocks, as Of gave them. A kind that
// cannot be got at does not cost the others: what can be is given with an
// error that says what could not. That it can be got at does not say that
// it can be read, which the packages that read it say. A block of a kind
// that is not read, as a JPEG's comment, a PNG's damaged
// chunk or what heif did not take of a HEIC's, is passed over.
func Read(blocks []Block) (Own, error) {
	var own Own
	var segs []jpegseg.Placed
	var chunks []pngchunk.Chunk
	for _, b := range blocks {
		switch b.Kind {
		case heifExif:
			own.Exif = b.Data
		case heifXMP:
			own.XMP = append(own.XMP, b.Data)
		default:
			if typ, ok := strings.CutPrefix(b.Kind, png); ok {
				chunks = append(chunks, pngchunk.Chunk{Type: typ, Data: b.Data})
			}
			for _, marker := range []byte{0xe1, 0xed} { // APP1, APP13
				if b.Kind == jpegKind(marker) {
					segs = append(segs, jpegseg.Placed{At: b.N, Segment: jpegseg.Segment{Marker: marker, Data: b.Data}})
				}
			}
		}
	}
	var err error
	switch {
	case segs != nil:
		j := jpegseg.OfMetadata(segs)
		own.Exif, own.XMP = j.Exif(), j.XMP()
		own.IPTC, err = iptc.Photoshop(j.Photoshop()...)
		err = named("IPTC", err)
	case chunks != nil:
		own.Exif, own.XMP, err = pngchunk.Metadata(chunks, MaxSize)
	}
	return own, err
}

// Parsed is a photo file's own metadata, read: nil for what it has none of,
// or that could not be read.
type Parsed struct {
	Exif *exif.Metadata
	XMP  *xmp.Metadata
	IPTC *iptc.Metadata
}

// Parse reads the metadata in a photo's blocks (Read). A kind that cannot
// be read does not cost the others, and is said in the error.
func Parse(blocks []Block) (Parsed, error) {
	own, err := Read(blocks)
	var p Parsed
	var eerr, xerr, ierr error
	if own.Exif != nil {
		p.Exif, eerr = exif.Read(own.Exif)
	}
	p.XMP, xerr = xmp.ReadCopies(own.XMP)
	if own.IPTC != nil {
		p.IPTC, ierr = iptc.Read(own.IPTC)
	}
	return p, errors.Join(err, named("EXIF", eerr), named("XMP", xerr), named("IPTC", ierr))
}

// Sidecar reads the XMP file at path. One that is not XMP, or of nothing,
// is refused, so that it does not take the place of one kept before; and so
// is one ParseSidecar refuses.
func Sidecar(path string) ([]byte, error) {
	b, err := media.ReadFile(path, MaxSize)
	if err != nil {
		return nil, err
	}
	if _, err := ParseSidecar(b); err != nil {
		return nil, err
	}
	return b, nil
}

// ParseSidecar reads a sidecar's XMP. One with a title or caption that
// cannot be read is refused, as it would pass for one that has none, which
// is how one is taken back.
func ParseSidecar(data []byte) (*xmp.Metadata, error) {
	x, err := xmp.Read(data)
	if err == nil && x.Lost {
		return nil, errors.New("its title or caption cannot be read")
	}
	return x, err
}
