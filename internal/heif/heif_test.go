package heif

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/xmp"
)

func u16(v int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(v)) }
func u32(v int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }

func box(typ string, parts ...[]byte) []byte {
	data := slices.Concat(parts...)
	return slices.Concat(u32(8+len(data)), []byte(typ), data)
}

// full is a box with a version, and flags of 0.
func full(typ string, version int, parts ...[]byte) []byte {
	return box(typ, append([][]byte{u32(version << 24)}, parts...)...)
}

func infe(id int, typ, rest string) []byte {
	return full("infe", 2, u16(id), u16(0), []byte(typ), []byte(rest))
}

const xmpType = "\x00application/rdf+xml\x00"

func ref(typ string, from int, to ...int) []byte {
	b := slices.Concat(u16(from), u16(len(to)))
	for _, t := range to {
		b = append(b, u16(t)...)
	}
	return box(typ, b)
}

// loc is an item's entry in an iloc of version 1, offsets, lengths and
// bases of 4 bytes: in the idat.
func loc(id int, extents ...int) []byte { return locOf(id, 1, 0, 0, extents...) }

func locOf(id, method, source, base int, extents ...int) []byte {
	b := slices.Concat(u16(id), u16(method), u16(source), u32(base), u16(len(extents)/2))
	for _, e := range extents {
		b = append(b, u32(e)...)
	}
	return b
}

func iloc(entries ...[]byte) []byte {
	return full("iloc", 1, u16(0x4440), u16(len(entries)), slices.Concat(entries...))
}

var (
	ftyp = box("ftyp", []byte("heic\x00\x00\x00\x00mif1heic"))
	hdlr = full("hdlr", 0, u32(0), []byte("pict"), make([]byte, 13))
	pitm = full("pitm", 0, u16(1))
)

func iinf(entries ...[]byte) []byte {
	return full("iinf", 0, u16(len(entries)), slices.Concat(entries...))
}

// photo is iinf with the photo itself, item 1.
func photo(entries ...[]byte) []byte {
	return iinf(append([][]byte{infe(1, "hvc1", "\x00")}, entries...)...)
}

func file(boxes ...[]byte) []byte {
	return slices.Concat(ftyp, full("meta", 0, boxes...))
}

const (
	tiffA = "MM\x00*\x00\x00\x00\x08\x00\x00"
	tiffB = "II*\x00\x08\x00\x00\x00\x00\x00"
	// Of 20 bytes, as Apple writes it, and of 14.
	exifA = "\x00\x00\x00\x06Exif\x00\x00" + tiffA
	exifB = "\x00\x00\x00\x00" + tiffB
)

// check holds a file to the EXIF and the XMP wanted, packets joined by
// "|", or to errors, as "!" and a part of what they say.
func check(t *testing.T, b []byte, wantExif, wantXMP string) {
	t.Helper()
	f, err := Read(b)
	if err != nil {
		t.Errorf("refused: %v", err)
		return
	}
	is := func(name, got string, err error, want string) {
		t.Helper()
		if part, ok := strings.CutPrefix(want, "!"); ok {
			if err == nil || !strings.Contains(err.Error(), part) || got != "" {
				t.Errorf("%s: %q, %v; want an error of %q", name, got, err, part)
			}
		} else if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, want)
		}
	}
	e, err := f.Exif()
	is("EXIF", string(e), err, wantExif)
	x, err := f.XMP()
	is("XMP", string(bytes.Join(x, []byte("|"))), err, wantXMP)
}

