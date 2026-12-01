package render

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lostsh/rawroom/internal/lut"
)

// slider describes one scalar parameter: default value and allowed range.
type slider struct{ def, lo, hi float64 }

// HSLBands lists the eight hue bands with their centre hue in degrees.
var HSLBands = []struct {
	Name   string
	Centre float32
}{
	{"red", 0}, {"orange", 30}, {"yellow", 60}, {"green", 120},
	{"aqua", 180}, {"blue", 240}, {"purple", 270}, {"magenta", 300},
}

// GradeZones lists the colour-grading zones.
var GradeZones = []string{"shadow", "mid", "high", "global"}

var sliders = func() map[string]slider {
	s := map[string]slider{
		"exposure": {0, -5, 5}, "contrast": {0, -100, 100},
		"highlights": {0, -100, 100}, "shadows": {0, -100, 100},
		"whites": {0, -100, 100}, "blacks": {0, -100, 100},
		"temp": {0, -100, 100}, "tint": {0, -100, 100},
		"vibrance": {0, -100, 100}, "saturation": {0, -100, 100},
		"grade_blend": {50, 0, 100}, "grade_balance": {0, -100, 100},
		"bw":        {0, 0, 1},
		"vigAmount": {0, -100, 100}, "vigMidpoint": {50, 0, 100},
		"vigFeather": {50, 0, 100}, "vigRoundness": {0, -100, 100},
		"nrColor": {0, 0, 100}, "nrLuma": {0, 0, 100},
		"sharpAmount": {0, 0, 100}, "sharpRadius": {1, 0.5, 3}, "sharpMasking": {0, 0, 100},
		"texture": {0, -100, 100}, "clarity": {0, -100, 100}, "dehaze": {0, -100, 100},
		"grainAmount": {0, 0, 100}, "grainSize": {25, 0, 100}, "grainRoughness": {50, 0, 100},
		"lutAmount": {100, 0, 100},
	}
	for _, b := range HSLBands {
		for _, k := range []string{"hue", "sat", "lum"} {
			s["hsl_"+b.Name+"_"+k] = slider{0, -100, 100}
		}
	}
	for _, z := range GradeZones {
		s["grade_"+z+"_hue"] = slider{0, 0, 360}
		s["grade_"+z+"_sat"] = slider{0, 0, 100}
		s["grade_"+z+"_lum"] = slider{0, -100, 100}
	}
	return s
}()

// Curves holds tone-curve control points (x, y in 0..1). An empty list
// means identity.
type Curves struct {
	RGB, R, G, B [][2]float64
}

// StringParams lists the parameters that take a text value.
var StringParams = []string{"lut", "hald", "lutInterp"}

// Params is a complete, validated set of edit parameters.
type Params struct {
	values map[string]float64
	Curves Curves

	// LUT is the parsed .cube file (Lut) or HaldCLUT (Hald), nil if none.
	Lut, Hald string
	LUT       *lut.LUT
	LutInterp lut.Interp
}

// NewParams returns parameters with every slider at its default.
func NewParams() *Params {
	p := &Params{values: make(map[string]float64, len(sliders))}
	for k, s := range sliders {
		p.values[k] = s.def
	}
	return p
}

