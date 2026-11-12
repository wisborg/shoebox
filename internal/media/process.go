package media

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"slices"

	"github.com/wisborg/shoebox/internal/icc"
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
	// the right way up, with its profile: the same photo imported twice,
	// from two files, has the same (pixelHash).
	PixelHash string
	// Profile is the colour profile its renditions carry, rebuilt from its
	// colour alone (icc.Rebuild); nil for sRGB, which they carry none of.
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
	r := &Result{Width: p.w, Height: p.h, PixelHash: p.pixelHash, Space: "sRGB"}
	var colorants [3][3]float64
	if p.profile != nil {
		if r.Profile, err = icc.Rebuild(p.profile, p.profile.Version); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if colorants, err = p.profile.Colorants(); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		r.Space = icc.Name(colorants)
	}

	widths := slices.DeleteFunc(slices.Clone(Ladder), func(w int) bool { return w >= p.w })
	widths = append(widths, min(p.w, Ladder[len(Ladder)-1]))
	widths = slices.Compact(widths)
	// Widest first, each made from the one before it, unsharpened: a
	// resize of the whole photo costs much the same whatever its width,
	// and at these ratios a cascade is indistinguishable from it.
	from := p.frame
	for _, w := range slices.Backward(widths) {
		h := max(1, int((int64(p.h)*int64(w)+int64(p.w)/2)/int64(p.w)))
		f := from.resize(w, h)
		from = f
		if w != p.w {
			f = f.sharpen(sharpness)
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, f.toRGBA(p.transfer), &jpeg.Options{Quality: quality}); err != nil {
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
	scale := min(1, 100/float64(max(p.w, p.h)))
	tw, th := max(1, int(float64(p.w)*scale)), max(1, int(float64(p.h)*scale))
	small := from.resize(tw, th)
	if p.profile != nil {
		small = small.toSRGB(colorants)
	}
	if r.ThumbHash, err = thumbhash.Encode(tw, th, small.toRGBA(srgb).Pix); err != nil {
		return nil, err
	}
	return r, nil
}
