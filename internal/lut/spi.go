package lut

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseSPI1D reads a Sony Pictures Imageworks .spi1d table, the 1D format
// of OpenColorIO:
//
//	Version 1
//	From <min> <max>      input domain, shared by the channels
//	Length <N>
//	Components <1|3>      1: one curve for all channels
//	{
//	  <N lines of Components numbers>
//	}
//
// Keywords may come in any order before the brace.
func ParseSPI1D(data []byte) (*LUT, error) {
	lines := textLines(data)
	lo, hi := float32(0), float32(1)
	n, comp := 0, 0
	open := -1
	for i, line := range lines {
		if line == "" || line[0] == '#' {
			continue
		}
		if strings.HasPrefix(line, "{") {
			open = i
			break
		}
		f := strings.Fields(line)
		switch f[0] {
		case "Version":
			if len(f) != 2 || f[1] != "1" {
				return nil, lineError(i+1, "unsupported spi1d version %q", strings.Join(f[1:], " "))
			}
		case "From":
			v, err := parseFloats(f[1:])
			if err != nil || len(v) != 2 || v[0] >= v[1] {
				return nil, lineError(i+1, "From needs min < max")
			}
			lo, hi = float32(v[0]), float32(v[1])
		case "Length":
			if len(f) != 2 {
				return nil, lineError(i+1, "Length needs one integer")
			}
			v, err := strconv.Atoi(f[1])
			if err != nil || v < 2 || v > 1<<24 {
				return nil, lineError(i+1, "bad Length %q", f[1])
			}
			n = v
		case "Components":
			if len(f) != 2 || (f[1] != "1" && f[1] != "3") {
				return nil, lineError(i+1, "Components must be 1 or 3")
			}
			comp = int(f[1][0] - '0')
		default:
			return nil, lineError(i+1, "unknown keyword %q", f[0])
		}
	}
	if open < 0 || n == 0 || comp == 0 {
		return nil, fmt.Errorf("spi1d needs Length, Components and a { } block")
	}
	t := &Table1D{N: n, Min: [3]float32{lo, lo, lo}, Max: [3]float32{hi, hi, hi}, Data: make([]float32, 0, 3*n)}
	rest := strings.TrimSpace(strings.TrimPrefix(lines[open], "{"))
	lines[open] = rest
	rows := 0
	for i := open; i < len(lines); i++ {
		line := lines[i]
		if line == "" || line[0] == '#' {
			continue
		}
		if strings.HasPrefix(line, "}") {
			if rows != n {
				return nil, lineError(i+1, "table has %d rows, Length says %d", rows, n)
			}
			return &LUT{T1: t}, nil
		}
		v, err := parseFloats(strings.Fields(line))
		if err != nil {
			return nil, lineError(i+1, "%v", err)
		}
		if len(v) != comp {
			return nil, lineError(i+1, "want %d numbers, got %d", comp, len(v))
		}
		if rows >= n {
			return nil, lineError(i+1, "more than Length=%d rows", n)
		}
		if comp == 1 {
			t.Data = append(t.Data, float32(v[0]), float32(v[0]), float32(v[0]))
		} else {
			t.Data = append(t.Data, float32(v[0]), float32(v[1]), float32(v[2]))
		}
		rows++
	}
	return nil, fmt.Errorf("missing closing '}'")
}

// ParseSPI3D reads a Sony Pictures Imageworks .spi3d table:
//
//	SPILUT 1.0
//	3 3                   input and output channel counts
//	<N> <N> <N>           lattice size per axis (must be equal)
//	<i> <j> <k> <r> <g> <b>   one line per lattice point, in any order
//
// The input domain is [0,1].
func ParseSPI3D(data []byte) (*LUT, error) {
	lines := textLines(data)
	var hdr [][]string
	i := 0
	for ; i < len(lines) && len(hdr) < 3; i++ {
		if lines[i] == "" || lines[i][0] == '#' {
			continue
		}
		hdr = append(hdr, strings.Fields(lines[i]))
	}
	if len(hdr) < 3 || hdr[0][0] != "SPILUT" {
		return nil, fmt.Errorf("not an spi3d file (want SPILUT 1.0)")
	}
	if strings.Join(hdr[1], " ") != "3 3" {
		return nil, fmt.Errorf("spi3d: only 3 inputs / 3 outputs are supported, got %q", strings.Join(hdr[1], " "))
	}
	if len(hdr[2]) != 3 || hdr[2][0] != hdr[2][1] || hdr[2][0] != hdr[2][2] {
		return nil, fmt.Errorf("spi3d: lattice size %q must be N N N", strings.Join(hdr[2], " "))
	}
	n, err := strconv.Atoi(hdr[2][0])
	if err != nil || n < 2 || n > 256 {
		return nil, fmt.Errorf("spi3d: bad lattice size %q", hdr[2][0])
	}
	t := &Table3D{N: n, Data: make([]float32, 3*n*n*n)}
	t.Min, t.Max = unit()
	seen := make([]bool, n*n*n)
	count := 0
	for ; i < len(lines); i++ {
		line := lines[i]
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 6 {
			return nil, lineError(i+1, "want i j k r g b, got %d fields", len(f))
		}
		var idx [3]int
		for c := 0; c < 3; c++ {
			v, err := strconv.Atoi(f[c])
			if err != nil || v < 0 || v >= n {
				return nil, lineError(i+1, "bad lattice index %q", f[c])
			}
			idx[c] = v
		}
		v, err := parseFloats(f[3:])
		if err != nil {
			return nil, lineError(i+1, "%v", err)
		}
		p := idx[0] + n*idx[1] + n*n*idx[2]
		if seen[p] {
			return nil, lineError(i+1, "lattice point %d %d %d repeated", idx[0], idx[1], idx[2])
		}
		seen[p] = true
		count++
		t.Data[3*p], t.Data[3*p+1], t.Data[3*p+2] = float32(v[0]), float32(v[1]), float32(v[2])
	}
	if count != n*n*n {
		return nil, fmt.Errorf("spi3d: %d of %d lattice points given", count, n*n*n)
	}
	return &LUT{T3: t}, nil
}

// ParseSPIMTX reads a Sony Pictures Imageworks .spimtx matrix: 12 numbers,
// three rows of "m0 m1 m2 offset". The offsets are in 16-bit code values
// (divided by 65535), as OpenColorIO defines them.
func ParseSPIMTX(data []byte) (*LUT, error) {
	var f []string
	for _, line := range textLines(data) {
		if line != "" && line[0] != '#' {
			f = append(f, strings.Fields(line)...)
		}
	}
	if len(f) != 12 {
		return nil, fmt.Errorf("spimtx: want 12 numbers, got %d", len(f))
	}
	v, err := parseFloats(f)
	if err != nil {
		return nil, err
	}
	m := &Matrix{}
	for r := 0; r < 3; r++ {
		for c := 0; c < 3; c++ {
			m.M[r][c] = float32(v[4*r+c])
		}
		m.Off[r] = float32(v[4*r+3] / 65535)
	}
	return &LUT{Pre: []Op{m}}, nil
}
