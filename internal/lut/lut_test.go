package lut

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cubeText writes a 3D cube of size n for f, red fastest.
func cubeText(n int, f func(r, g, b float64) (float64, float64, float64)) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "TITLE \"test\"\n# comment\nLUT_3D_SIZE %d\n\n", n)
	for b := 0; b < n; b++ {
		for g := 0; g < n; g++ {
			for r := 0; r < n; r++ {
				x, y, z := f(float64(r)/float64(n-1), float64(g)/float64(n-1), float64(b)/float64(n-1))
				fmt.Fprintf(&sb, "%.7f %.7f %.7f\n", x, y, z)
			}
		}
	}
	return sb.String()
}

func mustParse(t *testing.T, s string) *LUT {
	t.Helper()
	l, err := ParseCube([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func near(a, b, tol float32) bool { return float32(math.Abs(float64(a-b))) <= tol }

func TestIdentityCubeEvery8BitValue(t *testing.T) {
	for _, n := range []int{2, 17, 33, 65} {
		l := mustParse(t, cubeText(n, func(r, g, b float64) (float64, float64, float64) { return r, g, b }))
		for _, in := range []Interp{Tetrahedral, Trilinear} {
			for v := 0; v < 256; v++ {
				x := float32(v) / 255
				// Every level on each channel, with the others varied.
				r, g, b := l.Apply(x, float32(255-v)/255, float32((v*7)%256)/255, in)
				if q := int(r*255 + 0.5); q != v || !near(g, float32(255-v)/255, 1e-6) || !near(b, float32((v*7)%256)/255, 1e-6) {
					t.Fatalf("n=%d %v: identity broke at %d: %g %g %g", n, in, v, r, g, b)
				}
			}
		}
	}
}

func TestIdentityHald(t *testing.T) {
	for _, level := range []int{2, 4, 8} {
		l, err := FromHaldImage(IdentityHald(level))
		if err != nil {
			t.Fatal(err)
		}
		if l.T3.N != level*level {
			t.Fatalf("level %d: N=%d", level, l.T3.N)
		}
		for v := 0; v < 256; v++ {
			x := float32(v) / 255
			for _, in := range []Interp{Tetrahedral, Trilinear} {
				r, g, b := l.Apply(x, 1-x, x, in)
				if !near(r, x, 1e-4) || !near(g, 1-x, 1e-4) || !near(b, x, 1e-4) {
					t.Fatalf("level %d %v: %d -> %g %g %g", level, in, v, r, g, b)
				}
			}
		}
	}
}

func TestHaldPNGRoundTripAndOrder(t *testing.T) {
	// A level-2 hald (4x4x4 lattice, 8x8 image) where every pixel is
	// distinct: pixel i must be lattice point r + 4g + 16b.
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for i := 0; i < 64; i++ {
		img.SetNRGBA(i%8, i/8, color.NRGBA{uint8(i), uint8(2 * i), uint8(3 * i), 255})
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	path := filepath.Join(t.TempDir(), "h.png")
	os.WriteFile(path, buf.Bytes(), 0o644)
	l, err := LoadHald(path)
	if err != nil {
		t.Fatal(err)
	}
	// Lattice point r=1, g=2, b=3 -> index 1 + 8 + 48 = 57.
	r, g, b := l.Apply(1.0/3, 2.0/3, 1, Tetrahedral)
	if !near(r, 57.0/255, 1e-5) || !near(g, 114.0/255, 1e-5) || !near(b, 171.0/255, 1e-5) {
		t.Fatalf("hald order: got %g %g %g", r*255, g*255, b*255)
	}
	for _, bad := range []image.Rectangle{image.Rect(0, 0, 8, 9), image.Rect(0, 0, 10, 10)} {
		var bb bytes.Buffer
		png.Encode(&bb, image.NewNRGBA(bad))
		os.WriteFile(path, bb.Bytes(), 0o644)
		if _, err := LoadHald(path); err == nil {
			t.Errorf("%v accepted as a HaldCLUT", bad)
		}
	}
}

func TestChannelSwap(t *testing.T) {
	// out = (b, r, g): linear, so exact with any size and either method.
	for _, n := range []int{2, 5} {
		l := mustParse(t, cubeText(n, func(r, g, b float64) (float64, float64, float64) { return b, r, g }))
		for _, in := range []Interp{Tetrahedral, Trilinear} {
			r, g, b := l.Apply(0.2, 0.55, 0.9, in)
			if !near(r, 0.9, 1e-6) || !near(g, 0.2, 1e-6) || !near(b, 0.55, 1e-6) {
				t.Fatalf("n=%d %v: swap gave %g %g %g", n, in, r, g, b)
			}
		}
	}
}

func TestGamma1D(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("LUT_1D_SIZE 4096\n")
	for i := 0; i < 4096; i++ {
		v := math.Pow(float64(i)/4095, 1/2.2)
		fmt.Fprintf(&sb, "%.8f %.8f %.8f\n", v, v, v)
	}
	l := mustParse(t, sb.String())
	if l.T1 == nil || l.T3 != nil {
		t.Fatal("not parsed as 1D")
	}
	for _, x := range []float32{0, 0.01, 0.18, 0.5, 0.73, 1} {
		r, _, _ := l.Apply(x, x, x, Tetrahedral)
		if want := float32(math.Pow(float64(x), 1/2.2)); !near(r, want, 2e-3) {
			t.Errorf("gamma(%g) = %g, want %g", x, r, want)
		}
	}
}

func TestSpecSamples(t *testing.T) {
	// Annex A.3: per-channel domains 0..1, 0..2, 0..3; the middle sample
	// maps each channel's mid-domain value to itself.
	l, err := LoadCube("testdata/Demo.cube")
	if err != nil {
		t.Fatal(err)
	}
	r, g, b := l.Apply(0.5, 1, 1.5, Tetrahedral)
	if !near(r, 0.5, 1e-6) || !near(g, 1, 1e-6) || !near(b, 1.5, 1e-6) {
		t.Errorf("Demo.cube: %g %g %g", r, g, b)
	}
	if r, g, b := l.Apply(1, 2, 9, Tetrahedral); r != 1 || g != 1 || b != 1 { // top samples, clamped
		t.Errorf("Demo.cube top: %g %g %g", r, g, b)
	}
	r, g, b = l.Apply(0.25, 0.5, 0.75, Tetrahedral)
	if !near(r, 0.25, 1e-6) || !near(g, 0.5, 1e-6) || !near(b, 0.75, 1e-6) {
		t.Errorf("Demo.cube: %g %g %g", r, g, b)
	}
	// Annex A.4: {r, (3g + b)/4, b}, red changing fastest.
	l, err = LoadCube("testdata/Three_Dimensional_Table.cube")
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []Interp{Tetrahedral, Trilinear} {
		r, g, b = l.Apply(0.3, 0.6, 0.2, in)
		if !near(r, 0.3, 1e-6) || !near(g, (3*0.6+0.2)/4, 1e-6) || !near(b, 0.2, 1e-6) {
			t.Errorf("A.4 %v: %g %g %g", in, r, g, b)
		}
	}
	// colour-science sRGB EOTF table over DOMAIN -0.1..1.5 / -0.15..2 / -0.2..3:
	// the far corner holds eotf(1.5), eotf(2), eotf(3).
	l, err = LoadCube("testdata/eotf_sRGB_3D.cube")
	if err != nil {
		t.Fatal(err)
	}
	eotf := func(v float64) float32 { return float32(math.Pow((v+0.055)/1.055, 2.4)) }
	r, g, b = l.Apply(1.5, 2, 3, Tetrahedral)
	if !near(r, eotf(1.5), 1e-4) || !near(g, eotf(2), 1e-4) || !near(b, eotf(3), 1e-4) {
		t.Errorf("eotf corner: %g %g %g", r, g, b)
	}
	// OCIO Resolve 1D shaper + 3D, and OCIO DOMAIN samples, must parse.
	for _, f := range []string{"resolve_1d3d.cube", "iridas_3d.cube", "iridas_1d.cube", "Colour_Correct.cube", "ACES_Proxy_10_to_ACES.cube"} {
		l, err := LoadCube("testdata/" + f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if f == "resolve_1d3d.cube" && (l.T1 == nil || l.T3 == nil || l.T1.Min[0] != -1 || l.T1.Max[0] != 3 || l.T3.Max[0] != 4) {
			t.Errorf("resolve_1d3d: shaper/3D ranges not read: %+v %+v", l.T1, l.T3)
		}
	}
	// OCIO iridas_3d: DOMAIN 0..2, 1..2, 0..1, output 2*corner; middle maps to 1.
	l, _ = LoadCube("testdata/iridas_3d.cube")
	r, g, b = l.Apply(1, 1.5, 0.5, Trilinear)
	if !near(r, 1, 1e-6) || !near(g, 1, 1e-6) || !near(b, 1, 1e-6) {
		t.Errorf("iridas_3d: %g %g %g", r, g, b)
	}
}

func TestParserEdgeCases(t *testing.T) {
	ok := []string{
		"LUT_3D_SIZE 2\r\n0 0 0\r\n1 0 0\r\n0 1 0\r\n1 1 0\r\n0 0 1\r\n1 0 1\r\n0 1 1\r\n1 1 1\r\n", // CRLF
		"# c\n\nTITLE \"a # b\"\nDOMAIN_MIN 0 0 0\nDOMAIN_MAX 1 1 1\nLUT_3D_SIZE 2\n0 0 0\n1 0 0 # trailing\n# mid\n0 1 0\n1 1 0\n0 0 1\n1 0 1\n0 1 1\n1 1 1",
		"LUT_1D_SIZE 2\n  0 0 0  \n\t1e0 1E0 +1.0\n",
	}
	for i, s := range ok {
		l, err := ParseCube([]byte(s))
		if err != nil {
			t.Errorf("ok[%d]: %v", i, err)
			continue
		}
		if i == 1 && l.Title != "a # b" {
			t.Errorf("title %q", l.Title)
		}
	}
	bad := map[string]string{
		"LUT_3D_SIZE 1\n0 0 0\n":                                            "outside 2..256",
		"LUT_3D_SIZE 257\n":                                                 "outside 2..256",
		"LUT_1D_SIZE 65537\n":                                               "outside 2..65536",
		"LUT_1D_SIZE 3\n0 0 0\n1 1 1\n":                                     "has 2 lines, want 3",
		"LUT_1D_SIZE 2\n0 0 0\n1 1 1\n1 1 1\n":                              "too many",
		"LUT_1D_SIZE 2\n0 0 0\nTITLE \"x\"\n1 1 1\n":                        "after table data",
		"LUT_1D_SIZE 2\nLUT_1D_SIZE 2\n0 0 0\n1 1 1\n":                      "repeated",
		"FOO 1\nLUT_1D_SIZE 2\n0 0 0\n1 1 1\n":                              "unknown keyword",
		"LUT_1D_SIZE 2\n0 0 x\n1 1 1\n":                                     "bad number",
		"LUT_1D_SIZE 2\n0 0\n1 1 1\n":                                       "want 3 numbers",
		"LUT_1D_SIZE 2\n0 0 nan\n1 1 1\n":                                   "bad number",
		"DOMAIN_MIN 0 1 0\nDOMAIN_MAX 1 1 1\nLUT_1D_SIZE 2\n0 0 0\n1 1 1\n": "not below",
		"DOMAIN_MIN 0 0\nLUT_1D_SIZE 2\n0 0 0\n1 1 1\n":                     "want 3 numbers",
		"0 0 0\n": "before LUT_1D_SIZE",
		"TITLE no quotes\nLUT_1D_SIZE 2\n0 0 0\n1 1 1\n": "quoted",
		"# nothing\n":       "no LUT_1D_SIZE",
		"LUT_3D_SIZE two\n": "not an integer",
	}
	for s, want := range bad {
		_, err := ParseCube([]byte(s))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want error containing %q", s, err, want)
		}
	}
	if _, err := ParseCube([]byte("LUT_1D_SIZE 2\n0 0 0\nTITLE \"x\"\n")); err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Errorf("error should name the line: %v", err)
	}
}

func TestTetrahedralTrilinearAgreeOnSmoothLUT(t *testing.T) {
	f := func(r, g, b float64) (float64, float64, float64) {
		return 0.4*r + 0.5*r*r + 0.1*g, 0.5 + 0.5*math.Sin(2*g+b-1), r*b*0.5 + g*0.5
	}
	l := mustParse(t, cubeText(33, f))
	var maxD, maxE float64
	for i := 0; i < 20000; i++ {
		r, g, b := float32(i%97)/96, float32(i%89)/88, float32(i%83)/82
		a1, a2, a3 := l.Apply(r, g, b, Tetrahedral)
		b1, b2, b3 := l.Apply(r, g, b, Trilinear)
		w1, w2, w3 := f(float64(r), float64(g), float64(b))
		for _, d := range []float64{float64(a1 - b1), float64(a2 - b2), float64(a3 - b3)} {
			maxD = math.Max(maxD, math.Abs(d))
		}
		for _, d := range []float64{float64(a1) - w1, float64(a2) - w2, float64(a3) - w3} {
			maxE = math.Max(maxE, math.Abs(d))
		}
	}
	t.Logf("33^3 smooth LUT: |tetra-trilinear| max %.5f, |tetra-exact| max %.5f", maxD, maxE)
	if maxD > 0.5/255 || maxE > 0.5/255 {
		t.Errorf("tetra vs trilinear max %.5f, tetra vs exact max %.5f (want < 1/510)", maxD, maxE)
	}
}

func TestGreyAxisUsesDiagonalOnly(t *testing.T) {
	// For r=g=b tetrahedral interpolation reads only the two diagonal
	// corners, so off-diagonal entries must not matter.
	l := mustParse(t, cubeText(3, func(r, g, b float64) (float64, float64, float64) {
		if r == g && g == b {
			return r * r, r * r, r * r
		}
		return 1, 0, 1
	}))
	r, g, b := l.Apply(0.25, 0.25, 0.25, Tetrahedral)
	if !near(r, 0.125, 1e-6) || r != g || g != b {
		t.Errorf("grey axis: %g %g %g", r, g, b)
	}
}

func TestResampleAndWriteCube(t *testing.T) {
	l := mustParse(t, cubeText(9, func(r, g, b float64) (float64, float64, float64) { return g, b, r }))
	var buf bytes.Buffer
	if err := l.Resample3D(5, Tetrahedral).WriteCube(&buf); err != nil {
		t.Fatal(err)
	}
	l2 := mustParse(t, buf.String())
	r, g, b := l2.Apply(0.1, 0.2, 0.3, Tetrahedral)
	if !near(r, 0.2, 1e-5) || !near(g, 0.3, 1e-5) || !near(b, 0.1, 1e-5) {
		t.Errorf("round trip: %g %g %g", r, g, b)
	}
}
