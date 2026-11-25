// Package lut reads colour look-up tables in the open interchange formats
// used by grading, compositing and photo tools, and applies them to RGB
// values:
//
//   - the Cube format (Adobe "Cube LUT Specification 1.0", 2013, originally
//     IRIDAS), with one-dimensional or three-dimensional tables, plus the
//     DaVinci Resolve extension that puts a 1D shaper and a 3D table in one
//     file (LUT_1D_INPUT_RANGE / LUT_3D_INPUT_RANGE);
//   - HaldCLUT images (as used by ImageMagick -hald-clut, G'MIC, darktable,
//     RawTherapee and ffmpeg haldclut), PNG of any level 2..16;
//   - Autodesk Lustre / Flame / Nuke .3dl integer meshes;
//   - Sony Pictures Imageworks .spi1d, .spi3d and .spimtx (OpenColorIO);
//   - Rising Sun Research cinespace .csp, with per-channel pre-LUT shapers;
//   - the Academy / ASC Common LUT Format (CLF, .clf) process lists;
//   - ASC CDL corrections (.cc, .ccc, .cdl) and IRIDAS .look tables.
//
// Load picks the parser from the file extension. Every format is converted
// to the same model: an optional chain of Pre operations (shapers,
// matrices, CDL, log and exponent curves, any table) followed by an
// optional 1D table, an optional 3D table and Post operations. The common
// 3D-only case keeps its direct path, so adding formats does not slow down
// applying a cube or HaldCLUT.
//
// Values are float32. A 3D table is stored with red changing fastest, as in
// a cube file: index = r + N*g + N*N*b. Formats with blue fastest (3dl, CLF)
// are reordered on load.
package lut

import (
	"fmt"
	"math"
	"sync"
)

// Interp selects the 3D interpolation.
type Interp int

const (
	// Tetrahedral is what the Cube specification asks readers to use.
	Tetrahedral Interp = iota
	// Trilinear is what ImageMagick's -hald-clut uses.
	Trilinear
)

// ParseInterp converts "tetrahedral" or "trilinear" (or "") to an Interp.
func ParseInterp(s string) (Interp, error) {
	switch s {
	case "", "tetrahedral":
		return Tetrahedral, nil
	case "trilinear":
		return Trilinear, nil
	}
	return 0, fmt.Errorf("lutInterp %q: want tetrahedral or trilinear", s)
}

func (i Interp) String() string {
	if i == Trilinear {
		return "trilinear"
	}
	return "tetrahedral"
}

// Table1D holds three 1D tables (red, green, blue) of N entries each,
// interleaved as r0 g0 b0 r1 g1 b1 ...
type Table1D struct {
	N        int
	Min, Max [3]float32
	Data     []float32
}

// Table3D holds an N×N×N table of RGB triples, red fastest.
type Table3D struct {
	N        int
	Min, Max [3]float32
	Data     []float32
}

// LUT is a parsed look-up table: an optional 1D stage followed by an
// optional 3D stage (at least one is present).
type LUT struct {
	Title  string
	Source string // file name, for messages
	Format string // "cube", "hald", "3dl", "spi1d", "clf", ... for messages
	// Pre runs before T1 and T3, Post after them. Formats richer than a
	// cube (CLF process lists, CSP shapers, CDL) use them.
	Pre  []Op
	T1   *Table1D
	T3   *Table3D
	Post []Op
}

// Apply maps one RGB triple through the LUT. Inputs outside the domain
// are clamped to it (as ffmpeg, OCIO and ImageMagick do).
func (l *LUT) Apply(r, g, b float32, in Interp) (float32, float32, float32) {
	for _, op := range l.Pre {
		r, g, b = op.Apply(r, g, b, in)
	}
	if l.T1 != nil {
		r, g, b = l.T1.apply(r, g, b)
	}
	if l.T3 != nil {
		if in == Trilinear {
			r, g, b = l.T3.trilinear(r, g, b)
		} else {
			r, g, b = l.T3.tetrahedral(r, g, b)
		}
	}
	for _, op := range l.Post {
		r, g, b = op.Apply(r, g, b, in)
	}
	return r, g, b
}

// Pure3D reports whether l is a single 3D table, the form a cube or
// HaldCLUT file can hold exactly.
func (l *LUT) Pure3D() bool {
	return l.T3 != nil && l.T1 == nil && len(l.Pre) == 0 && len(l.Post) == 0
}

// coord maps value v of channel c into table coordinates [0, n-1] and
// returns the lower index, the upper index and the fraction.
func coord(v, lo, hi float32, n int) (int, int, float32) {
	f := (v - lo) / (hi - lo) * float32(n-1)
	if !(f > 0) { // also catches NaN
		return 0, 0, 0
	}
	if f >= float32(n-1) {
		return n - 1, n - 1, 0
	}
	i := int(f)
	return i, i + 1, f - float32(i)
}

func (t *Table1D) apply(r, g, b float32) (float32, float32, float32) {
	var out [3]float32
	for c, v := range [3]float32{r, g, b} {
		i0, i1, f := coord(v, t.Min[c], t.Max[c], t.N)
		a, z := t.Data[3*i0+c], t.Data[3*i1+c]
		out[c] = a + (z-a)*f
	}
	return out[0], out[1], out[2]
}

