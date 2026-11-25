package lut

import (
	"bufio"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAgainstOCIO compares every LUT reader with OpenColorIO, black box:
// verify/ocio/ocio_ref.py writes inputs and OCIO's outputs, this test
// applies pixclia to the same inputs. It runs only when PIXCLIA_OCIO_REF
// names that output directory (OCIO is not a dependency of pixclia).
func TestAgainstOCIO(t *testing.T) {
	dir := os.Getenv("PIXCLIA_OCIO_REF")
	if dir == "" {
		t.Skip("set PIXCLIA_OCIO_REF to the output of verify/ocio/ocio_ref.py")
	}
	f, err := os.Open(filepath.Join(dir, "manifest.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		id, interp, path := parts[0], parts[1], parts[2]
		data, err := os.ReadFile(filepath.Join(dir, id+".f32"))
		if err != nil {
			t.Fatal(err)
		}
		n := int(binary.LittleEndian.Uint32(data))
		vals := make([]float32, 6*n)
		for i := range vals {
			vals[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4+4*i:]))
		}
		l, err := LoadFile(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		in, _ := ParseInterp(interp)
		var maxErr, sumErr, maxRef float64
		for i := 0; i < n; i++ {
			x := vals[3*i : 3*i+3]
			y := vals[3*n+3*i : 3*n+3*i+3]
			r, g, b := l.Apply(x[0], x[1], x[2], in)
			for c, v := range [3]float32{r, g, b} {
				e := math.Abs(float64(v - y[c]))
				sumErr += e
				maxErr = math.Max(maxErr, e)
				maxRef = math.Max(maxRef, math.Abs(float64(y[c])))
			}
		}
		rel := maxErr / math.Max(maxRef, 1)
		t.Logf("%-40s %-11s %-6s mean %.2e  max %.2e  (max |out| %.3g)", filepath.Base(path), interp, l.Format, sumErr/float64(3*n), maxErr, maxRef)
		if rel > 2e-4 {
			t.Errorf("%s %s: max error %.3g vs OCIO", path, interp, maxErr)
		}
	}
}
