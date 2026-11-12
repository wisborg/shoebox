// Package media makes, of one photo file, what Shoebox serves of it: its
// pixels turned the right way up, resized in linear light to a ladder of
// widths and encoded as JPEGs that carry the photo's colour profile and
// nothing else; its ThumbHash; and a hash of its pixels, by which the same
// photo is known again (docs/plan.md, "The media pipeline").
package media

import (
	"image"
	"image/color"
	"math"

	"github.com/wisborg/shoebox/internal/icc"
)

// frame is an image in linear light: red, green and blue for each pixel,
// row by row, each from 0 to 1.
type frame struct {
	w, h int
	px   []float32
}

func newFrame(w, h int) *frame {
	return &frame{w: w, h: h, px: make([]float32, w*h*3)}
}

// transfer goes between a photo's encoded values and linear light, by its
// profile's tone curves.
type transfer struct {
	// toLinear holds each channel's curve at every 16-bit value.
	toLinear [3][]float32
	// toCode holds, for each channel, the 8-bit value whose light is
	// nearest, at 65536 even steps of linear light.
	toCode [3][]uint8
}

// srgbCurve is sRGB's tone curve: what a photo with no profile is taken
// to be in, as browsers take it.
type srgbCurve struct{}

func (srgbCurve) Linear(v float64) float64 {
	v = math.Min(1, math.Max(0, v))
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

// newTransfer makes the transfer for a photo's curves.
func newTransfer(curves [3]icc.Curve) *transfer {
	t := &transfer{}
	for c, curve := range curves {
		lin := make([]float32, 65536)
		for i := range lin {
			lin[i] = float32(curve.Linear(float64(i) / 65535))
		}
		t.toLinear[c] = lin
		// The light of each 8-bit value, then each linear step's nearest.
		var levels [256]float64
		for v := range levels {
			levels[v] = curve.Linear(float64(v) / 255)
		}
		code := make([]uint8, 65536)
		v := 0
		for i := range code {
			y := float64(i) / 65535
			for v < 255 && math.Abs(levels[v+1]-y) <= math.Abs(levels[v]-y) {
				v++
			}
			code[i] = uint8(v)
		}
		t.toCode[c] = code
	}
	return t
}

// srgb is the transfer of a photo with no profile.
var srgb = newTransfer([3]icc.Curve{srgbCurve{}, srgbCurve{}, srgbCurve{}})

// fromImage takes an image's pixels into linear light, through t.
func fromImage(img image.Image, t *transfer) *frame {
	b := img.Bounds()
	f := newFrame(b.Dx(), b.Dy())
	set := func(i int, r, g, bl uint32) {
		f.px[i] = t.toLinear[0][r]
		f.px[i+1] = t.toLinear[1][g]
		f.px[i+2] = t.toLinear[2][bl]
	}
	switch src := img.(type) {
	case *image.YCbCr:
		// JPEG's own: converted here, without an interface call a pixel.
		for y := range f.h {
			for x := range f.w {
				yi := src.YOffset(b.Min.X+x, b.Min.Y+y)
				ci := src.COffset(b.Min.X+x, b.Min.Y+y)
				r, g, bl := color.YCbCrToRGB(src.Y[yi], src.Cb[ci], src.Cr[ci])
				set((y*f.w+x)*3, uint32(r)*0x101, uint32(g)*0x101, uint32(bl)*0x101)
			}
		}
	default:
		// Anything else, at 16 bits: a PNG from sips may be 8 or 16.
		// Photos are opaque; what alpha there is is not drawn.
		for y := range f.h {
			for x := range f.w {
				c := color.NRGBA64Model.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA64)
				set((y*f.w+x)*3, uint32(c.R), uint32(c.G), uint32(c.B))
			}
		}
	}
	return f
}

// toRGBA encodes f back through t, to 8 bits a channel.
func (f *frame) toRGBA(t *transfer) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, f.w, f.h))
	for i := range f.w * f.h {
		for c := range 3 {
			v := f.px[i*3+c]
			step := int(math.Round(float64(min(max(v, 0), 1)) * 65535))
			img.Pix[i*4+c] = t.toCode[c][step]
		}
		img.Pix[i*4+3] = 255
	}
	return img
}

// orient turns f to EXIF orientation o (1 to 8, as TIFF numbers them):
// what is shown is the photo the right way up.
func (f *frame) orient(o int) *frame {
	if o <= 1 || o > 8 {
		return f
	}
	w, h := f.w, f.h
	ow, oh := w, h
	if o >= 5 {
		ow, oh = h, w
	}
	out := newFrame(ow, oh)
	for y := range h {
		for x := range w {
			var nx, ny int
			switch o {
			case 2: // mirrored
				nx, ny = w-1-x, y
			case 3: // turned half round
				nx, ny = w-1-x, h-1-y
			case 4: // mirrored, upside down
				nx, ny = x, h-1-y
			case 5: // mirrored about the top-left to bottom-right diagonal
				nx, ny = y, x
			case 6: // to be turned a quarter clockwise
				nx, ny = h-1-y, x
			case 7: // mirrored about the other diagonal
				nx, ny = h-1-y, w-1-x
			case 8: // to be turned a quarter anticlockwise
				nx, ny = y, w-1-x
			}
			copy(out.px[(ny*ow+nx)*3:][:3], f.px[(y*w+x)*3:][:3])
		}
	}
	return out
}