// corners returns the base index, the index steps along r, g and b (0 at
// the top edge) and the fractions.
func (t *Table3D) corners(r, g, b float32) (base, sr, sg, sb int, fr, fg, fb float32) {
	n := t.N
	r0, r1, fr := coord(r, t.Min[0], t.Max[0], n)
	g0, g1, fg := coord(g, t.Min[1], t.Max[1], n)
	b0, b1, fb := coord(b, t.Min[2], t.Max[2], n)
	base = 3 * (r0 + n*g0 + n*n*b0)
	return base, 3 * (r1 - r0), 3 * n * (g1 - g0), 3 * n * n * (b1 - b0), fr, fg, fb
}

func (t *Table3D) trilinear(r, g, b float32) (float32, float32, float32) {
	base, sr, sg, sb, fr, fg, fb := t.corners(r, g, b)
	d := t.Data
	var out [3]float32
	for c := 0; c < 3; c++ {
		i := base + c
		c00 := d[i] + (d[i+sr]-d[i])*fr
		c10 := d[i+sg] + (d[i+sg+sr]-d[i+sg])*fr
		c01 := d[i+sb] + (d[i+sb+sr]-d[i+sb])*fr
		c11 := d[i+sb+sg] + (d[i+sb+sg+sr]-d[i+sb+sg])*fr
		c0 := c00 + (c10-c00)*fg
		c1 := c01 + (c11-c01)*fg
		out[c] = c0 + (c1-c0)*fb
	}
	return out[0], out[1], out[2]
}

// tetrahedral splits the lattice cell into six tetrahedra along the main
// diagonal and interpolates barycentrically inside the one holding the
// point (Kasson et al. 1995; same decomposition as ffmpeg and OCIO).
func (t *Table3D) tetrahedral(r, g, b float32) (float32, float32, float32) {
	base, sr, sg, sb, fr, fg, fb := t.corners(r, g, b)
	// Pick the two intermediate corners and the four weights.
	var s1, s2 int
	var w0, w1, w2, w3 float32
	switch {
	case fr > fg && fg > fb: // r > g > b
		s1, s2 = sr, sr+sg
		w0, w1, w2, w3 = 1-fr, fr-fg, fg-fb, fb
	case fr > fg && fr > fb: // r > b >= g
		s1, s2 = sr, sr+sb
		w0, w1, w2, w3 = 1-fr, fr-fb, fb-fg, fg
	case fr > fg: // b >= r > g
		s1, s2 = sb, sr+sb
		w0, w1, w2, w3 = 1-fb, fb-fr, fr-fg, fg
	case fb > fg: // b > g >= r
		s1, s2 = sb, sg+sb
		w0, w1, w2, w3 = 1-fb, fb-fg, fg-fr, fr
	case fb > fr: // g >= b > r
		s1, s2 = sg, sg+sb
		w0, w1, w2, w3 = 1-fg, fg-fb, fb-fr, fr
	default: // g >= r >= b
		s1, s2 = sg, sg+sr
		w0, w1, w2, w3 = 1-fg, fg-fr, fr-fb, fb
	}
	s3 := sr + sg + sb
	d := t.Data
	var out [3]float32
	for c := 0; c < 3; c++ {
		i := base + c
		out[c] = w0*d[i] + w1*d[i+s1] + w2*d[i+s2] + w3*d[i+s3]
	}
	return out[0], out[1], out[2]
}

// Identity3D returns an identity 3D LUT of size n on [0,1].
func Identity3D(n int) *LUT {
	t := &Table3D{N: n, Max: [3]float32{1, 1, 1}, Data: make([]float32, 3*n*n*n)}
	for b := 0; b < n; b++ {
		for g := 0; g < n; g++ {
			for r := 0; r < n; r++ {
				i := 3 * (r + n*g + n*n*b)
				t.Data[i] = float32(r) / float32(n-1)
				t.Data[i+1] = float32(g) / float32(n-1)
				t.Data[i+2] = float32(b) / float32(n-1)
			}
		}
	}
	return &LUT{Title: "identity", T3: t}
}

// Resample3D tabulates l (including any 1D stage) as a new n×n×n table on
// [0,1], for writing a cube of a chosen size.
func (l *LUT) Resample3D(n int, in Interp) *LUT {
	return l.Resample3DDomain(n, in, [3]float32{}, [3]float32{1, 1, 1})
}

// Resample3DDomain is Resample3D over the input box [lo, hi], which
// becomes the DOMAIN_MIN/MAX of the new table. It is used to bake LUTs
// that expect scene-linear or log input beyond [0,1].
func (l *LUT) Resample3DDomain(n int, in Interp, lo, hi [3]float32) *LUT {
	out := Identity3D(n)
	t := out.T3
	t.Min, t.Max = lo, hi
	d := t.Data
	for i := 0; i < len(d); i += 3 {
		for c := 0; c < 3; c++ {
			d[i+c] = lo[c] + d[i+c]*(hi[c]-lo[c])
		}
		d[i], d[i+1], d[i+2] = l.Apply(d[i], d[i+1], d[i+2], in)
	}
	out.Title = l.Title
	return out
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

var (
	cacheMu sync.Mutex
	cache   = map[string]*LUT{}
)

// Load reads a LUT file, caching the result by path so batch jobs parse
// each file once. With hald true the file must be a HaldCLUT PNG;
// otherwise the format follows the extension (see LoadFile).
func Load(path string, hald bool) (*LUT, error) {
	key := fmt.Sprint(hald, "\x00", path)
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if l, ok := cache[key]; ok {
		return l, nil
	}
	var l *LUT
	var err error
	if hald {
		l, err = LoadHald(path)
	} else {
		l, err = LoadFile(path)
	}
	if err != nil {
		return nil, err
	}
	cache[key] = l
	return l, nil
}