func TestRead(t *testing.T) {
	infos := photo(infe(2, "Exif", "\x00"), infe(3, "mime", xmpType))
	refs := full("iref", 0, ref("cdsc", 2, 1), ref("cdsc", 3, 1))
	idat := box("idat", []byte(exifA+"<x/>"))
	locs := iloc(loc(1, 0, 4), loc(2, 0, 20), loc(3, 20, 4))
	usual := file(hdlr, pitm, infos, refs, locs, idat)

	wide := func(id int, typ, rest string) []byte {
		return full("infe", 3, u32(id), u16(0), []byte(typ), []byte(rest))
	}
	// Of 4-byte ids throughout, and 8-byte numbers with an index.
	loc2 := func(id, offset, length int) []byte {
		return slices.Concat(u32(id), u16(1), u16(0), u32(0), u32(2), u16(1),
			u32(0), u32(9), u32(0), u32(offset-2), u32(0), u32(length))
	}
	ref32 := func(from, to int) []byte { return box("cdsc", u32(from), u16(1), u32(to)) }
	wideIDs := file(hdlr, full("pitm", 1, u32(1<<16)),
		full("iinf", 1, u32(4), wide(1<<16, "hvc1", ""), wide(1<<16+2, "Exif", "\x00"), wide(1<<16+3, "mime", xmpType), wide(7, "hvc1", "")),
		full("iref", 1, ref32(1<<16+2, 1<<16), ref32(1<<16+3, 7)),
		full("iloc", 2, u16(0x8888), u32(2), loc2(1<<16+2, 2, 20), loc2(1<<16+3, 22, 4)),
		box("idat", []byte("zz"+exifA+"<x/>")))

	// Of version 0, in the file: the item after the meta, in an mdat. What
	// would be the index's size is reserved.
	inFile := func(at int) []byte {
		return file(hdlr, pitm, photo(infe(2, "Exif", "\x00")),
			full("iloc", 0, u16(0x4447), u16(1), u16(2), u16(0), u32(at-1), u16(1), u32(1), u32(20)))
	}
	n := len(inFile(0))
	mdat := box("mdat", []byte(exifA))

	large := slices.Concat(u32(1), []byte("free"), u32(0), u32(20), u32(0))
	for name, c := range map[string]struct {
		b         []byte
		exif, xmp string
	}{
		"usual":               {usual, tiffA, "<x/>"},
		"any order":           {file(idat, locs, refs, infos, pitm, hdlr), tiffA, "<x/>"},
		"wide":                {wideIDs, tiffA, ""},
		"in the file":         {slices.Concat(inFile(n+8), mdat), tiffA, ""},
		"no references":       {file(hdlr, pitm, infos, locs, idat), tiffA, "<x/>"},
		"a large box between": {slices.Concat(ftyp, large, usual[len(ftyp):]), tiffA, "<x/>"},
		"a tail":              {append(bytes.Clone(usual), 1, 2, 3), tiffA, "<x/>"},
		"a box cut after":     {append(bytes.Clone(usual), "\x00\x00\x00\xffmdat"...), tiffA, "<x/>"},
		"a meta to the end":   {slices.Concat(ftyp, u32(0), usual[len(ftyp)+4:]), tiffA, "<x/>"},
		"no meta":             {slices.Concat(ftyp, box("moov")), "", ""},
		"another handler's":   {file(full("hdlr", 0, u32(0), []byte("mdir")), box("ilst")), "", ""},
		"no metadata":         {file(hdlr, pitm, photo(), iloc()), "", ""},
		"mime of another":     {file(hdlr, pitm, photo(infe(3, "mime", "\x00text/plain\x00")), iloc()), "", ""},
	} {
		t.Run(name, func(t *testing.T) { check(t, c.b, c.exif, c.xmp) })
	}
}

// Whose metadata it is: the primary item's, or no one's said.
func TestOfThePhoto(t *testing.T) {
	infos := photo(infe(2, "mime", xmpType), infe(3, "mime", xmpType), infe(8, "hvc1", ""), infe(9, "hvc1", ""))
	locs := iloc(loc(2, 0, 1), loc(3, 1, 1))
	idat := box("idat", []byte("ab"))
	for name, c := range map[string]struct {
		refs []byte
		want string
	}{
		"both":                       {slices.Concat(ref("cdsc", 2, 1), ref("cdsc", 3, 1)), "a|b"},
		"one of another":             {slices.Concat(ref("cdsc", 2, 9), ref("cdsc", 3, 1)), "b"},
		"one of another, one unsaid": {ref("cdsc", 3, 9), "a"},
		"one unsaid":                 {ref("cdsc", 3, 1), "b"},
		"of several":                 {slices.Concat(ref("cdsc", 2, 9, 1), ref("cdsc", 3, 1, 9)), "a|b"},
		"of one not there":           {slices.Concat(ref("cdsc", 2, 7), ref("cdsc", 3, 9)), "!item 2 describes one that is not listed"},
		"not there, but another is":  {slices.Concat(ref("cdsc", 2, 7), ref("cdsc", 3, 1)), "b"},
		"not there, one unsaid":      {ref("cdsc", 2, 7), "!item 2 describes one that is not listed"},
		"not there, and the photo":   {slices.Concat(ref("cdsc", 2, 7, 1), ref("cdsc", 3, 9)), "a"},
		"another, then not there":    {slices.Concat(ref("cdsc", 2, 9, 7), ref("cdsc", 3, 8)), ""},
		"not there, then another":    {slices.Concat(ref("cdsc", 2, 7, 9), ref("cdsc", 3, 8)), ""},
		"other references":           {slices.Concat(ref("thmb", 2, 9), ref("dimg", 3, 9)), "a|b"},
	} {
		t.Run(name, func(t *testing.T) {
			check(t, file(hdlr, pitm, infos, full("iref", 0, c.refs), locs, idat), "", c.want)
		})
	}
	// Of each kind on its own: the EXIF says it is the photo's, the XMP not.
	check(t, file(hdlr, pitm, photo(infe(2, "Exif", ""), infe(3, "mime", xmpType)), full("iref", 0, ref("cdsc", 2, 1)),
		iloc(loc(2, 0, 20), loc(3, 20, 1)), box("idat", []byte(exifA+"a"))), tiffA, "a")
	// What is another image's is not read.
	check(t, file(hdlr, pitm, infos, full("iref", 0, ref("cdsc", 3, 9)), iloc(loc(2, 0, 1), loc(3, 99, 1)), idat), "", "a")
}

