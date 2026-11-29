// Package media makes, of one photo file, what Shoebox serves of it: its
// pixels turned the right way up, resized in linear light to a ladder of
// widths and encoded as JPEGs that carry the photo's colour and nothing
// else; its ThumbHash; and a hash of its pixels, by which the same photo
// is known again (docs/plan.md, "The media pipeline").
package media

import (
	"image"
	"image/color"
	"math"
	"slices"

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
	// nearest, at 65536 even steps of the square root of linear light:
	// fine in the shadows, where a gamma curve puts many values in little
	// light, as even steps of light itself would not be.
	toCode [3][]uint8
}

// readTransfer makes the transfer a photo's values are read by: to linear
// light alone (toLinear), since nothing is written by it.
func readTransfer(curves [3]icc.Curve) *transfer {
	return makeTransfer(curves, srgb, false)
}

// newTransfer makes the transfer for a photo's curves. Red, green and
// blue are usually one curve, read once (icc.Curve values are == then),
// and share its tables; sRGB's curve shares srgb's.
func newTransfer(curves [3]icc.Curve) *transfer {
	return makeTransfer(curves, srgb, true)
}

// makeTransfer is newTransfer, sRGB's curve sharing shared's tables (nil
// for none: as srgb itself is made), and the tables for encoding (toCode)
// made only if encodes.
func makeTransfer(curves [3]icc.Curve, shared *transfer, encodes bool) *transfer {
	t := &transfer{}
	for c, curve := range curves {
		if same := slices.Index(curves[:c], curve); same >= 0 {
			t.toLinear[c], t.toCode[c] = t.toLinear[same], t.toCode[same]
			continue
		}
		if curve == (icc.SRGBCurve{}) && shared != nil {
			t.toLinear[c], t.toCode[c] = shared.toLinear[0], shared.toCode[0]
			continue
		}
		lin := make([]float32, 65536)
		for i := range lin {
			lin[i] = float32(curve.Linear(float64(i) / 65535))
		}
		t.toLinear[c] = lin
		if !encodes {
			continue
		}
		// The light of each 8-bit value, on the square-root scale, made
		// never to fall, so that the walk below can only go up.
		var levels [256]float64
		for v := range levels {
			levels[v] = math.Sqrt(curve.Linear(float64(v) / 255))
			if v > 0 {
				levels[v] = max(levels[v], levels[v-1])
			}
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

// encode is the 8-bit value of light v in channel c.
func (t *transfer) encode(c int, v float32) uint8 {
	step := int(math.Round(math.Sqrt(float64(min(max(v, 0), 1))) * 65535))
	return t.toCode[c][step]
}

// srgb is the transfer of a photo with no profile, and of a ThumbHash.
var srgb = makeTransfer([3]icc.Curve{icc.SRGBCurve{}, icc.SRGBCurve{}, icc.SRGBCurve{}}, nil, true)

// sampler reads a decoded image's pixel at x, y (from its bounds' corner)
// as 16-bit red, green and blue, as stored: by the image's own type where
// it is one decoders give, without an allocation a pixel.
func sampler(img image.Image) func(x, y int) (r, g, b uint16) {
	o := img.Bounds().Min
	switch src := img.(type) {
	case *image.YCbCr:
		return func(x, y int) (uint16, uint16, uint16) {
			yi, ci := src.YOffset(o.X+x, o.Y+y), src.COffset(o.X+x, o.Y+y)
			r, g, b := color.YCbCrToRGB(src.Y[yi], src.Cb[ci], src.Cr[ci])
			return uint16(r) * 0x101, uint16(g) * 0x101, uint16(b) * 0x101
		}
	case *image.RGBA, *image.NRGBA:
		// Photos are opaque, so premultiplied or not, the colour is the
		// same; what alpha there is is not drawn.
		var pix []uint8
		var stride int
		if s, ok := src.(*image.RGBA); ok {
			pix, stride = s.Pix, s.Stride
		} else {
			s := src.(*image.NRGBA)
			pix, stride = s.Pix, s.Stride
		}
		return func(x, y int) (uint16, uint16, uint16) {
			i := y*stride + x*4
			return uint16(pix[i]) * 0x101, uint16(pix[i+1]) * 0x101, uint16(pix[i+2]) * 0x101
		}
	case *image.RGBA64, *image.NRGBA64:
		var pix []uint8
		var stride int
		if s, ok := src.(*image.RGBA64); ok {
			pix, stride = s.Pix, s.Stride
		} else {
			s := src.(*image.NRGBA64)
			pix, stride = s.Pix, s.Stride
		}
		return func(x, y int) (uint16, uint16, uint16) {
			i := y*stride + x*8
			return uint16(pix[i])<<8 | uint16(pix[i+1]), uint16(pix[i+2])<<8 | uint16(pix[i+3]), uint16(pix[i+4])<<8 | uint16(pix[i+5])
		}
	case *image.Gray:
		return func(x, y int) (uint16, uint16, uint16) {
			v := uint16(src.Pix[y*src.Stride+x]) * 0x101
			return v, v, v
		}
	case *image.Gray16:
		return func(x, y int) (uint16, uint16, uint16) {
			i := y*src.Stride + x*2
			v := uint16(src.Pix[i])<<8 | uint16(src.Pix[i+1])
			return v, v, v
		}
	case *image.Paletted:
		var palette [256][3]uint16
		for i, c := range src.Palette {
			n := color.NRGBA64Model.Convert(c).(color.NRGBA64)
			palette[i] = [3]uint16{n.R, n.G, n.B}
		}
		return func(x, y int) (uint16, uint16, uint16) {
			c := palette[src.Pix[y*src.Stride+x]]
			return c[0], c[1], c[2]
		}
	}
	return func(x, y int) (uint16, uint16, uint16) {
		c := color.NRGBA64Model.Convert(img.At(o.X+x, o.Y+y)).(color.NRGBA64)
		return c.R, c.G, c.B
	}
}

// shownSize is a w by h image's size turned to orientation o.
func shownSize(o, w, h int) (int, int) {
	if o >= 5 && o <= 8 {
		return h, w
	}
	return w, h
}

// toImage encodes f back through t, to 8 bits a channel: as grey, one
// channel, if grey -- a photo all of whose channels are alike, which a JPEG
// then holds as one component, not three -- or as RGB.
func (f *frame) toImage(t *transfer, grey bool) image.Image {
	return encodeRows(f.w, f.h, t, grey, f.rows)
}

// sharpenedImage is f sharpened (sharpen) and encoded (toImage), in one
// pass: the sharpened frame is never held, only three rows of its sums.
func (f *frame) sharpenedImage(amount float32, t *transfer, grey bool) image.Image {
	return encodeRows(f.w, f.h, t, grey, func(fn func(y int, row []float32)) { f.sharpenRows(amount, fn) })
}

// rows hands fn each row of f, top to bottom.
func (f *frame) rows(fn func(y int, row []float32)) {
	for y := range f.h {
		fn(y, f.px[y*f.w*3:][:f.w*3])
	}
}

// encodeRows encodes the rows of a w by h image in linear light, as each
// gives them, through t, to 8 bits a channel (toImage).
func encodeRows(w, h int, t *transfer, grey bool, each func(fn func(y int, row []float32))) image.Image {
	if grey {
		img := image.NewGray(image.Rect(0, 0, w, h))
		each(func(y int, row []float32) {
			pix := img.Pix[y*img.Stride:][:w]
			for x := range w {
				pix[x] = t.encode(0, row[x*3])
			}
		})
		return img
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	each(func(y int, row []float32) {
		pix := img.Pix[y*img.Stride:][:w*4]
		for x := range w {
			for c := range 3 {
				pix[x*4+c] = t.encode(c, row[x*3+c])
			}
			pix[x*4+3] = 255
		}
	})
	return img
}

// toRGBA encodes f back through t, to 8 bits a channel.
func (f *frame) toRGBA(t *transfer) *image.RGBA {
	return f.toImage(t, false).(*image.RGBA)
}

// toSRGB is f, in a profile of the given primaries (D50 XYZ, by
// channel), in sRGB's primaries: for what is drawn as sRGB whatever the
// photo's space, as a ThumbHash is. Colours sRGB cannot show are clipped.
func (f *frame) toSRGB(colorants [3][3]float64) *frame {
	m := icc.ToSRGB(colorants)
	out := newFrame(f.w, f.h)
	for i := 0; i < len(f.px); i += 3 {
		r, g, b := float64(f.px[i]), float64(f.px[i+1]), float64(f.px[i+2])
		for c := range 3 {
			out.px[i+c] = float32(min(max(m[c][0]*r+m[c][1]*g+m[c][2]*b, 0), 1))
		}
	}
	return out
}
