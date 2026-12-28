package media

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"syscall"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/icc"
	"github.com/wisborg/shoebox/internal/jpegseg"
	"github.com/wisborg/shoebox/internal/pngchunk"
)

// Limits on what a photo may be. A file's header is read and its size
// checked against them before its pixels are decoded -- by Go, or by sips
// -- so a small file claiming to be enormous costs nothing.
const (
	MaxPixels = 120_000_000 // past any camera Shoebox expects, by far
	MaxBytes  = 300 << 20
	MaxAspect = 1000 // past any panorama, by far
)

// displayP3 is macOS's Display P3 profile: what a photo whose profile is
// not simple is converted to at import (docs/plan.md, step 4). Its bytes
// are not served: a rendition carries a profile written anew from its colour
// alone (icc.Served).
const displayP3 = "/System/Library/ColorSync/Profiles/Display P3.icc"

// photo is a photo as loaded: its pixels as decoded, as stored; the
// orientation they are shown at; and their colour. They are taken into
// linear light, the right way up, and hashed, by decode. grey: a grey
// photo, served as sRGB, whose renditions are grey (newPhoto).
type photo struct {
	img image.Image
	o   int
	colour
	grey bool
}

// newPhoto is a photo of img, shown at orientation o, of colour c. Grey,
// if img is, its three channels are read by one curve, and it is served
// with no profile, as sRGB: then its channels are alike, and its
// renditions are encoded as grey, of one component. One with an RGB
// profile applied (profileOf) keeps three if the profile is of another
// space than sRGB, which it is then served in, or if its channels' curves
// differ, which tints the grey.
func newPhoto(img image.Image, o int, c colour, grey bool) *photo {
	one := &c.in.toLinear[0][0] == &c.in.toLinear[1][0] && &c.in.toLinear[1][0] == &c.in.toLinear[2][0]
	return &photo{img, o, c, grey && one && c.rebuilt == nil}
}

// maxFtyp is the most bytes an ftyp box is taken to be: past any real
// one's few brands by far.
const maxFtyp = 4096

// heicBrands are the HEIF brands of an HEVC-coded image (or sequence of
// them): HEIC. mif1 and msf1 say only "HEIF", which an AVIF is too.
var heicBrands = []string{"heic", "heix", "heim", "heis", "hevc", "hevx"}

// Kind is a photo file's format -- "jpeg", "png" or "heic", or "" for one
// Shoebox does not take -- by its first bytes, not its name. A HEIF
// is a HEIC if its major brand, or one of the brands it is compatible
// with, is HEIC's; an AVIF is not taken (docs/plan.md: AVIF, not yet).
func Kind(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "jpeg"
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case len(b) >= 16 && string(b[4:8]) == "ftyp":
		// No ftyp is longer than a few brands: a box of more is no HEIC's.
		size := int(binary.BigEndian.Uint32(b))
		if size < 16 || size > min(len(b), maxFtyp) || size%4 != 0 {
			return ""
		}
		// The major brand, the minor version, then the compatible brands,
		// each looked at where it is.
		brand := func(at int) string { return string(b[at : at+4]) }
		heic := slices.Contains(heicBrands, brand(8))
		for at := 16; at+4 <= size; at += 4 {
			switch {
			case brand(at) == "avif" || brand(at) == "avis":
				return ""
			case slices.Contains(heicBrands, brand(at)):
				heic = true
			}
		}
		if brand(8) == "avif" || brand(8) == "avis" || !heic {
			return ""
		}
		return "heic"
	}
	return ""
}

// boxesWhole reports whether the boxes an ISO-BMFF file's image is in (a
// HEIC's ftyp and meta -- or the moov of a sequence of images, which may
// have no meta of the file's own -- and its mdat if it has one) are whole,
// at the top level: none of them runs past the end of the file, as in one
// cut short.
// What follows them -- a tail too short to be a box, a box of no use to
// the image -- is let be: a photo with a few bytes more than it needs is
// still the photo. (One whose image data is missing all the same, sips
// gives back black, which is refused: errSipsBlack.)
func boxesWhole(b []byte) bool {
	seen := map[string]bool{}
	needed := func(typ string) bool {
		return typ == "ftyp" || typ == "meta" || typ == "moov" || typ == "mdat"
	}
	whole := func() bool { return seen["ftyp"] && (seen["meta"] || seen["moov"]) }
	for at := 0; at < len(b); {
		if at+8 > len(b) {
			break // a tail too short to be a box
		}
		size, head := uint64(binary.BigEndian.Uint32(b[at:])), uint64(8)
		typ := string(b[at+4 : at+8])
		switch size {
		case 0:
			size = uint64(len(b) - at) // to the end of the file
		case 1:
			if at+16 > len(b) {
				return whole() && !needed(typ)
			}
			size, head = binary.BigEndian.Uint64(b[at+8:]), 16
		}
		if size < head || size > uint64(len(b)-at) {
			// Running past the end: cut short, if it is one the image is in.
			return whole() && !needed(typ)
		}
		seen[typ] = true
		at += int(size)
	}
	return whole()
}

// ErrNotPhoto is a file not of a format Shoebox takes, by its contents.
var ErrNotPhoto = errors.New("not a photo Shoebox takes: JPEG, PNG or HEIC, by its contents")

// Read reads the photo file at path, for Process: a regular file of at
// most MaxBytes (readUpTo). Its first bytes are looked at before the rest
// is read: one whose first bytes are not a photo's is ErrNotPhoto, having
// read no more of it -- a video, say, of whatever size, is not read whole
// each time a folder is imported, nor called a photo too large.
func Read(path string) ([]byte, error) {
	return readUpTo(path, MaxBytes, true)
}

// ReadFile reads the file at path, of any kind, as Read reads a photo: a
// regular file, of at most limit bytes (readUpTo).
func ReadFile(path string, limit int64) ([]byte, error) {
	return readUpTo(path, limit, false)
}

