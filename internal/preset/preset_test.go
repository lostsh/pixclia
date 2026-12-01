package preset

import (
	"os"
	"strings"
	"testing"

	"github.com/lostsh/rawroom/internal/render"
)

func load(t *testing.T, path string) *Result {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s *Settings
	if strings.HasSuffix(path, ".lrtemplate") {
		s, err = ParseLRTemplate(data)
	} else {
		s, err = ParseXMP(data)
	}
	if err != nil {
		t.Fatal(err)
	}
	res := Convert(s)
	js, err := res.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if err := render.NewParams().SetJSON(js); err != nil {
		t.Fatalf("generated params rejected: %v\n%s", err, js)
	}
	return res
}

func want(t *testing.T, res *Result, kv map[string]float64) {
	t.Helper()
	for k, v := range kv {
		got, ok := res.Params[k].(float64)
		if !ok || got != v {
			t.Errorf("%s = %v, want %v", k, res.Params[k], v)
		}
	}
}

func hasWarning(res *Result, sub string) bool {
	for _, w := range res.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

// Attribute-form preset (peva3, MIT): basic, HSL, colour grading with the
// ColorGrade*Hue/Sat spelling, grain, sharpening.
func TestClassicChrome(t *testing.T) {
	res := load(t, "testdata/peva3_classic_chrome.xmp")
	if res.Name != "Fujifilm Classic Chrome" {
		t.Errorf("name %q", res.Name)
	}
	want(t, res, map[string]float64{
		"blacks": -22, "contrast": 22, "highlights": -50, "shadows": -22,
		"saturation": -7.5, "vibrance": -2.5,
		"hsl_orange_hue": 2.5, "hsl_green_hue": -20, "hsl_blue_sat": -26, "hsl_magenta_lum": -15,
		"grade_high_hue": 50, "grade_high_sat": 4.5, "grade_shadow_hue": 212, "grade_shadow_sat": 8,
		"grade_balance": -5, "grainAmount": 22.5, "sharpAmount": 6.667,
	})
	for _, k := range []string{"exposure", "clarity", "dehaze", "whites", "grade_mid_hue", "grainSize", "curves"} {
		if _, ok := res.Params[k]; ok {
			t.Errorf("%s should be omitted (neutral)", k)
		}
	}
	if !hasWarning(res, `"Adobe Color" not applied`) {
		t.Errorf("profile not reported: %v", res.Warnings)
	}
}

// Element-form preset (Adobe XMP Core 5.6 layout): tone curve as rdf:Seq,
// calibration fields that must be reported.
func TestPortraOpenFilmStocks(t *testing.T) {
	res := load(t, "testdata/peva3_portra400_openfilmstocks.xmp")
	want(t, res, map[string]float64{"contrast": 75, "vibrance": -5, "hsl_green_sat": -40, "hsl_orange_lum": 30})
	c, ok := res.Params["curves"].(map[string][][2]float64)
	if !ok || len(c["rgb"]) != 6 || c["rgb"][1] != [2]float64{0.07059, 0.02353} {
		t.Errorf("tone curve: %v", res.Params["curves"])
	}
	if _, ok := c["r"]; ok {
		t.Error("identity red curve should be omitted")
	}
	for _, w := range []string{"RedHue=+15 (camera calibration)", "BlueSaturation=+10"} {
		if !hasWarning(res, w) {
			t.Errorf("missing warning %q in %v", w, res.Warnings)
		}
	}
}

func TestTriXBlackAndWhite(t *testing.T) {
	res := load(t, "testdata/peva3_trix400.xmp")
	want(t, res, map[string]float64{"bw": 1, "grainAmount": 55, "grainSize": 35, "grainRoughness": 65})
	if !hasWarning(res, "GrayMixerRed=+30 (B&W colour mix)") {
		t.Errorf("gray mixer not reported: %v", res.Warnings)
	}
}

// Lightroom 10+ layout (clebert, MIT): SplitToning* plus ColorGrade*Lum,
// texture, clarity, AutoTone (unsupported).
func TestClebertExample(t *testing.T) {
	res := load(t, "testdata/clebert_example.xmp")
	want(t, res, map[string]float64{"texture": 30, "clarity": 20, "grade_high_lum": -5, "nrColor": 25})
	if !hasWarning(res, "AutoTone=True") || !hasWarning(res, "LensProfileEnable=1") {
		t.Errorf("unsupported fields not reported: %v", res.Warnings)
	}
	if !hasWarning(res, "ParametricShadows") { // neutral summary
		t.Errorf("neutral fields not listed: %v", res.Warnings)
	}
}

func TestSyntheticXMPEdgeCases(t *testing.T) {
	x := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
 <rdf:Description xmlns:crs="http://ns.adobe.com/camera-raw-settings/1.0/" crs:Exposure2012="+7.00"
   crs:WhiteBalance="Custom" crs:Temperature="6500" crs:Tint="+15" crs:ConvertToGrayscale="True"
   crs:ParametricShadows="-20" crs:Sharpness="150">
  <crs:Saturation>-30</crs:Saturation>
  <crs:ToneCurvePV2012Blue><rdf:Seq><rdf:li>0, 20</rdf:li><rdf:li>255, 240</rdf:li></rdf:Seq></crs:ToneCurvePV2012Blue>
  <crs:Look><rdf:Description crs:Name="Creative X"><crs:Parameters><rdf:Description crs:Version="1" crs:RGBTable="ABC"/></crs:Parameters></rdf:Description></crs:Look>
  <crs:MaskGroupBasedCorrections><rdf:Seq><rdf:li><rdf:Description crs:What="Correction"/></rdf:li></rdf:Seq></crs:MaskGroupBasedCorrections>
 </rdf:Description></rdf:RDF></x:xmpmeta>`
	s, err := ParseXMP([]byte(x))
	if err != nil {
		t.Fatal(err)
	}
	res := Convert(s)
	want(t, res, map[string]float64{"exposure": 5, "saturation": -30, "bw": 1, "tint": 10, "sharpAmount": 100})
	if tmp, _ := res.Params["temp"].(float64); tmp < 27 || tmp > 29 { // 1e6/5500 - 1e6/6500 = 28 mired
		t.Errorf("temp from 6500 K = %v", res.Params["temp"])
	}
	c := res.Params["curves"].(map[string][][2]float64)
	if c["b"][0] != [2]float64{0, 0.07843} {
		t.Errorf("blue curve %v", c["b"])
	}
	for _, w := range []string{"Exposure2012=7 is outside", "5500 K", "ParametricShadows=-20", "embedded Adobe RGB table", "MaskGroupBasedCorrections"} {
		if !hasWarning(res, w) {
			t.Errorf("missing warning %q in %q", w, res.Warnings)
		}
	}
	if _, err := ParseXMP([]byte(`<x:xmpmeta xmlns:x="adobe:ns:meta/"/>`)); err == nil {
		t.Error("XMP without crs settings accepted")
	}
	if _, err := ParseXMP([]byte(`<a><b></a>`)); err == nil {
		t.Error("malformed XML accepted")
	}
}

func TestLRTemplate(t *testing.T) {
	src := `s = {
	id = "X",
	title = "Test \"quoted\"",
	type = "Develop",
	value = {
		settings = {
			-- a comment
			Exposure2012 = -0.7,
			Highlights2012 = -87,
			ConvertToGrayscale = false,
			HueAdjustmentRed = 12,
			SplitToningShadowHue = 61, SplitToningShadowSaturation = 20;
			ToneCurvePV2012 = { 0, 0, 68, 54, 190, 213, 255, 255, },
			ToneCurvePV2012Red = { 0, 40, 255, 234 },
			GrayMixerRed = -8,
			Look = { Name = "Adobe Standard", Amount = 1, },
		},
		uuid = "Y",
	},
	version = 0,
}`
	s, err := ParseLRTemplate([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	res := Convert(s)
	if res.Name != `Test "quoted"` {
		t.Errorf("title %q", res.Name)
	}
	want(t, res, map[string]float64{"exposure": -0.7, "highlights": -87, "hsl_red_hue": 12, "grade_shadow_hue": 61, "grade_shadow_sat": 20})
	if _, ok := res.Params["bw"]; ok {
		t.Error("bw set from false")
	}
	c := res.Params["curves"].(map[string][][2]float64)
	if len(c["rgb"]) != 4 || c["r"][1] != [2]float64{1, 0.91765} {
		t.Errorf("curves %v", c)
	}
	if !hasWarning(res, "GrayMixerRed=-8") || !hasWarning(res, `"Adobe Standard"`) {
		t.Errorf("warnings %v", res.Warnings)
	}
	for _, bad := range []string{`s = { value = { settings = { A = os.exit() } } }`, `s = { value = { settings = { A = 1 `, `s = { title = "x" }`} {
		if _, err := ParseLRTemplate([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
