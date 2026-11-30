package media

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"slices"

	"github.com/wisborg/shoebox/internal/jpegseg"
	"github.com/wisborg/shoebox/internal/thumbhash"
)

// Ladder is the widths renditions are made at. A photo gets those
// narrower than itself, and one at its own width if that is narrower than
// the widest: it is never made larger than it is.
var Ladder = []int{320, 640, 1280, 1920, 2560, 3840}

// quality is the renditions' JPEG quality.
const quality = 90

// sharpness is how much each rendition made smaller is sharpened.
const sharpness = 0.2

// maxSide is the most pixels a JPEG may be on a side.
const maxSide = 65535

// sizes are the sizes of a w by h photo's renditions, narrowest first:
// the ladder's widths narrower than it, and its own width if that is
// narrower than the widest; none taller than a JPEG may be. (A photo is
// at most MaxAspect times longer than it is wide, so there is always one.)
func sizes(w, h int) [][2]int {
	widths := slices.DeleteFunc(slices.Clone(Ladder), func(l int) bool { return l >= w })
	if w <= Ladder[len(Ladder)-1] {
		widths = append(widths, w)
	}
	var out [][2]int
	for _, rw := range widths {
		rh := max(1, int((int64(h)*int64(rw)+int64(w)/2)/int64(w)))
		if rh > maxSide {
			rw = max(1, int(int64(maxSide)*int64(w)/int64(h)))
			rh = max(1, int((int64(h)*int64(rw)+int64(w)/2)/int64(w)))
		}
		// Only ever wider: a width made smaller to fit may come to one no
		// wider than the last, and every width after it would too.
		if len(out) > 0 && rw <= out[len(out)-1][0] {
			break
		}
		out = append(out, [2]int{rw, rh})
	}
	return out
}

// Rendition is one size of a photo: an encoded JPEG.
type Rendition struct {
	Width, Height int
	JPEG          []byte
}

// Result is what is made of one photo.
type Result struct {
	// Width and Height are the photo's, the right way up.
	Width, Height int
	// Renditions are its sizes, narrowest first; the widest stands in for
	// the full-size file until the stripper is written.
	Renditions []Rendition
	// ThumbHash is its blurred impression, in sRGB, for Clack's placeholder.
	ThumbHash []byte
	// PixelHash is the SHA-256, in hex, of its pixels as decoded, shown
	// the right way up, with its colour space: the same photo imported
	// twice, from two files, has the same (pixelHash).
	PixelHash string
	// Profile is the colour profile its renditions carry, written anew of
	// its colour alone (icc.Served); nil for sRGB -- a photo tagged sRGB
	// as well as one not tagged, and a grey one read by its grey curve,
	// whatever it is, and served as sRGB's grey -- which they carry none
	// of. A grey JPEG in an RGB profile is read in that, and carries it
	// unless it is served as sRGB.
	Profile []byte
	// Space is what that profile is called: "sRGB" for none.
	Space string
	// Renditions and ThumbHash are not promised to be the same bytes on
	// every machine: their arithmetic in float32, which one architecture
	// fuses (arm64) and another does not (amd64), and the system's own
	// math, may differ in a last bit, and a value on an 8-bit rounding's
	// edge go either way. PixelHash hashes the values as decoded, which are
	// the same everywhere, with its space's key, which is the same unless
	// that space is of no known form and a value of it falls within a last
	// bit of an edge of the rounding the key is made by.
	//
	// AsStored is whether the photo's own values, as its file stores them,
	// are what Profile describes (nil: sRGB), so that its file may be served
	// with Profile in place of its own (the stripper, docs/plan.md, step 6).
	// False where its curves are of no known form, or a grey one's not
	// sRGB's: its renditions are encoded anew by the curve they are served
	// with, and so must its full-size file be.
	AsStored bool
}

// Process makes the renditions, ThumbHash and pixel hash of the photo at
// path. Every rendition is encoded anew, carrying its colour profile --
// written anew, naming no device or date -- and nothing else: no EXIF, no
// GPS, no maker notes, by construction.
func Process(ctx context.Context, path string) (*Result, error) {
	p, err := load(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	b := p.img.Bounds()
	pw, ph := shownSize(p.o, b.Dx(), b.Dy())
	ladder := sizes(pw, ph)
	r := &Result{Width: pw, Height: ph, Profile: p.rebuilt, Space: p.space, AsStored: p.asStored}
	add := func(img image.Image) error {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: quality}); err != nil {
			return err
		}
		data := b.Bytes()
		if r.Profile != nil {
			var err error
			if data, err = jpegseg.WithICC(data, r.Profile); err != nil {
				return err
			}
		}
		r.Renditions = append(r.Renditions, Rendition{img.Bounds().Dx(), img.Bounds().Dy(), data})
		return nil
	}

	// The photo is read once, and never held whole in linear light: the
	// widest rendition is made as it is read, a row at a time; or, if that
	// is the photo at its own size, encoded straight from its values, and
	// the next made as it is read. If there is no next, what is made as it
	// is read is the ThumbHash's size, which it is made of.
	//
	// ThumbHash takes at most 100 pixels a side, and is drawn as sRGB.
	scale := min(1, 100/float64(max(pw, ph)))
	tw, th := max(1, int(float64(pw)*scale)), max(1, int(float64(ph)*scale))
	i := len(ladder) - 1
	rd := reading{in: p.in, mix: p.mix, o: p.o, key: p.key}
	if ladder[i] == [2]int{pw, ph} {
		rd.whole, rd.grey = p.out, p.grey
		i--
	}
	next := [2]int{tw, th}
	if i >= 0 {
		next = ladder[i]
	}
	rd.w, rd.h = next[0], next[1]
	from, whole, hash, err := decode(ctx, p.img, rd)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	r.PixelHash = hash
	p.img = nil
	if whole != nil {
		if err := add(whole); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}

	// Widest first, each made from the one before it, unsharpened: a
	// resize of the whole photo costs much the same whatever its width,
	// and at these ratios a cascade is indistinguishable from it.
	for ; i >= 0; i-- {
		// Each takes a while: a cancelled import stops between them.
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		w, h := ladder[i][0], ladder[i][1]
		// Not clamped between sizes: a resize's ringing past black or
		// white is cancelled by the next one's, and clamping it in between
		// leaves the smallest further from a resize of the whole photo
		// straight to it (measured: 0.010 of the light at a hard edge,
		// against 0.003 unclamped). Each is clamped as it is encoded.
		from = from.resize(w, h)
		var img image.Image
		if w != pw {
			// Sharpened as it is encoded: the sharpened frame is not held.
			img = from.sharpenedImage(sharpness, p.out, p.grey)
		} else {
			img = from.toImage(p.out, p.grey)
		}
		if err := add(img); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	slices.Reverse(r.Renditions)

	small := from.resize(tw, th)
	if p.rebuilt != nil {
		small = small.toSRGB(p.colorants)
	}
	if r.ThumbHash, err = thumbhash.Encode(tw, th, small.toRGBA(srgb).Pix); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}
