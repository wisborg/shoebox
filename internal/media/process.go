package media

import (
	"bytes"
	"context"
	"fmt"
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
	// Profile is the colour profile its renditions carry, rebuilt from its
	// colour alone (icc.Rebuild); nil for sRGB -- a photo tagged sRGB as
	// well as one not tagged, or a grey one -- which they carry none of.
	Profile []byte
	// Space is what that profile is called: "sRGB" for none.
	Space string
}

// Process makes the renditions, ThumbHash and pixel hash of the photo at
// path. Every rendition is encoded anew, carrying its colour profile --
// rebuilt, naming no device or date -- and nothing else: no EXIF, no GPS,
// no maker notes, by construction.
func Process(ctx context.Context, path string) (*Result, error) {
	p, err := load(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	b := p.img.Bounds()
	pw, ph := shownSize(p.o, b.Dx(), b.Dy())
	ladder := sizes(pw, ph)
	widest := ladder[len(ladder)-1]
	// The widest is made as the photo is decoded, a row at a time: the
	// whole photo is held in linear light only where it is no wider than
	// the widest rendition, which is then the whole photo.
	from, hash, err := decode(ctx, p.img, p.in, p.o, p.key, widest[0], widest[1])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	p.img = nil
	r := &Result{Width: pw, Height: ph, PixelHash: hash, Profile: p.rebuilt, Space: p.space}

	// Widest first, each made from the one before it, unsharpened: a
	// resize of the whole photo costs much the same whatever its width,
	// and at these ratios a cascade is indistinguishable from it.
	for _, size := range slices.Backward(ladder) {
		// Each takes a while: a cancelled import stops between them.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w, h := size[0], size[1]
		// Not clamped between sizes: a resize's ringing past black or
		// white is cancelled by the next one's, and clamping it in between
		// leaves the smallest further from a resize of the whole photo
		// straight to it (measured: 0.010 of the light at a hard edge,
		// against 0.003 unclamped). Each is clamped as it is encoded.
		f := from.resize(w, h)
		from = f
		if w != pw {
			f = f.sharpen(sharpness)
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, f.toRGBA(p.out), &jpeg.Options{Quality: quality}); err != nil {
			return nil, err
		}
		data := b.Bytes()
		if r.Profile != nil {
			if data, err = jpegseg.WithICC(data, r.Profile); err != nil {
				return nil, err
			}
		}
		r.Renditions = append(r.Renditions, Rendition{w, h, data})
	}
	slices.Reverse(r.Renditions)

	// ThumbHash takes at most 100 pixels a side, and is drawn as sRGB.
	scale := min(1, 100/float64(max(pw, ph)))
	tw, th := max(1, int(float64(pw)*scale)), max(1, int(float64(ph)*scale))
	small := from.resize(tw, th)
	if p.rebuilt != nil {
		small = small.toSRGB(p.colorants)
	}
	if r.ThumbHash, err = thumbhash.Encode(tw, th, small.toRGBA(srgb).Pix); err != nil {
		return nil, err
	}
	return r, nil
}
