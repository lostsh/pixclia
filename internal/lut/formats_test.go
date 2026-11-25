package lut

import (
	"bufio"
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestOCIOGolden checks every reader against OpenColorIO 2.6 outputs
// stored in testdata/ocio_golden.tsv (see verify/ocio/ocio_ref.py). The
// test files are OpenColorIO's own samples (BSD-3) plus synthetic ones.
func TestOCIOGolden(t *testing.T) {
	f, err := os.Open("testdata/ocio_golden.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	luts := map[string]*LUT{}
	worst := map[string]float64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		p := strings.Split(line, "\t")
		name := p[0]
		l, ok := luts[name]
		if !ok {
			if l, err = LoadFile(filepath.Join("testdata", name)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			luts[name] = l
		}
		in, _ := ParseInterp(p[1])
		x, y := floats3(t, p[2]), floats3(t, p[3])
		r, g, b := l.Apply(x[0], x[1], x[2], in)
		for c, v := range [3]float32{r, g, b} {
			e := math.Abs(float64(v-y[c])) / math.Max(1, math.Abs(float64(y[c])))
			worst[name] = math.Max(worst[name], e)
			if e > 2e-5 {
				t.Errorf("%s %s %v: got %v %v %v, OCIO %v", name, p[1], x, r, g, b, y)
				break
			}
		}
	}
	if len(luts) < 20 {
		t.Fatalf("only %d LUTs in the golden file", len(luts))
	}
	for k, v := range worst {
		t.Logf("%-32s max rel error %.2g", k, v)
	}
}

func floats3(t *testing.T, s string) [3]float32 {
	t.Helper()
	var out [3]float32
	for i, f := range strings.Fields(s) {
		v, err := strconv.ParseFloat(f, 32)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = float32(v)
	}
	return out
}

func TestFormatsRejectBadInput(t *testing.T) {
	cases := []struct {
		name, text, want string
	}{
		{"x.3dl", "0 256 512 1023\n0 0 0\n", "rows"},
		{"x.3dl", "0 1023\n0 0 0\n1 1 1\n", "rows"},
		{"x.3dl", "0 1023\n" + strings.Repeat("0 0\n", 8), "want 3 numbers"},
		{"x.spi1d", "Version 1\nFrom 0 1\nLength 3\nComponents 1\n{\n0\n1\n}\n", "2 rows"},
		{"x.spi1d", "Version 1\nFrom 1 0\nLength 2\nComponents 1\n{\n0\n1\n}\n", "min < max"},
		{"x.spi3d", "SPILUT 1.0\n3 3\n2 2 2\n0 0 0 0 0 0\n", "1 of 8"},
		{"x.spi3d", "SPILUT 1.0\n3 3\n2 2 2\n0 0 0 0 0 0\n0 0 0 1 1 1\n", "repeated"},
		{"x.csp", "CSPLUTV100\n3D\n2\n1 0\n0 1\n2\n0 1\n0 1\n2\n0 1\n0 1\n2 2 2\n" + strings.Repeat("0 0 0\n", 8), "ascending"},
		{"x.csp", "CSPLUTV100\n2D\n", "1D or 3D"},
		{"x.clf", `<ProcessList><FixedFunction style="RedMod03Fwd"/><Matrix><Array dim="3 3">1 0 0 0 1 0 0 0 1</Array></Matrix></ProcessList>`, "unsupported operators: FixedFunction"},
		{"x.clf", `<ProcessList><Matrix><Array dim="3 3">1 0 0 0 1 0 0 0</Array></Matrix></ProcessList>`, "wants 9 values"},
		{"x.clf", `<ProcessList><LUT1D halfDomain="true"><Array dim="2 1">0 1</Array></LUT1D></ProcessList>`, "halfDomain"},
		{"x.cc", `<ColorCorrection id="a"><SOPNode><Slope>1 1</Slope></SOPNode></ColorCorrection>`, "three numbers"},
		{"x.cc", `<ColorCorrection id="a"></ColorCorrection>`, "neither"},
		{"x.look", `<look><LUT><size>"2"</size><data>"00"</data></LUT></look>`, "floats"},
	}
	dir := t.TempDir()
	for _, c := range cases {
		p := filepath.Join(dir, c.name)
		if err := os.WriteFile(p, []byte(c.text), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadFile(p)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %q: error %v, want it to mention %q", c.name, c.text, err, c.want)
		}
	}
}

// CDL by hand: ASC CDL v1.2 with clamping, from the spec's equations.
func TestCDLEquations(t *testing.T) {
	l, err := ParseCDL([]byte(`<ColorCorrectionCollection xmlns="urn:ASC:CDL:v1.01">
	  <ColorCorrection id="a"><SOPNode><Slope>2 1 1</Slope><Offset>0 0.1 0</Offset><Power>1 1 2</Power></SOPNode></ColorCorrection>
	  <ColorCorrection id="b"><SatNode><Saturation>0</Saturation></SatNode></ColorCorrection>
	</ColorCorrectionCollection>`), "")
	if err != nil {
		t.Fatal(err)
	}
	r, g, b := l.Apply(0.3, 0.3, 0.5, Tetrahedral)
	if !near(r, 0.6, 1e-6) || !near(g, 0.4, 1e-6) || !near(b, 0.25, 1e-6) {
		t.Errorf("SOP: %v %v %v", r, g, b)
	}
	if r, _, _ = l.Apply(0.7, 0, 0, Tetrahedral); r != 1 {
		t.Errorf("v1.2 clamp: r = %v, want 1", r)
	}
	l, err = ParseCDL([]byte(`<ColorCorrectionCollection><ColorCorrection id="a"><SatNode><Saturation>2</Saturation></SatNode></ColorCorrection>
	  <ColorCorrection id="b"><SatNode><Saturation>0</Saturation></SatNode></ColorCorrection></ColorCorrectionCollection>`), "b")
	if err != nil {
		t.Fatal(err)
	}
	r, g, b = l.Apply(1, 0, 0, Tetrahedral)
	if !near(r, 0.2126, 1e-6) || r != g || g != b {
		t.Errorf("sat 0 should give Rec.709 luma: %v %v %v", r, g, b)
	}
	if _, err := ParseCDL([]byte(`<ColorCorrection id="a"><SatNode><Saturation>1</Saturation></SatNode></ColorCorrection>`), "zz"); err == nil {
		t.Error("unknown id accepted")
	}
}

func TestSpecExamples(t *testing.T) {
	// cinespace "arbitrary" sample: every output is input + 0.1 at the
	// lattice corners.
	l, err := LoadFile("testdata/lut3d_arbitrary.csp")
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b := l.Apply(1, 0, 1, Tetrahedral); !near(r, 1.1, 1e-6) || !near(g, 0.1, 1e-6) || !near(b, 1.1, 1e-6) {
		t.Errorf("csp corner: %v %v %v", r, g, b)
	}
	// spimtx: 3×4 matrix, offsets in 16-bit units.
	l, err = ParseSPIMTX([]byte("2 0 0 65535\n0 1 0 0\n0 0 1 -32767.5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b := l.Apply(0.25, 0.5, 0.75, Tetrahedral); r != 1.5 || g != 0.5 || !near(b, 0.25, 1e-6) {
		t.Errorf("spimtx: %v %v %v", r, g, b)
	}
	// .3dl without a mesh line: N from the row count; blue fastest.
	var sb strings.Builder
	sb.WriteString("3DMESH\nMesh 1 12\n")
	for r := 0; r < 2; r++ {
		for g := 0; g < 2; g++ {
			for b := 0; b < 2; b++ {
				sb.WriteString(strconv.Itoa(b*4095) + " " + strconv.Itoa(g*4095) + " " + strconv.Itoa(r*4095) + "\n")
			}
		}
	}
	l, err = Parse3DL([]byte(sb.String()))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b := l.Apply(1, 0.5, 0, Tetrahedral); !near(r, 0, 1e-6) || !near(g, 0.5, 1e-6) || !near(b, 1, 1e-6) {
		t.Errorf("3dl swap: %v %v %v", r, g, b)
	}
	// CLF v2 IndexMap: input 0.25 sits on the last table entry.
	l, err = ParseCLF([]byte(`<ProcessList id="x"><LUT1D inBitDepth="32f" outBitDepth="32f">
	  <IndexMap dim="2">0@0 0.25@2</IndexMap><Array dim="3 1">0 0.5 0.9</Array></LUT1D></ProcessList>`))
	if err != nil {
		t.Fatal(err)
	}
	if r, _, _ := l.Apply(0.125, 0, 0, Tetrahedral); !near(r, 0.5, 1e-6) {
		t.Errorf("IndexMap: %v", r)
	}
}

func TestLoadDispatchAndSniff(t *testing.T) {
	dir := t.TempDir()
	clf, _ := os.ReadFile("testdata/range.clf")
	p := filepath.Join(dir, "no_extension")
	if err := os.WriteFile(p, clf, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := LoadFile(p)
	if err != nil || l.Format != "clf" {
		t.Fatalf("sniff: %v %v", l, err)
	}
	if _, err := LoadFile("testdata/cdl_test1.ccc#cc0003"); err != nil {
		t.Errorf("ccc#id: %v", err)
	}
	l1, err := Load("testdata/lut3d_17x17x17_10i_12i.clf", false)
	if err != nil {
		t.Fatal(err)
	}
	if !l1.Pure3D() {
		t.Error("a CLF holding one LUT3D should be simplified to a plain 3D table")
	}
	if l2, _ := Load("testdata/lut3d_17x17x17_10i_12i.clf", false); l2 != l1 {
		t.Error("Load does not cache")
	}
}

func TestExportCube(t *testing.T) {
	for _, name := range []string{"multiple_ops.clf", "synth_prelut.csp", "synth_1d.csp", "lut1d_1.spi1d", "discreet-3d-lut.3dl", "resolve_1d3d.cube", "cdl_test1.cc", "log_all_styles.clf"} {
		l, err := LoadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		exact, err := l.ExportCube(&buf, ExportOptions{Size3D: 65})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		back, err := ParseCube(buf.Bytes())
		if err != nil {
			t.Fatalf("%s: written cube does not parse: %v", name, err)
		}
		// Compare over the baked domain, away from the steepest parts.
		lo, hi := l.inputDomain()
		var maxErr float64
		for i := 0; i < 2000; i++ {
			var x [3]float32
			for c := range x {
				f := float32((i*(7+c*13))%997) / 996
				x[c] = lo[c] + f*(hi[c]-lo[c])
			}
			r1, g1, b1 := l.Apply(x[0], x[1], x[2], Tetrahedral)
			r2, g2, b2 := back.Apply(x[0], x[1], x[2], Tetrahedral)
			for _, d := range []float32{r1 - r2, g1 - g2, b1 - b2} {
				maxErr = math.Max(maxErr, math.Abs(float64(d)))
			}
		}
		t.Logf("%-24s exact=%v  max |baked - original| %.2g", name, exact, maxErr)
		tol := 0.01
		if name == "multiple_ops.clf" {
			tol = 0.04 // clamps and a mirrored cube between two tables: kinks a lattice cannot follow
		}
		if exact {
			tol = 1e-5
		}
		if maxErr > tol {
			t.Errorf("%s: baked cube differs by %g", name, maxErr)
		}
	}
}

func benchApply(b *testing.B, l *LUT, in Interp) {
	b.ReportAllocs()
	var s float32
	for i := 0; i < b.N; i++ {
		x := float32(i&1023) / 1023
		r, g, bl := l.Apply(x, 1-x, x*x, in)
		s += r + g + bl
	}
	_ = s
}

func BenchmarkApply3DTetrahedral(b *testing.B) {
	l, _ := LoadFile("testdata/lut3d_17x17x17_10i_12i.clf")
	benchApply(b, l, Tetrahedral)
}

func BenchmarkApply3DTrilinear(b *testing.B) {
	l, _ := LoadFile("testdata/lut3d_17x17x17_10i_12i.clf")
	benchApply(b, l, Trilinear)
}

func BenchmarkApplyCSPPrelut(b *testing.B) {
	l, _ := LoadFile("testdata/synth_prelut.csp")
	benchApply(b, l, Tetrahedral)
}

func BenchmarkApplyCLFChain(b *testing.B) {
	l, _ := LoadFile("testdata/multiple_ops.clf")
	benchApply(b, l, Tetrahedral)
}

func BenchmarkParse3DL33(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("3DMESH\nMesh 5 12\n")
	for i := 0; i < 33*33*33; i++ {
		sb.WriteString("100 2000 4095\n")
	}
	data := []byte(sb.String())
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		if _, err := Parse3DL(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseCLF17(b *testing.B) {
	data, _ := os.ReadFile("testdata/lut3d_17x17x17_10i_12i.clf")
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		if _, err := ParseCLF(data); err != nil {
			b.Fatal(err)
		}
	}
}
