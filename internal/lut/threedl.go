package lut

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Parse3DL reads an Autodesk .3dl 3D LUT (Lustre, Flame/Smoke, and the
// Nuke variant). The format has no formal specification; this follows
// the layout Autodesk documents for Lustre/Flame and that OpenColorIO
// reads:
//
//   - optional keyword lines (3DMESH, "Mesh <inBits-ish> <outBits>",
//     LUT8, gamma ...) and '#' comments, which are ignored;
//   - an optional mesh line of N integers: the input code value of each
//     lattice point (e.g. 0 64 128 ... 1023 for 17 points over 10-bit
//     input). Its last value gives the input bit depth. When the points
//     are not evenly spaced over that range they become a shaper (the
//     common power-of-two step ending at the maximum code counts as even);
//   - N³ lines of three integers with blue changing fastest (red
//     slowest), the opposite of a cube file.
//
// Output values are integers at a bit depth the file does not state
// reliably ("Mesh 5 12" files exist with 16-bit data), so it is inferred
// from the largest value: 10, 12, 14 or 16 bits, the smallest that holds
// it (OpenColorIO does the same). Without a mesh line, N is the cube root
// of the number of rows.
func Parse3DL(data []byte) (*LUT, error) {
	lines := textLines(data)
	var mesh []float64
	var vals []float32
	rows, first := 0, 0
	maxV := 0.0
	for i, line := range lines {
		if line == "" || line[0] == '#' {
			continue
		}
		fields := strings.Fields(line)
		if _, err := strconv.ParseFloat(fields[0], 64); err != nil {
			continue // 3DMESH, Mesh, LUT8, gamma: informative only
		}
		v, err := parseFloats(fields)
		if err != nil {
			return nil, lineError(i+1, "%v", err)
		}
		if mesh == nil && rows == 0 && len(v) != 3 {
			mesh = v
			continue
		}
		if len(v) != 3 {
			return nil, lineError(i+1, "want 3 numbers, got %d", len(v))
		}
		if rows == 0 {
			first = i + 1
		}
		for _, x := range v {
			if x < 0 {
				return nil, lineError(i+1, "negative value %g in an integer table", x)
			}
			maxV = math.Max(maxV, x)
			vals = append(vals, float32(x))
		}
		rows++
	}
	if rows == 0 {
		return nil, fmt.Errorf("no table data")
	}
	n := len(mesh)
	if n == 0 {
		n = int(math.Round(math.Cbrt(float64(rows))))
	}
	if n < 2 || n > 256 {
		return nil, fmt.Errorf("mesh size %d outside 2..256", n)
	}
	if rows != n*n*n {
		return nil, fmt.Errorf("table has %d rows from line %d, want %d (%d³)", rows, first, n*n*n, n)
	}
	outMax := float32(bitDepthMax(maxV))
	for i := range vals {
		vals[i] /= outMax
	}
	t := &Table3D{N: n, Data: reorderBlueFastest(vals, n)}
	t.Min, t.Max = unit()
	l := &LUT{T3: t}
	if mesh != nil {
		inMax := bitDepthMax(mesh[n-1])
		x := make([]float32, n)
		y := make([]float32, n)
		uniform := true
		for i, m := range mesh {
			x[i] = float32(m / inMax)
			y[i] = float32(i) / float32(n-1)
			if i > 0 && !(m > mesh[i-1]) {
				return nil, fmt.Errorf("mesh line is not ascending at entry %d (%g)", i, m)
			}
			uniform = uniform && math.Abs(m/inMax-float64(i)/float64(n-1)) < 1e-6
		}
		// The usual Lustre/Flame mesh is a power-of-two step with the last
		// point pulled down to the maximum code (0 64 ... 960 1023). It
		// means an evenly spaced lattice over the whole input range, which
		// is how OpenColorIO reads it (an exact shaper differs by up to
		// 0.5 % there).
		step := mesh[1] - mesh[0]
		even := mesh[0] == 0
		for i := 1; i < n-1 && even; i++ {
			even = mesh[i] == float64(i)*step
		}
		if last := float64(n-1) * step; even && (mesh[n-1] == last || mesh[n-1] == last-1) {
			uniform = true
		}
		if !uniform {
			l.Pre = []Op{NewShaper([3][]float32{x, x, x}, [3][]float32{y, y, y})}
		}
	}
	return l, nil
}

// bitDepthMax returns the largest code value of the smallest of the usual
// integer bit depths (10, 12, 14, 16) holding v, or 2^k-1 above that.
func bitDepthMax(v float64) float64 {
	for _, bits := range []int{10, 12, 14, 16} {
		if m := float64(int(1)<<bits - 1); v <= m {
			return m
		}
	}
	return math.Exp2(math.Ceil(math.Log2(v+1))) - 1
}
