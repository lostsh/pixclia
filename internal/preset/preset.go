// Package preset imports Adobe Camera Raw / Lightroom develop presets
// (.xmp, crs: namespace, and the older Lua-based .lrtemplate) into pixclia
// parameters. Every setting is either mapped, or reported as a warning;
// only preset metadata (name, UUID, support flags, ...) is skipped
// silently.
package preset

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/lostsh/pixclia/internal/render"
)

// Settings is the raw content of a preset: scalar fields as text, list
// fields (tone curves) as text items, and the attributes of the Look
// (profile) if any.
type Settings struct {
	Fields map[string]string
	Lists  map[string][]string
	Look   map[string]string
	Extra  []string // structures that cannot be mapped (local adjustments, ...)
}

func newSettings() *Settings {
	return &Settings{Fields: map[string]string{}, Lists: map[string][]string{}}
}

// Result is the converted preset.
type Result struct {
	Name     string
	Params   map[string]any // scalar values (float64) and "curves"
	Warnings []string
}

// JSON returns the params as JSON, one parameter per line, keys sorted.
func (r *Result) JSON() ([]byte, error) {
	var b strings.Builder
	b.WriteString("{")
	for i, k := range sortedKeys(r.Params) {
		v, err := json.Marshal(r.Params[k])
		if err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "\n  %q: %s", k, v)
	}
	b.WriteString("\n}")
	return []byte(b.String()), nil
}

var bands = []string{"Red", "Orange", "Yellow", "Green", "Aqua", "Blue", "Purple", "Magenta"}

// mapping is one direct field → parameter conversion: param = value*scale.
type mapping struct {
	field, param string
	scale        float64
}

// Mappings lists the direct conversions, in documentation order.
var Mappings = func() []mapping {
	m := []mapping{
		{"Exposure2012", "exposure", 1},
		{"Contrast2012", "contrast", 1},
		{"Highlights2012", "highlights", 1},
		{"Shadows2012", "shadows", 1},
		{"Whites2012", "whites", 1},
		{"Blacks2012", "blacks", 1},
		{"IncrementalTemperature", "temp", 1},
		{"IncrementalTint", "tint", 1},
		{"Vibrance", "vibrance", 1},
		{"Saturation", "saturation", 1},
		{"Clarity2012", "clarity", 1},
		{"Texture", "texture", 1},
		{"Dehaze", "dehaze", 1},
	}
	for _, b := range bands {
		lb := strings.ToLower(b)
		m = append(m,
			mapping{"HueAdjustment" + b, "hsl_" + lb + "_hue", 1},
			mapping{"SaturationAdjustment" + b, "hsl_" + lb + "_sat", 1},
			mapping{"LuminanceAdjustment" + b, "hsl_" + lb + "_lum", 1})
	}
	m = append(m,
		mapping{"SplitToningShadowHue", "grade_shadow_hue", 1},
		mapping{"SplitToningShadowSaturation", "grade_shadow_sat", 1},
		mapping{"ColorGradeShadowLum", "grade_shadow_lum", 1},
		mapping{"ColorGradeMidtoneHue", "grade_mid_hue", 1},
		mapping{"ColorGradeMidtoneSat", "grade_mid_sat", 1},
		mapping{"ColorGradeMidtoneLum", "grade_mid_lum", 1},
		mapping{"SplitToningHighlightHue", "grade_high_hue", 1},
		mapping{"SplitToningHighlightSaturation", "grade_high_sat", 1},
		mapping{"ColorGradeHighlightLum", "grade_high_lum", 1},
		mapping{"ColorGradeGlobalHue", "grade_global_hue", 1},
		mapping{"ColorGradeGlobalSat", "grade_global_sat", 1},
		mapping{"ColorGradeGlobalLum", "grade_global_lum", 1},
		mapping{"ColorGradeBlending", "grade_blend", 1},
		mapping{"SplitToningBalance", "grade_balance", 1},
		mapping{"PostCropVignetteAmount", "vigAmount", 1},
		mapping{"PostCropVignetteMidpoint", "vigMidpoint", 1},
		mapping{"PostCropVignetteFeather", "vigFeather", 1},
		mapping{"PostCropVignetteRoundness", "vigRoundness", 1},
		mapping{"GrainAmount", "grainAmount", 1},
		mapping{"GrainSize", "grainSize", 1},
		mapping{"GrainFrequency", "grainRoughness", 1},
		mapping{"Sharpness", "sharpAmount", 100.0 / 150},
		mapping{"SharpenRadius", "sharpRadius", 1},
		mapping{"SharpenEdgeMasking", "sharpMasking", 1},
		mapping{"LuminanceSmoothing", "nrLuma", 1},
		mapping{"ColorNoiseReduction", "nrColor", 1},
	)
	return m
}()