// Names returns all scalar parameter names, sorted.
func Names() []string {
	names := make([]string, 0, len(sliders))
	for k := range sliders {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// SetText validates and stores a text parameter (lut, hald, lutInterp).
// lut and hald files are read here, so a bad file fails before any image
// is processed.
func (p *Params) SetText(name, v string) error {
	switch name {
	case "lutInterp":
		in, err := lut.ParseInterp(v)
		if err != nil {
			return err
		}
		p.LutInterp = in
		return nil
	case "lut", "hald":
		if v == "" {
			return fmt.Errorf("parameter %s: empty path", name)
		}
		if (name == "lut" && p.Hald != "") || (name == "hald" && p.Lut != "") {
			return fmt.Errorf("lut and hald cannot be used together")
		}
		l, err := lut.Load(v, name == "hald")
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if name == "lut" {
			p.Lut = v
		} else {
			p.Hald = v
		}
		p.LUT = l
		return nil
	}
	return fmt.Errorf("unknown parameter %q", name)
}

func isText(name string) bool { return slices.Contains(StringParams, name) }

// Get returns the value of a scalar parameter (0 for unknown names).
func (p *Params) Get(name string) float64 { return p.values[name] }

// Set validates and stores a scalar parameter.
func (p *Params) Set(name string, v float64) error {
	s, ok := sliders[name]
	if !ok {
		return fmt.Errorf("unknown parameter %q", name)
	}
	if v < s.lo || v > s.hi {
		return fmt.Errorf("parameter %s=%g out of range [%g, %g]", name, v, s.lo, s.hi)
	}
	p.values[name] = v
	return nil
}

// SetString parses "name=value" pairs separated by commas.
func (p *Params) SetString(list string) error {
	for _, kv := range strings.Split(list, ",") {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("bad --set entry %q (want name=value)", kv)
		}
		if k := strings.TrimSpace(k); isText(k) {
			if err := p.SetText(k, strings.TrimSpace(v)); err != nil {
				return err
			}
			continue
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return fmt.Errorf("bad value for %s: %v", k, err)
		}
		if err := p.Set(strings.TrimSpace(k), f); err != nil {
			return err
		}
	}
	return nil
}

// SetJSON applies a JSON object of parameters ({"exposure": 0.5, "curves": {...}}).
func (p *Params) SetJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("params: %w", err)
	}
	for k, v := range raw {
		if k == "curves" {
			if err := p.setCurves(v); err != nil {
				return err
			}
			continue
		}
		if isText(k) {
			var str string
			if err := json.Unmarshal(v, &str); err != nil {
				return fmt.Errorf("parameter %s: not a string", k)
			}
			if err := p.SetText(k, str); err != nil {
				return err
			}
			continue
		}
		var f float64
		if err := json.Unmarshal(v, &f); err != nil {
			var b bool // allow "bw": true
			if json.Unmarshal(v, &b) != nil {
				return fmt.Errorf("parameter %s: not a number", k)
			}
			if b {
				f = 1
			}
		}
		if err := p.Set(k, f); err != nil {
			return err
		}
	}
	return nil
}

func (p *Params) setCurves(data []byte) error {
	var c map[string][][2]float64
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("curves: %w", err)
	}
	for k, pts := range c {
		for _, pt := range pts {
			if pt[0] < 0 || pt[0] > 1 || pt[1] < 0 || pt[1] > 1 {
				return fmt.Errorf("curves.%s: point %v outside 0..1", k, pt)
			}
		}
		switch k {
		case "rgb":
			p.Curves.RGB = pts
		case "r":
			p.Curves.R = pts
		case "g":
			p.Curves.G = pts
		case "b":
			p.Curves.B = pts
		default:
			return fmt.Errorf("unknown curve %q (want rgb, r, g, b)", k)
		}
	}
	return nil
}

// Range returns the allowed range and default of a scalar parameter.
func Range(name string) (lo, hi, def float64, ok bool) {
	s, ok := sliders[name]
	return s.lo, s.hi, s.def, ok
}

// ParamInfo describes one parameter for machine consumers (the JSON
// Schema printed by `rawroom schema`, the MCP list_params tool and agent
// documentation). It is derived from the same registry that validates
// values, so it cannot drift from what Set accepts.
type ParamInfo struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"` // "number", "string", "curves"
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
	Default any      `json:"default,omitempty"`
	Unit    string   `json:"unit,omitempty"`
	Group   string   `json:"group"`
	Doc     string   `json:"doc"`
}