// readUpTo reads a regular file of at most limit bytes: opened without
// blocking, since opening a FIFO waits for a writer, and refused if it is
// not a regular file once open; read through the limit, so that one that
// grew past it after it was looked at is refused too. Read into a buffer
// of the size it says it is, so that it is held once, not grown into and
// copied -- with room past it, which ReadFrom leaves, for a PNG lacking
// only its IEND to be given one (withIEND).
//
// photo: refused as ErrNotPhoto, before it is read, if its first bytes are
// not a photo's (Kind).
func readUpTo(path string, limit int64, photo bool) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if photo {
		head := make([]byte, maxFtyp)
		n, err := f.ReadAt(head, 0)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if Kind(head[:n]) == "" {
			return nil, ErrNotPhoto
		}
	}
	// Refused at once if it is larger than the limit already: a photo too
	// large is not read through 300 MB of it to be refused.
	if info.Size() > limit {
		return nil, fmt.Errorf("more than the %d bytes it may be", limit)
	}
	buf := bytes.NewBuffer(make([]byte, 0, min(max(info.Size(), 0), limit)+bytes.MinRead))
	if _, err := buf.ReadFrom(io.LimitReader(f, limit+1)); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("more than the %d bytes it may be", limit)
	}
	return b, nil
}

// load reads the photo whose file's bytes are b.
func load(ctx context.Context, b []byte) (*photo, error) {
	switch Kind(b) {
	case "jpeg":
		return loadJPEG(ctx, b)
	case "png":
		return loadPNG(ctx, b, false, false, nil)
	case "heic":
		// Decoded by the system's own decoder (docs/plan.md, "HEIC, and
		// Apple Photos").
		// One cut short is no one's to read: sips gives it back black.
		if !boxesWhole(b) {
			return nil, errors.New("a HEIC cut short, which neither Go nor the system reads")
		}
		return throughSips(ctx, b, sipsJob{"heic", "a HEIC", false, nil, false})
	}
	return nil, ErrNotPhoto
}

// loadJPEG reads a JPEG. Its image data is Go's to decode first, if Go
// can, whatever is to be done with its colour: damaged, it is refused,
// as sips fills what it cannot read with grey or black and says nothing.
func loadJPEG(ctx context.Context, b []byte) (*photo, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		// Coded as Go's decoder does not take -- twelve bits a channel, or
		// arithmetic coding -- or damaged, which the system's decoder may
		// still make sense of, as browsers' do: its size asked of sips,
		// since Go cannot read it. Its colour is its own, if Go can read
		// that from its header (jpegColour), or the profile sips finds.
		// Its own colour only of one or three components: a CMYK JPEG's is
		// the system's to convert, as when Go can decode it.
		if err := endsWhole(b); err != nil {
			return nil, err
		}
		n := jpegComponents(b)
		var own *colour
		if n == 1 || n == 3 {
			own = jpegColour(b, n == 1)
		}
		return throughSips(ctx, b, sipsJob{"jpg", fmt.Sprintf("a JPEG Go cannot decode (%v)", err), n == 1, own, false})
	}
	if err := checkPixels(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	grey := cfg.ColorModel == color.GrayModel
	cmyk := cfg.ColorModel == color.CMYKModel
	img, err := jpeg.Decode(bytes.NewReader(b))
	if errors.Is(err, io.ErrUnexpectedEOF) && !bytes.HasSuffix(b, []byte{0xff, 0xd9}) && oneScan(b) {
		// Ended without its end-of-image marker, and perhaps no more than
		// that: every pixel there, as browsers show it. One truly cut
		// short fails again, its scan short. Only of one scan, of every
		// component: Go takes the end of the image after any scan, so one
		// of several, cut short between them, would be taken with what its
		// scans to come had of it missing -- its detail, or a component.
		if whole, err2 := jpeg.Decode(io.MultiReader(bytes.NewReader(b), bytes.NewReader([]byte{0xff, 0xd9}))); err2 == nil {
			img, err = whole, nil
		}
	}
	if _, ok := errors.AsType[jpeg.UnsupportedError](err); ok {
		// Coded as Go does not take, which shows only past its header (a
		// DC coefficient past its range, a marker after the first scan):
		// its pixels sips's, its colour its own -- but a CMYK JPEG's.
		if err := endsWhole(b); err != nil {
			return nil, err
		}
		var own *colour
		if !cmyk {
			own = jpegColour(b, grey)
		}
		return throughSips(ctx, b, sipsJob{"jpg", fmt.Sprintf("a JPEG Go cannot decode (%v)", err), grey, own, false})
	}
	if err != nil {
		// Its image data damaged -- cut short, a stray marker in it --
		// which is no one's to read whole.
		return nil, fmt.Errorf("a JPEG whose image data is damaged, which neither Go nor the system reads whole (%v)", err)
	}
	if cmyk {
		// Go would take CMYK into RGB with no regard to ink: the system's.
		return throughSips(ctx, b, sipsJob{"jpg", "a CMYK JPEG", grey, nil, false})
	}
	segs, err := jpegseg.Read(b)
	if err != nil {
		return throughSips(ctx, b, sipsJob{"jpg", "a JPEG whose segments are not as the format says", grey, nil, false})
	}
	raw, err := segs.ICC()
	if err != nil {
		// A profile that cannot be put together is the system's to make
		// sense of, as a browser's colour management would, not a reason
		// to lose the photo.
		return throughSips(ctx, b, sipsJob{"jpg", "a JPEG whose colour profile cannot be put together", grey, nil, false})
	}
	c, ok := jpegProfileColour(raw, grey)
	if !ok {
		return throughSips(ctx, b, sipsJob{"jpg", "a JPEG whose colour profile is of lookup tables, or cannot be read", grey, nil, false})
	}
	return newPhoto(img, orientation(segs.Exif()), c, grey), nil
}

// endsWhole refuses a JPEG Go cannot decode, which the system is to,
// that has no end-of-image marker after its image data begins: cut short.
// Not after its first byte of image data -- an EXIF thumbnail before it
// ends in one of its own. In the image data, the format has no 0xff 0xd9
// but its end. (Damage short of the end, Go cannot tell in a photo it
// cannot decode; of one whole but for its end marker, the system is not
// asked, as it is not known to be whole.)
func endsWhole(b []byte) error {
	at, err := jpegseg.ImageData(b)
	if err != nil || !bytes.Contains(b[at:], []byte{0xff, 0xd9}) {
		return errors.New("a JPEG Go cannot decode, cut short (it has no end after its image data), which neither Go nor the system reads whole")
	}
	return nil
}