// aliases are alternative field names some presets use for a mapped
// field; the canonical name wins when both are present.
var aliases = map[string]string{
	"ColorGradeShadowHue":    "SplitToningShadowHue",
	"ColorGradeShadowSat":    "SplitToningShadowSaturation",
	"ColorGradeHighlightHue": "SplitToningHighlightHue",
	"ColorGradeHighlightSat": "SplitToningHighlightSaturation",
	"ColorGradeBalance":      "SplitToningBalance",
	"GrainRoughness":         "GrainFrequency",
}

// handled are fields consumed by special-case code below.
var handled = map[string]bool{
	"Temperature": true, "Tint": true, "WhiteBalance": true,
	"ConvertToGrayscale": true, "Treatment": true,
	"ToneCurvePV2012": true, "ToneCurvePV2012Red": true,
	"ToneCurvePV2012Green": true, "ToneCurvePV2012Blue": true,
	"ToneCurveName2012": true, "ToneCurveName": true,
}

// metadata fields describe the preset, not the edit; they are skipped
// without a warning.
var metadata = map[string]bool{
	"PresetType": true, "Cluster": true, "UUID": true, "SupportsAmount": true,
	"SupportsColor": true, "SupportsMonochrome": true, "SupportsHighDynamicRange": true,
	"SupportsNormalDynamicRange": true, "SupportsSceneReferred": true,
	"SupportsOutputReferred": true, "RequiresRenditionBehavior": true,
	"CameraModelRestriction": true, "Copyright": true, "ContactInfo": true,
	"Version": true, "ProcessVersion": true, "HasSettings": true, "Name": true,
	"ShortName": true, "SortName": true, "Group": true, "Description": true,
	"OverrideLookVignette": true, "HasCrop": true, "AlreadyApplied": true,
	"PresetAmount": true,
}

// defaults of unsupported fields whose neutral value is not 0, so that a
// neutral value is not reported as an active setting.
var defaults = map[string]float64{
	"ParametricShadowSplit": 25, "ParametricMidtoneSplit": 50, "ParametricHighlightSplit": 75,
	"ColorNoiseReductionDetail": 50, "ColorNoiseReductionSmoothness": 50,
	"LuminanceNoiseReductionDetail": 50, "SharpenDetail": 25,
	"DefringeGreenHueLo": 40, "DefringeGreenHueHi": 60, "DefringePurpleHueLo": 30,
	"DefringePurpleHueHi": 70, "DefringeGreenHue": 60, "DefringePurpleHue": 30,
	"PostCropVignetteStyle": 1, "Brightness": 50, "Contrast": 25, "Shadows": 5,
	"ToneMapStrength": 0, "CropRight": 1, "CropBottom": 1, "CropAngle": 0,
	"PerspectiveScale": 100, "AutoLateralCA": 0, "LensProfileEnable": 0,
	"VignetteMidpoint": 50, "LensManualDistortionAmount": 0,
}

var textDefaults = map[string]string{
	"LensProfileSetup": "LensDefaults", "CameraProfile": "Adobe Standard",
}

// whiteBalanceK gives the nominal colour temperature of Lightroom's
// white-balance presets.
var whiteBalanceK = map[string]float64{
	"Daylight": 5500, "Cloudy": 6500, "Shade": 7500, "Tungsten": 2850,
	"Fluorescent": 3800, "Flash": 5500,
}

func parseNum(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "+")
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func isTrue(s string) bool { return strings.EqualFold(strings.TrimSpace(s), "true") }

