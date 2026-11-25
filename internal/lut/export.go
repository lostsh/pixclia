package lut

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"strings"
)

// ExportOptions control ExportCube.
type ExportOptions struct {
	Size3D int    // lattice size when a 3D bake is needed (default 33)
	Size1D int    // table size when a 1D bake is needed (default 4096)
	Interp Interp // 3D interpolation used while baking
	// Min/Max, when Max is not zero, set the input domain of a bake.
	// Otherwise the domain of the LUT's first stage is used (a shaper's
	// input range or a 1D table's domain), or [0,1].
	Min, Max [3]float32
}

// ExportCube writes any LUT as a .cube file, so a look from any supported
// format (or a CLF chain, a CDL) can be handed to tools that only read
// cubes. Tables the Cube format can hold as they are (a 3D table, a 1D
// table, a Resolve 1D shaper + 3D table) are written exactly; anything
// else is baked by sampling the whole pipeline: into a 1D table when every
// stage works per channel (shapers, 1D tables, CDL without saturation,
// Range, Log, Exponent); into a Resolve 1D + 3D pair when only the first
// stages do (see shaperSplit); and into a plain 3D table otherwise. exact
// reports whether no resampling happened.
func (l *LUT) ExportCube(w io.Writer, o ExportOptions) (exact bool, err error) {
	if o.Size3D == 0 {
		o.Size3D = 33
	}
	if o.Size1D == 0 {
		o.Size1D = 4096
	}
	if o.Size3D < 2 || o.Size3D > 256 || o.Size1D < 2 || o.Size1D > 65536 {
		return false, fmt.Errorf("export: sizes must be 2..256 (3D) and 2..65536 (1D)")
	}
	noOps := len(l.Pre) == 0 && len(l.Post) == 0
	switch {
	case noOps && l.Pure3D():
		return true, l.WriteCube(w)
	case noOps && l.T3 == nil && l.T1 != nil:
		return true, writeCube1D(w, l.Title, l.T1)
	case noOps && l.T1 != nil && l.T3 != nil && sameRange(l.T1) && l.T3.Min == [3]float32{} && l.T3.Max == [3]float32{1, 1, 1}:
		return true, writeResolve(w, l)
	}
	lo, hi := o.Min, o.Max
	if hi == [3]float32{} {
		lo, hi = l.inputDomain()
	}
	if l.separable() {
		return false, writeCube1D(w, l.Title, l.bake1D(o.Size1D, lo, hi))
	}
	if t1, t3, ok := l.shaperSplit(o, lo, hi); ok {
		return false, writeResolveTables(w, l.Title, t1, t3)
	}
	return false, l.Resample3DDomain(o.Size3D, o.Interp, lo, hi).WriteCube(w)
}

// shaperSplit bakes a LUT whose first stages work per channel (a log or
// cinespace shaper, a CLF Log/Range before a LUT3D) into the Resolve
// 1D + 3D form: the per-channel prefix becomes the 1D table and the rest
// a 3D table over the prefix's output range. A plain 3D bake over a
// scene-linear domain would put most lattice points in the highlights and
// miss the shape of the shadows; this keeps a log-shaped LUT accurate.
func (l *LUT) shaperSplit(o ExportOptions, lo, hi [3]float32) (*Table1D, *Table3D, bool) {
	if l.T1 != nil || lo[0] != lo[1] || lo[0] != lo[2] || hi[0] != hi[1] || hi[0] != hi[2] {
		return nil, nil, false
	}
	k := 0
	for k < len(l.Pre) && (&LUT{Pre: l.Pre[k : k+1]}).separable() {
		k++
	}
	if k == 0 {
		return nil, nil, false
	}
	t1 := (&LUT{Pre: l.Pre[:k]}).bake1D(o.Size1D, lo, hi)
	rest := &LUT{Pre: l.Pre[k:], T3: l.T3, Post: l.Post}
	mn, mx := float32(math.Inf(1)), float32(math.Inf(-1))
	for _, v := range t1.Data {
		mn, mx = min(mn, v), max(mx, v)
	}
	if rest.Pure3D() && rest.T3.Min == [3]float32{} && rest.T3.Max == [3]float32{1, 1, 1} {
		return t1, rest.T3, true // the table itself, unchanged
	}
	if !(mx > mn) {
		return nil, nil, false
	}
	r := rest.Resample3DDomain(o.Size3D, o.Interp, [3]float32{mn, mn, mn}, [3]float32{mx, mx, mx})
	return t1, r.T3, true
}