// An item that cannot be read costs its own kind, and no other.
func TestItems(t *testing.T) {
	const data = exifA + exifB + "<x/>" // at 0, 20 and 34, to 38
	exif2, x3, exif4, x5 := infe(2, "Exif", "\x00"), infe(3, "mime", xmpType), infe(4, "Exif", "\x00"), infe(5, "mime", xmpType)
	a, x := loc(2, 0, 20), loc(3, 34, 4)
	secret := full("infe", 2, u16(2), u16(1), []byte("Exif\x00"))
	for name, c := range map[string]struct {
		infos, locs [][]byte
		exif, xmp   string
	}{
		"extents":                {[][]byte{exif2, x3}, [][]byte{loc(2, 0, 5, 5, 15), loc(3, 35, 1, 34, 1, 37, 1)}, tiffA, "x<>"},
		"a base":                 {[][]byte{exif2, x3}, [][]byte{a, locOf(3, 1, 0, 30, 4, 4)}, tiffA, "<x/>"},
		"past the end":           {[][]byte{exif2, x3}, [][]byte{a, loc(3, 34, 5)}, tiffA, "!item 3: past the end"},
		"its offset past":        {[][]byte{exif2, x3}, [][]byte{a, loc(3, 39, 0)}, tiffA, "!past the end"},
		"its base past":          {[][]byte{exif2, x3}, [][]byte{a, locOf(3, 1, 0, 39, 0, 0)}, tiffA, "!past the end"},
		"no extents":             {[][]byte{exif2, x3}, [][]byte{loc(2), x}, "!no extents", "<x/>"},
		"another file's":         {[][]byte{exif2, x3}, [][]byte{locOf(2, 0, 1, 0, 0, 20), x}, "!another file", "<x/>"},
		"idat's, of a source":    {[][]byte{exif2, x3}, [][]byte{locOf(2, 1, 1, 0, 0, 20), x}, tiffA, "<x/>"},
		"idat's rest":            {[][]byte{exif2, x3}, [][]byte{a, loc(3, 34, 0)}, tiffA, "<x/>"},
		"rest, of a base":        {[][]byte{exif2, x3}, [][]byte{a, locOf(3, 1, 0, 30, 4, 0)}, tiffA, "<x/>"},
		"one extent of rest":     {[][]byte{exif2, x3}, [][]byte{a, loc(3, 34, 1, 35, 0)}, tiffA, "<"},
		"emptied in the file":    {[][]byte{exif2, x3}, [][]byte{a, locOf(3, 0, 0, 0, 9, 0)}, tiffA, ""},
		"of other items":         {[][]byte{exif2, x3}, [][]byte{locOf(2, 2, 0, 0, 0, 20), x}, "!construction method 2", "<x/>"},
		"protected":              {[][]byte{secret, x3}, [][]byte{a, x}, "!protected", "<x/>"},
		"compressed":             {[][]byte{exif2, infe(3, "mime", xmpType+"deflate\x00")}, [][]byte{a, x}, tiffA, "!content encoded"},
		"encoded as nothing":     {[][]byte{exif2, infe(3, "mime", xmpType+"\x00")}, [][]byte{a, x}, tiffA, "<x/>"},
		"type's end left out":    {[][]byte{exif2, infe(3, "mime", "\x00Application/RDF+XML")}, [][]byte{a, x}, tiffA, "<x/>"},
		"two alike":              {[][]byte{exif2, x3, exif4, x5}, [][]byte{a, x, loc(4, 0, 20), loc(5, 34, 4)}, tiffA, "<x/>"},
		"two that differ":        {[][]byte{exif2, x3, exif4, x5}, [][]byte{a, x, loc(4, 20, 14), loc(5, 34, 2)}, "!differ", "<x/>|<x"},
		"differ, then alike":     {[][]byte{exif2, exif4, infe(6, "Exif", "\x00")}, [][]byte{a, loc(4, 20, 14), loc(6, 0, 20)}, "!differ", ""},
		"one bad, one not":       {[][]byte{exif2, exif4, x3, x5}, [][]byte{loc(2, 99, 1), loc(4, 20, 14), loc(3, 99, 1), loc(5, 34, 4)}, "!past the end", "!past the end"},
		"one good, one not":      {[][]byte{exif2, exif4, x3, x5}, [][]byte{a, loc(4, 99, 1), x, loc(5, 99, 1)}, "!past the end", "!past the end"},
		"emptied, and a new one": {[][]byte{exif2, x3, x5}, [][]byte{a, locOf(3, 0, 0, 0, 9, 0), loc(5, 34, 4)}, tiffA, "<x/>"},
		"reserved bits":          {[][]byte{exif2}, [][]byte{locOf(2, 0xfff1, 0, 0, 0, 20)}, tiffA, ""},
		"not of the metadata":    {[][]byte{exif2}, [][]byte{locOf(1, 2, 7, 0, 0, 1), a}, tiffA, ""},
	} {
		t.Run(name, func(t *testing.T) {
			check(t, file(hdlr, pitm, photo(c.infos...), iloc(c.locs...), box("idat", []byte(data))), c.exif, c.xmp)
		})
	}
	// A packet of nothing is none.
	f, err := Read(file(hdlr, pitm, photo(exif2, x3), iloc(locOf(2, 0, 0, len(ftyp), 0, 20), loc(3, 0, 0)), box("idat")))
	if err != nil {
		t.Fatal(err)
	}
	if packets, _ := f.XMP(); packets != nil {
		t.Errorf("a packet of nothing: %q", packets)
	}
	// What is given is not to be appended to in the file's own bytes.
	f, err = Read(file(hdlr, pitm, photo(exif2), iloc(a), box("idat", []byte(data))))
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := f.Exif(); len(e) == 0 || cap(e) != len(e) {
		t.Errorf("EXIF of %d bytes with room for %d", len(e), cap(e))
	}
	// Nothing, beside one of something, is no other.
	empty := func(refs ...[]byte) []byte {
		b := file(hdlr, pitm, photo(refs...), iloc(loc(2, 0, 0), locOf(4, 0, 0, 0, 0, 20)), box("idat"))
		at := len(b)
		b = bytes.Replace(b, slices.Concat(u16(4), u16(0), u16(0), u32(0)), slices.Concat(u16(4), u16(0), u16(0), u32(at)), 1)
		return append(b, exifA...)
	}
	check(t, empty(exif2, exif4), tiffA, "")
	check(t, empty(exif4, exif2), tiffA, "")
	// Of numbers of no bytes, a length is not given.
	check(t, file(hdlr, pitm, photo(exif2), full("iloc", 0, u16(0x4000), u16(1), u16(2), u16(0), u16(1), u32(0))), "!no length", "")
	// Numbers that would wrap a uint64.
	huge := bytes.Repeat([]byte{0xff}, 8)
	for _, l := range [][]byte{
		slices.Concat(huge, u16(1), u32(0), u32(1), u32(0), u32(1)),
		slices.Concat(u32(0), u32(1), u16(1), huge, u32(0), u32(1)),
		slices.Concat(u32(0), u32(1), u16(1), u32(0), u32(1), huge),
	} {
		check(t, file(hdlr, pitm, photo(exif2), full("iloc", 0, u16(0x8880), u16(1), u16(2), u16(0), l)), "!past the end", "")
	}
}

