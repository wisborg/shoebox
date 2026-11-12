package media

import (
	"image"
	"image/color"
	"math"
	"testing"
)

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
	out := fromImage(img, srgb).resize(16, 16).toRGBA(srgb)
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
	out := fromImage(img, srgb).resize(17, 11).sharpen(0.3).toRGBA(srgb)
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
	out := fromImage(img, srgb).toRGBA(srgb)
	for x := range 256 {
		if got := out.RGBAAt(x, 0).R; int(got) != x {
			t.Errorf("%d came back as %d", x, got)
		}
	}
}

// Each orientation puts the pixel marked at the top left of the stored
// image where TIFF says it belongs in the image shown.
func TestOrient(t *testing.T) {
	// 3 wide, 2 high; the top left pixel marked.
	f := newFrame(3, 2)
	f.px[0] = 1
	for o, want := range map[int][2]int{ // where the mark lands, x and y
		1: {0, 0}, 2: {2, 0}, 3: {2, 1}, 4: {0, 1},
		5: {0, 0}, 6: {1, 0}, 7: {1, 2}, 8: {0, 2},
	} {
		g := f.orient(o)
		if o >= 5 && (g.w != 2 || g.h != 3) {
			t.Errorf("%d: %dx%d, want 2x3", o, g.w, g.h)
		}
		if got := g.px[(want[1]*g.w+want[0])*3]; got != 1 {
			t.Errorf("%d: the mark is not at %v", o, want)
		}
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
