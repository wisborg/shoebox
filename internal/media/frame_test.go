package media

import (
	"context"
	"image"
	"image/color"
	"math"
	"slices"
	"testing"

	"github.com/wisborg/shoebox/internal/icc"
)

// shown is where stored pixel x, y of a w by h image goes when it is
// turned to orientation o: what stored undoes.
func shown(o, w, h, x, y int) (int, int) {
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
		return h - 1 - y, x
	case 7:
		return h - 1 - y, w - 1 - x
	case 8:
		return y, w - 1 - x
	}
	return x, y
}

// fromImage is decode's frame alone, at its full size, as the tests here
// want it.
func fromImage(img image.Image, t *transfer, o int) *frame {
	w, h := shownSize(o, img.Bounds().Dx(), img.Bounds().Dy())
	f, _, _, err := decode(context.Background(), img, reading{in: t, o: o, w: w, h: h})
	if err != nil {
		panic(err)
	}
	return f
}

// The point of resizing in linear light: a fine pattern of black and
// white, halved, is the grey of half the light -- 188 in sRGB, not 128,
// which is what averaging the encoded values gives, and looks too dark.
func TestResizeIsInLinearLight(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			v := uint8(0)
			if (x+y)%2 == 0 {
				v = 255
			}
			img.Set(x, y, color.RGBA{v, v, v, 255})
		}
	}
	out := fromImage(img, srgb, 1).resize(16, 16).toRGBA(srgb)
	if got := out.RGBAAt(8, 8).R; got < 186 || got > 190 {
		t.Errorf("a black and white checkerboard, shrunk: %d, want about 188", got)
	}
}

// A flat colour stays that colour, through every step.
func TestFlatStaysFlat(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 50, 30))
	for i := range img.Pix {
		img.Pix[i] = []uint8{200, 60, 30, 255}[i%4]
	}
	out := fromImage(img, srgb, 1).resize(17, 11).sharpen(0.3).toRGBA(srgb)
	for i := 0; i < len(out.Pix); i += 4 {
		if out.Pix[i] != 200 || out.Pix[i+1] != 60 || out.Pix[i+2] != 30 {
			t.Fatalf("pixel %d: %v", i/4, out.Pix[i:i+3])
		}
	}
}

// Every value comes back as it went in, untouched by the round trip.
func TestTransferRoundTrips(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 256, 1))
	for x := range 256 {
		img.Set(x, 0, color.RGBA{uint8(x), uint8(x), uint8(x), 255})
	}
	out := fromImage(img, srgb, 1).toRGBA(srgb)
	for x := range 256 {
		if got := out.RGBAAt(x, 0).R; int(got) != x {
			t.Errorf("%d came back as %d", x, got)
		}
	}
}

// Each orientation puts the pixel marked at the top left of the stored
// image where TIFF says it belongs in the image shown; and stored undoes
// shown, for every pixel.
func TestOrient(t *testing.T) {
	// 3 wide, 2 high; the top left pixel marked.
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(0, 0, color.RGBA{255, 255, 255, 255})
	for o, want := range map[int][2]int{ // where the mark lands, x and y
		1: {0, 0}, 2: {2, 0}, 3: {2, 1}, 4: {0, 1},
		5: {0, 0}, 6: {1, 0}, 7: {1, 2}, 8: {0, 2},
	} {
		f := fromImage(img, srgb, o)
		if o >= 5 && (f.w != 2 || f.h != 3) {
			t.Errorf("%d: %dx%d, want 2x3", o, f.w, f.h)
		}
		if got := f.px[(want[1]*f.w+want[0])*3]; got != 1 {
			t.Errorf("%d: the mark is not at %v", o, want)
		}
		for y := range 2 {
			for x := range 3 {
				nx, ny := shown(o, 3, 2, x, y)
				if sx, sy := stored(o, 3, 2, nx, ny); sx != x || sy != y {
					t.Errorf("%d: %d,%d shown at %d,%d, stored back at %d,%d", o, x, y, nx, ny, sx, sy)
				}
			}
		}
	}
}

// A pure gamma curve puts many values in little light: each comes back as
// it went in, the darkest too.
func TestShadowsComeBack(t *testing.T) {
	for _, g := range []float64{2.2, 2.6} {
		tr := newTransfer([3]icc.Curve{gammaCurve(g), gammaCurve(g), gammaCurve(g)})
		img := image.NewRGBA(image.Rect(0, 0, 256, 1))
		for x := range 256 {
			img.Set(x, 0, color.RGBA{uint8(x), uint8(x), uint8(x), 255})
		}
		out := fromImage(img, tr, 1).toRGBA(tr)
		for x := range 256 {
			if got := out.RGBAAt(x, 0).R; int(got) != x {
				t.Errorf("gamma %v: %d came back as %d", g, x, got)
			}
		}
	}
}

type gammaCurve float64

func (g gammaCurve) Linear(v float64) float64 {
	return math.Pow(math.Min(1, math.Max(0, v)), float64(g))
}