func sameRange(t *Table1D) bool {
	return t.Min[0] == t.Min[1] && t.Min[0] == t.Min[2] && t.Max[0] == t.Max[1] && t.Max[0] == t.Max[2]
}

// inputDomain is the input box the first stage of l covers.
func (l *LUT) inputDomain() (lo, hi [3]float32) {
	lo, hi = unit()
	if len(l.Pre) > 0 {
		if s, ok := l.Pre[0].(*Shaper); ok {
			for c := 0; c < 3; c++ {
				lo[c], hi[c] = s.X[c][0], s.X[c][len(s.X[c])-1]
			}
		}
		return lo, hi
	}
	if l.T1 != nil {
		return l.T1.Min, l.T1.Max
	}
	if l.T3 != nil {
		return l.T3.Min, l.T3.Max
	}
	return lo, hi
}

// separable reports whether every stage maps each channel on its own.
func (l *LUT) separable() bool {
	if l.T3 != nil {
		return false
	}
	for _, ops := range [][]Op{l.Pre, l.Post} {
		for _, op := range ops {
			switch o := op.(type) {
			case *Shaper, Table1DOp, *Range, *Log, *Exponent:
			case *CDL:
				if o.Sat != 1 {
					return false
				}
			case *Matrix:
				if o.M[0][1] != 0 || o.M[0][2] != 0 || o.M[1][0] != 0 || o.M[1][2] != 0 || o.M[2][0] != 0 || o.M[2][1] != 0 {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

func (l *LUT) bake1D(n int, lo, hi [3]float32) *Table1D {
	t := &Table1D{N: n, Min: lo, Max: hi, Data: make([]float32, 3*n)}
	for i := 0; i < n; i++ {
		f := float32(i) / float32(n-1)
		var in [3]float32
		for c := range in {
			in[c] = lo[c] + f*(hi[c]-lo[c])
		}
		t.Data[3*i], t.Data[3*i+1], t.Data[3*i+2] = l.Apply(in[0], in[1], in[2], Tetrahedral)
	}
	return t
}

func cubeHeader(bw *bufio.Writer, title string) {
	if title != "" {
		fmt.Fprintf(bw, "TITLE \"%s\"\n", strings.ReplaceAll(title, "\"", "'"))
	}
	fmt.Fprintf(bw, "# written by pixclia\n")
}

func writeRows(bw *bufio.Writer, d []float32) {
	for i := 0; i < len(d); i += 3 {
		fmt.Fprintf(bw, "%.6f %.6f %.6f\n", d[i], d[i+1], d[i+2])
	}
}

func writeCube1D(w io.Writer, title string, t *Table1D) error {
	bw := bufio.NewWriterSize(w, 1<<20)
	cubeHeader(bw, title)
	fmt.Fprintf(bw, "LUT_1D_SIZE %d\n", t.N)
	if t.Min != [3]float32{} || t.Max != [3]float32{1, 1, 1} {
		fmt.Fprintf(bw, "DOMAIN_MIN %g %g %g\nDOMAIN_MAX %g %g %g\n", t.Min[0], t.Min[1], t.Min[2], t.Max[0], t.Max[1], t.Max[2])
	}
	writeRows(bw, t.Data)
	return bw.Flush()
}

// writeResolve writes the DaVinci Resolve 1D shaper + 3D form.
func writeResolve(w io.Writer, l *LUT) error {
	return writeResolveTables(w, l.Title, l.T1, l.T3)
}

// writeResolveTables writes a 1D shaper (same domain on every channel)
// feeding a 3D table, with LUT_1D_INPUT_RANGE / LUT_3D_INPUT_RANGE when the
// ranges are not [0,1].
func writeResolveTables(w io.Writer, title string, t1 *Table1D, t3 *Table3D) error {
	bw := bufio.NewWriterSize(w, 1<<20)
	cubeHeader(bw, title)
	fmt.Fprintf(bw, "LUT_1D_SIZE %d\nLUT_3D_SIZE %d\n", t1.N, t3.N)
	if t1.Min[0] != 0 || t1.Max[0] != 1 {
		fmt.Fprintf(bw, "LUT_1D_INPUT_RANGE %g %g\n", t1.Min[0], t1.Max[0])
	}
	if t3.Min[0] != 0 || t3.Max[0] != 1 {
		fmt.Fprintf(bw, "LUT_3D_INPUT_RANGE %g %g\n", t3.Min[0], t3.Max[0])
	}
	writeRows(bw, t1.Data)
	writeRows(bw, t3.Data)
	return bw.Flush()
}