// oneScan reports whether a JPEG's image data is all of one scan, of
// every component -- sequential, Huffman-coded (SOF0, SOF1), and its
// first scan of as many components as its frame -- by its header.
func oneScan(b []byte) bool {
	sof, frame := frameHeader(b)
	scan := 0
	jpegseg.Walk(b, func(s jpegseg.Segment) bool {
		if s.Marker == 0xda && len(s.Data) > 0 {
			scan = int(s.Data[0])
		}
		return true
	})
	return (sof == 0xc0 || sof == 0xc1) && frame > 0 && scan == frame
}

// jpegProfileColour is the colour of a JPEG's raw profile, if Go reads by
// it. An RGB profile on a grey JPEG is applied, as Chrome and Firefox
// apply it: each grey value is the same in all three of its channels. Not
// as stored, then: macOS's own decoder, Safari's, passes such a profile
// over, so the photo's own file would be shown otherwise than its
// renditions.
func jpegProfileColour(raw []byte, grey bool) (colour, bool) {
	p, ok := profileOf(raw, grey, true)
	if !ok {
		return colour{}, false
	}
	c, ok := colourOf(p, grey, stated{})
	if ok && grey && p != nil && p.Space == "RGB " {
		c.asStored = false
	}
	return c, ok
}

// jpegColour is a JPEG's own colour, if Go can read it from its header
// alone, as it can of one whose image data it cannot decode; nil if not.
func jpegColour(b []byte, grey bool) *colour {
	segs, err := jpegseg.Read(b)
	if err != nil {
		return nil
	}
	raw, err := segs.ICC()
	if err != nil {
		return nil
	}
	c, ok := jpegProfileColour(raw, grey)
	if !ok {
		return nil
	}
	return &c
}

// errSipsColour is sips's PNG coming out in colour Go cannot read.
var errSipsColour = errors.New("sips gave colour Shoebox cannot read")

// loadPNG reads a PNG. fromSips: it is sips's decoding of a photo, whose
// colour must be one Go reads by now, unless the photo's own is given
// (own), which it is read in; greySource: that photo is grey.
func loadPNG(ctx context.Context, b []byte, fromSips, greySource bool, own *colour) (*photo, error) {
	b, endless := withIEND(b)
	// Grey by its header's colour type (grey, or grey and alpha), not by
	// the model Go decodes it to; by its IHDR, wherever that is.
	ct, hasIHDR := pngchunk.ColourType(b)
	grey := hasIHDR && (ct == 0 || ct == 4)
	// A PNG Go cannot read -- damaged, a chunk failing its CRC -- is the
	// system's to make sense of, as browsers' decoders do; sips's own
	// must be read. Its colour is its own, if Go can read that.
	// One for the system to read begins with its IHDR, as the format has
	// it: sips reads no other, and says only that it cannot (Go passes a
	// chunk before it over).
	toSips := func(job sipsJob) (*photo, error) {
		if len(b) < 16 || string(b[12:16]) != "IHDR" {
			return nil, errors.New("a PNG with a chunk before its IHDR, which the format does not allow, and the system does not read")
		}
		return throughSips(ctx, b, job)
	}
	damaged := func(err error, c *colour) (*photo, error) {
		if fromSips {
			return nil, fmt.Errorf("sips's PNG: %w", err)
		}
		// Damage to a chunk not of its image -- one failing its CRC, one
		// cut short after its image data -- the system reads truly past;
		// damage to its image data (an IDAT failing its CRC, or not as
		// zlib makes it, too few pixels, cut short) sips fills with black,
		// and says nothing: no one's to read whole. Its image chunks alone
		// must be whole (imageWhole), whatever Go stopped at.
		if err := imageWhole(b, endless); err != nil {
			return nil, err
		}
		// A cICP neither reads is refused, damaged or not; one of high
		// dynamic range is the system's to convert.
		if f, _, ok := pngchunk.ReadColour(b); ok {
			if cc := f.Colour().CICP; cc != nil && pngStated(f.Colour(), false, grey).unknown {
				if !cicpForSystem(*cc, grey) {
					return nil, fmt.Errorf("a cICP of %d/%d/%d/%d, which names a space neither Shoebox nor the system reads", cc[0], cc[1], cc[2], cc[3])
				}
				return toSips(sipsJob{"png", "a PNG whose cICP is of high dynamic range (PQ, HLG)", grey, nil, true})
			}
		}
		return toSips(sipsJob{"png", fmt.Sprintf("a PNG Go cannot decode (%v)", err), grey, c, false})
	}
	// Its own colour, from its colour chunks, which come before what is
	// damaged, if Go reads by it.
	ownOf := func() *colour {
		f, failed, ok := pngchunk.ReadColour(b)
		if !ok || !colourStands(f, failed, grey) {
			return nil
		}
		if c, ok := pngColour(f, grey); ok {
			return &c
		}
		return nil
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return damaged(err, ownOf())
	}
	if err := checkPixels(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	f, err := pngchunk.Read(b)
	if err != nil {
		return damaged(err, ownOf())
	}
	// Its image data Go's to decode first, whatever is to be done with
	// its colour: damaged, it is refused (damaged).
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return damaged(err, ownOf())
	}
	// A photo is opaque, and is served as JPEG, which has no transparency:
	// what is transparent would show what was under it.
	if o, ok := img.(interface{ Opaque() bool }); ok && !o.Opaque() {
		return nil, errors.New("it has transparency, which a photo has not, and a JPEG cannot keep")
	}
	if cc := f.Colour().CICP; own == nil && cc != nil && pngStated(f.Colour(), false, grey).unknown {
		if fromSips {
			return nil, errSipsColour
		}
		if !cicpForSystem(*cc, grey) {
			return nil, fmt.Errorf("a cICP of %d/%d/%d/%d, which names a space neither Shoebox nor the system reads", cc[0], cc[1], cc[2], cc[3])
		}
		return toSips(sipsJob{"png", "a PNG whose cICP is of high dynamic range (PQ, HLG)", grey, nil, true})
	}
	var c colour
	ok := true
	if own != nil {
		c = *own
	} else {
		c, ok = pngColour(f, grey)
	}
	if !ok {
		if fromSips {
			return nil, errSipsColour
		}
		return toSips(sipsJob{"png", "a PNG whose colour profile is of lookup tables, or cannot be read, or whose gAMA or cHRM give a space Shoebox does not know (a gamma past all reason, primaries with no gamma)", grey, nil, false})
	}
	return newPhoto(img, orientation(f.Exif()), c, grey || greySource), nil
}

