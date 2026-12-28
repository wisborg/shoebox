package pngchunk

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"slices"
	"strings"
	"testing"
)

func piece(typ, data string) string {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	b = append(append(b, typ...), data...)
	return string(binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:])))
}

func deflated(s string) string {
	var b bytes.Buffer
	z := zlib.NewWriter(&b)
	z.Write([]byte(s))
	z.Close()
	return b.String()
}

// metadataOf reads the metadata of a PNG, from its chunks.
func metadataOf(png []byte, limit int) ([]byte, [][]byte, error) {
	var chunks []Chunk
	err := MetadataChunks(png, func(_ int, c Chunk, damaged bool) {
		if !damaged {
			chunks = append(chunks, c)
		}
	})
	exif, xmp, rerr := Metadata(chunks, limit)
	return exif, xmp, errors.Join(err, rerr)
}

// Every chunk of text is given, and EXIF, with its place.
func TestMetadataChunks(t *testing.T) {
	bad := []byte(piece("tEXt", "damaged"))
	bad[len(bad)-1] ^= 1
	var got []string
	err := MetadataChunks([]byte(string(signature)+piece("IHDR", "x")+piece("tEXt", "a")+piece("iTXt", "b")+string(bad)+string(bad)+piece("IDAT", "x")+
		piece("zTXt", "c")+piece("eXIf", "d")+piece("eXIf", "e")+piece("tIME", "x")+piece("IEND", "")+piece("tEXt", "f")), func(at int, c Chunk, damaged bool) {
		got = append(got, fmt.Sprint(at, " ", c.Type, " ", string(c.Data), " ", damaged))
	})
	if want := []string{"1 tEXt a false", "2 iTXt b false", "3 tEXt damaged true", "4 tEXt damaged true", "6 zTXt c false", "7 eXIf d false", "8 eXIf e false"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if err == nil || strings.Count(err.Error(), "CRC") != 1 {
		t.Errorf("a damaged chunk: %v", err)
	}
}

func TestMetadata(t *testing.T) {
	const key = "XML:com.adobe.xmp\x00"
	xmp := func(text string) string { return piece("iTXt", key+"\x00\x00en\x00key\x00"+text) }
	small := func(text string) string { return piece("iTXt", key+"\x01\x00\x00\x00"+deflated(text)) }
	damaged := func(s string) string { return s[:len(s)-1] + string(s[len(s)-1]^1) }
	end := piece("IEND", "")
	const limit = 1000
	var many, most []string
	for i := range maxPackets + 1 {
		many = append(many, xmp(fmt.Sprint(i)))
		most = append(most, fmt.Sprint(i))
	}
	for name, c := range map[string]struct {
		png, exif string
		xmp       []string
		err       string
	}{
		"none":                         {png: piece("IHDR", "x") + end},
		"both, around the image":       {png: piece("eXIf", "II") + piece("IDAT", "x") + xmp("<a>") + end, exif: "II", xmp: []string{"<a>"}},
		"compressed":                   {png: small("<a>") + end, xmp: []string{"<a>"}},
		"two, one of them twice":       {png: xmp("a") + small("b") + xmp("a") + end, xmp: []string{"a", "b"}},
		"of nothing":                   {png: xmp("") + end},
		"text of another keyword":      {png: piece("iTXt", "Comment\x00\x00\x00\x00\x00hello") + end},
		"past IEND":                    {png: end + xmp("a")},
		"without IEND":                 {png: xmp("a"), xmp: []string{"a"}},
		"a raw profile":                {png: piece("zTXt", "Raw profile type iptc\x00\x00x") + piece("eXIf", "II") + end, exif: "II", err: "Raw profile"},
		"a raw profile, as tEXt":       {png: piece("tEXt", "Raw profile type xmp\x00x") + end, err: "Raw profile"},
		"a raw profile, as iTXt":       {png: piece("iTXt", "Raw profile type 8bim\x00x") + end, err: "Raw profile"},
		"a raw profile in capitals":    {png: piece("zTXt", "Raw profile type APP1\x00\x00x") + end, err: "Raw profile"},
		"a bad XMP chunk among others": {png: xmp("a") + piece("iTXt", key) + xmp("b") + end, err: "not as the format says"},
		"raw profiles, said once":      {png: piece("tEXt", "Raw profile type APP1\x00x") + piece("iTXt", "Raw profile type exif\x00x") + end, err: "is not read"},
		"a raw colour profile":         {png: piece("zTXt", "Raw profile type icc\x00\x00x") + piece("tEXt", "Raw profile type") + piece("tEXt", "Comment\x00iptc") + piece("tEXt", "iptc\x00x") + piece("prVt", "Raw profile type iptc\x00x") + end},
		"cut short":                    {png: piece("eXIf", "II") + xmp("a")[:20], exif: "II", err: "cut short"},
		"EXIF twice: the first":        {png: piece("eXIf", "II") + piece("eXIf", "MM") + end, exif: "II"},
		"EXIF damaged":                 {png: damaged(piece("eXIf", "II")) + piece("eXIf", "MM") + xmp("a") + end, exif: "MM", xmp: []string{"a"}, err: "CRC"},
		"XMP damaged":                  {png: xmp("a") + damaged(xmp("b")) + xmp("c") + piece("eXIf", "II") + end, exif: "II", xmp: []string{"a", "c"}, err: "CRC"},
		"another chunk damaged":        {png: damaged(piece("iCCP", "x")) + piece("eXIf", "II") + end, exif: "II"},
		"compressed some other way":    {png: piece("iTXt", key+"\x01\x01\x00\x00x") + end, err: "not as the format says"},
		"no such flag":                 {png: piece("iTXt", key+"\x02\x00\x00\x00x") + end, err: "not as the format says"},
		"nothing after the keyword":    {png: piece("iTXt", key) + end, err: "not as the format says"},
		"no text":                      {png: piece("iTXt", key+"\x00\x00\x00x") + end, err: "not as the format says"},
		"not zlib":                     {png: piece("iTXt", key+"\x01\x00\x00\x00x") + end, err: "iTXt"},
		"as much as may be":            {png: xmp(strings.Repeat("a", 600)) + small(strings.Repeat("b", 400)) + end, xmp: []string{strings.Repeat("a", 600), strings.Repeat("b", 400)}},
		"more than may be, together":   {png: xmp(strings.Repeat("a", 600)) + small(strings.Repeat("b", 401)) + end, err: "more than"},
		"as many as may be":            {png: strings.Join(many[:maxPackets], "") + many[0] + end, xmp: most[:maxPackets]},
		"more than may be":             {png: strings.Join(many, "") + many[0] + end, err: "XMP packets"},
		"more than may be, stored":     {png: xmp(strings.Repeat("a", 1001)) + end, err: "more than"},
	} {
		exif, got, err := metadataOf([]byte(string(signature)+c.png), limit)
		var texts []string
		for _, p := range got {
			texts = append(texts, string(p))
		}
		if string(exif) != c.exif || !slices.Equal(texts, c.xmp) || (err != nil) != (c.err != "") || err != nil && strings.Count(err.Error(), c.err) != 1 {
			t.Errorf("%s: %q, %q, %v", name, exif, texts, err)
		}
	}
	if err := MetadataChunks([]byte("GIF89a"), nil); err == nil {
		t.Error("a GIF was read")
	}
}

func FuzzMetadata(f *testing.F) {
	f.Add([]byte(piece("eXIf", "II") + piece("iTXt", "XML:com.adobe.xmp\x00\x01\x00\x00\x00"+deflated("<a>")) + piece("IEND", "")))
	f.Fuzz(func(t *testing.T, b []byte) {
		_, xmp, _ := metadataOf(append(bytes.Clone(signature), b...), 1000)
		total := 0
		for _, p := range xmp {
			total += len(p)
		}
		if total > 1000 {
			t.Errorf("%d bytes of XMP", total)
		}
	})
}