// An item of the file through a data reference is read if that is of the
// file itself.
func TestDataReferences(t *testing.T) {
	own := box("url ", u32(1))
	other := box("url ", u32(0), []byte("file:///x\x00"))
	dinf := func(entries ...[]byte) []byte {
		return box("dinf", full("dref", 0, u32(len(entries)), slices.Concat(entries...)))
	}
	for name, c := range map[string]struct {
		dinf   []byte
		source int
		want   string
	}{
		"its own":        {dinf(own), 1, tiffA},
		"none":           {dinf(other), 0, tiffA},
		"another":        {dinf(other), 1, "!another file"},
		"the second":     {dinf(other, own), 2, tiffA},
		"not the second": {dinf(own, other), 2, "!another file"},
		"past them":      {dinf(own), 2, "!another file"},
		"after a fault":  {dinf(own, []byte("\x00\x00\x00\x01url "), own), 3, "!another file"},
		"before a fault": {dinf(own, []byte("\x00\x00\x00\x01url ")), 1, tiffA},
		"of no flags":    {dinf(box("url ")), 1, "!another file"},
		"no dref":        {box("dinf", box("free", u32(0), u32(1), own)), 1, "!another file"},
		"an empty dinf":  {box("dinf"), 1, "!another file"},
	} {
		t.Run(name, func(t *testing.T) {
			make := func(at int) []byte {
				return file(hdlr, pitm, photo(infe(2, "Exif", "")), c.dinf, iloc(locOf(2, 0, c.source, 0, at, 20)))
			}
			check(t, append(make(len(make(0))), exifA...), c.want, "")
		})
	}
}

func TestTIFF(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{exifA, tiffA},
		{exifB, tiffB},
		{"\x00\x00\x00\x02ab" + tiffB, tiffB},
		{"\x00\x00\x00\x00Exif\x00\x00" + tiffA, tiffA},
		{tiffA, tiffA},
		{tiffB, tiffB},
		{"Exif\x00\x00" + tiffB, tiffB},
		{"\x00\x00\x00\x07Exif\x00\x00" + tiffA, "!"},
		{"\x00\x00\x00\x00", "!"},
		{"\x00", "!"},
		{"", ""},
	} {
		got, err := tiff([]byte(c.in))
		if c.want == "!" {
			if err == nil {
				t.Errorf("%q: %q", c.in, got)
			}
		} else if err != nil || string(got) != c.want {
			t.Errorf("%q: %q, %v", c.in, got, err)
		}
	}
}

