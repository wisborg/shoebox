// Package icc reads what Shoebox needs of an ICC colour profile: whether
// it is a simple one -- three primaries and a tone curve each, as sRGB,
// Display P3 and Adobe RGB are -- which browsers and Shoebox's resampler
// both take as it is, and if so, its tone curves, for resizing in linear
// light. A profile of lookup tables (as on iPhone photos) is not simple,
// and is converted at import instead (docs/plan.md, "The media
// pipeline"). Only the bytes given are read, and a profile not as the
// format says is refused.
package icc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// Profile is a parsed ICC profile.
type Profile struct {
	// Version is the header's major version: at most 4 (2 or 4, as
	// profiles are written).
	Version byte
	// Class, Space and PCS are the header's device class ("mntr"), data
	// colour space ("RGB ") and connection space ("XYZ " or "Lab ").
	Class, Space, PCS string
	// Tags are the profile's tags, by signature.
	Tags map[string][]byte

	// simple is what Simple found, once it has looked: reading a curve
	// samples it a thousand times, and a profile is asked more than once.
	simple *simple
}

type simple struct {
	curves [3]Curve
	ok     bool
}

// Parse reads a profile's header and tag table.
func Parse(b []byte) (*Profile, error) {
	if len(b) < 132 {
		return nil, errors.New("icc: shorter than a header and a tag count")
	}
	size := uint64(binary.BigEndian.Uint32(b))
	if size < 132 || size > uint64(len(b)) {
		return nil, fmt.Errorf("icc: a profile of %d bytes, in %d", size, len(b))
	}
	b = b[:size]
	if string(b[36:40]) != "acsp" {
		return nil, errors.New("icc: no profile signature (acsp)")
	}
	// Of the versions browsers read (skcms: up to 4): not iccMAX (5) or
	// later, whose tags of their own what is read here would pass over.
	if b[8] > 4 {
		return nil, fmt.Errorf("icc: a profile of version %d, past 4", b[8])
	}
	p := &Profile{Version: b[8], Class: string(b[12:16]), Space: string(b[16:20]), PCS: string(b[20:24]), Tags: map[string][]byte{}}
	n := uint64(binary.BigEndian.Uint32(b[128:]))
	if 132+n*12 > size {
		return nil, fmt.Errorf("icc: %d tags, more than %d bytes hold", n, size)
	}
	// Real profiles have tens of tags; one of a great many, each held in
	// the map, would cost many times its size.
	if n > maxTags {
		return nil, fmt.Errorf("icc: %d tags, more than the %d a profile may have", n, maxTags)
	}
	for i := range n {
		e := b[132+i*12:][:12]
		sig := string(e[:4])
		off, sz := uint64(binary.BigEndian.Uint32(e[4:])), uint64(binary.BigEndian.Uint32(e[8:]))
		// After the tag table, as the format has it: not of its bytes.
		if off+sz > size || off < 132+n*12 {
			return nil, fmt.Errorf("icc: tag %q at %d, %d bytes, outside the profile", sig, off, sz)
		}
		if _, twice := p.Tags[sig]; twice {
			return nil, fmt.Errorf("icc: tag %q twice", sig)
		}
		p.Tags[sig] = b[off : off+sz]
	}
	return p, nil
}

// maxTags is the most tags a profile may have: far past any real one.
const maxTags = 1000

// lutTags are the tags by which a colour management system would take a
// profile's lookup tables over its matrix and curves.
var lutTags = []string{"A2B0", "A2B1", "A2B2", "B2A0", "B2A1", "B2A2", "D2B0", "D2B1", "D2B2", "D2B3", "B2D0", "B2D1", "B2D2", "B2D3"}

// Simple reports whether p is an RGB profile of primaries and tone curves
// alone, and returns its curves, red, green and blue, if so. A profile
// that also has lookup tables is not simple: they would be what a browser
// went by.
func (p *Profile) Simple() ([3]Curve, bool) {
	if p.simple == nil {
		curves, ok := p.findSimple()
		p.simple = &simple{curves, ok}
	}
	return p.simple.curves, p.simple.ok
}