// isNeutral reports whether an unsupported field's value has no effect.
func isNeutral(k, v string) bool {
	if strings.HasPrefix(k, "Enable") { // Lightroom panel switches
		return isTrue(v)
	}
	if d, ok := textDefaults[k]; ok {
		return v == d
	}
	if n, ok := parseNum(v); ok {
		return n == defaults[k]
	}
	return v == "" || strings.EqualFold(v, "false")
}

// Convert maps preset settings to pixclia parameters.
func Convert(s *Settings) *Result {
	res := &Result{Params: map[string]any{}, Name: s.Fields["Name"]}
	warn := func(f string, a ...any) { res.Warnings = append(res.Warnings, fmt.Sprintf(f, a...)) }
	used := map[string]bool{}
	set := func(param string, v float64, from string) {
		lo, hi, def, ok := render.Range(param)
		if !ok {
			panic("preset: unknown param " + param)
		}
		if v < lo || v > hi {
			c := math.Min(math.Max(v, lo), hi)
			warn("%s=%g is outside pixclia's %s range [%g, %g]; clamped to %g", from, v, param, lo, hi, c)
			v = c
		}
		v = math.Round(v*1000) / 1000
		if v != def {
			res.Params[param] = v
		} else {
			delete(res.Params, param)
		}
	}
	fields := s.Fields
	for alias, canon := range aliases {
		if v, ok := fields[alias]; ok {
			used[alias] = true
			if _, has := fields[canon]; !has {
				fields[canon] = v
			}
		}
	}
	for _, m := range Mappings {
		v, ok := fields[m.field]
		if !ok {
			continue
		}
		used[m.field] = true
		n, okn := parseNum(v)
		if !okn {
			warn("%s=%q is not a number; ignored", m.field, v)
			continue
		}
		set(m.param, n*m.scale, m.field)
	}

	// Absolute white balance (raw files): pixclia only has relative
	// sliders. Approximate as a shift from 5500 K, 1 unit per mired.
	wb := fields["WhiteBalance"]
	k, hasK := parseNum(fields["Temperature"])
	if !hasK {
		k, hasK = whiteBalanceK[wb]
	}
	if hasK && k > 0 {
		t := 1e6/5500 - 1e6/k
		set("temp", t, "Temperature")
		warn("absolute white balance %s (%.0f K) approximated as temp=%.0f, assuming the photo was shot at 5500 K (pixclia has relative sliders only)", orDefault(wb, "Custom"), k, t)
	} else if wb != "" && wb != "As Shot" && wb != "Custom" && wb != "Auto" {
		warn("WhiteBalance=%q not supported", wb)
	} else if wb == "Auto" {
		warn("WhiteBalance=Auto not supported (no auto white balance)")
	}
	if tn, ok := parseNum(fields["Tint"]); ok && tn != 0 {
		set("tint", tn*100/150, "Tint")
		warn("absolute Tint=%g approximated as tint=%.0f (scaled from ±150 to ±100)", tn, tn*100/150)
	}
	// A zone hue has no effect without saturation; keep the output minimal.
	for _, z := range render.GradeZones {
		if _, ok := res.Params["grade_"+z+"_sat"]; !ok {
			delete(res.Params, "grade_"+z+"_hue")
		}
	}
	if fields["Sharpness"] == "40" || fields["Sharpness"] == "+40" || fields["ColorNoiseReduction"] == "25" || fields["ColorNoiseReduction"] == "+25" {
		warn("Sharpness=40 / ColorNoiseReduction=25 are Lightroom's raw-file defaults (capture sharpening and NR); they are mapped, remove sharpAmount/nrColor for JPEGs if not wanted")
	}
	if isTrue(fields["ConvertToGrayscale"]) || strings.HasPrefix(fields["Treatment"], "Black") {
		res.Params["bw"] = 1.0
	}

	// Tone curves: points are 0..255 code values.
	curves := map[string][][2]float64{}
	for field, key := range map[string]string{"ToneCurvePV2012": "rgb", "ToneCurvePV2012Red": "r",
		"ToneCurvePV2012Green": "g", "ToneCurvePV2012Blue": "b"} {
		items, ok := s.Lists[field]
		if !ok {
			continue
		}
		pts, err := curvePoints(items)
		if err != nil {
			warn("%s: %v; ignored", field, err)
			continue
		}
		identity := true
		for _, p := range pts {
			identity = identity && p[0] == p[1]
		}
		if !identity {
			curves[key] = pts
		}
	}
	if len(curves) > 0 {
		res.Params["curves"] = curves
	}

	// Anything else is reported.
	var neutral []string
	for _, k := range sortedKeys(fields) {
		if used[k] || handled[k] || metadata[k] {
			continue
		}
		v := fields[k]
		if strings.HasPrefix(k, "Parametric") && !isNeutral(k, v) {
			warn("unsupported: %s=%s (parametric tone curve; use point curves)", k, v)
		} else if isNeutral(k, v) {
			neutral = append(neutral, k)
		} else {
			warn("unsupported: %s=%s%s", k, v, family(k))
		}
	}
	for _, k := range sortedKeys(s.Lists) {
		if !handled[k] {
			warn("unsupported list field: %s (%d items)", k, len(s.Lists[k]))
		}
	}
	if s.Look != nil {
		name := s.Look["Name"]
		if s.Look["HasTable"] != "" {
			warn("profile/look %q contains an embedded Adobe RGB table (proprietary binary); not applied — export it as a .cube or HaldCLUT and use lut/hald", name)
		} else {
			warn("profile/look %q not applied (pixclia renders the JPEG's own colours; camera profiles are not supported)", name)
		}
	}
	for _, e := range s.Extra {
		warn("unsupported: %s", e)
	}
	if len(neutral) > 0 {
		warn("unsupported but at neutral value (no effect): %s", strings.Join(neutral, ", "))
	}
	return res
}