// withIEND is a PNG that ends without its IEND, and no more than that --
// its chunks whole -- given its IEND: whole, as browsers take it, if its
// image is (given, so). Others are as they are. Appended where its file
// was read into, which readUpTo leaves room for: a large file is not held
// twice.
func withIEND(b []byte) ([]byte, bool) {
	if !pngchunk.EndsWithoutIEND(b) {
		return b, false
	}
	return append(b, 0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82), true
}

// imageWhole refuses a PNG whose image data is not whole, by its image
// chunks alone (pngchunk.ImageOf, Check), whatever is damaged outside
// them: without decoding it, so that no more than a row of it is held
// while the system is asked to. Its size, by its IHDR, is held to the
// limits first (checkPixels), and refused as too large, not as damaged.
// One that ended without its IEND (endless), given one, whose image data
// then ran out, was cut short at the end of a chunk.
func imageWhole(b []byte, endless bool) error {
	im, err := pngchunk.ImageOf(b)
	if err == nil {
		if err := checkPixels(im.Width, im.Height); err != nil {
			return err
		}
		err = im.Check()
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pngchunk.ErrSecondIHDR):
		return fmt.Errorf("a PNG of a second IHDR, which the system does not read (%w)", err)
	case errors.Is(err, pngchunk.ErrCutShort) || endless && errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("a PNG cut short, which neither Go nor the system reads (%w)", err)
	}
	return fmt.Errorf("a PNG whose image data is damaged, which neither Go nor the system reads whole (%w)", err)
}

// colourStands reports whether what a damaged PNG's whole colour chunks
// say of its colour stands, those that failed their CRC (failed) passed
// over: a whole cICP comes before every other chunk; a whole iCCP before
// gAMA, cHRM and sRGB; a whole sRGB before gAMA and cHRM; a grey photo's
// cHRM says nothing; and where one that would have spoken failed, its
// colour is not known.
func colourStands(f *pngchunk.PNG, failed []string, grey bool) bool {
	if grey {
		// A grey photo's cHRM says nothing of it (pngStated).
		failed = slices.DeleteFunc(slices.Clone(failed), func(typ string) bool { return typ == "cHRM" })
	}
	if len(failed) == 0 || f.Colour().CICP != nil {
		return true
	}
	if slices.Contains(failed, "cICP") {
		return false
	}
	if raw, err := f.ICC(); err == nil && raw != nil {
		return true
	}
	if slices.Contains(failed, "iCCP") {
		return false
	}
	// A whole sRGB comes before gAMA and cHRM, as pngStated has it; one
	// that failed is not there.
	return f.Colour().SRGB // a gAMA or cHRM that would have spoken, if not
}

// pngColour is the colour a PNG's chunks say it is in, if Go reads by it.
func pngColour(f *pngchunk.PNG, grey bool) (colour, bool) {
	chunks := f.Colour()
	if chunks.CICP != nil {
		// A cICP comes before any profile: the space it names is the
		// photo's, whatever its profile says, or whether it can be read
		// at all (PNG, third edition), as browsers take it.
		return colourOf(nil, grey, pngStated(chunks, false, grey))
	}
	raw, err := f.ICC()
	if err != nil {
		return colour{}, false
	}
	// An RGB profile on a grey PNG is passed over, which the format
	// forbids, as libpng passes over it.
	p, ok := profileOf(raw, grey, false)
	if !ok {
		return colour{}, false
	}
	// Whether it has a profile, used or not: gAMA and cHRM come after any,
	// and a profile of another space, passed over, does not let them speak
	// -- browsers show the photo as sRGB.
	return colourOf(p, grey, pngStated(chunks, raw != nil, grey))
}

// jpegComponents is how many components a JPEG is of, by its frame
// header, which one Go cannot decode has too; 0 if it has none.
func jpegComponents(b []byte) int {
	_, n := frameHeader(b)
	return n
}

// frameHeader is a JPEG's first frame header's marker (SOF0 to SOF15, but
// for DHT, JPG and DAC, which share their range), and how many components
// it says the frame is of: 0 for none, or one too short to say -- not a
// later one, which no decoder reads. Up to that header: what is past it,
// damaged or not, does not change what it says.
func frameHeader(b []byte) (marker byte, components int) {
	jpegseg.Walk(b, func(s jpegseg.Segment) bool {
		if s.Marker >= 0xc0 && s.Marker <= 0xcf && s.Marker != 0xc4 && s.Marker != 0xc8 && s.Marker != 0xcc {
			marker = s.Marker
			if len(s.Data) > 5 {
				components = int(s.Data[5])
			}
			return false
		}
		return true
	})
	return marker, components
}

// profileOf is a photo's raw profile, parsed, and whether Go may go on to
// read the photo: nil, for none, or for one of another space than the
// photo's (grey, CMYK or Lab on a colour photo; CMYK or Lab on a grey
// one), or an RGB one whose colorants make no space (icc.NoSpace), which
// is passed over, as browsers pass over it. An RGB profile on
// a grey photo is applied if rgbOnGrey (a JPEG's), and passed over if not
// (a PNG's). A profile that cannot be parsed is the system's to make
// sense of.
func profileOf(raw []byte, grey, rgbOnGrey bool) (*icc.Profile, bool) {
	if raw == nil {
		return nil, true
	}
	p, err := icc.Parse(raw)
	if err != nil {
		return nil, false
	}
	// An RGB profile whose colorants make no space is passed over too, as
	// browsers pass it over: read by it, the photo would be black.
	if grey && p.Space == "GRAY" || (!grey || rgbOnGrey) && p.Space == "RGB " && !p.NoSpace() {
		return p, true
	}
	return nil, true
}

