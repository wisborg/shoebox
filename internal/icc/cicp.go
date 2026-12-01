package icc

import "math"

// The colour spaces a PNG's cICP chunk (ITU-T H.273) names, in the terms
// a profile gives them: primaries as D50 XYZ colorants, as an ICC profile
// holds them, and a tone curve. Only those a photo Shoebox serves may be
// in: of these primaries and these curves; anything else (PQ, HLG) is
// none of them.

// chromaticities are H.273's colour primaries, by code: red, green and
// blue, then the white point, as CIE xy.
var chromaticities = map[byte][4][2]float64{
	1:  {{0.640, 0.330}, {0.300, 0.600}, {0.150, 0.060}, {0.3127, 0.3290}}, // BT.709, sRGB
	9:  {{0.708, 0.292}, {0.170, 0.797}, {0.131, 0.046}, {0.3127, 0.3290}}, // BT.2020
	12: {{0.680, 0.320}, {0.265, 0.690}, {0.150, 0.060}, {0.3127, 0.3290}}, // Display P3
}

// bt709 is BT.709's tone curve, as its profile gives it: the inverse of its
// camera's (H.273 transfer 1, 6, 14, 15).
type bt709 struct{}

func (bt709) Linear(v float64) float64 {
	v = clamp(v)
	if v < 0.081 {
		return v / 4.5
	}
	return math.Pow((v+0.099)/1.099, 1/0.45)
}

type linear struct{}

func (linear) Linear(v float64) float64 { return clamp(v) }

// CICP is the space of a cICP chunk's primaries and transfer, as D50
// colorants and a curve; false for one Shoebox does not know.
func CICP(primaries, transfer byte) ([3][3]float64, Curve, bool) {
	ch, ok := chromaticities[primaries]
	curve, known := CICPTransfer(transfer)
	if !ok || !known {
		return [3][3]float64{}, nil, false
	}
	return colorantsOf(ch), curve, true
}

// CICPTransfer is the curve of a cICP chunk's transfer, alone, as a grey
// photo, which has no primaries, takes it; false for one Shoebox does not
// know (PQ, HLG).
func CICPTransfer(transfer byte) (Curve, bool) {
	switch transfer {
	case 13:
		return SRGBCurve{}, true
	case 1, 6, 14, 15:
		return bt709{}, true
	case 8:
		return linear{}, true
	}
	return nil, false
}

// Same reports whether two spaces' primaries and curves are the same, as
// near as profiles write them.
func Same(a [3][3]float64, ac [3]Curve, b [3][3]float64, bc Curve) bool {
	if !SamePrimaries(a, b) {
		return false
	}
	for _, c := range ac {
		if !SameCurve(c, bc) {
			return false
		}
	}
	return true
}

// SamePrimaries reports whether two spaces' primaries, as D50 colorants,
// are the same, as near as profiles write them.
func SamePrimaries(a, b [3][3]float64) bool {
	for i := range 3 {
		for j := range 3 {
			if math.Abs(a[i][j]-b[i][j]) > 0.003 {
				return false
			}
		}
	}
	return true
}

// SameCurve reports whether two tone curves are the same, as near as
// profiles write them: within 1/1000 of the light, at 257 even steps over
// the whole of their range, and at every point of a table -- between
// which it is straight, and a smooth curve differs from it by far less
// than that -- so that a curve that is sRGB's only in part, as far as
// some few points, is not sRGB's.
func SameCurve(a, b Curve) bool {
	if a == b {
		return true
	}
	differ := func(v float64) bool { return math.Abs(a.Linear(v)-b.Linear(v)) > 1e-3 }
	for i := 0; i <= 256; i++ {
		if differ(float64(i) / 256) {
			return false
		}
	}
	for _, c := range []Curve{a, b} {
		if t, ok := c.(*table); ok {
			for i := range t.v {
				if differ(float64(i) / float64(len(t.v)-1)) {
					return false
				}
			}
		}
	}
	return true
}

// Gamma is the tone curve of a pure power, light = value^g, as a PNG's
// gAMA gives one (of 1/g).
func Gamma(g float64) Curve { return gamma(g) }

