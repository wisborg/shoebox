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
// position is taken into account (no aliasing). What the kernel reaches
// past an edge is the edge's pixel, and its weight is added to the edge's
// own: every position a weight is for is within 0 to n-1.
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
		a, b := max(lo, 0), min(hi, n-1)
		within := make([]float32, b-a+1)
		for k, wt := range row {
			within[clampIndex(lo+k, n)-a] += wt
		}
		ws.first[i], ws.w[i] = a, within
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
	return f.across(w).down(h)
}

// across returns f at w pixels wide.
func (f *frame) across(w int) *frame {
	if w == f.w {
		return f
	}
	out := newFrame(w, f.h)
	ws := newWeights(f.w, w)
	for y := range f.h {
		acrossRow(f.px[y*f.w*3:][:f.w*3], out.px[y*w*3:][:w*3], ws)
	}
	return out
}

// acrossRow resizes one row of pixels, row, into out, by ws.
func acrossRow(row, out []float32, ws weights) {
	for x := range len(out) / 3 {
		var r, g, b float32
		for k, wt := range ws.w[x] {
			j := (ws.first[x] + k) * 3
			r += wt * row[j]
			g += wt * row[j+1]
			b += wt * row[j+2]
		}
		out[x*3], out[x*3+1], out[x*3+2] = r, g, b
	}
}

// down returns f at h pixels high.
func (f *frame) down(h int) *frame {
	if h == f.h {
		return f
	}
	w := f.w
	out := newFrame(w, h)
	ws := newWeights(f.h, h)
	for y := range h {
		for k, wt := range ws.w[y] {
			src := f.px[(ws.first[y]+k)*w*3:][:w*3]
			dst := out.px[y*w*3:][:w*3]
			for i, v := range src {
				dst[i] += wt * v
			}
		}
	}
	return out
}

// sharpen lightly undoes the softening a resize leaves: f, plus amount of
// how much each pixel stands out from its neighbours' 3x3 average,
// clamped. Flat areas are left as they are. The 3x3 sums are made across,
// then down, so a pixel costs six additions, not nine of each channel.
func (f *frame) sharpen(amount float32) *frame {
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