// stated is what a PNG's colour chunks other than its profile say of its
// space: nothing (set false), a space (its colorants and curve), or one
// Shoebox does not know (unknown).
type stated struct {
	set, unknown bool
	colorants    [3][3]float64
	curve        icc.Curve
}

// pngStated is what a PNG's colour chunks say of its space, besides its
// profile (hasProfile). A cICP comes before a profile, and is the photo's
// space whatever the profile says (loadPNG passes it over); a cICP of a
// space Shoebox does not know is unknown, and is the system's to read if
// it is of high dynamic range (PQ, HLG), and refused if not, as of limited
// range or a matrix (cicpForSystem). gAMA and cHRM come after a profile
// and an sRGB chunk; without
// either, they make a space as browsers make it: gAMA's power for a curve,
// and cHRM's primaries, or sRGB's without one. A gAMA of 1/2.2 of sRGB's
// primaries is how many tools write sRGB, and is taken for it; primaries
// with no gAMA, a power out of all reason, or primaries that make no
// space, are the system's to read. A grey photo (grey) has no primaries:
// only its curve is taken of what its chunks say, and a cHRM, or a cICP's
// primaries, say nothing of it.
func pngStated(c pngchunk.Colour, hasProfile, grey bool) stated {
	if c.CICP != nil {
		if c.CICP[2] != 0 || c.CICP[3] != 1 {
			return stated{unknown: true}
		}
		if grey {
			// A grey photo has no primaries: whatever its cICP says of
			// them, its curve is all that it says.
			curve, ok := icc.CICPTransfer(c.CICP[1])
			if !ok {
				return stated{unknown: true}
			}
			return stated{set: true, colorants: icc.SRGBColorants, curve: curve}
		}
		colorants, curve, ok := icc.CICP(c.CICP[0], c.CICP[1])
		if !ok {
			return stated{unknown: true}
		}
		return stated{set: true, colorants: colorants, curve: curve}
	}
	if hasProfile || c.SRGB || (c.Gamma == 0 && (c.Chromaticities == nil || grey)) {
		// A grey photo's cHRM alone says nothing of it.
		return stated{}
	}
	power := 100000 / float64(c.Gamma)
	if c.Gamma == 0 || power < 0.2 || power > 5 {
		return stated{unknown: true}
	}
	colorants := icc.SRGBColorants
	if ch := c.Chromaticities; ch != nil && !grey {
		xy := func(i int) [2]float64 { return [2]float64{float64(ch[2*i]) / 100000, float64(ch[2*i+1]) / 100000} }
		var ok bool
		if colorants, ok = icc.FromChromaticities(xy(0), xy(1), xy(2), xy(3)); !ok {
			return stated{unknown: true}
		}
	}
	if c.Gamma >= 45450 && c.Gamma <= 45460 && icc.SamePrimaries(colorants, icc.SRGBColorants) {
		return stated{}
	}
	return stated{set: true, colorants: colorants, curve: icc.Gamma(power)}
}

func checkPixels(w, h int) error {
	if w <= 0 || h <= 0 {
		return fmt.Errorf("a size of %d by %d pixels, which is none", w, h)
	}
	// Side by side, so that two large sides cannot overflow their product
	// into one that passes.
	if w > MaxPixels/h {
		return fmt.Errorf("%d by %d pixels, more than the %d a photo may be", w, h, MaxPixels)
	}
	// No photo is a thousand times longer than it is wide; a strip that
	// is would cost resizing in proportion to its length, and fit no JPEG.
	if w > MaxAspect*h || h > MaxAspect*w {
		return fmt.Errorf("%d by %d pixels, longer than %d times its width", w, h, MaxAspect)
	}
	return nil
}

// colour is how a photo's values are read and written: the transfer they
// come in by and the one they go out by; the profile they go out in,
// written anew (nil for sRGB), and its space's name and primaries, as
// served; what is hashed of its colour space with its pixels; and whether
// the photo's values as stored are what that profile describes, the
// curves it is written by its own (icc.Space's AsStored); and, for one
// served in other primaries than its own (icc.Space's Converted), the
// matrix that takes its light into them.
type colour struct {
	in, out   *transfer
	rebuilt   []byte
	space     string
	colorants [3][3]float64
	key       []byte
	asStored  bool
	mix       *[3][3]float32
}

// srgbColour is the colour of a photo in sRGB, tagged or not: served as
// sRGB, with no profile -- the same photo either way.
var srgbColour = colour{srgb, srgb, nil, "sRGB", icc.SRGBColorants, nil, true, nil}

// colourOf is the colour of a photo's profile (profileOf), and whether Go
// can read by it: none, sRGB itself, any other simple RGB profile, or a
// grey one of a tone curve. said is the space a PNG's other colour
// chunks say it is in (pngStated), for one with no profile: a cICP passes
// any profile over (loadPNG), and gAMA and cHRM speak only where there is
// none. A grey photo -- grey, its profile grey or none -- has a curve and
// no primaries, whichever way its curve is given (greyColour).
func colourOf(p *icc.Profile, grey bool, said stated) (colour, bool) {
	if said.unknown {
		return colour{}, false
	}
	if p == nil {
		switch {
		case !said.set:
			return srgbColour, true
		case grey:
			// A grey photo's primaries, said or not, make no difference
			// to a grey: only its curve does.
			return greyColour(said.curve), true
		}
		// A space said and no profile of it given: its own.
		return rgbColour(said.colorants, [3]icc.Curve{said.curve, said.curve, said.curve})
	}
	if g, ok := p.Grey(); ok {
		return greyColour(g), true
	}
	curves, ok := p.Simple()
	if !ok {
		return colour{}, false
	}
	colorants, err := p.Colorants()
	if err != nil {
		return colour{}, false
	}
	return rgbColour(colorants, curves)
}