// family explains which Lightroom panel an unsupported field belongs to.
func family(k string) string {
	for _, f := range []struct{ prefix, what string }{
		{"RedHue", "camera calibration"}, {"RedSaturation", "camera calibration"},
		{"GreenHue", "camera calibration"}, {"GreenSaturation", "camera calibration"},
		{"BlueHue", "camera calibration"}, {"BlueSaturation", "camera calibration"},
		{"ShadowTint", "camera calibration"}, {"GrayMixer", "B&W colour mix"},
		{"Lens", "lens correction"}, {"Defringe", "lens correction"},
		{"AutoLateralCA", "lens correction"}, {"Vignette", "lens vignetting"},
		{"Perspective", "geometry"}, {"Crop", "geometry"}, {"Upright", "geometry"},
		{"SharpenDetail", "sharpening detail"}, {"PostCropVignette", "vignette style"},
		{"LuminanceNoiseReduction", "noise reduction detail"},
		{"ColorNoiseReduction", "noise reduction detail"},
		{"Auto", "auto settings"}, {"Enable", "panel switched off"},
	} {
		if strings.HasPrefix(k, f.prefix) {
			return " (" + f.what + ")"
		}
	}
	if d, ok := legacy[k]; ok {
		return " (" + d + ")"
	}
	return ""
}

var legacy = map[string]string{
	"Exposure": "process 2010 slider; use Exposure2012", "Brightness": "process 2010 slider",
	"Contrast": "process 2010 slider; use Contrast2012", "Shadows": "process 2010 slider",
	"FillLight": "process 2010 slider", "HighlightRecovery": "process 2010 slider",
	"Clarity": "process 2010 slider; use Clarity2012",
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// curvePoints parses "x, y" items (or a flat x, y, x, y list from an
// .lrtemplate) in 0..255 into 0..1 points.
func curvePoints(items []string) ([][2]float64, error) {
	var nums []float64
	for _, it := range items {
		for _, f := range strings.Split(it, ",") {
			v, ok := parseNum(f)
			if !ok {
				return nil, fmt.Errorf("bad number %q", f)
			}
			nums = append(nums, v)
		}
	}
	if len(nums)%2 != 0 || len(nums) < 4 {
		return nil, fmt.Errorf("need at least two x,y pairs, got %d numbers", len(nums))
	}
	pts := make([][2]float64, 0, len(nums)/2)
	for i := 0; i < len(nums); i += 2 {
		x, y := nums[i], nums[i+1]
		if x < 0 || x > 255 || y < 0 || y > 255 {
			return nil, fmt.Errorf("point (%g, %g) outside 0..255", x, y)
		}
		pts = append(pts, [2]float64{math.Round(x/255*1e5) / 1e5, math.Round(y/255*1e5) / 1e5})
	}
	return pts, nil
}
