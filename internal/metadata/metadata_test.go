package metadata

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wisborg/shoebox/internal/media"
)

const packet = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"/></x:xmpmeta>`

func be16(n int) string { return string(binary.BigEndian.AppendUint16(nil, uint16(n))) }
func be32(n int) string { return string(binary.BigEndian.AppendUint32(nil, uint32(n))) }

func segment(marker byte, data string) string {
	return "\xff" + string([]byte{marker}) + be16(len(data)+2) + data
}

// resource is a Photoshop image resource of IPTC records.
func resource(iim string) string {
	return "8BIM" + be16(0x0404) + "\x00\x00" + be32(len(iim)) + iim + strings.Repeat("\x00", len(iim)%2)
}

func jpegOf(segments ...string) string {
	return "\xff\xd8" + strings.Join(segments, "") + segment(0xda, "x") + "\xff\xd9"
}

func pngOf(chunks ...string) string {
	out := "\x89PNG\r\n\x1a\n"
	for i := 0; i < len(chunks); i += 2 {
		body := chunks[i] + chunks[i+1]
		out += be32(len(chunks[i+1])) + body + be32(int(crc32.ChecksumIEEE([]byte(body))))
	}
	return out
}

func box(typ string, parts ...string) string {
	body := strings.Join(parts, "")
	return be32(len(body)+8) + typ + body
}

// heicOf is a HEIC of a photo, item 1, and an EXIF item of tiff and an XMP
// item of xmp, each describing it; the XMP's length is said to be past more
// than it is.
func heicOf(tiff, xmp string, past int) string {
	exif := be32(0) + tiff
	infe := func(id int, rest string) string { return box("infe", be32(2<<24), be16(id), be16(0), rest) }
	loc := func(id, at, n int) string {
		return be16(id) + be16(1) + be16(0) + be16(1) + be32(at) + be32(n)
	}
	ref := func(from int) string { return box("cdsc", be16(from), be16(1), be16(1)) }
	return box("ftyp", "heic", be32(0), "mif1") + box("meta", be32(0),
		box("hdlr", be32(0), be32(0), "pict", strings.Repeat("\x00", 13)),
		box("pitm", be32(0), be16(1)),
		box("iinf", be32(0), be16(3), infe(1, "hvc1\x00"), infe(2, "Exif\x00"), infe(3, "mime\x00application/rdf+xml\x00")),
		box("iref", be32(0), ref(2), ref(3)),
		box("iloc", be32(1<<24), "\x44\x00", be16(3), loc(1, 0, 1), loc(2, 0, len(exif)), loc(3, len(exif), len(xmp)+past)),
		box("idat", exif, xmp))
}

func TestRead(t *testing.T) {
	const tiff = "II*\x00\x08\x00\x00\x00\x00\x00\x00\x00\x00\x00"
	const iim = "\x1c\x02\x78\x00\x02hi"
	const ps, xap = "Photoshop 3.0\x00", "http://ns.adobe.com/xap/1.0/\x00"
	app1, app13 := "Exif\x00\x00"+tiff, ps+resource(iim)
	for name, c := range map[string]struct {
		file       string
		exif, iptc string
		xmp        []string
		err        string
	}{
		"a JPEG of each":                          {file: jpegOf(segment(0xe1, app1), segment(0xe1, xap+packet), segment(0xed, app13)), exif: tiff, xmp: []string{packet}, iptc: iim},
		"a JPEG of none":                          {file: jpegOf()},
		"a JPEG of two IPTCs":                     {file: jpegOf(segment(0xe1, app1), segment(0xed, app13), segment(0xe0, "x"), segment(0xed, ps+resource("\x1c\x02\x78\x00\x02ho"))), exif: tiff, err: "IPTC: "},
		"a HEIC whose XMP is past its end":        {file: heicOf(tiff, packet, 1), exif: tiff, err: "XMP: "},
		"a JPEG cut short":                        {file: "\xff\xd8\xff\xe1\x00", err: "jpegseg"},
		"a PNG of both":                           {file: pngOf("eXIf", tiff, "iTXt", "XML:com.adobe.xmp\x00\x00\x00\x00\x00"+packet, "IEND", ""), exif: tiff, xmp: []string{packet}},
		"a PNG cut short":                         {file: pngOf("eXIf", tiff) + "xx", exif: tiff, err: "cut short"},
		"a PNG of a raw profile":                  {file: pngOf("tEXt", "Raw profile type iptc\x00x", "eXIf", tiff, "IEND", ""), exif: tiff, err: "not read"},
		"a JPEG of EXIF in two":                   {file: jpegOf(segment(0xe1, "Exif\x00\x00II*\x00"), segment(0xe1, "Exif\x00\x00and"), segment(0xe0, "x"), segment(0xe1, "Exif\x00\x00not")), exif: "II*\x00and"},
		"a HEIC of both":                          {file: heicOf(tiff, packet, 0), exif: tiff, xmp: []string{packet}},
		"a HEIC whose EXIF is none, its XMP kept": {file: heicOf("not a TIFF", packet, 0), xmp: []string{packet}, err: "EXIF: "},
		"a HEIC with no index":                    {file: box("ftyp", "heic", be32(0), "mif1"), err: "heif"},
		"not a photo":                             {file: "GIF89a", err: media.ErrNotPhoto.Error()},
	} {
		b := []byte(c.file)
		blocks, err := Of(b)
		clear(b) // what is given is not the file's bytes
		own, rerr := Read(blocks)
		err = errors.Join(err, rerr)
		var xmp []string
		for _, p := range own.XMP {
			xmp = append(xmp, string(p))
		}
		if string(own.Exif) != c.exif || string(own.IPTC) != c.iptc || !slices.Equal(xmp, c.xmp) {
			t.Errorf("%s: %.200q", name, own)
		}
		if (err != nil) != (c.err != "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, want %q", name, err, c.err)
		}
	}
}

