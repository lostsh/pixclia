package preset

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lostsh/rawroom/internal/lut"
	"github.com/lostsh/rawroom/internal/render"
)

// imp imports a preset through Import and checks the renderer accepts the
// generated parameters as they are.
func imp(t *testing.T, path string) *Result {
	t.Helper()
	res, err := Import(path)
	if err != nil {
		t.Fatal(err)
	}
	js, err := res.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if err := render.NewParams().SetJSON(js); err != nil {
		t.Fatalf("generated params rejected: %v\n%s", err, js)
	}
	return res
}

func wantWarnings(t *testing.T, res *Result, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !hasWarning(res, s) {
			t.Errorf("no warning containing %q; warnings:\n%s", s, strings.Join(res.Warnings, "\n"))
		}
	}
}

func TestImportDispatch(t *testing.T) {
	res := imp(t, "testdata/peva3_classic_chrome.xmp")
	if res.Name != "Fujifilm Classic Chrome" {
		t.Errorf("xmp via Import: name %q", res.Name)
	}
	if _, err := Import("testdata/SOURCES.txt"); err == nil {
		t.Error("unknown extension accepted")
	}
}

func TestPP3(t *testing.T) {
	res := imp(t, "testdata/synthetic.pp3")
	want(t, res, map[string]float64{
		"exposure": 0.5, "contrast": 20, "saturation": -15, "temp": 27.972,
		"vibrance": 30, "highlights": -40, "shadows": 25, "vigAmount": -50,
		"vigFeather": 60, "sharpRadius": 0.8, "sharpAmount": 50, "nrLuma": 20,
		"nrColor": 30, "clarity": 30, "hsl_green_sat": 50, "hsl_yellow_sat": 25,
		"hsl_aqua_sat": 25,
	})
	for _, k := range []string{"vigRoundness", "hsl_red_sat", "lutAmount", "hald", "dehaze", "bw"} {
		if v, ok := res.Params[k]; ok {
			t.Errorf("%s = %v, want unset", k, v)
		}
	}
	c := res.Params["curves"].(map[string][][2]float64)
	if !reflect.DeepEqual(c["rgb"], [][2]float64{{0, 0}, {0.25, 0.2}, {0.75, 0.8}, {1, 1}}) {
		t.Errorf("rgb curve %v", c["rgb"])
	}
	wantWarnings(t, res,
		"Exposure/Brightness=10",
		"[Exposure] HighlightCompr=40",
		"Vibrance/Saturated=10",
		"Missing Film.png\" not found",
		"[Gradient] Degree=30, Strength=0.6",
		"[Dehaze] (disabled)",
		"raw development / colour management sections ignored (rawroom develops raws itself and works in sRGB): RAW Bayer, Color Management",
		"absolute white balance Custom (6500 K)",
	)
	for _, w := range res.Warnings {
		if strings.Contains(w, "General") || strings.Contains(w, "Version") || strings.Contains(w, "Channel Mixer] Red") {
			t.Errorf("metadata or neutral value reported: %s", w)
		}
	}
}

// A film simulation CLUT next to the profile is used as hald, with its
// strength; two curves are composed.
func TestPP3FilmSimAndCurves(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "film.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := lut.WriteHaldPNG(f, 2); err != nil {
		t.Fatal(err)
	}
	f.Close()
	pp3 := "[Exposure]\nCurve=1;0;0;1;1;\nCurve2=1;0;0;0.5;0.25;1;1;\nCurveMode2=Standard\n" +
		"[Film Simulation]\nEnabled=true\nClutFilename=film.png\nStrength=70\n" +
		"[Black & White]\nEnabled=true\n"
	path := filepath.Join(dir, "x.pp3")
	if err := os.WriteFile(path, []byte(pp3), 0o644); err != nil {
		t.Fatal(err)
	}
	res := imp(t, path)
	if res.Params["hald"] != filepath.Join(dir, "film.png") {
		t.Errorf("hald = %v", res.Params["hald"])
	}
	want(t, res, map[string]float64{"lutAmount": 70, "bw": 1})
	rgb := res.Params["curves"].(map[string][][2]float64)["rgb"]
	if len(rgb) != 17 || rgb[8] != [2]float64{0.5, 0.25} {
		t.Errorf("composed curve %v", rgb)
	}
}