// paramDocs gives the unit, group and one-line meaning of each base
// parameter. HSL and grading parameters are described by pattern in
// Describe.
var paramDocs = map[string][3]string{
	"exposure":       {"EV", "light", "brightness in stops, linear light, soft highlight shoulder; +1 doubles mid-grey"},
	"contrast":       {"", "light", "S-curve around mid-grey (negative flattens)"},
	"highlights":     {"", "light", "regional: negative recovers bright areas, positive brightens them"},
	"shadows":        {"", "light", "regional: positive opens dark areas, negative deepens them"},
	"whites":         {"", "light", "white point: positive brightens the top end (can clip)"},
	"blacks":         {"", "light", "black point: positive lifts (fades), negative crushes"},
	"temp":           {"", "colour", "relative white balance: negative cooler (bluer), positive warmer (yellower)"},
	"tint":           {"", "colour", "relative tint: negative greener, positive more magenta"},
	"vibrance":       {"", "colour", "saturation boost weighted toward muted colours (skin-safe)"},
	"saturation":     {"", "colour", "uniform saturation; -100 is greyscale"},
	"grade_blend":    {"", "grade", "overlap of the shadow/mid/highlight grading zones"},
	"grade_balance":  {"", "grade", "moves the shadow/highlight split"},
	"bw":             {"", "colour", "1 converts to black and white (Rec.709 luminance)"},
	"vigAmount":      {"", "effects", "post-crop vignette: negative darkens the corners"},
	"vigMidpoint":    {"", "effects", "where the vignette fall-off starts"},
	"vigFeather":     {"", "effects", "width of the vignette fall-off"},
	"vigRoundness":   {"", "effects", "0 follows the frame, +100 circle, -100 rounded rectangle"},
	"nrColor":        {"", "detail", "colour noise reduction (camera JPEGs: ~12 is safe)"},
	"nrLuma":         {"", "detail", "luminance noise reduction (smooths texture)"},
	"sharpAmount":    {"", "detail", "unsharp mask on luma; keep 0 for camera JPEGs (already sharpened)"},
	"sharpRadius":    {"px", "detail", "sharpening Gaussian sigma"},
	"sharpMasking":   {"", "detail", "restricts sharpening to edges"},
	"texture":        {"", "detail", "fine local contrast (negative smooths skin)"},
	"clarity":        {"", "detail", "mid-scale local contrast (negative softens)"},
	"dehaze":         {"", "light", "removes (positive) or adds (negative) haze"},
	"grainAmount":    {"", "effects", "monochrome film grain strength"},
	"grainSize":      {"", "effects", "grain size"},
	"grainRoughness": {"", "effects", "grain roughness"},
	"lutAmount":      {"%", "lut", "blend of the lut/hald result with the input"},
}

// Describe lists every parameter: sliders sorted by name, then curves and
// the text parameters.
func Describe() []ParamInfo {
	var out []ParamInfo
	for _, n := range Names() {
		s := sliders[n]
		lo, hi := s.lo, s.hi
		pi := ParamInfo{Name: n, Type: "number", Min: &lo, Max: &hi, Default: s.def}
		if d, ok := paramDocs[n]; ok {
			pi.Unit, pi.Group, pi.Doc = d[0], d[1], d[2]
		} else if b, k, ok := strings.Cut(strings.TrimPrefix(n, "hsl_"), "_"); ok && strings.HasPrefix(n, "hsl_") {
			pi.Group = "hsl"
			switch k {
			case "hue":
				pi.Doc = "shifts the hue of the " + b + " band (±100 ≈ ±30°)"
			case "sat":
				pi.Doc = "saturation of the " + b + " band"
			case "lum":
				pi.Doc = "brightness of the " + b + " band"
			}
		} else if z, k, ok := strings.Cut(strings.TrimPrefix(n, "grade_"), "_"); ok {
			pi.Group = "grade"
			switch k {
			case "hue":
				pi.Unit, pi.Doc = "deg", "tint hue of the "+z+" zone (use with grade_"+z+"_sat)"
			case "sat":
				pi.Doc = "tint strength of the " + z + " zone"
			case "lum":
				pi.Doc = "lightness of the " + z + " zone"
			}
		}
		out = append(out, pi)
	}
	return append(out,
		ParamInfo{Name: "curves", Type: "curves", Group: "tone",
			Doc: `tone curves {"rgb":[[x,y],...],"r":...,"g":...,"b":...}, points in 0..1, natural cubic spline`},
		ParamInfo{Name: "lut", Type: "string", Group: "lut", Doc: "path to a LUT file: .cube, .3dl, .spi1d/.spi3d/.spimtx, .csp, .clf/.ctf, .cc/.ccc/.cdl, .look"},
		ParamInfo{Name: "hald", Type: "string", Group: "lut", Doc: "path to a HaldCLUT PNG (not with lut)"},
		ParamInfo{Name: "lutInterp", Type: "string", Group: "lut", Default: "tetrahedral", Doc: "tetrahedral or trilinear"},
	)
}
