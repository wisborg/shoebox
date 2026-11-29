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

// resize returns f at w by h pixels, by Lanczos-3 in linear light: each
// row across, then added into the rows it is part of down (taps), as it
// comes. Only the frame made is held, and a row; it is the same to the
// bit as resizing across, all of it, and then down, since each output row
// is added up in the same order either way.
func (f *frame) resize(w, h int) *frame {
	if h == f.h {
		return f.across(w)
	}
	out := newFrame(w, h)
	taps := tapsOf(f.h, h)
	var ws weights
	var row []float32
	if w != f.w {
		ws, row = newWeights(f.w, w), make([]float32, w*3)
	}
	for y := range f.h {
		if len(taps[y]) == 0 {
			continue
		}
		src := f.px[y*f.w*3:][:f.w*3]
		if row != nil {
			acrossRow(src, row, ws)
			src = row
		}
		addInto(out, taps[y], src)
	}
	return out
}

// tap is one source row's part in an output row: which, and by how much.
type tap struct {
	y  int
	wt float32
}

// tapsOf is, for each of n rows resized to m, the rows it is part of, and
// by how much: newWeights, the other way about. Each output row's taps
// come in the order of its source rows, as newWeights gives them.
func tapsOf(n, m int) [][]tap {
	ws := newWeights(n, m)
	taps := make([][]tap, n)
	for y := range m {
		for k, wt := range ws.w[y] {
			j := ws.first[y] + k
			taps[j] = append(taps[j], tap{y, wt})
		}
	}
	return taps
}

// addInto adds a source row, row, into the rows of out it is part of.
func addInto(out *frame, taps []tap, row []float32) {
	w := out.w
	for _, tp := range taps {
		o := out.px[tp.y*w*3:][:w*3]
		for i, v := range row {
			o[i] += tp.wt * v
		}
	}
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

// sharpen lightly undoes the softening a resize leaves: f, plus amount of
// how much each pixel stands out from its neighbours' 3x3 average,
// clamped (sharpenRows).
func (f *frame) sharpen(amount float32) *frame {
	out := newFrame(f.w, f.h)
	f.sharpenRows(amount, func(y int, row []float32) { copy(out.px[y*f.w*3:], row) })
	return out
}

// sharpenRows hands fn each row of f sharpened, top to bottom, in a buffer
// it uses again: f, plus amount of how much each pixel stands out from its
// neighbours' 3x3 average, clamped. Flat areas are left as they are. The
// 3x3 sums are made across, then down, so a pixel costs six additions,
// not nine of each channel; and only three rows of the sums across are
// held, the one above, its own and the one below.
func (f *frame) sharpenRows(amount float32, fn func(y int, row []float32)) {
	n := 3 * f.w
	var sums [3][]float32
	held := [3]int{-1, -1, -1}
	for i := range sums {
		sums[i] = make([]float32, n)
	}
	sumOf := func(y int) []float32 {
		slot := y % 3
		if held[slot] != y {
			src, dst := f.px[y*n:][:n], sums[slot]
			for x := range f.w {
				l, r := clampIndex(x-1, f.w)*3, clampIndex(x+1, f.w)*3
				for c := range 3 {
					dst[x*3+c] = src[l+c] + src[x*3+c] + src[r+c]
				}
			}
			held[slot] = y
		}
		return sums[slot]
	}
	out := make([]float32, n)
	for y := range f.h {
		up, mid, down := sumOf(clampIndex(y-1, f.h)), sumOf(y), sumOf(clampIndex(y+1, f.h))
		src := f.px[y*n:][:n]
		for i, v := range src {
			avg := (up[i] + mid[i] + down[i]) / 9
			out[i] = min(max(v+amount*(v-avg), 0), 1)
		}
		fn(y, out)
	}
}
