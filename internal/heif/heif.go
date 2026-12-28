// Package heif reads the metadata of a HEIF file, as a HEIC is one: where,
// among its boxes (ISO 14496-12) and its items (ISO 23008-12), the EXIF and
// the XMP of its photo are. The pixels, their size, rotation and colour are
// sips's to read (internal/media). Only the bytes given are read.
//
// The boxes that say what items there are, which image each describes and
// where it is, are a HEIF's index. A file with any fault in it is refused,
// both kinds of metadata at once: what a fault hides may be that an XMP
// packet is a gain map's and not the photo's, or that there is one at all.
// A fault is what the format does not have, or one box gainsaying another;
// a number or a type damaged into another that makes sense is not to be
// told: a HEIF has no checksum, and a check for each byte that may be wrong
// has no end. What describes an image the photo is derived from (dimg), and
// not the photo, is not read either: no writer is known to do so.
// An item that cannot be read, of an index with no fault, costs only its
// own kind of metadata.
package heif

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/wisborg/shoebox/internal/xmp"
)

// File is the metadata of a HEIF file's photo, its primary item.
type File struct {
	exif    []byte
	exifErr error
	xmp     [][]byte
	xmpErr  error

	meta   []byte
	unread []Item
}

// Item is a metadata item: its id, and its bytes as the file has them.
type Item struct {
	ID   uint64
	Data []byte
}

// Unread returns the items that may be the photo's and are not in what Exif
// and XMP give, as the file has them, for keeping: of a kind that could not
// be got at, each whose bytes could be found; of one that could, those
// passed over for items that say they are the photo's (Read), if they hold
// anything. With them, what another reader would need to tell what each is:
// what the file's meta box holds, its index. nil if there are none, and
// neither kind failed.
func (f *File) Unread() (meta []byte, items []Item) { return f.meta, f.unread }

// Exif returns the TIFF structure of the photo's EXIF, for exif.Read; nil
// if it has none. Of two that differ, which is meant is not plain: an error.
func (f *File) Exif() ([]byte, error) { return f.exif, f.exifErr }

// XMP returns the photo's XMP packets, for xmp.ReadCopies, but one alike to
// one before it; nil if it has none. One that cannot be got at is an error
// for them all, as what it gives is not known.
func (f *File) XMP() ([][]byte, error) { return f.xmp, f.xmpErr }

// kind is a kind of metadata item.
type kind int

const (
	none kind = iota
	exifItem
	xmpItem
)

// item is a metadata item, as its infe box has it.
type item struct {
	id   uint64
	kind kind
	// unread is why its bytes are not to be read, if they are not:
	// protected, or compressed.
	unread error
}

// location is where an item's bytes are, as iloc has it.
type location struct {
	method, source uint64 // construction_method, data_reference_index
	base           uint64
	extents        []byte // n of them, as written
	n              int
	// How many bytes each of an extent's numbers is of.
	index, offset, length int
}