// greyColour is the colour of a grey photo of tone curve g: its values
// read by its curve, and written as sRGB's, which it is served as. Keyed
// by its curve, as an RGB space is (icc.GreyKey): none for sRGB's, whose
// grey is the same photo untagged.
func greyColour(g icc.Curve) colour {
	key := icc.GreyKey(g)
	return colour{readTransfer([3]icc.Curve{g, g, g}), srgb, nil, "sRGB", icc.SRGBColorants, key, key == nil, nil}
}

// rgbColour is the colour of an RGB space, as icc.Served serves it: its
// values read by their own curves, and written by the served profile's;
// keyed by the space they are in (icc.Served's Key). Exactly sRGB is
// srgbColour, the same photo untagged; another space served as sRGB (of
// its primaries, and a curve of no known form) is served with no profile,
// but keyed by its own curves.
func rgbColour(colorants [3][3]float64, curves [3]icc.Curve) (colour, bool) {
	s, err := icc.Served(colorants, curves)
	if err != nil {
		return colour{}, false
	}
	switch {
	case s.Name == "sRGB" && s.Key == nil:
		return srgbColour, true
	case s.Name == "sRGB":
		return colour{readTransfer(curves), srgb, nil, "sRGB", icc.SRGBColorants, s.Key, false, nil}, true
	}
	var mix *[3][3]float32
	if s.Converted {
		m := icc.Between(colorants, s.Colorants)
		mix = &[3][3]float32{}
		for i := range 3 {
			for j := range 3 {
				mix[i][j] = float32(m[i][j])
			}
		}
	}
	return colour{readTransfer(curves), newTransfer(s.Curves), s.Profile, s.Name, s.Colorants, s.Key, s.AsStored, mix}, true
}

// readable reports whether Go can read by a raw profile, without making
// what reading by it takes.
func readable(raw []byte) bool {
	p, err := icc.Parse(raw)
	return err == nil && p.Readable()
}

// orientation is the EXIF orientation in tiff, or 1. EXIF from cameras of
// 1999 on is often malformed; a malformed or missing orientation is taken
// as none, the pixels as they are, never as a guess.
func orientation(tiff []byte) int {
	if tiff == nil {
		return 1
	}
	o, err := exif.Orientation(tiff)
	if err != nil {
		return 1
	}
	return o
}

var sipsSize = regexp.MustCompile(`(?m)^\s*pixel(Width|Height): (\d+)$`)