func TestReadRefuses(t *testing.T) {
	infos := photo(infe(2, "Exif", "\x00"))
	locs := iloc(loc(2, 0, 1))
	idat := box("idat", []byte("a"))
	long := func(b []byte) []byte { // whose size says more
		b = bytes.Clone(b)
		binary.BigEndian.PutUint32(b, uint32(len(b)+1))
		return b
	}
	meta := file(hdlr)[len(ftyp):]
	for name, c := range map[string]struct {
		b    []byte
		want string
	}{
		"nothing":                 {nil, "cut short"},
		"seven bytes":             {ftyp[:7], "cut short"},
		"no ftyp":                 {meta, "no ftyp"},
		"a meta cut short":        {file(hdlr)[:len(ftyp)+20], `"meta" of`},
		"a second cut short":      {slices.Concat(ftyp, meta, meta[:12]), `"meta" of`},
		"a meta of no version":    {slices.Concat(ftyp, box("meta", []byte("abc"))), "meta box cut short"},
		"no meta":                 {ftyp, "neither a meta"},
		"a meta's head cut":       {file(hdlr)[:len(ftyp)+5], "neither a meta"},
		"a meta hidden":           {slices.Concat(ftyp, u32(0), []byte("free"), meta), "neither a meta"},
		"two metas":               {slices.Concat(ftyp, meta, meta), "two meta"},
		"a box before it cut":     {slices.Concat(ftyp, long(box("free"))), `"free" of`},
		"a size less than a head": {slices.Concat(ftyp, u32(7), []byte("free")), `"free" of 7`},
		"a large size cut":        {slices.Concat(ftyp, u32(1), []byte("free"), u32(0)), `"free" cut short`},
		"a large size of 15":      {slices.Concat(ftyp, u32(1), []byte("free"), u32(0), u32(15)), `"free" of 15`},
		"a box cut, no handler":   {file(long(hdlr)), `"hdlr" of`},
		"two of a box":            {file(hdlr, pitm, pitm), "two pitm"},
		"no primary":              {file(hdlr, infos, locs, idat), "no pitm"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Read(c.b); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v; want %q", err, c.want)
			}
		})
	}
}

// A file with a fault in its index is refused, whatever could be read.
func TestFaults(t *testing.T) {
	long := func(b []byte) []byte { // whose size says more
		b = bytes.Clone(b)
		binary.BigEndian.PutUint32(b, uint32(len(b)+1))
		return b
	}
	short := func(b []byte, by int) []byte { // and whose size says so
		b = bytes.Clone(b[:len(b)-by])
		binary.BigEndian.PutUint32(b, uint32(len(b)))
		return b
	}
	unsized := func(b []byte) []byte { return slices.Concat(u32(0), b[4:]) }
	e, x, i9 := infe(2, "Exif", "\x00"), infe(3, "mime", xmpType), infe(9, "hvc1", "")
	infos := photo(e, x, i9)
	locs := iloc(loc(2, 0, 20), loc(3, 20, 4))
	idat := box("idat", []byte(exifA+"<x/>"))
	refs := func(b ...[]byte) []byte { return full("iref", 0, b...) }
	r2 := ref("cdsc", 2, 1)
	both := refs(r2, ref("cdsc", 3, 1))
	free := box("free")
	in := func(infos, refs, locs []byte) []byte { return file(hdlr, pitm, infos, refs, locs, idat) }
	check(t, in(infos, both, locs), tiffA, "<x/>")
	for name, c := range map[string]struct {
		b    []byte
		want string
	}{
		"a box past the meta":   {file(hdlr, pitm, infos, both, locs, idat, long(free)), `"free" of`},
		"a head cut":            {file(hdlr, pitm, infos, both, locs, idat, free[:7]), "a box cut short"},
		"a box of no size":      {file(hdlr, pitm, infos, locs, idat, unsized(free), both), `"free" in another, of no size`},
		"no handler":            {file(pitm, infos, both, locs, idat), "no hdlr"},
		"a handler cut":         {file(short(hdlr, 14), pitm, infos, both, locs, idat), "no hdlr"},
		"no iinf":               {file(hdlr, pitm, both, locs, idat), "no iinf"},
		"another handler":       {file(full("hdlr", 0, u32(0), []byte("pibt")), pitm, infos, both, locs, idat), "of handler"},
		"a handler, and pitm":   {file(full("hdlr", 0, u32(0), []byte("pibt")), pitm), "of handler"},
		"a handler, and iinf":   {file(full("hdlr", 0, u32(0), []byte("pibt")), infos), "of handler"},
		"iinf cut":              {in(short(iinf(), 1), both, locs), "no iinf"},
		"an infe cut":           {in(photo(short(e, 5), x), both, locs), "infe box not"},
		"an infe cut in its id": {in(photo(e, x, full("infe", 1, []byte{0})), both, locs), "infe box not"},
		"an infe past iinf":     {in(photo(e, long(x)), both, locs), `"infe" of`},
		"an infe's head cut":    {in(photo(e, x[:5]), both, locs), "a box cut short"},
		"an infe of no size":    {in(photo(unsized(i9), e, x), both, locs), "of no size"},
		"iref cut":              {in(infos, box("iref", u16(0)), locs), "iref box not"},
		"a reference cut":       {in(infos, refs(short(ref("cdsc", 3, 9), 1), r2), locs), "cdsc reference cut"},
		"its count cut":         {in(infos, refs(r2, short(ref("cdsc", 3), 1)), locs), "cdsc reference cut"},
		"its count left out":    {in(infos, refs(r2, short(ref("cdsc", 3), 2)), locs), "cdsc reference cut"},
		"a reference past iref": {in(infos, refs(r2, long(ref("cdsc", 3, 9))), locs), `"cdsc" of`},
		"a reference's head":    {in(infos, refs(r2, ref("cdsc", 3, 9)[:5]), locs), "a box cut short"},
		"primary not listed":    {in(iinf(e, x, i9), refs(), locs), "not listed"},
		"pitm of a version":     {file(hdlr, full("pitm", 2, u32(1)), infos, both, locs, idat), "no pitm"},
		"iinf of a version":     {in(full("iinf", 2, u32(4), infos[14:]), both, locs), "no iinf"},
		"iinf of one more":      {in(full("iinf", 0, u16(5), infos[14:]), both, locs), "which says 5"},
		"iinf of one fewer":     {in(full("iinf", 0, u16(3), infos[14:]), both, locs), "which says 3"},
		"another box in iinf":   {in(photo(e, x, box("infx")), both, locs), "which says 4"},
		"an old infe":           {in(photo(e, x, full("infe", 1, u16(9), u16(0), []byte("hvc1"))), both, locs), "infe box not"},
		"a new infe":            {in(photo(e, x, full("infe", 4, u32(9), u16(0), []byte("hvc1"))), both, locs), "infe box not"},
		"an item twice":         {in(photo(e, x, x), both, locs), "item 3 is listed twice"},
		"a type cut":            {in(photo(e, infe(3, "mime", "\x00application/rdf+x")), both, locs), "no whole content type"},
		"a name cut":            {in(photo(e, infe(3, "mime", "a")), both, locs), "no whole content type"},
		"a name for a type":     {in(photo(e, infe(3, "mime", "")), both, locs), "no whole content type"},
		"iref of a version":     {in(infos, full("iref", 2, r2), locs), "iref box not"},
		"a reference of more":   {in(infos, refs(r2, box("cdsc", u16(3), u16(0), u16(9))), locs), "more than it says"},
		"one from no item":      {in(infos, refs(r2, ref("cdsc", 260, 9)), locs), "item 260, which is not listed"},
		"an iloc of more":       {in(infos, both, full("iloc", 1, locs[12:], []byte{0})), "more than it says"},
		"no location":           {in(infos, both, iloc(loc(2, 0, 20))), "item 3 has no location"},
		"two locations":         {in(infos, both, iloc(loc(2, 0, 20), loc(3, 20, 4), loc(3, 20, 4))), "item 3 has two"},
		"two references":        {in(infos, refs(r2, ref("cdsc", 3, 9), ref("cdsc", 3, 1)), locs), "two cdsc references from item 3"},
		"no type":               {in(photo(e, infe(3, "mime", "application/rdf+xml\x00\x00")), both, locs), "no whole content type"},
		"no metadata, a fault":  {file(hdlr, photo()), "no pitm"},
		"an iloc cut":           {in(infos, both, short(locs, 1)), "iloc box cut"},
		"no iloc":               {file(hdlr, pitm, infos, both, idat), "no iloc"},
		"an iloc's head cut":    {in(infos, both, full("iloc", 1, u16(0x4440))), "no iloc"},
		"an iloc of a version":  {in(infos, both, full("iloc", 3, make([]byte, 9))), "no iloc"},
		"numbers of 5 bytes":    {in(infos, both, full("iloc", 1, u16(0x4450), u16(0))), "5 bytes"},
		"an index of 1 byte":    {in(infos, both, full("iloc", 1, u16(0x4441), u16(0))), "1 bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			if f, err := Read(c.b); f != nil || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v, %v; want an error of %q", f, err, c.want)
			}
		})
	}
	// Not of the index: an item not to be read, and a reference to one of
	// text.
	check(t, in(photo(full("infe", 2, u16(2), u16(1), []byte("Exif\x00")), x), both, locs), "!protected", "<x/>")
	check(t, in(photo(e, x, infe(7, "mime", "\x00text/plain\x00")), refs(ref("cdsc", 2, 7)), locs), "", "<x/>")
}