func (p *Profile) findSimple() ([3]Curve, bool) {
	var none [3]Curve
	if p.Space != "RGB " || p.PCS != "XYZ " {
		return none, false
	}
	for _, t := range lutTags {
		if _, ok := p.Tags[t]; ok {
			return none, false
		}
	}
	for _, t := range []string{"rXYZ", "gXYZ", "bXYZ"} {
		if d, ok := p.Tags[t]; !ok || len(d) < 20 || string(d[:4]) != "XYZ " {
			return none, false
		}
	}
	if p.NoSpace() {
		return none, false
	}
	// A tag of the same bytes as one before it is the same curve, the same
	// value: rTRC, gTRC and bTRC are usually one, and are read once.
	var curves [3]Curve
	read := map[string]Curve{}
	for i, t := range []string{"rTRC", "gTRC", "bTRC"} {
		if c, ok := read[string(p.Tags[t])]; ok {
			curves[i] = c
			continue
		}
		c, err := ParseCurve(p.Tags[t])
		if err != nil {
			return none, false
		}
		curves[i], read[string(p.Tags[t])] = c, c
	}
	return curves, true
}

// NoSpace reports whether p is an RGB profile of a matrix -- its
// colorants, no lookup tables -- whose colorants make no space: none at
// all, or the same, or in a line, which cannot be undone. Browsers pass
// such a profile over, and show the photo as sRGB; read by it, the photo
// would be black, or its colours collapsed.
func (p *Profile) NoSpace() bool {
	if p.Space != "RGB " {
		return false
	}
	for _, t := range lutTags {
		if _, ok := p.Tags[t]; ok {
			return false
		}
	}
	m, err := p.Colorants()
	if err != nil {
		return false
	}
	d := det(m)
	return math.IsNaN(d) || math.Abs(d) < 1e-6
}

// Curve is a tone curve: from a value as encoded, 0 to 1, to the light it
// stands for, 0 to 1. Every Curve is comparable: two are == if they are
// the same curve read once (media shares one's tables by it).
type Curve interface {
	Linear(v float64) float64
}

// ParseCurve reads a curv or para tag. It must rise, or at least never
// fall, from 0 to 1: a curve that does not cannot be undone, as encoding
// a resized image needs.
func ParseCurve(d []byte) (Curve, error) {
	if len(d) < 12 {
		return nil, errors.New("icc: a curve shorter than its header")
	}
	var c Curve
	switch string(d[:4]) {
	case "curv":
		n := uint64(binary.BigEndian.Uint32(d[8:]))
		if 12+2*n > uint64(len(d)) {
			return nil, fmt.Errorf("icc: a curve of %d points in %d bytes", n, len(d))
		}
		switch n {
		case 0:
			c = gamma(1)
		case 1:
			g := float64(binary.BigEndian.Uint16(d[12:])) / 256
			if g <= 0 {
				return nil, errors.New("icc: a gamma of 0")
			}
			c = gamma(g)
		default:
			t := &table{v: make([]float64, n)}
			top := 0.0
			for i := range t.v {
				t.v[i] = float64(binary.BigEndian.Uint16(d[12+2*i:])) / 65535
				// Checked at the table's own points, not only at the
				// steps below, which a dip between them would pass; and
				// against the highest point yet, not the one before, which
				// a slow fall, a little at each point, would pass.
				if t.v[i] < top-fallTolerance {
					return nil, errors.New("icc: a curve table that falls")
				}
				top = max(top, t.v[i])
			}
			c = t
		}
	case "para":
		fn := binary.BigEndian.Uint16(d[8:])
		counts := paraCounts
		if int(fn) >= len(counts) || 12+4*counts[fn] > len(d) {
			return nil, fmt.Errorf("icc: parametric curve type %d in %d bytes", fn, len(d))
		}
		var ps parametric
		ps.kind = int(fn)
		for i := range counts[fn] {
			ps.p[i] = float64(int32(binary.BigEndian.Uint32(d[12+4*i:]))) / 65536
		}
		if ps.p[0] <= 0 {
			return nil, fmt.Errorf("icc: a parametric curve of gamma %g", ps.p[0])
		}
		// Each part rising, or level, and no fall where they meet: a fall
		// between the steps below would pass them. (Of kinds 3 and 4, the
		// straight part below d rising by c, the power above it by a.)
		if fn > 0 && ps.p[1] <= 0 || fn >= 3 && ps.p[3] < 0 {
			return nil, errors.New("icc: a parametric curve whose part falls")
		}
		if fn >= 3 && ps.seamFalls() {
			return nil, errors.New("icc: a parametric curve that falls where its parts meet")
		}
		c = ps
	default:
		return nil, fmt.Errorf("icc: a curve of type %q", d[:4])
	}
	// Never falling, at a fine step, and from 0 to near 1: as an encoded
	// value is undone, a falling curve would have no one answer. A fall too
	// small to see is let be, as at the seam of a parametric curve's two
	// parts (ROMM RGB's, which drops by 1e-4 of the light at its toe); the
	// transfer that undoes a curve takes it as level (media).
	last := -1.0
	for i := 0; i <= 1024; i++ {
		v := c.Linear(float64(i) / 1024)
		if math.IsNaN(v) || v < last-fallTolerance {
			return nil, errors.New("icc: a curve that falls, or is not a number")
		}
		last = max(last, v)
	}
	if c.Linear(0) > 0.01 || c.Linear(1) < 0.99 {
		return nil, errors.New("icc: a curve that does not run from 0 to 1")
	}
	return c, nil
}