// Of keeps what metadata may be in, whether or not it can be read.
func TestOf(t *testing.T) {
	full := strings.Repeat("a", 65533)
	var many, large []string
	for range MaxBlocks + 2 {
		many = append(many, segment(0xfe, "x"))
	}
	for range MaxSize/len(full) + 3 {
		large = append(large, segment(0xe1, full))
	}
	for name, c := range map[string]struct {
		file string
		want string // the kinds and places
		n    int    // or how many
		err  string
	}{
		"a JPEG": {file: jpegOf(segment(0xe1, "EXIF?"), segment(0xe0, "JFIF\x00"), segment(0xe1, ""), segment(0xe1, "http://ns.adobe.com/xmp/extension/\x00x"),
			segment(0xe2, "MPF\x00"), segment(0xed, "x"), segment(0xfe, "x"), segment(0xec, "x")), want: "jpeg:app1 0, jpeg:app1 3, jpeg:app13 5, jpeg:com 6, jpeg:app12 7"},
		"a PNG":                {file: pngOf("tEXt", "x", "IDAT", "x", "zTXt", "x", "iTXt", "x", "eXIf", "x", "IEND", ""), want: "png:tEXt 0, png:zTXt 2, png:iTXt 3, png:eXIf 4"},
		"a HEIC":               {file: heicOf("II*\x00\x08\x00\x00\x00\x00\x00\x00\x00\x00\x00", packet, 0), want: "heif:exif 0, heif:xmp 1"},
		"a PNG damaged":        {file: strings.Replace(pngOf("tEXt", "Raw profile type iptc\x00x", "eXIf", "x", "IEND", ""), "iptc", "iptd", 1), want: "png-damaged:tEXt 0, png:eXIf 1", err: "CRC"},
		"a HEIC of no EXIF":    {file: heicOf("not a TIFF", packet, 0), want: "heif:xmp 1, heif:meta 2, heif:item:2 3", err: "EXIF: "},
		"more than may be":     {file: jpegOf(many...), n: MaxBlocks, err: "2 parts"},
		"larger, but the last": {file: jpegOf(append(large, segment(0xfe, "x"))...), n: MaxSize/len(full) + 1, err: "3 parts"},
	} {
		blocks, err := Of([]byte(c.file))
		var got []string
		size := 0
		for _, b := range blocks {
			got = append(got, fmt.Sprint(b.Kind, " ", b.N))
			size += len(b.Data)
		}
		if g := strings.Join(got, ", "); c.want != "" && g != c.want || c.n != 0 && len(blocks) != c.n || size > MaxSize {
			t.Errorf("%s: %d, of %d bytes: %.200s", name, len(blocks), size, g)
		}
		if (err != nil) != (c.err != "") || err != nil && strings.Count(err.Error(), c.err) != 1 {
			t.Errorf("%s: %v, want %q, once", name, err, c.err)
		}
	}
}

// What can be read is kept before what cannot, wherever each is; and all is
// given in the file's order.
func TestOfKeepsWhatIsReadFirst(t *testing.T) {
	const xap = "http://ns.adobe.com/xap/1.0/\x00"
	const key = "XML:com.adobe.xmp\x00\x00\x00\x00\x00"
	var large, chunks []string
	for range MaxSize/65533 + 1 {
		large = append(large, segment(0xe1, strings.Repeat("a", 65533)))
	}
	for range MaxBlocks {
		large = append(large, segment(0xfe, "x"))
		chunks = append(chunks, "tEXt", "x")
	}
	for name, c := range map[string]struct {
		file  string
		kinds []string
		last  int
	}{
		"a JPEG": {jpegOf(append(large, segment(0xe1, "Exif\x00\x00II"), segment(0xe1, xap+packet), segment(0xed, "Photoshop 3.0\x00"))...),
			[]string{"jpeg:app1", "jpeg:app1", "jpeg:app13"}, len(large) + 2},
		"a PNG": {pngOf(append(chunks, "eXIf", "II", "iTXt", key+packet, "IEND", "")...), []string{"png:eXIf", "png:iTXt"}, MaxBlocks + 1},
	} {
		blocks, err := Of([]byte(c.file))
		if err == nil || len(blocks) < len(c.kinds) {
			t.Fatalf("%s: %d blocks, %v", name, len(blocks), err)
		}
		if !slices.IsSortedFunc(blocks, func(a, b Block) int { return a.N - b.N }) {
			t.Errorf("%s: not in the file's order", name)
		}
		var kinds []string
		for _, b := range blocks[len(blocks)-len(c.kinds):] {
			kinds = append(kinds, b.Kind)
		}
		if !slices.Equal(kinds, c.kinds) || blocks[len(blocks)-1].N != c.last {
			t.Errorf("%s: last %q, at %d", name, kinds, blocks[len(blocks)-1].N)
		}
	}
}

func TestSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.xmp")
	for name, c := range map[string]struct {
		file string
		ok   bool
	}{"XMP": {packet, true}, "nothing": {"", false}, "other XML": {"<a/>", false}, "too large": {packet + strings.Repeat(" ", MaxSize), false}} {
		if err := os.WriteFile(path, []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		b, err := Sidecar(path)
		if (err == nil) != c.ok || c.ok && !bytes.Equal(b, []byte(c.file)) {
			t.Errorf("%s: %d bytes, %v", name, len(b), err)
		}
	}
	if _, err := Sidecar(path + "x"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("none: %v", err)
	}
}
