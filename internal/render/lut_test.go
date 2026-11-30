package render

import (
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lostsh/pixclia/internal/lut"
)

// allLevels is an 8-bit image where every channel takes every value.
func allLevels() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 256, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 256; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = uint8(x), uint8((x*7+y*13)%256), uint8((255-x+y*29)%256), 255
		}
	}
	return img
}

func writeCube(t *testing.T, n int, f func(r, g, b float64) (float64, float64, float64)) string {
	t.Helper()
	var sb strings.Builder
	fmt.Fprintf(&sb, "LUT_3D_SIZE %d\n", n)
	for b := 0; b < n; b++ {
		for g := 0; g < n; g++ {
			for r := 0; r < n; r++ {
				x, y, z := f(float64(r)/float64(n-1), float64(g)/float64(n-1), float64(b)/float64(n-1))
				fmt.Fprintf(&sb, "%.7f %.7f %.7f\n", x, y, z)
			}
		}
	}
	path := filepath.Join(t.TempDir(), "t.cube")
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func maxDiff(t *testing.T, a, b *image.RGBA) int {
	t.Helper()
	m := 0
	for i := range a.Pix {
		d := int(a.Pix[i]) - int(b.Pix[i])
		m = max(m, d, -d)
	}
	return m
}

func TestIdentityLUTsThroughPipeline(t *testing.T) {
	src := allLevels()
	cube := writeCube(t, 33, func(r, g, b float64) (float64, float64, float64) { return r, g, b })
	hald := filepath.Join(t.TempDir(), "id8.png")
	f, _ := os.Create(hald)
	png.Encode(f, lut.IdentityHald(8))
	f.Close()
	for _, set := range []string{
		"lut=" + cube, "lut=" + cube + ",lutInterp=trilinear",
		"hald=" + hald, "hald=" + hald + ",lutInterp=trilinear",
	} {
		out := renderWith(t, src, set)
		if d := maxDiff(t, src, out); d > 1 {
			t.Errorf("%s: identity LUT changed a value by %d levels", set, d)
		} else {
			t.Logf("%s: max difference %d", filepath.Base(set), d)
		}
	}
}

func TestLUTAmountAndOrder(t *testing.T) {
	src := allLevels()
	inv := writeCube(t, 2, func(r, g, b float64) (float64, float64, float64) { return 1 - r, 1 - g, 1 - b })
	full := renderWith(t, src, "lut="+inv)
	half := renderWith(t, src, "lut="+inv+",lutAmount=50")
	none := renderWith(t, src, "lut="+inv+",lutAmount=0")
	for i := 0; i < len(src.Pix); i += 4 {
		for c := 0; c < 3; c++ {
			v := int(src.Pix[i+c])
			if d := int(full.Pix[i+c]) - (255 - v); d > 1 || d < -1 {
				t.Fatalf("invert: %d -> %d", v, full.Pix[i+c])
			}
			if d := int(half.Pix[i+c]) - 128; d > 1 || d < -1 {
				t.Fatalf("lutAmount=50 of invert should be mid-grey, got %d", half.Pix[i+c])
			}
			if d := int(none.Pix[i+c]) - v; d > 1 || d < -1 {
				t.Fatalf("lutAmount=0 changed %d -> %d", v, none.Pix[i+c])
			}
		}
	}
	// The LUT runs after the curves: a curve that lifts black to 0.2
	// followed by the inverting LUT gives 0.8 at black (the other order
	// would give 1.0 -> 1.0).
	p := NewParams()
	path, _ := json.Marshal(inv) // escapes the backslashes of Windows paths
	if err := p.SetJSON([]byte(`{"lut": ` + string(path) + `, "curves": {"rgb": [[0, 0.2], [1, 1]]}}`)); err != nil {
		t.Fatal(err)
	}
	black := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i := 3; i < len(black.Pix); i += 4 {
		black.Pix[i] = 255
	}
	out, err := Render(toLinear(black), p)
	if err != nil {
		t.Fatal(err)
	}
	if v := out.Pix[0]; v < 203 || v > 205 {
		t.Errorf("curve then LUT: black -> %d, want 204", v)
	}
}

func TestLUTParamErrors(t *testing.T) {
	cube := writeCube(t, 2, func(r, g, b float64) (float64, float64, float64) { return r, g, b })
	for set, want := range map[string]string{
		"lut=/no/such.cube":             "no such file|cannot find",
		"hald=/no/such.png":             "no such file|cannot find",
		"lutInterp=cubic":               "tetrahedral or trilinear",
		"lut=" + cube + ",hald=" + cube: "cannot be used together",
		"lutAmount=150":                 "out of range",
		"hald=" + cube:                  "not a PNG",
	} {
		p := NewParams()
		err := p.SetString(set)
		// Alternatives separated by "|" cover OS-specific wording.
		if err == nil || !slices.ContainsFunc(strings.Split(want, "|"), func(w string) bool {
			return strings.Contains(err.Error(), w)
		}) {
			t.Errorf("%s: got %v, want %q", set, err, want)
		}
	}
	p := NewParams()
	if err := p.SetJSON([]byte(`{"lut": 3}`)); err == nil {
		t.Error("numeric lut accepted")
	}
}