// FromChromaticities is the D50 colorants of primaries -- red, green and
// blue -- under a white point, given as CIE xy, as a PNG's cHRM gives
// them; false if they make no space a photo can be in: a y of 0 or less,
// an x below 0, an x and y past 1, primaries in a line, or so nearly that
// the light of each is past all reason, or a white outside them -- which
// no mix of them makes, as it is given, before it is adapted to D50 (a
// primary of a small y, adapted, may come to a Y of 0 or less, and still
// be a primary of the space: ROMM's blue, under D65).
func FromChromaticities(white, red, green, blue [2]float64) ([3][3]float64, bool) {
	for _, p := range [][2]float64{white, red, green, blue} {
		if p[1] <= 0 || p[0] < 0 || p[0]+p[1] > 1 {
			return [3][3]float64{}, false
		}
	}
	m := colorantsOf([4][2]float64{red, green, blue, white})
	for _, row := range m {
		for _, v := range row {
			if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 10 {
				return [3][3]float64{}, false
			}
		}
	}
	// The white a mix of every primary, each of more than no light.
	if _, s := primaries([4][2]float64{red, green, blue, white}); s[0] <= 0 || s[1] <= 0 || s[2] <= 0 {
		return [3][3]float64{}, false
	}
	return m, true
}

// colorantsOf is the D50 colorants of primaries and a white point given
// as xy: their XYZ under that white, adapted to D50 by Bradford, as ICC
// profiles adapt them.
func colorantsOf(ch [4][2]float64) [3][3]float64 {
	prim, s := primaries(ch)
	w := whiteXYZ(ch[3])
	var rgb2xyz [3][3]float64
	for i := range 3 {
		for j := range 3 {
			rgb2xyz[i][j] = prim[i][j] * s[j]
		}
	}
	m := mul(adaptation(w), rgb2xyz)
	var out [3][3]float64 // by channel: its XYZ
	for i := range 3 {
		for j := range 3 {
			out[i][j] = m[j][i]
		}
	}
	return out
}

// primaries is the XYZ of primaries given as xy, each of a Y of 1, as
// the columns of a matrix -- red, green, blue -- and how much of each
// makes the white (ch[3]), as it is given: a white outside them takes
// less than none of one.
func primaries(ch [4][2]float64) ([3][3]float64, [3]float64) {
	xyz := func(p [2]float64) [3]float64 { return [3]float64{p[0] / p[1], 1, (1 - p[0] - p[1]) / p[1]} }
	var prim [3][3]float64
	for i := range 3 {
		c := xyz(ch[i])
		for j := range 3 {
			prim[j][i] = c[j]
		}
	}
	return prim, apply(inv(prim), whiteXYZ(ch[3]))
}

// adaptation is the matrix that takes XYZ under the white w to XYZ under
// D50, by Bradford, as ICC profiles adapt colours and give it (chad).
func adaptation(w [3]float64) [3][3]float64 {
	bradford := [3][3]float64{{0.8951, 0.2664, -0.1614}, {-0.7502, 1.7135, 0.0367}, {0.0389, -0.0685, 1.0296}}
	d50 := [3]float64{0.9642, 1, 0.8249}
	src, dst := apply(bradford, w), apply(bradford, d50)
	var scale [3][3]float64
	for i := range 3 {
		scale[i][i] = dst[i] / src[i]
	}
	return mul(inv(bradford), mul(scale, bradford))
}

// whiteXYZ is a white point's XYZ, of Y 1, from its xy.
func whiteXYZ(p [2]float64) [3]float64 {
	return [3]float64{p[0] / p[1], 1, (1 - p[0] - p[1]) / p[1]}
}

func apply(m [3][3]float64, v [3]float64) [3]float64 {
	var out [3]float64
	for i := range 3 {
		for j := range 3 {
			out[i] += m[i][j] * v[j]
		}
	}
	return out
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

func det(m [3][3]float64) float64 {
	a, b, c := m[0][0], m[0][1], m[0][2]
	d, e, f := m[1][0], m[1][1], m[1][2]
	g, h, i := m[2][0], m[2][1], m[2][2]
	return a*(e*i-f*h) - b*(d*i-f*g) + c*(d*h-e*g)
}

func inv(m [3][3]float64) [3][3]float64 {
	a, b, c := m[0][0], m[0][1], m[0][2]
	d, e, f := m[1][0], m[1][1], m[1][2]
	g, h, i := m[2][0], m[2][1], m[2][2]
	det := det(m)
	return [3][3]float64{
		{(e*i - f*h) / det, (c*h - b*i) / det, (b*f - c*e) / det},
		{(f*g - d*i) / det, (a*i - c*g) / det, (c*d - a*f) / det},
		{(d*h - e*g) / det, (b*g - a*h) / det, (a*e - b*d) / det},
	}
}