// Read reads a HEIF file's boxes, and gets its photo's metadata.
//
// The photo's is the metadata that says it describes the primary item (a
// cdsc reference); or, of a kind of which none that does holds anything,
// what says of nothing in the file what it describes, as some writers leave
// it. What describes only other images of the file is not the photo's. What
// describes only an item not in the file may be left of the photo, since
// replaced, or of another image, since removed: if it holds anything, and
// nothing describes the photo, it is an error. A file with no items of images --
// a sequence of them, in a moov -- has none.
func Read(heif []byte) (*File, error) {
	meta, err := metaBox(heif)
	if err != nil {
		return nil, err
	}
	if meta == nil {
		return &File{}, nil
	}
	// The boxes of a meta are in any order, so are found before any is read.
	found := map[string][]byte{}
	err = within(meta, func(typ string, data []byte) error {
		switch typ {
		case "hdlr", "pitm", "iinf", "iref", "iloc", "idat", "dinf":
			if _, ok := found[typ]; ok {
				return fmt.Errorf("heif: two %s boxes", typ)
			}
			found[typ] = data
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch h := found["hdlr"]; {
	case len(h) < 12:
		return nil, errors.New("heif: no hdlr box, or one cut short")
	case string(h[8:12]) != "pict":
		// Another handler's meta holds no images: a video's, of its tags.
		if found["pitm"] != nil || found["iinf"] != nil {
			return nil, fmt.Errorf("heif: a meta of items, but of handler %q", h[8:12])
		}
		return &File{}, nil
	}
	items, listed, err := metadataItems(found["iinf"])
	if err != nil {
		return nil, err
	}
	primary, err := primaryItem(found["pitm"])
	if err != nil {
		return nil, err
	}
	if !listed[primary] {
		return nil, fmt.Errorf("heif: the primary item, %d, is not listed", primary)
	}
	describes, err := described(found["iref"], primary, listed)
	if err != nil {
		return nil, err
	}
	wanted := map[uint64]*location{}
	for _, it := range items {
		wanted[it.id] = nil
	}
	if err := locate(found["iloc"], wanted); err != nil {
		return nil, err
	}
	for _, it := range items {
		if wanted[it.id] == nil {
			return nil, fmt.Errorf("heif: item %d has no location", it.id)
		}
	}
	src := sources{file: heif, idat: found["idat"], here: ownSources(found["dinf"])}

	// of returns what the photo's items of a kind hold, each once, and none
	// of nothing. One that cannot be read is an error at once: of many, each
	// could copy most of the file before it failed.
	said := map[kind]bool{} // those of which some did say they are the photo's
	of := func(k kind) ([][]byte, error) {
		// Items may share bytes, and extents too, so that a small file could
		// give more than any memory holds: they give no more than it has.
		left := len(heif)
		var all [][]byte
		seen := map[string]bool{}
		for _, photos := range []bool{true, false} {
			for _, it := range items {
				is := describes[it.id]
				if it.kind != k || is == another || photos != (is == thePhoto) {
					continue
				}
				b, took, err := it.read(wanted[it.id], src, left)
				if err != nil {
					return nil, fmt.Errorf("heif: item %d: %w", it.id, err)
				}
				left -= took
				if is == removed && len(b) > 0 {
					return nil, fmt.Errorf("heif: item %d describes one that is not listed", it.id)
				}
				if len(b) > 0 && !seen[string(b)] {
					seen[string(b)] = true
					all = append(all, b)
				}
			}
			if all != nil {
				said[k] = photos
				break
			}
		}
		return all, nil
	}
	f := &File{}
	f.xmp, f.xmpErr = of(xmpItem)
	switch structures, err := of(exifItem); {
	case err != nil:
		f.exifErr = err
	case len(structures) > 1:
		f.exifErr = errors.New("heif: two EXIF items, which differ")
	case len(structures) == 1:
		f.exif = structures[0]
	}
	failed := map[kind]bool{exifItem: f.exifErr != nil, xmpItem: f.xmpErr != nil}
	left, failures := len(heif), 0
	for _, it := range items {
		is := describes[it.id]
		if is == another || !failed[it.kind] && (!said[it.kind] || is == thePhoto) {
			continue
		}
		b, err := wanted[it.id].read(src, left)
		if err != nil {
			// Each may have copied most of the file first (of).
			if failures++; failures == maxFailures {
				break
			}
			continue
		}
		if left -= len(b); !blank(it.kind, b) {
			f.unread = append(f.unread, Item{it.id, b})
		}
	}
	if f.unread != nil || failed[exifItem] || failed[xmpItem] {
		f.meta = meta
	}
	return f, nil
}

// maxFailures is how many items whose bytes cannot be found Unread's are
// looked for past.
const maxFailures = 10

// read returns what an item holds, at l: of EXIF, its TIFF structure. took
// is how many bytes were got for it, which that may be only a few of.
func (it item) read(l *location, src sources, most int) (b []byte, took int, err error) {
	b, err = l.read(src, most)
	took = len(b)
	switch {
	case err != nil:
	case blank(it.kind, b):
		// Even if what it held was not to be read.
		b = nil
	case it.unread != nil:
		b, err = nil, it.unread
	case it.kind == exifItem:
		b, err = tiff(b)
	}
	return b, took, err
}

// blank reports whether an item was emptied, or blanked where it was. EXIF
// is not text, for xmp.Blank to decode: one cut short in its first bytes
// would be blank.
func blank(k kind, b []byte) bool {
	return len(bytes.Trim(b, " \t\r\n\x00")) == 0 || k == xmpItem && xmp.Blank(b)
}

// within hands fn each box of those that fill b, a box's own. None of them
// may be of a size of 0, for all that is left: only the last of a file's
// may, and one here would hide those after it.
func within(b []byte, fn func(typ string, data []byte) error) error {
	for len(b) > 0 {
		typ, data, rest, err := next(b)
		if err != nil {
			return err
		}
		if binary.BigEndian.Uint32(b) == 0 {
			return fmt.Errorf("heif: box %q in another, of no size", typ)
		}
		if err := fn(typ, data); err != nil {
			return err
		}
		b = rest
	}
	return nil
}

// next splits the first box off b: its type and what it holds.
func next(b []byte) (typ string, data, rest []byte, err error) {
	if len(b) < 8 {
		return "", nil, nil, errors.New("heif: a box cut short")
	}
	size, head := uint64(binary.BigEndian.Uint32(b)), uint64(8)
	typ = string(b[4:8])
	switch size {
	case 0: // to the end
		size = uint64(len(b))
	case 1:
		if len(b) < 16 {
			return typ, nil, nil, fmt.Errorf("heif: box %q cut short", typ)
		}
		size, head = binary.BigEndian.Uint64(b[8:]), 16
	}
	if size < head || size > uint64(len(b)) {
		return typ, nil, nil, fmt.Errorf("heif: box %q of %d bytes, of %d there are", typ, size, len(b))
	}
	return typ, b[head:size], b[size:], nil
}

// metaBox returns what the file's own meta box holds, after its version and
// flags; nil if it has a moov and no meta. What follows the meta is not
// looked at but for a second: a photo with a few bytes more than it needs, or whose image data
// is cut short, still has its metadata.
func metaBox(heif []byte) ([]byte, error) {
	typ, _, rest, err := next(heif)
	if err != nil {
		return nil, err
	}
	if typ != "ftyp" {
		return nil, errors.New("heif: not a HEIF (no ftyp box first)")
	}
	var meta []byte
	moov := false
	for len(rest) >= 8 {
		var data []byte
		typ, data, rest, err = next(rest)
		switch {
		case err != nil && meta != nil && typ != "meta":
			return meta, nil
		case err != nil:
			return nil, err
		case typ == "moov":
			moov = true
		case typ != "meta":
		case meta != nil:
			return nil, errors.New("heif: two meta boxes")
		case len(data) < 4:
			return nil, errors.New("heif: a meta box cut short")
		default:
			meta = data[4:]
		}
	}
	if meta == nil && !moov {
		return nil, errors.New("heif: neither a meta box nor a moov")
	}
	return meta, nil
}

// fields reads a box's numbers in turn. Past its end they are 0, and short
// is set.
type fields struct {
	b     []byte
	short bool
}

func (f *fields) take(n int) []byte {
	if n > len(f.b) {
		f.b, f.short = nil, true
		return nil
	}
	v := f.b[:n]
	f.b = f.b[n:]
	return v
}

// uint reads a number of n bytes, 0 to 8.
func (f *fields) uint(n int) uint64 {
	var v uint64
	for _, c := range f.take(n) {
		v = v<<8 | uint64(c)
	}
	return v
}

// text reads up to a NUL, or, of one with none, whole false, to the end.
func (f *fields) text() (v string, whole bool) {
	b, rest, whole := bytes.Cut(f.b, []byte{0})
	f.b = rest
	return string(b), whole
}

// version reads the version of a box that has one, of least to most, and
// passes its flags. Another is not read, as what it holds is not known.
func (f *fields) version(least, most uint64) uint64 {
	v := f.uint(1)
	f.uint(3)
	if v < least || v > most {
		f.short = true
	}
	return v
}

// wide is n, or of a box of a version from which its numbers are wider, 4.
func wide(n int, is bool) int {
	if is {
		return 4
	}
	return n
}

func primaryItem(pitm []byte) (uint64, error) {
	f := fields{b: pitm}
	id := f.uint(wide(2, f.version(0, 1) > 0))
	if f.short {
		return 0, errors.New("heif: no pitm box, or one not as the format says")
	}
	return id, nil
}

// metadataItems returns the EXIF and XMP items of iinf, in its order, and
// the ids of every item.
func metadataItems(iinf []byte) ([]item, map[uint64]bool, error) {
	f := fields{b: iinf}
	count := f.uint(wide(2, f.version(0, 1) > 0))
	if f.short {
		return nil, nil, errors.New("heif: no iinf box, or one not as the format says")
	}
	var items []item
	listed := map[uint64]bool{}
	err := within(f.b, func(typ string, data []byte) error {
		if typ != "infe" {
			return nil
		}
		it, err := itemOf(data)
		if err != nil {
			return err
		}
		if listed[it.id] {
			return fmt.Errorf("heif: item %d is listed twice", it.id)
		}
		listed[it.id] = true
		if it.kind != none {
			items = append(items, it)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if uint64(len(listed)) != count {
		return nil, nil, fmt.Errorf("heif: an iinf box of %d items, which says %d", len(listed), count)
	}
	return items, listed, nil
}

// itemOf reads an infe box, of a version HEIF has: those before give an item
// no type.
func itemOf(infe []byte) (item, error) {
	f := fields{b: infe}
	it := item{id: f.uint(wide(2, f.version(2, 3) > 2))}
	if f.uint(2) != 0 {
		it.unread = errors.New("protected")
	}
	typ := string(f.take(4))
	if f.short {
		return item{}, errors.New("heif: an infe box not as the format says")
	}
	switch typ {
	case "Exif":
		it.kind = exifItem
	case "mime":
		_, named := f.text()
		of, whole := f.text()
		isXMP := strings.EqualFold(of, "application/rdf+xml")
		// XMP's type is plain without its NUL; another may be XMP's, cut.
		if !named || of == "" || !whole && !isXMP {
			return item{}, errors.New("heif: an infe box with no whole content type")
		}
		if !isXMP {
			return it, nil
		}
		it.kind = xmpItem
		if how, _ := f.text(); how != "" {
			// How is not said: that may be as long as the file.
			it.unread = errors.New("its content encoded")
		}
	}
	return it, nil
}

// subject is what an item says it describes.
type subject int

const (
	unsaid subject = iota
	thePhoto
	another
	removed // only what the file does not have
)

// described returns what each item with a cdsc reference describes: the
// primary item, whatever else too, or only another, or only what is not
// listed. A reference from an item not listed may be another's, and is a
// fault, as is a second from one item, whose references are all in one box.
func described(iref []byte, primary uint64, listed map[uint64]bool) (map[uint64]subject, error) {
	of := map[uint64]subject{}
	if iref == nil {
		return of, nil
	}
	f := fields{b: iref}
	n := wide(2, f.version(0, 1) > 0)
	if f.short {
		return nil, errors.New("heif: an iref box not as the format says")
	}
	seen := map[uint64]bool{}
	return of, within(f.b, func(typ string, data []byte) error {
		if typ != "cdsc" {
			return nil
		}
		r := fields{b: data}
		from := r.uint(n)
		if seen[from] {
			return fmt.Errorf("heif: two cdsc references from item %d", from)
		}
		seen[from] = true
		for i := r.uint(2); i > 0 && !r.short; i-- {
			switch to := r.uint(n); {
			case to == primary:
				of[from] = thePhoto
			case of[from] == thePhoto:
			case listed[to]:
				of[from] = another
			case of[from] == unsaid:
				of[from] = removed
			}
		}
		switch {
		case r.short:
			return errors.New("heif: a cdsc reference cut short")
		case len(r.b) > 0:
			return errors.New("heif: a cdsc reference of more than it says")
		case !listed[from]:
			return fmt.Errorf("heif: a cdsc reference from item %d, which is not listed", from)
		}
		return nil
	})
}

// sources are what an item's bytes may be in.
type sources struct {
	file, idat []byte
	// here has the data references, by their index, that are of this file.
	here map[uint64]bool
}

// ownSources returns the data references of dinf that are of the file
// itself, by their index: 0, and those whose entry says so by its flag. Of
// a dinf not as the format says, those before the fault.
func ownSources(dinf []byte) map[uint64]bool {
	here := map[uint64]bool{0: true}
	typ, dref, _, err := next(dinf)
	if err != nil || typ != "dref" {
		return here
	}
	f := fields{b: dref}
	f.version(0, 255)
	f.uint(4) // how many
	for i, rest := uint64(1), f.b; len(rest) >= 8; i++ {
		var entry []byte
		if _, entry, rest, err = next(rest); err != nil {
			break
		}
		if len(entry) >= 4 && entry[3]&1 != 0 {
			here[i] = true
		}
	}
	return here
}

// locate finds the locations of the items wanted in iloc.
func locate(iloc []byte, wanted map[uint64]*location) error {
	f := fields{b: iloc}
	v := f.version(0, 2)
	sizes := f.uint(2)
	offset, length, base, index := int(sizes>>12), int(sizes>>8&15), int(sizes>>4&15), int(sizes&15)
	if v == 0 {
		index = 0 // reserved
	}
	for _, n := range []int{offset, length, base, index} {
		if n != 0 && n != 4 && n != 8 {
			return fmt.Errorf("heif: an iloc box of numbers of %d bytes", n)
		}
	}
	count := f.uint(wide(2, v == 2))
	if f.short {
		return errors.New("heif: no iloc box, or one not as the format says")
	}
	for range count {
		id := f.uint(wide(2, v == 2))
		l := &location{}
		if v > 0 {
			l.method = f.uint(2) & 15
		}
		l.source = f.uint(2)
		l.base = f.uint(base)
		l.n = int(f.uint(2))
		// Not looped over here: extents of no bytes each would take a
		// file's every 6 bytes 65535 turns.
		l.extents = f.take(l.n * (index + offset + length))
		if f.short {
			return errors.New("heif: an iloc box cut short")
		}
		if had, ok := wanted[id]; ok {
			if had != nil {
				return fmt.Errorf("heif: item %d has two locations", id)
			}
			l.index, l.offset, l.length = index, offset, length
			wanted[id] = l
		}
	}
	if len(f.b) > 0 {
		return errors.New("heif: an iloc box of more than it says")
	}
	return nil
}

// read returns an item's bytes, of the file or of its idat box: of one
// extent, those there; of more, put together, at most most of them.
//
// A length of 0, or of no bytes, is ISO 14496-12's for all of what the item
// is in, which of an idat is its rest. No metadata is a whole HEIC: in the
// file, a 0 is of an item emptied where it was, and gives nothing; a length
// of no bytes is an error.
func (l *location) read(src sources, most int) ([]byte, error) {
	switch {
	case l.n == 0:
		return nil, errors.New("of no extents")
	}
	var from []byte
	switch l.method {
	case 0:
		if !src.here[l.source] {
			return nil, errors.New("in another file")
		}
		from = src.file
	case 1: // which has no use for a data reference
		if src.idat == nil {
			return nil, errors.New("in an idat box, of which there is none")
		}
		from = src.idat
	default:
		return nil, fmt.Errorf("of construction method %d", l.method)
	}
	var all []byte
	f := fields{b: l.extents}
	for range l.n {
		f.uint(l.index)
		offset, length := f.uint(l.offset), f.uint(l.length)
		if length == 0 && l.length > 0 && l.method == 0 {
			continue // emptied, wherever it was
		}
		size := uint64(len(from))
		if l.base > size || offset > size-l.base || length > size-l.base-offset {
			return nil, errors.New("past the end of the file")
		}
		switch {
		case length == 0 && l.method == 1 && l.n == 1:
			length = size - l.base - offset
		case l.length == 0:
			return nil, errors.New("of no length given")
		}
		if length > uint64(most-len(all)) {
			return nil, errors.New("of more bytes than the file has")
		}
		at := l.base + offset
		part := from[at : at+length : at+length]
		if all == nil {
			all = part // not copied, unless there are more
		} else {
			all = append(all, part...)
		}
	}
	return all, nil
}

// tiff returns the TIFF structure of an EXIF item: after four bytes that
// say how far after them it begins, past an "Exif" header if there is one.
// Where they do not lead to one, one plain to see is taken, as ExifTool
// does: of an item with no such four bytes, or whose four bytes do not
// count the header. nil of an item of nothing.
func tiff(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var said []byte
	if len(b) >= 4 {
		if n := uint64(binary.BigEndian.Uint32(b)); n <= uint64(len(b)-4) {
			said = b[4+n:]
		}
	}
	for _, t := range [][]byte{said, b} {
		t = bytes.TrimPrefix(t, []byte("Exif\x00\x00"))
		if bytes.HasPrefix(t, []byte("II*\x00")) || bytes.HasPrefix(t, []byte("MM\x00*")) {
			return t, nil
		}
	}
	return nil, errors.New("heif: an EXIF item of no TIFF structure")
}