func TestPP3Errors(t *testing.T) {
	for _, s := range []string{"no sections", "[A\nx=1", "x=1\n[A]"} {
		if _, err := ConvertPP3([]byte(s), "."); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
	res, err := ConvertPP3([]byte("[Exposure]\nCurve=2;0.25;0.5;0.75;10;0;0;0;\n"), ".")
	if err != nil {
		t.Fatal(err)
	}
	wantWarnings(t, res, "parametric curve")
}

func TestCOStyle(t *testing.T) {
	res := imp(t, "testdata/synthetic.costyle")
	if res.Name != "Synthetic Warm" {
		t.Errorf("name %q", res.Name)
	}
	want(t, res, map[string]float64{
		"exposure": 0.3, "contrast": 12, "saturation": -10, "highlights": -30,
		"shadows": 20, "clarity": 15,
		"grade_shadow_hue": 220, "grade_shadow_sat": 30,
		"grade_high_hue": 36, "grade_high_sat": 40,
	})
	for _, k := range []string{"texture", "grade_mid_sat", "grade_mid_hue"} {
		if v, ok := res.Params[k]; ok {
			t.Errorf("%s = %v, want unset", k, v)
		}
	}
	c := res.Params["curves"].(map[string][][2]float64)
	if !reflect.DeepEqual(c["b"], [][2]float64{{0, 0.05}, {1, 1}}) {
		t.Errorf("blue curve %v", c["b"])
	}
	// Levels 10..245 then the gradation curve: x=0 is below the black
	// point, x=1 above the white point, and the middle is unchanged
	// (levels are symmetric, the curve passes 0.5 -> 0.5 by symmetry).
	rgb := c["rgb"]
	if len(rgb) != 17 || rgb[0] != [2]float64{0, 0} || rgb[16] != [2]float64{1, 1} || rgb[8][1] != 0.5 {
		t.Errorf("rgb curve %v", rgb)
	}
	wantWarnings(t, res, "unsupported: Brightness=5", "unsupported: FilmGrainAmount=20",
		"levels folded", "neutral value or disabled (no effect): Rotation")
	for _, w := range res.Warnings {
		if strings.Contains(w, "UUID") || strings.Contains(w, "ColorBalanceMidtone") {
			t.Errorf("metadata or neutral value reported: %s", w)
		}
	}
}

func TestCOStyleErrors(t *testing.T) {
	for _, s := range []string{"<x/>", "not xml <"} {
		if _, err := ConvertCOStyle([]byte(s)); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
	res, err := ConvertCOStyle([]byte(`<SL><E K="GradationCurve" V="0,0;2,1"/><LDS/></SL>`))
	if err != nil {
		t.Fatal(err)
	}
	wantWarnings(t, res, "outside 0..1", "<LDS> (layers")
}

func TestDTStyle(t *testing.T) {
	res := imp(t, "testdata/synthetic.dtstyle")
	if res.Name != "synthetic look" {
		t.Errorf("name %q", res.Name)
	}
	want(t, res, map[string]float64{
		"exposure": 0.7, "contrast": 20, "saturation": -30, "sharpRadius": 2,
		"sharpAmount": 50, "grainAmount": 25,
	})
	if _, ok := res.Params["vibrance"]; ok {
		t.Error("disabled velvia mapped")
	}
	wantWarnings(t, res,
		"exposure black level correction 0.01",
		"colisa brightness 0.1",
		"darktable module filmicrgb (enabled)",
		"exposure (1) version 7: 4-byte parameters not decoded",
		"velvia (disabled)",
	)
}

func TestDTStyleErrors(t *testing.T) {
	for _, s := range []string{"<x/>", "<darktable_style/>",
		"<darktable_style><style><plugin><operation>exposure</operation><op_params>zz</op_params></plugin></style></darktable_style>"} {
		if _, err := ConvertDTStyle([]byte(s)); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}
