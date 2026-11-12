package media

import "math"

// lanczos is the Lanczos kernel of three lobes.
func lanczos(x float64) float64 {
	const a = 3
	if x == 0 {
		return 1
	}
	if x <= -a || x >= a {
		return 0
	}
	px := math.Pi * x
	return a * math.Sin(px) * math.Sin(px/a) / (px * px)
}

// weights says, for each output position along one axis, which input
// positions it takes and by how much (summing to 1).
type weights struct {
	first []int
	w     [][]float32
}

// newWeights makes the weights for resizing n positions to m, m <= n.
// Shrinking, the kernel is widened by the ratio, so that every input
// position is taken into account (no aliasing).
func newWeights(n, m int) weights {
	scale := float64(n) / float64(m)
	support := 3 * max(scale, 1)
	ws := weights{first: make([]int, m), w: make([][]float32, m)}
	for i := range m {
		center := (float64(i)+0.5)*scale - 0.5
		lo := int(math.Floor(center - support + 1))
		hi := int(math.Ceil(center + support - 1))
		var row []float32
		var sum float64
		for j := lo; j <= hi; j++ {
			k := lanczos((float64(j) - center) / max(scale, 1))
			row = append(row, float32(k))
			sum += k
		}
		for k := range row {
			row[k] /= float32(sum)
		}
		ws.first[i], ws.w[i] = lo, row
	}
	return ws
}

// clampIndex keeps i within 0 to n-1: the edge's pixel stands for what is
// beyond it.
func clampIndex(i, n int) int {
	return min(max(i, 0), n-1)
}

// resize returns f at w by h pixels, by Lanczos-3 in linear light: across,
// then down.
func (f *frame) resize(w, h int) *frame {
	if w == f.w && h == f.h {
		return f
	}
	across := newFrame(w, f.h)
	ws := newWeights(f.w, w)
	for y := range f.h {
		row := f.px[y*f.w*3:][:f.w*3]
		out := across.px[y*w*3:][:w*3]
		for x := range w {
			var r, g, b float32
			for k, wt := range ws.w[x] {
				j := clampIndex(ws.first[x]+k, f.w) * 3
				r += wt * row[j]
				g += wt * row[j+1]
				b += wt * row[j+2]
			}
			out[x*3], out[x*3+1], out[x*3+2] = r, g, b
		}
	}
	down := newFrame(w, h)
	ws = newWeights(f.h, h)
	for y := range h {
		for k, wt := range ws.w[y] {
			src := across.px[clampIndex(ws.first[y]+k, f.h)*w*3:][:w*3]
			dst := down.px[y*w*3:][:w*3]
			for i, v := range src {
				dst[i] += wt * v
			}
		}
	}
	return down
}

// sharpen lightly undoes the softening a resize leaves: f, plus amount of
// how much each pixel stands out from its neighbours' 3x3 average,
// clamped. Flat areas are left as they are.
func (f *frame) sharpen(amount float32) *frame {
	out := newFrame(f.w, f.h)
	for y := range f.h {
		for x := range f.w {
			for c := range 3 {
				var sum float32
				for dy := -1; dy <= 1; dy++ {
					for dx := -1; dx <= 1; dx++ {
						sum += f.px[(clampIndex(y+dy, f.h)*f.w+clampIndex(x+dx, f.w))*3+c]
					}
				}
				v := f.px[(y*f.w+x)*3+c]
				out.px[(y*f.w+x)*3+c] = min(max(v+amount*(v-sum/9), 0), 1)
			}
		}
	}
	return out
}