// throughSips decodes a photo, the bytes already read and checked, with
// macOS's sips, into a PNG, which it reads. The bytes are written to a
// file of its own for sips, so that what sips decodes is what was checked,
// whatever has become of the photo's own file since, and no name of the
// photo's reaches sips's options. Its size is asked of sips, from its
// header, before it is decoded, with its profile -- even where Go has read
// the size itself, since the profile is wanted. Converted to Display P3,
// unless the profile sips finds is one Go can read, which is kept
// (converting sRGB into the wider space at 8 bits invites banding): a
// JPEG sent to sips for its segments' layout, or its profile's chunks, is
// not widened for that. Only on macOS: elsewhere such a photo is refused,
// with why it is sips's to read (what it is). grey: the photo is grey
// (of one component, jpegComponents, or its PNG header's), and is read so
// (sipsDecode).
func throughSips(ctx context.Context, b []byte, job sipsJob) (*photo, error) {
	if sipsJobSeen != nil {
		sipsJobSeen(job)
	}
	ext, what, grey := job.ext, job.what, job.grey
	if !onMac {
		return nil, fmt.Errorf("%s, which only macOS's sips reads (shoebox import, on a Mac)", what)
	}
	dir, err := os.MkdirTemp("", "shoebox-sips-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "photo."+ext)
	if err := os.WriteFile(in, b, 0o600); err != nil {
		return nil, err
	}
	// Its size and its profile, in one call. No profile -- sips could not
	// give one -- leaves it to be converted.
	extracted := filepath.Join(dir, "profile.icc")
	out, first := sips(ctx, "-g", "pixelWidth", "-g", "pixelHeight", "--extractProfile", extracted, in)
	if first != nil {
		if ctx.Err() != nil {
			return nil, first // cancelled, not wanting its profile
		}
		// No profile to extract fails the call: its size, then, alone.
		if out, err = sips(ctx, "-g", "pixelWidth", "-g", "pixelHeight", in); err != nil {
			return nil, err
		}
	}
	size := map[string]int{}
	for _, m := range sipsSize.FindAllStringSubmatch(string(out), -1) {
		size[m[1]], _ = strconv.Atoi(m[2])
	}
	if _, ok := size["Width"]; !ok {
		// A photo sips cannot read is given a size of "<nil>", and no
		// error, by the second call: the first said why.
		if first == nil {
			first = errors.New("it gave no size")
		}
		return nil, fmt.Errorf("sips could not read it: %w", first)
	}
	if err := checkPixels(size["Width"], size["Height"]); err != nil {
		return nil, err
	}
	// Its own colour, if Go knows it, is what its pixels are read in:
	// sips is asked for its pixels alone, as they are, since what sips
	// writes of the colour it does not keep (a profile ColorSync refuses,
	// an RGB profile on grey, a cICP) is not the photo's.
	raw, err := readUpTo(extracted, pngchunk.MaxProfile, false)
	found := err == nil
	target := displayP3
	if !job.convert && (job.own != nil || found && readable(raw)) {
		target = "" // kept as it is
	}
	p, err := sipsDecode(ctx, in, filepath.Join(dir, "decoded.png"), target, grey, job.own)
	var failed *exec.ExitError
	if target == "" && ctx.Err() == nil && (errors.Is(err, errSipsColour) || errors.As(err, &failed)) {
		// Kept as it was, it came out in colour Go cannot read after all
		// -- a HEIC with a readable profile and an HDR colour box (PQ,
		// HLG), which sips writes as a cICP Shoebox does not know -- or
		// sips could not write it so (a profile ColorSync refuses, a PNG
		// cut short): converted, it can be. Not for what the photo is,
		// which would fail again (transparency, its size).
		if job.own != nil && found {
			// Its own colour known: converted into the profile sips takes
			// it to be in, which leaves its values as they are (but for
			// their depth), to be read in its own.
			p, err = sipsDecode(ctx, in, filepath.Join(dir, "same.png"), extracted, grey, job.own)
		}
		if p == nil && ctx.Err() == nil {
			p, err = sipsDecode(ctx, in, filepath.Join(dir, "converted.png"), displayP3, grey, nil)
		}
	}
	if p != nil {
		// Its values are sips's decoding, converted or not: not what the
		// photo's own file stores, which cannot be served for it.
		p.asStored = false
	}
	return p, err
}

// sipsDecode decodes in with sips into a PNG at out, converted into the
// profile at to ("": as it is), and reads it: a grey photo still, if
// grey, though sips writes it as RGB; in the photo's own colour, if own is
// given, which is so only as it is, or converted into the profile sips
// takes it to be in, which leaves its values as they are.
func sipsDecode(ctx context.Context, in, out, to string, grey bool, own *colour) (*photo, error) {
	args := []string{"-s", "format", "png"}
	if to != "" {
		args = append(args, "-m", to)
	}
	if to == displayP3 {
		// Converted, its values are Display P3's, not in its own colour.
		own = nil
	}
	if _, err := sips(ctx, append(args, in, "--out", out)...); err != nil {
		return nil, err
	}
	decoded, err := readUpTo(out, maxSipsPNG, false)
	if err != nil {
		return nil, fmt.Errorf("sips's PNG: %w", err)
	}
	p, err := loadPNG(ctx, decoded, true, grey, own)
	if to == displayP3 && errors.Is(err, errSipsColour) {
		return nil, fmt.Errorf("%w, though Display P3 was asked for", err)
	}
	if err != nil {
		return nil, err
	}
	if black, err := allBlack(ctx, p.img); err != nil || black {
		return nil, cmp.Or(err, errSipsBlack)
	}
	return p, nil
}

// errSipsBlack is sips giving back a photo of nothing but black, as it
// gives back what it could not read -- and says it could.
var errSipsBlack = errors.New("sips gave back nothing but black, as it gives back a photo it could not read (or the photo is black, every pixel of it)")

// allBlack reports whether every pixel of img is black, as decoded; it
// stops at once if ctx is done, as it may be in the pass over a photo of
// a hundred million pixels.
func allBlack(ctx context.Context, img image.Image) (bool, error) {
	at := sampler(img)
	b := img.Bounds()
	for y := range b.Dy() {
		if y%256 == 0 && ctx.Err() != nil {
			return false, ctx.Err()
		}
		for x := range b.Dx() {
			if r, g, bl := at(x, y); r|g|bl != 0 {
				return false, nil
			}
		}
	}
	return true, nil
}

// maxSipsPNG is the most bytes sips's PNG may be: as large as a PNG of the
// most pixels a photo may have, at 16 bits a channel, might come to. The
// photo's own file was limited by MaxBytes; sips's has more to hold.
const maxSipsPNG = MaxPixels*8 + 1<<20

// sipsPath is sips's. A variable for the tests, which watch what is
// asked of it.
var sipsPath = "/usr/bin/sips"

// sipsJobSeen, if set, is told of every job throughSips is given: for the
// tests, which look at what is asked of it where sips could not tell.
var sipsJobSeen func(sipsJob)

// onMac is whether sips is there to be asked. A variable for the tests,
// which run what is done elsewhere than macOS on a Mac too.
var onMac = runtime.GOOS == "darwin"

// sipsJob is what throughSips is told of a photo: its file's extension;
// why it is sips's to read (what); whether it is grey; its own colour, if
// Go can read that from its own bytes (own), as it can of a photo sent to
// sips for its coding alone; and whether it is to be converted whatever
// profile sips finds (convert), as one sent for a colour that profile
// does not say.
type sipsJob struct {
	ext, what string
	grey      bool
	own       *colour
	convert   bool
}

// cicpForSystem reports, of a PNG's cICP Go does not read, whether the
// system reads it: a transfer of high dynamic range (PQ, HLG), of
// primaries Shoebox knows, full range and no matrix, which sips converts.
// Any other -- limited range, a matrix, a transfer or primaries it does
// not know (gamma 2.2 or 2.8 as BT.470 gives them, DCI's, unspecified) --
// sips passes over as well, and gives back as sRGB, its values unchanged:
// refused, then, on every system alike.
func cicpForSystem(c [4]byte, grey bool) bool {
	if c[2] != 0 || c[3] != 1 || (c[1] != 16 && c[1] != 18) {
		return false
	}
	if grey {
		return true
	}
	_, _, ok := icc.CICP(c[0], 13)
	return ok
}

// sips runs macOS's sips, and returns what it wrote, or its own words.
func sips(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, sipsPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		// Cancelled, sips is killed, and says so as any failure: the
		// import was cancelled, not the photo refused.
		if ctx.Err() != nil {
			return nil, fmt.Errorf("sips: %w", ctx.Err())
		}
		return nil, fmt.Errorf("sips: %w\n%s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

// stored is where the pixel shown at x, y is stored, in a w by h stored
// image turned to orientation o: shown, undone.
func stored(o, w, h, x, y int) (int, int) {
	switch o {
	case 2:
		return w - 1 - x, y
	case 3:
		return w - 1 - x, h - 1 - y
	case 4:
		return x, h - 1 - y
	case 5:
		return y, x
	case 6:
		return y, h - 1 - x
	case 7:
		return w - 1 - y, h - 1 - x
	case 8:
		return w - 1 - y, x
	}
	return x, y
}

// shownRows hands fn each row of img as it is shown at orientation o, top
// to bottom: its 16-bit red, green and blue, as decoded, three a pixel.
// It hashes them as it goes, and returns the hash: the SHA-256 of the
// pixels 16 bits a channel, with the size and the colour space (key:
// icc.Key's of an RGB space, icc.GreyKey's of a grey one, none for sRGB).
// So the same photo, stored upright or turned with a tag, tagged sRGB or
// not, from two files, hashes alike; the same values in two colour spaces
// -- two grey curves too -- do not. Decoded values, not Shoebox's own
// arithmetic on them, so that a change to that does not change every
// photo's hash. (A photo decoded by sips is hashed as sips decodes it.)
// A large photo takes seconds: a cancelled import stops it.
func shownRows(ctx context.Context, img image.Image, o int, key []byte, fn func(y int, rgb []uint16)) (string, error) {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	fw, fh := shownSize(o, sw, sh)
	at := sampler(img)
	sum := sha256.New()
	fmt.Fprintf(sum, "shoebox pixels 1\n%d %d\n", fw, fh)
	keySum := sha256.Sum256(key)
	sum.Write(keySum[:])
	rgb := make([]uint16, fw*3)
	row := make([]byte, fw*6)
	for y := range fh {
		if y%256 == 0 {
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
		for x := range fw {
			sx, sy := stored(o, sw, sh, x, y)
			r, g, bl := at(sx, sy)
			rgb[x*3], rgb[x*3+1], rgb[x*3+2] = r, g, bl
			binary.BigEndian.PutUint16(row[x*6:], r)
			binary.BigEndian.PutUint16(row[x*6+2:], g)
			binary.BigEndian.PutUint16(row[x*6+4:], bl)
		}
		sum.Write(row)
		fn(y, rgb)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// reading is how decode reads a photo: by the transfer its values come in
// by, in, and its orientation, o; key, for its hash (shownRows); the frame
// it makes, w by h, no larger than the photo is shown; and whole, if the
// photo is also to be encoded at its own size, by that transfer -- grey, a
// photo all of whose channels are alike, as grey. mix, if set, takes its
// light into the primaries it is served in (colour's), as it is read.
type reading struct {
	in    *transfer
	mix   *[3][3]float32
	o     int
	key   []byte
	w, h  int
	whole *transfer
	grey  bool
}

// decode takes an image's pixels into linear light, shown at its
// orientation, and resizes them as it goes, across and down, into a frame
// of r.w by r.h: only a row at a time is held at the photo's full size,
// and only the frame it makes is held in full. Each source row is added
// into the rows of the frame it is part of as it comes, in the order a
// resize of the whole would add it (resize), so the frame is the same to
// the bit. In the same pass, the photo is encoded at its own size, if
// r.whole is set: each value's 8 bits worked out once, for every pixel of
// that value, as the photo whole in linear light would be encoded
// (toImage), to the bit, without its being so held. It returns the hash
// of the pixels too (shownRows).
func decode(ctx context.Context, img image.Image, r reading) (*frame, image.Image, string, error) {
	fw, fh := shownSize(r.o, img.Bounds().Dx(), img.Bounds().Dy())
	w, h := r.w, r.h
	out := newFrame(w, h)
	var ws weights
	var line []float32 // a row as read, if resized across
	if w != fw {
		ws, line = newWeights(fw, w), make([]float32, fw*3)
	}
	var taps [][]tap // for each source row, if resized down
	var across []float32
	if h != fh {
		taps, across = tapsOf(fh, h), make([]float32, w*3)
	}
	var code [3][]uint8
	var whole image.Image
	var rgba *image.RGBA
	var gray *image.Gray
	if r.whole != nil && r.mix == nil {
		for c := range 3 {
			code[c] = make([]uint8, 65536)
			for v := range code[c] {
				code[c][v] = r.whole.encode(c, r.in.toLinear[c][v])
			}
		}
	}
	if r.whole != nil {
		if r.grey {
			gray = image.NewGray(image.Rect(0, 0, fw, fh))
			whole = gray
		} else {
			rgba = image.NewRGBA(image.Rect(0, 0, fw, fh))
			whole = rgba
		}
	}
	hash, err := shownRows(ctx, img, r.o, r.key, func(y int, rgb []uint16) {
		dst := across
		if dst == nil {
			dst = out.px[y*w*3:][:w*3]
		}
		src := dst
		if line != nil {
			src = line
		}
		lr, lg, lb := r.in.toLinear[0], r.in.toLinear[1], r.in.toLinear[2]
		for i := 0; i+2 < len(rgb); i += 3 {
			src[i], src[i+1], src[i+2] = lr[rgb[i]], lg[rgb[i+1]], lb[rgb[i+2]]
		}
		if m := r.mix; m != nil {
			for i := 0; i+2 < len(src); i += 3 {
				a, b, c := src[i], src[i+1], src[i+2]
				src[i] = m[0][0]*a + m[0][1]*b + m[0][2]*c
				src[i+1] = m[1][0]*a + m[1][1]*b + m[1][2]*c
				src[i+2] = m[2][0]*a + m[2][1]*b + m[2][2]*c
			}
		}
		switch {
		case gray != nil:
			pix := gray.Pix[y*gray.Stride:][:fw]
			for x := range fw {
				pix[x] = code[0][rgb[x*3]]
			}
		case rgba != nil && r.mix != nil:
			// Mixed, a pixel's channels are not each of one value: encoded
			// from its light, as the frame is (toRGBA).
			pix := rgba.Pix[y*rgba.Stride:][:fw*4]
			for x := range fw {
				pix[x*4] = r.whole.encode(0, src[x*3])
				pix[x*4+1] = r.whole.encode(1, src[x*3+1])
				pix[x*4+2] = r.whole.encode(2, src[x*3+2])
				pix[x*4+3] = 255
			}
		case rgba != nil:
			pix := rgba.Pix[y*rgba.Stride:][:fw*4]
			for x := range fw {
				pix[x*4] = code[0][rgb[x*3]]
				pix[x*4+1] = code[1][rgb[x*3+1]]
				pix[x*4+2] = code[2][rgb[x*3+2]]
				pix[x*4+3] = 255
			}
		}
		if line != nil {
			acrossRow(line, dst, ws)
		}
		if taps != nil {
			addInto(out, taps[y], across)
		}
	})
	if err != nil {
		return nil, nil, "", err
	}
	return out, whole, hash, nil
}
