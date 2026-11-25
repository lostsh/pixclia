package lut

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// LoadCube reads a .cube file.
func LoadCube(path string) (*LUT, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	l, err := ParseCube(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	l.Source = path
	return l, nil
}

// cubeError is a parse error with a line number.
func cubeError(line int, format string, a ...any) error {
	return fmt.Errorf("line %d: %s", line, fmt.Sprintf(format, a...))
}

// ParseCube parses the text of a cube file. It follows the Adobe Cube LUT
// Specification 1.0:
//
//   - keywords (TITLE, DOMAIN_MIN, DOMAIN_MAX, LUT_1D_SIZE, LUT_3D_SIZE)
//     come before the table data, each at most once;
//   - lines starting with '#' are comments, anywhere; blank lines are skipped;
//   - LUT_1D_SIZE is 2..65536, LUT_3D_SIZE is 2..256;
//   - DOMAIN_MIN must be below DOMAIN_MAX for every channel (default 0 / 1);
//   - 3D data is ordered with red changing fastest;
//   - exactly N (1D) or N³ (3D) data lines of three numbers.
//
// Accepted extensions, because common tools write them: CR or CRLF line
// ends, a trailing '#' comment after data, and the DaVinci Resolve form
// with both LUT_1D_SIZE and LUT_3D_SIZE (1D shaper data first, then the 3D
// data) with LUT_1D_INPUT_RANGE / LUT_3D_INPUT_RANGE lo hi. Anything else
// (an unknown keyword, a repeated keyword, a short or long table, a value
// that is not a finite number) is an error naming the line.
func ParseCube(data []byte) (*LUT, error) {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	data = bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 1<<20)

	l := &LUT{}
	seen := map[string]int{}
	size1, size3 := 0, 0
	dmin, dmax := [3]float64{0, 0, 0}, [3]float64{1, 1, 1}
	var r1, r3 [2]float64
	have1Range, have3Range := false, false
	var values []float32
	want := -1 // number of data lines expected, known after the header
	lineNo, dataLines, firstData := 0, 0, 0

	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if i := strings.IndexByte(line, '#'); i >= 0 && !strings.HasPrefix(line, "TITLE") { // trailing comment
			line = strings.TrimSpace(line[:i])
		}
		fields := strings.Fields(line)
		kw := fields[0]
		if c := kw[0]; c == '-' || c == '+' || c == '.' || (c >= '0' && c <= '9') {
			// Table data.
			if want < 0 {
				if size1 == 0 && size3 == 0 {
					return nil, cubeError(lineNo, "table data before LUT_1D_SIZE or LUT_3D_SIZE")
				}
				want = size1 + size3*size3*size3
				values = make([]float32, 0, 3*want)
				firstData = lineNo
			}
			if len(fields) != 3 {
				return nil, cubeError(lineNo, "want 3 numbers, got %d (%q)", len(fields), line)
			}
			if dataLines >= want {
				return nil, cubeError(lineNo, "too many table lines (want %d)", want)
			}
			for _, f := range fields {
				v, err := strconv.ParseFloat(f, 64)
				if err != nil || !finite(v) || v > 1e37 || v < -1e37 {
					return nil, cubeError(lineNo, "bad number %q", f)
				}
				values = append(values, float32(v))
			}
			dataLines++
			continue
		}
		if want >= 0 {
			return nil, cubeError(lineNo, "keyword %s after table data (line %d); keywords must come first", kw, firstData)
		}
		if seen[kw] > 0 {
			return nil, cubeError(lineNo, "keyword %s repeated (first on line %d)", kw, seen[kw])
		}
		seen[kw] = lineNo
		args := fields[1:]
		switch kw {
		case "TITLE":
			rest := strings.TrimSpace(line[len("TITLE"):])
			if len(rest) < 2 || rest[0] != '"' || rest[len(rest)-1] != '"' {
				return nil, cubeError(lineNo, "TITLE must be a quoted string")
			}
			l.Title = rest[1 : len(rest)-1]
		case "DOMAIN_MIN", "DOMAIN_MAX":
			v, err := nums(args, 3)
			if err != nil {
				return nil, cubeError(lineNo, "%s: %v", kw, err)
			}
			if kw == "DOMAIN_MIN" {
				copy(dmin[:], v)
			} else {
				copy(dmax[:], v)
			}
		case "LUT_1D_SIZE", "LUT_3D_SIZE":
			if len(args) != 1 {
				return nil, cubeError(lineNo, "%s needs one integer", kw)
			}
			n, err := strconv.Atoi(args[0])
			if err != nil {
				return nil, cubeError(lineNo, "%s: %q is not an integer", kw, args[0])
			}
			if kw == "LUT_1D_SIZE" {
				if n < 2 || n > 65536 {
					return nil, cubeError(lineNo, "LUT_1D_SIZE %d outside 2..65536", n)
				}
				size1 = n
			} else {
				if n < 2 || n > 256 {
					return nil, cubeError(lineNo, "LUT_3D_SIZE %d outside 2..256", n)
				}
				size3 = n
			}
		case "LUT_1D_INPUT_RANGE", "LUT_3D_INPUT_RANGE":
			v, err := nums(args, 2)
			if err != nil {
				return nil, cubeError(lineNo, "%s: %v", kw, err)
			}
			if v[0] >= v[1] {
				return nil, cubeError(lineNo, "%s: min %g not below max %g", kw, v[0], v[1])
			}
			if kw == "LUT_1D_INPUT_RANGE" {
				r1, have1Range = [2]float64{v[0], v[1]}, true
			} else {
				r3, have3Range = [2]float64{v[0], v[1]}, true
			}
		default:
			return nil, cubeError(lineNo, "unknown keyword %q (supported: TITLE, DOMAIN_MIN, DOMAIN_MAX, LUT_1D_SIZE, LUT_3D_SIZE, LUT_1D_INPUT_RANGE, LUT_3D_INPUT_RANGE)", kw)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if size1 == 0 && size3 == 0 {
		return nil, fmt.Errorf("no LUT_1D_SIZE or LUT_3D_SIZE keyword")
	}
	if want < 0 {
		want = size1 + size3*size3*size3
	}
	if dataLines != want {
		return nil, fmt.Errorf("table has %d lines, want %d", dataLines, want)
	}
	for c := 0; c < 3; c++ {
		if dmin[c] >= dmax[c] {
			return nil, fmt.Errorf("DOMAIN_MIN %g not below DOMAIN_MAX %g for channel %d", dmin[c], dmax[c], c)
		}
	}
	if (have1Range && size1 == 0) || (have3Range && size3 == 0) {
		return nil, fmt.Errorf("an INPUT_RANGE keyword is given without the matching LUT size")
	}
	if (have1Range || have3Range) && (seen["DOMAIN_MIN"] > 0 || seen["DOMAIN_MAX"] > 0) {
		return nil, fmt.Errorf("DOMAIN_MIN/MAX and LUT_*_INPUT_RANGE cannot be combined")
	}
	f3 := func(a [3]float64) [3]float32 { return [3]float32{float32(a[0]), float32(a[1]), float32(a[2])} }
	if size1 > 0 {
		t := &Table1D{N: size1, Min: f3(dmin), Max: f3(dmax), Data: values[:3*size1]}
		if have1Range {
			t.Min = [3]float32{float32(r1[0]), float32(r1[0]), float32(r1[0])}
			t.Max = [3]float32{float32(r1[1]), float32(r1[1]), float32(r1[1])}
		}
		l.T1 = t
	}
	if size3 > 0 {
		t := &Table3D{N: size3, Min: f3(dmin), Max: f3(dmax), Data: values[3*size1:]}
		if size1 > 0 { // Resolve shaper: the 3D stage reads the 1D output
			t.Min, t.Max = [3]float32{0, 0, 0}, [3]float32{1, 1, 1}
		}
		if have3Range {
			t.Min = [3]float32{float32(r3[0]), float32(r3[0]), float32(r3[0])}
			t.Max = [3]float32{float32(r3[1]), float32(r3[1]), float32(r3[1])}
		}
		l.T3 = t
	}
	return l, nil
}

func nums(args []string, n int) ([]float64, error) {
	if len(args) != n {
		return nil, fmt.Errorf("want %d numbers, got %d", n, len(args))
	}
	out := make([]float64, n)
	for i, a := range args {
		v, err := strconv.ParseFloat(a, 64)
		if err != nil || !finite(v) {
			return nil, fmt.Errorf("bad number %q", a)
		}
		out[i] = v
	}
	return out, nil
}

// WriteCube writes a 3D LUT (any 1D stage must have been folded in with
// Resample3D first) in the Cube format.
func (l *LUT) WriteCube(w io.Writer) error {
	if l.T3 == nil || l.T1 != nil {
		return fmt.Errorf("WriteCube needs a pure 3D LUT")
	}
	bw := bufio.NewWriterSize(w, 1<<20)
	t := l.T3
	if l.Title != "" {
		fmt.Fprintf(bw, "TITLE \"%s\"\n", strings.ReplaceAll(l.Title, "\"", "'"))
	}
	fmt.Fprintf(bw, "# written by pixclia\nLUT_3D_SIZE %d\n", t.N)
	if t.Min != [3]float32{} || t.Max != [3]float32{1, 1, 1} {
		fmt.Fprintf(bw, "DOMAIN_MIN %g %g %g\nDOMAIN_MAX %g %g %g\n", t.Min[0], t.Min[1], t.Min[2], t.Max[0], t.Max[1], t.Max[2])
	}
	for i := 0; i < len(t.Data); i += 3 {
		fmt.Fprintf(bw, "%.6f %.6f %.6f\n", t.Data[i], t.Data[i+1], t.Data[i+2])
	}
	return bw.Flush()
}