// An item emptied where it was says nothing against one that is not: of
// those said to be the photo's, or, if they hold nothing, the rest.
func TestEmptied(t *testing.T) {
	infos := photo(infe(3, "mime", xmpType), infe(5, "mime", xmpType))
	idat := box("idat", []byte("<x/>"))
	for name, c := range map[string]struct {
		refs   []byte
		offset int
	}{
		"both said":        {slices.Concat(ref("cdsc", 3, 1), ref("cdsc", 5, 1)), 9},
		"the new not said": {ref("cdsc", 3, 1), 9},
		"its place gone":   {ref("cdsc", 3, 1), 1 << 20},
	} {
		t.Run(name, func(t *testing.T) {
			check(t, file(hdlr, pitm, infos, full("iref", 0, c.refs), iloc(locOf(3, 0, 0, 0, c.offset, 0), loc(5, 0, 4)), idat), "", "<x/>")
		})
	}
	// Emptied, what was not to be read; and one blanked where it was.
	check(t, file(hdlr, pitm, photo(infe(3, "mime", xmpType+"deflate\x00"), infe(5, "mime", xmpType)),
		iloc(locOf(3, 0, 0, 0, 9, 0), loc(5, 0, 4)), idat), "", "<x/>")
	check(t, file(hdlr, pitm, infos, full("iref", 0, ref("cdsc", 3, 1)), iloc(loc(3, 4, 5), loc(5, 0, 4)),
		box("idat", []byte("<x/> \t\r\n\x00"))), "", "<x/>")
	for _, c := range []struct{ encoding, blank string }{
		{"", "\xef\xbb\xbf   "},
		{"deflate\x00", "       "},
		{"", "\x00   "},
	} {
		check(t, file(hdlr, pitm, photo(infe(3, "mime", xmpType+c.encoding), infe(5, "mime", xmpType)),
			full("iref", 0, ref("cdsc", 3, 1)), iloc(loc(3, 4, len(c.blank)), loc(5, 0, 4)),
			box("idat", []byte("<x/>"+c.blank))), "", "<x/>")
	}
	check(t, file(hdlr, pitm, photo(infe(3, "Exif", ""), infe(5, "Exif", "")), full("iref", 0, ref("cdsc", 3, 1)),
		iloc(loc(3, 20, 9), loc(5, 0, 20)), box("idat", []byte(exifA), make([]byte, 9))), tiffA, "")
	// EXIF cut short is not blank.
	for _, cut := range []int{4, 7} {
		check(t, file(hdlr, pitm, photo(infe(3, "Exif", "")), iloc(loc(3, 0, cut)), box("idat", []byte(exifA))), "!no TIFF structure", "")
	}
	// Of an item not there, emptied: nothing, alone or not.
	gone := full("iref", 0, ref("cdsc", 3, 7))
	check(t, file(hdlr, pitm, photo(infe(3, "mime", xmpType)), gone, iloc(locOf(3, 0, 0, 0, 9, 0))), "", "")
	check(t, file(hdlr, pitm, infos, gone, iloc(locOf(3, 0, 0, 0, 9, 0), loc(5, 0, 4)), idat), "", "<x/>")
	// In an idat there is not, even of all of it.
	check(t, file(hdlr, pitm, infos, iloc(loc(3, 0, 0), loc(5, 0, 0))), "", "!an idat box, of which there is none")
	// Extents emptied among others.
	check(t, file(hdlr, pitm, infos, iloc(locOf(3, 0, 0, 0, 1<<20, 0, 4, 4, 1<<20, 0), locOf(5, 0, 0, 0, 1<<20, 0))), "", "ftyp")
}

