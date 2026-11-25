package lut

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// textLines splits a text LUT into trimmed lines with CR, LF or CRLF line
// ends, keeping 1-based line numbers for error messages.
func textLines(data []byte) []string {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	data = bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
	lines := strings.Split(string(data), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	return lines
}

// isNumber reports whether s starts like a number.
func isNumber(s string) bool {
	if s == "" {
		return false
	}
	c := s[0]
	return c == '-' || c == '+' || c == '.' || (c >= '0' && c <= '9')
}

// parseFloats parses every field as a finite number.
func parseFloats(fields []string) ([]float64, error) {
	out := make([]float64, len(fields))
	for i, f := range fields {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil || !finite(v) || math.Abs(v) > 1e37 {
			return nil, fmt.Errorf("bad number %q", f)
		}
		out[i] = v
	}
	return out, nil
}

// lineError is a parse error with a line number.
func lineError(line int, format string, a ...any) error {
	return fmt.Errorf("line %d: %s", line, fmt.Sprintf(format, a...))
}

// tokens is a whitespace token reader over a whole file, for formats whose
// layout is defined by counts rather than by lines (cinespace, spi1d).
type tokens struct {
	f    []string
	line []int
	i    int
}

func newTokens(lines []string, first int) *tokens {
	t := &tokens{}
	for n := first; n < len(lines); n++ {
		for _, f := range strings.Fields(lines[n]) {
			t.f = append(t.f, f)
			t.line = append(t.line, n+1)
		}
	}
	return t
}

func (t *tokens) more() bool { return t.i < len(t.f) }

func (t *tokens) lineNo() int {
	if t.i < len(t.line) {
		return t.line[t.i]
	}
	if len(t.line) > 0 {
		return t.line[len(t.line)-1]
	}
	return 0
}

func (t *tokens) float() (float64, error) {
	if !t.more() {
		return 0, fmt.Errorf("unexpected end of file")
	}
	v, err := strconv.ParseFloat(t.f[t.i], 64)
	if err != nil || !finite(v) || math.Abs(v) > 1e37 {
		return 0, lineError(t.lineNo(), "bad number %q", t.f[t.i])
	}
	t.i++
	return v, nil
}

func (t *tokens) int(lo, hi int, what string) (int, error) {
	if !t.more() {
		return 0, fmt.Errorf("unexpected end of file, want %s", what)
	}
	n, err := strconv.Atoi(t.f[t.i])
	if err != nil {
		return 0, lineError(t.lineNo(), "%s: %q is not an integer", what, t.f[t.i])
	}
	if n < lo || n > hi {
		return 0, lineError(t.lineNo(), "%s %d outside %d..%d", what, n, lo, hi)
	}
	t.i++
	return n, nil
}

func (t *tokens) floats(n int) ([]float32, error) {
	out := make([]float32, n)
	for i := range out {
		v, err := t.float()
		if err != nil {
			return nil, err
		}
		out[i] = float32(v)
	}
	return out, nil
}

// reorderBlueFastest converts table data with blue changing fastest (3dl,
// CLF) to the red-fastest order of Table3D.
func reorderBlueFastest(src []float32, n int) []float32 {
	dst := make([]float32, len(src))
	i := 0
	for r := 0; r < n; r++ {
		for g := 0; g < n; g++ {
			for b := 0; b < n; b++ {
				j := 3 * (r + n*g + n*n*b)
				dst[j], dst[j+1], dst[j+2] = src[i], src[i+1], src[i+2]
				i += 3
			}
		}
	}
	return dst
}

// unit returns the [0,1] domain bounds.
func unit() ([3]float32, [3]float32) { return [3]float32{}, [3]float32{1, 1, 1} }
