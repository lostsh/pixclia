package lut

import (
	"fmt"
	"strings"
)

// ParseCSP reads a Rising Sun Research cinespace .csp LUT:
//
//	CSPLUTV100
//	3D                         (or 1D)
//	BEGIN METADATA             optional free text block
//	...
//	END METADATA
//	<n>                        pre-LUT for red: n points,
//	<n input values>           ascending input values,
//	<n output values>          and where they land in [0,1]
//	... the same for green and blue
//	<N> <N> <N>                3D: lattice size, then N³ rows, red fastest
//	<n>                        1D: table size, then n rows of r g b over [0,1]
//
// The pre-LUTs are how cinespace files cover scene-linear or log input
// ranges with a [0,1] table; they become a cubic Shaper stage (see
// Shaper.SetCubic). Layout is
// count-driven, so lines are read as a token stream.
func ParseCSP(data []byte) (*LUT, error) {
	lines := textLines(data)
	k := 0
	next := func() string {
		for k < len(lines) && lines[k] == "" {
			k++
		}
		if k >= len(lines) {
			return ""
		}
		k++
		return lines[k-1]
	}
	if !strings.HasPrefix(next(), "CSPLUTV100") {
		return nil, fmt.Errorf("not a cinespace file (want CSPLUTV100 on the first line)")
	}
	kind := next()
	if kind != "1D" && kind != "3D" {
		return nil, lineError(k, "want 1D or 3D, got %q", kind)
	}
	l := &LUT{}
	// Optional metadata block.
	save := k
	if strings.HasPrefix(next(), "BEGIN METADATA") {
		for {
			line := next()
			if line == "" && k >= len(lines) {
				return nil, fmt.Errorf("BEGIN METADATA without END METADATA")
			}
			if strings.HasPrefix(line, "END METADATA") {
				break
			}
			if l.Title == "" && line != "" {
				l.Title = line
			}
		}
	} else {
		k = save
	}
	tk := newTokens(lines, k)
	var x, y [3][]float32
	identity := true
	for c := 0; c < 3; c++ {
		n, err := tk.int(2, 1<<20, "pre-LUT size")
		if err != nil {
			return nil, err
		}
		if x[c], err = tk.floats(n); err != nil {
			return nil, err
		}
		if y[c], err = tk.floats(n); err != nil {
			return nil, err
		}
		identity = identity && n == 2 && x[c][0] == 0 && x[c][1] == 1 && y[c][0] == 0 && y[c][1] == 1
	}
	if !identity {
		s := NewShaper(x, y)
		if s == nil {
			return nil, fmt.Errorf("pre-LUT input values must be strictly ascending")
		}
		s.SetCubic()
		l.Pre = []Op{s}
	}
	if kind == "3D" {
		var sz [3]int
		for c := range sz {
			v, err := tk.int(2, 256, "3D size")
			if err != nil {
				return nil, err
			}
			sz[c] = v
		}
		if sz[0] != sz[1] || sz[0] != sz[2] {
			return nil, fmt.Errorf("3D size %v: only cubic lattices are supported", sz)
		}
		n := sz[0]
		d, err := tk.floats(3 * n * n * n)
		if err != nil {
			return nil, fmt.Errorf("3D table: %w", err)
		}
		l.T3 = &Table3D{N: n, Data: d}
		l.T3.Min, l.T3.Max = unit()
	} else {
		n, err := tk.int(2, 1<<20, "1D size")
		if err != nil {
			return nil, err
		}
		d, err := tk.floats(3 * n)
		if err != nil {
			return nil, fmt.Errorf("1D table: %w", err)
		}
		l.T1 = &Table1D{N: n, Data: d}
		l.T1.Min, l.T1.Max = unit()
	}
	if tk.more() {
		return nil, lineError(tk.lineNo(), "unexpected data after the table")
	}
	return l, nil
}