// What could not be read is given as it is, with the index; of the photo's
// alone, and of the kind that failed.
func TestUnread(t *testing.T) {
	infos := func(encoding string) []byte {
		return photo(infe(2, "Exif", ""), infe(3, "mime", xmpType+encoding), infe(4, "mime", xmpType), infe(5, "mime", xmpType), infe(6, "mime", xmpType))
	}
	refs := full("iref", 0, ref("cdsc", 2, 1), ref("cdsc", 3, 1), ref("cdsc", 4, 2), ref("cdsc", 5, 1))
	in := func(encoding string, exif int) []byte {
		return file(hdlr, pitm, infos(encoding), refs, iloc(loc(2, 0, exif), loc(3, 20, 4), loc(4, 20, 3), loc(5, 20, 2), locOf(6, 0, 0, 0, 1<<20, 4)),
			box("idat", []byte(exifA+"<x/>")))
	}
	for name, c := range map[string]struct {
		b    []byte
		want string
	}{
		"all read":     {in("", 20), ""},
		"XMP encoded":  {in("deflate\x00", 20), "3 <x/> 5 <x "},
		"EXIF of none": {in("", 7), "2 " + exifA[:7] + " "},
	} {
		f, err := Read(c.b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		meta, items := f.Unread()
		got := ""
		for _, it := range items {
			got += fmt.Sprintf("%d %s ", it.ID, it.Data)
		}
		if got != c.want || (len(meta) > 0) != (c.want != "") || !bytes.Contains(c.b, meta) {
			t.Errorf("%s: %q, and %d bytes of meta; want %q", name, got, len(meta), c.want)
		}
	}
	// Those passed over for one that says it is the photo's: one that says
	// nothing, and one of an image no longer there; not the photo's own, nor
	// one of another image, nor one blanked. EXIF of its own kind is not.
	f, err := Read(file(hdlr, pitm, photo(infe(2, "Exif", ""), infe(3, "mime", xmpType), infe(4, "mime", xmpType), infe(5, "mime", xmpType), infe(6, "mime", xmpType), infe(7, "mime", xmpType)),
		full("iref", 0, ref("cdsc", 3, 1), ref("cdsc", 5, 99), ref("cdsc", 6, 2)),
		iloc(loc(2, 0, 20), loc(3, 20, 4), loc(4, 20, 3), loc(5, 20, 2), loc(6, 20, 1), loc(7, 24, 2)), box("idat", []byte(exifA+"<x/>  "))))
	if err != nil {
		t.Fatal(err)
	}
	if meta, items := f.Unread(); len(meta) == 0 || len(items) != 2 || items[0].ID != 4 || string(items[0].Data) != "<x/" || items[1].ID != 5 {
		t.Errorf("passed over: %+v, and %d bytes of meta", items, len(meta))
	}
	// Those that cannot be found are looked past, but not without end.
	for _, missing := range []int{maxFailures - 1, maxFailures} {
		var es, ls [][]byte
		for i := range missing {
			es, ls = append(es, infe(i+2, "Exif", "")), append(ls, locOf(i+2, 0, 0, 0, 1<<20, 4))
		}
		f, err := Read(file(hdlr, pitm, photo(append(es, infe(90, "Exif", ""))...), iloc(append(ls, loc(90, 0, 2))...), box("idat", []byte("ab"))))
		if err != nil {
			t.Fatal(err)
		}
		if _, items := f.Unread(); (len(items) == 1) != (missing < maxFailures) {
			t.Errorf("past %d missing: %d items", missing, len(items))
		}
	}
}

// What a small file can ask for is bounded by its size: items of many
// extents, each of the same bytes, and extents of no bytes.
func TestBounded(t *testing.T) {
	const size, items = 1 << 20, 2000
	big := box("idat", bytes.Repeat([]byte("a"), size))
	var infos, locs, failing, exifs [][]byte
	for i := range items {
		infos = append(infos, infe(i+2, "mime", xmpType))
		// Each unlike the others, for none to be passed over as alike.
		locs = append(locs, loc(i+2, 0, size/2, 0, i+1))
		// Each copying the most of it before it fails.
		exifs = append(exifs, infe(i+2, "Exif", ""))
		failing = append(failing, loc(i+2, 0, 1, 0, size-2, size, 1))
	}
	// EXIF items of all of it but the last, which say their structure is that:
	// 14 bytes, each unlike the others, of a megabyte.
	tail := u32(size - 14)
	trimmed := make([][]byte, items)
	for i := range items {
		tail = append(append(tail, tiffA...), u32(i)...)
		trimmed[i] = loc(i+2, size, 4, 0, size-14, size+4+14*i, 14)
	}
	trims := box("idat", make([]byte, size), tail)
	var none []byte
	for id := range 0xffff {
		none = append(none, slices.Concat(u16(id), u16(0), u16(0xffff))...)
	}
	for name, b := range map[string][]byte{
		"shared":  file(hdlr, pitm, photo(infos...), iloc(locs...), big),
		"failing": file(hdlr, pitm, photo(infos...), iloc(failing...), big),
		"trimmed": file(hdlr, pitm, photo(exifs...), iloc(trimmed...), trims),
		"none":    file(hdlr, pitm, photo(infos[:1]...), full("iloc", 0, u16(0), u16(0xffff), none)),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		f, err := Read(b)
		if err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		e, eerr := f.Exif()
		if x, err := f.XMP(); err == nil && eerr == nil {
			t.Errorf("%s: %d packets, and %d bytes of EXIF", name, len(x), len(e))
		} else if name == "trimmed" && !strings.Contains(eerr.Error(), "more bytes than") {
			t.Errorf("%s: %v", name, eerr)
		}
		if took, held := time.Since(start), after.TotalAlloc-before.TotalAlloc; took > 5*time.Second || held > 32<<20 {
			t.Errorf("%s: %v, and %d bytes", name, took, held)
		}
	}
}

// On a Mac: a HEIC as sips writes it, its description read of both.
func TestReadOfSips(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sips is macOS's")
	}
	dir := t.TempDir()
	src, heic := filepath.Join(dir, "a.png"), filepath.Join(dir, "a.heic")
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/usr/bin/sips", "-s", "format", "heic", "-s", "description", "a test", src, "--out", heic).CombinedOutput(); err != nil {
		t.Skipf("sips cannot write HEIC here: %v\n%s", err, out)
	}
	h, err := os.ReadFile(heic)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Read(h)
	if err != nil {
		t.Fatal(err)
	}
	e, err := f.Exif()
	if err != nil {
		t.Fatal(err)
	}
	if m, err := exif.Read(e); err != nil || m.ImageDescription != "a test" {
		t.Errorf("EXIF: %+v, %v", m, err)
	}
	packets, err := f.XMP()
	if err != nil {
		t.Fatal(err)
	}
	if m, err := xmp.ReadCopies(packets); err != nil || m == nil || len(m.Description) != 1 || m.Description[0].Text != "a test" {
		t.Errorf("XMP: %+v, %v", m, err)
	}
}

func FuzzRead(f *testing.F) {
	infos := photo(infe(2, "Exif", "\x00"), infe(3, "mime", xmpType))
	refs := full("iref", 0, ref("cdsc", 2, 1), ref("cdsc", 3, 1))
	f.Add(file(hdlr, pitm, infos, refs, iloc(loc(2, 0, 5, 5, 15), loc(3, 20, 4)), box("idat", []byte(exifA+"<x/>"))))
	f.Add(file(hdlr, pitm, infos, iloc(locOf(2, 0, 0, 0, 0, 20))))
	f.Fuzz(func(t *testing.T, b []byte) {
		file, err := Read(b)
		if err != nil {
			return
		}
		if e, err := file.Exif(); err != nil && e != nil || len(e) > len(b) {
			t.Errorf("%d bytes of EXIF of %d, %v", len(e), len(b), err)
		}
		packets, err := file.XMP()
		n := 0
		for _, p := range packets {
			n += len(p)
		}
		if err != nil && packets != nil || n > len(b) {
			t.Errorf("%d bytes of XMP of %d, %v", n, len(b), err)
		}
	})
}