// paraCounts are how many parameters each of the five kinds of para curve
// has.
var paraCounts = []int{1, 3, 4, 5, 7}

// Readable reports whether a profile is one Shoebox reads pixels by, as
// it is: a simple RGB one, or a grey one of a tone curve.
func (p *Profile) Readable() bool {
	if _, ok := p.Grey(); ok {
		return true
	}
	_, ok := p.Simple()
	return ok
}

// fallTolerance is the most of the light a curve may fall by, below the
// highest it has been, and still be taken.
const fallTolerance = 1e-3

// Grey returns a grey profile's tone curve (kTRC), if it is one of a tone
// curve alone; a grey photo's values are each the light of all three of
// sRGB's channels alike.
func (p *Profile) Grey() (Curve, bool) {
	if p.Space != "GRAY" || p.PCS != "XYZ " {
		return nil, false
	}
	for _, t := range lutTags {
		if _, ok := p.Tags[t]; ok {
			return nil, false
		}
	}
	c, err := ParseCurve(p.Tags["kTRC"])
	return c, err == nil
}

type gamma float64

func (g gamma) Linear(v float64) float64 { return math.Pow(clamp(v), float64(g)) }

// table is a curve of points, evenly spaced from 0 to 1: a pointer, so
// that it is comparable, as every Curve is.
type table struct {
	v []float64
}

// Linear interpolates between the table's points.
func (t *table) Linear(v float64) float64 {
	x := clamp(v) * float64(len(t.v)-1)
	i := int(x)
	if i >= len(t.v)-1 {
		return t.v[len(t.v)-1]
	}
	f := x - float64(i)
	return t.v[i] + f*(t.v[i+1]-t.v[i])
}

// parametric is a para curve: the ICC's five kinds, p holding g, a, b, c,
// d, e, f as each uses them.
type parametric struct {
	kind int
	p    [7]float64
}

func (c parametric) Linear(v float64) float64 {
	x := clamp(v)
	g, a, b, cc, d, e, f := c.p[0], c.p[1], c.p[2], c.p[3], c.p[4], c.p[5], c.p[6]
	pow := func(base float64) float64 {
		if base <= 0 {
			return 0
		}
		return math.Pow(base, g)
	}
	var y float64
	switch c.kind {
	case 0:
		y = pow(x)
	case 1:
		if x >= -b/a {
			y = pow(a*x + b)
		}
	case 2:
		y = cc
		if x >= -b/a {
			y = pow(a*x+b) + cc
		}
	case 3:
		if x >= d {
			y = pow(a*x + b)
		} else {
			y = cc * x
		}
	case 4:
		if x >= d {
			y = pow(a*x+b) + e
		} else {
			y = cc*x + f
		}
	}
	return clamp(y)
}

// seamFalls reports whether a para curve of kind 3 or 4 falls by more
// than fallTolerance where its two parts meet, at d: from the straight
// part's end below it to the power's start.
func (c parametric) seamFalls() bool {
	g, a, b, cc, d, e, f := c.p[0], c.p[1], c.p[2], c.p[3], c.p[4], c.p[5], c.p[6]
	if c.kind == 3 {
		e, f = 0, 0
	}
	if d <= 0 || d > 1 {
		return false // one part only, from 0 to 1
	}
	below := clamp(cc*d + f)
	above := e
	if base := a*d + b; base > 0 {
		above += math.Pow(base, g)
	}
	return below > clamp(above)+fallTolerance
}

func clamp(v float64) float64 {
	return math.Min(1, math.Max(0, v))
}
