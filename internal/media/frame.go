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

// newTransfer makes the transfer for a photo's curves. A curve the same as
// one before it -- red, green and blue are usually one curve -- shares its
// tables.
func newTransfer(curves [3]icc.Curve) *transfer {
	t := &transfer{}
	for c, curve := range curves {
		if same := sameAs(curves[:c], curve); same >= 0 {
			t.toLinear[c], t.toCode[c] = t.toLinear[same], t.toCode[same]
			continue
		}
		lin := make([]float32, 65536)
		for i := range lin {
			lin[i] = float32(curve.Linear(float64(i) / 65535))
		}
		t.toLinear[c] = lin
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

// sameAs is the index of a curve among those given that is the same as
// c, at every 8-bit value and between; -1 if none is.
func sameAs(curves []icc.Curve, c icc.Curve) int {
	for i, d := range curves {
		same := true
		for v := 0; v <= 1024 && same; v++ {
			same = d.Linear(float64(v)/1024) == c.Linear(float64(v)/1024)
		}
		if same {
			return i
		}
	}
	return -1
}

// encode is the 8-bit value of light v in channel c.
func (t *transfer) encode(c int, v float32) uint8 {
	step := int(math.Round(math.Sqrt(float64(min(max(v, 0), 1))) * 65535))
	return t.toCode[c][step]
}

// srgb is the transfer of a photo with no profile, and of a ThumbHash.
var srgb = newTransfer([3]icc.Curve{icc.SRGBCurve{}, icc.SRGBCurve{}, icc.SRGBCurve{}})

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

// shown is where stored pixel x, y of a w by h image goes when it is
// turned to EXIF orientation o (1 to 8, as TIFF numbers them), and the
// size it is shown at.
func shown(o, w, h, x, y int) (int, int) {
	switch o {
	case 2: // mirrored
		return w - 1 - x, y
	case 3: // turned half round
		return w - 1 - x, h - 1 - y
	case 4: // mirrored, upside down
		return x, h - 1 - y
	case 5: // mirrored about the top-left to bottom-right diagonal
		return y, x
	case 6: // to be turned a quarter clockwise
		return h - 1 - y, x
	case 7: // mirrored about the other diagonal
		return h - 1 - y, w - 1 - x
	case 8: // to be turned a quarter anticlockwise
		return y, w - 1 - x
	}
	return x, y
}

// shownSize is a w by h image's size turned to orientation o.
func shownSize(o, w, h int) (int, int) {
	if o >= 5 && o <= 8 {
		return h, w
	}
	return w, h
}

// fromImage takes an image's pixels into linear light, through t, each
// put where it is shown at orientation o: one pass, one frame.
func fromImage(img image.Image, t *transfer, o int) *frame {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	fw, fh := shownSize(o, w, h)
	f := newFrame(fw, fh)
	at := sampler(img)
	for y := range h {
		for x := range w {
			r, g, bl := at(x, y)
			nx, ny := shown(o, w, h, x, y)
			i := (ny*fw + nx) * 3
			f.px[i], f.px[i+1], f.px[i+2] = t.toLinear[0][r], t.toLinear[1][g], t.toLinear[2][bl]
		}
	}
	return f
}

// toRGBA encodes f back through t, to 8 bits a channel.
func (f *frame) toRGBA(t *transfer) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, f.w, f.h))
	for i := range f.w * f.h {
		for c := range 3 {
			img.Pix[i*4+c] = t.encode(c, f.px[i*3+c])
		}
		img.Pix[i*4+3] = 255
	}
	return img
}

// toSRGB is f, in a profile of the given primaries (D50 XYZ, by
// channel), in sRGB's primaries: for what is drawn as sRGB whatever the
// photo's space, as a ThumbHash is. Colours sRGB cannot show are clipped.
func (f *frame) toSRGB(colorants [3][3]float64) *frame {
	m := mul(inverse(columns(icc.SRGBColorants)), columns(colorants))
	out := newFrame(f.w, f.h)
	for i := 0; i < len(f.px); i += 3 {
		r, g, b := float64(f.px[i]), float64(f.px[i+1]), float64(f.px[i+2])
		for c := range 3 {
			out.px[i+c] = float32(min(max(m[c][0]*r+m[c][1]*g+m[c][2]*b, 0), 1))
		}
	}
	return out
}

// columns makes the matrix whose columns are the colorants: RGB to XYZ.
func columns(c [3][3]float64) [3][3]float64 {
	var m [3][3]float64
	for i := range 3 {
		for j := range 3 {
			m[j][i] = c[i][j]
		}
	}
	return m
}

func mul(a, b [3][3]float64) [3][3]float64 {
	var m [3][3]float64
	for i := range 3 {
		for j := range 3 {
			for k := range 3 {
				m[i][j] += a[i][k] * b[k][j]
			}
		}
	}
	return m
}

func inverse(m [3][3]float64) [3][3]float64 {
	det := m[0][0]*(m[1][1]*m[2][2]-m[1][2]*m[2][1]) - m[0][1]*(m[1][0]*m[2][2]-m[1][2]*m[2][0]) + m[0][2]*(m[1][0]*m[2][1]-m[1][1]*m[2][0])
	var inv [3][3]float64
	for i := range 3 {
		for j := range 3 {
			// The cofactor of m[j][i], over the determinant.
			r := slices.DeleteFunc([]int{0, 1, 2}, func(k int) bool { return k == j })
			c := slices.DeleteFunc([]int{0, 1, 2}, func(k int) bool { return k == i })
			minor := m[r[0]][c[0]]*m[r[1]][c[1]] - m[r[0]][c[1]]*m[r[1]][c[0]]
			if (i+j)%2 == 1 {
				minor = -minor
			}
			inv[i][j] = minor / det
		}
	}
	return inv
}