// sRGB in sRGB is itself; Display P3's white is sRGB's; and a muted P3
// colour is a more saturated sRGB one, as the wider space's values mean.
func TestToSRGB(t *testing.T) {
	p3 := [3][3]float64{{0.5151, 0.2412, -0.0011}, {0.2920, 0.6922, 0.0419}, {0.1571, 0.0666, 0.7841}}
	f := newFrame(2, 1)
	copy(f.px, []float32{1, 1, 1, 0.4, 0.3, 0.3})
	same := f.toSRGB(icc.SRGBColorants)
	for i := range f.px {
		if math.Abs(float64(same.px[i]-f.px[i])) > 1e-4 {
			t.Fatalf("sRGB to sRGB changed %v to %v", f.px, same.px)
		}
	}
	got := f.toSRGB(p3)
	for c := range 3 {
		if math.Abs(float64(got.px[c])-1) > 0.01 {
			t.Errorf("P3's white: %v", got.px[:3])
		}
	}
	if got.px[3] <= 0.4 || got.px[4] >= 0.3 {
		t.Errorf("a muted P3 red in sRGB: %v, want redder", got.px[3:])
	}
}
func TestLanczosWeightsSumToOne(t *testing.T) {
	for _, nm := range [][2]int{{100, 10}, {4032, 320}, {7, 7}, {10, 9}} {
		ws := newWeights(nm[0], nm[1])
		for i, row := range ws.w {
			var s float64
			for _, v := range row {
				s += float64(v)
			}
			if math.Abs(s-1) > 1e-5 {
				t.Fatalf("%v, output %d: weights sum to %v", nm, i, s)
			}
		}
	}
}

// Every weight is for a position within the row, what reaches past an
// edge given to the edge, and they sum to 1.
func TestWeightsKeepWithin(t *testing.T) {
	for _, nm := range [][2]int{{100, 7}, {13, 13}, {640, 320}, {5, 1}} {
		ws := newWeights(nm[0], nm[1])
		for i := range nm[1] {
			var sum float64
			for _, w := range ws.w[i] {
				sum += float64(w)
			}
			if ws.first[i] < 0 || ws.first[i]+len(ws.w[i]) > nm[0] || math.Abs(sum-1) > 1e-5 {
				t.Errorf("%v, output %d: from %d, %d weights summing to %v", nm, i, ws.first[i], len(ws.w[i]), sum)
			}
		}
	}
}

// wholeResize is resize as it was first written, across all of f and then
// down all of that, held whole: what the streamed resize must equal.
func wholeResize(f *frame, w, h int) *frame {
	across := f.across(w)
	if h == f.h {
		return across
	}
	out := newFrame(w, h)
	ws := newWeights(f.h, h)
	for y := range h {
		for k, wt := range ws.w[y] {
			src := across.px[(ws.first[y]+k)*w*3:][:w*3]
			dst := out.px[y*w*3:][:w*3]
			for i, v := range src {
				dst[i] += wt * v
			}
		}
	}
	return out
}

// wholeSharpen is sharpen as it was first written, of sums held whole.
func wholeSharpen(f *frame, amount float32) *frame {
	row := 3 * f.w
	across := make([]float32, len(f.px))
	for y := range f.h {
		src, dst := f.px[y*row:][:row], across[y*row:][:row]
		for x := range f.w {
			l, r := clampIndex(x-1, f.w)*3, clampIndex(x+1, f.w)*3
			for c := range 3 {
				dst[x*3+c] = src[l+c] + src[x*3+c] + src[r+c]
			}
		}
	}
	out := newFrame(f.w, f.h)
	for y := range f.h {
		up, down := across[clampIndex(y-1, f.h)*row:][:row], across[clampIndex(y+1, f.h)*row:][:row]
		mid, src, dst := across[y*row:][:row], f.px[y*row:][:row], out.px[y*row:][:row]
		for i, v := range src {
			avg := (up[i] + mid[i] + down[i]) / 9
			dst[i] = min(max(v+amount*(v-avg), 0), 1)
		}
	}
	return out
}

// Resizing and sharpening as rows come, holding only the frame made and a
// few rows, is doing so of the whole held, to the bit -- and so is
// sharpening as it is encoded.
func TestStreamedIsWhole(t *testing.T) {
	f := fromImage(marked(301, 199), srgb, 6)
	for _, size := range [][2]int{{70, 101}, {70, 301}, {199, 101}, {1, 1}, {2, 3}} {
		got, want := f.resize(size[0], size[1]), wholeResize(f, size[0], size[1])
		if !slices.Equal(got.px, want.px) {
			t.Errorf("%v: resized as rows come, otherwise than whole", size)
		}
		s, ws := got.sharpen(0.3), wholeSharpen(got, 0.3)
		if !slices.Equal(s.px, ws.px) {
			t.Errorf("%v: sharpened as rows come, otherwise than whole", size)
		}
		img := got.sharpenedImage(0.3, srgb, false).(*image.RGBA)
		if !slices.Equal(img.Pix, ws.toRGBA(srgb).Pix) {
			t.Errorf("%v: sharpened as it is encoded, otherwise", size)
		}
	}
}
