package analyze

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"

	"github.com/lostsh/pixclia/internal/geom"
	"github.com/lostsh/pixclia/internal/raster"
	"github.com/lostsh/pixclia/internal/render"
)

// Targets are what the solver aims for, measured on the rendered result.
// A zero field means "not targeted" (Clip and P01 use NaN-free zero as a
// valid target only through the looks table; see Look).
type Targets struct {
	SkinL   float64 `json:"skinL,omitempty"`   // face brightness (encoded luma)
	SkinHue float64 `json:"skinHue,omitempty"` // face HSV hue, degrees
	SkinSat float64 `json:"skinSat,omitempty"` // face HSV saturation
	FrameL  float64 `json:"frameL,omitempty"`  // median luma, used when there is no skin
	B       float64 `json:"b,omitempty"`       // warmth: Lab b* of the neutrals
	A       float64 `json:"a,omitempty"`       // Lab a* of the neutrals (tint without skin)
	P99     float64 `json:"p99,omitempty"`     // white point
	P01     float64 `json:"p01,omitempty"`     // black point
	Clip    float64 `json:"clip,omitempty"`    // max clipped share
	Spread  float64 `json:"spread,omitempty"`  // p95 - p05 (contrast); 0 = keep the look's contrast
}

// Look is a named set of targets plus fixed style parameters. Style
// carries the character (HSL, grading, curves, vignette, LUT); targets
// are solved per photo.
type Look struct {
	Doc     string         `json:"doc"`
	Targets Targets        `json:"targets"`
	Style   map[string]any `json:"style"`
	// Fixed lists tone keys kept from Style instead of solved.
	Fixed []string `json:"fixed,omitempty"`
}

// Looks are the built-in looks. Their skin, tone and style targets were
// tuned by eye on a set of portraits (warm indoor light, fair skin) and
// validated on contact sheets and 100 % crops. The warmth targets (b)
// were lowered by about 3 for general use: those portraits kept b* 7..10
// so that faces under tungsten did not turn magenta; pass --target b=9
// for such sets.
var Looks = map[string]Look{
	"neutral": {
		Doc:     "correction only: exposure, white balance, white/black points; no style",
		Targets: Targets{SkinL: 0.58, SkinHue: 22, SkinSat: 0.38, FrameL: 0.45, B: 3, A: 1, P99: 0.94, P01: 0.02, Clip: 0.002},
		Style:   map[string]any{},
	},
	"natural": {
		Doc:     "true to life, slightly warm, soft contrast, tamed greens and yellows",
		Targets: Targets{SkinL: 0.58, SkinHue: 22, SkinSat: 0.40, FrameL: 0.45, B: 6, A: 1, P99: 0.93, P01: 0.025, Clip: 0.002},
		Style: map[string]any{"contrast": 4, "vibrance": 4, "saturation": -2, "hsl_yellow_sat": -8,
			"hsl_green_sat": -10, "hsl_magenta_sat": -15, "nrColor": 12},
	},
	"crisp": {
		Doc:     "crisp and clean: cooler whites, punchier contrast and greens, purple tamed",
		Targets: Targets{SkinL: 0.60, SkinHue: 20, SkinSat: 0.42, FrameL: 0.47, B: 4, A: 1, P99: 0.95, P01: 0.015, Clip: 0.002},
		Style: map[string]any{"contrast": 14, "vibrance": 10, "hsl_green_hue": -10, "hsl_green_sat": 8,
			"hsl_yellow_hue": -8, "hsl_blue_sat": 5, "hsl_magenta_sat": -15, "hsl_purple_sat": -25, "nrColor": 12,
			"curves": map[string]any{"rgb": [][2]float64{{0, 0}, {0.22, 0.19}, {0.78, 0.81}, {1, 1}}}},
	},
	"moody": {
		Doc:     "muted warm-olive, faded blacks, vignette; darker key but faces stay lit",
		Targets: Targets{SkinL: 0.52, SkinHue: 24, SkinSat: 0.30, FrameL: 0.38, B: 14, A: 1, P99: 0.86, P01: 0.03, Clip: 0.001},
		Style: map[string]any{"contrast": 12, "saturation": -18, "hsl_green_sat": -35, "hsl_green_lum": -20,
			"hsl_yellow_sat": -20, "hsl_aqua_sat": -20, "hsl_magenta_sat": -20, "grade_shadow_hue": 210,
			"grade_shadow_sat": 12, "grade_high_hue": 38, "grade_high_sat": 10, "grade_blend": 60,
			"vigAmount": -20, "vigMidpoint": 40, "vigFeather": 70, "nrColor": 12,
			"curves": map[string]any{"rgb": [][2]float64{{0, 0.04}, {0.25, 0.2}, {0.75, 0.74}, {1, 0.95}}}},
	},
	"film": {
		Doc: "faded slide-film look after the MIT-licensed 'Classic Chrome' preset by peva3 " +
			"(standards/xmp/peva3), sharpening dropped, grain 10; its tone settings are kept fixed",
		Targets: Targets{SkinL: 0.56, SkinHue: 24, SkinSat: 0.30, FrameL: 0.43, B: 6, A: 1, P99: 0.92, P01: 0.03, Clip: 0.002},
		Fixed:   []string{"highlights", "shadows", "blacks"},
		Style: map[string]any{"blacks": -22, "contrast": 22, "grade_balance": -5, "grade_high_hue": 50,
			"grade_high_sat": 4.5, "grade_shadow_hue": 212, "grade_shadow_sat": 8, "grainAmount": 10,
			"highlights": -50, "hsl_aqua_hue": 10, "hsl_aqua_lum": -10, "hsl_aqua_sat": -20, "hsl_blue_hue": -7.5,
			"hsl_blue_lum": -17.5, "hsl_blue_sat": -26, "hsl_green_hue": -20, "hsl_green_lum": -20,
			"hsl_green_sat": -30, "hsl_magenta_lum": -15, "hsl_magenta_sat": -22.5, "hsl_orange_hue": 2.5,
			"hsl_orange_lum": -10, "hsl_orange_sat": -15, "hsl_purple_hue": -15, "hsl_purple_lum": -10,
			"hsl_purple_sat": -25, "hsl_red_lum": -15, "hsl_red_sat": -22.5, "hsl_yellow_lum": -7.5,
			"saturation": -7.5, "shadows": -22, "vibrance": -2.5, "nrColor": 12},
	},
}

// LookNames lists the built-in looks, sorted.
func LookNames() []string { return slices.Sorted(maps.Keys(Looks)) }

// AutoOptions configures Auto.
type AutoOptions struct {
	Look string // built-in look name (default "natural")
	// Targets overrides individual targets of the look (non-zero fields).
	Targets Targets
	// Style adds or overrides style parameters (e.g. a LUT).
	Style map[string]json.RawMessage
	// Face is a face box (fractions). Without one the solver works on
	// the frame only, unless DetectSkin is set: the colour heuristic also
	// matches wood, sand and warm walls, and a wrong "face" drives the
	// tint to its limit, so it is opt-in.
	Face       *[4]float64
	DetectSkin bool
}

// AutoResult is the solved recipe and how well it hit the targets.
type AutoResult struct {
	Look    string             `json:"look"`
	Params  map[string]any     `json:"params"`
	Solved  map[string]float64 `json:"solved"`
	Targets Targets            `json:"targets"`
	Before  Measure            `json:"before"`
	After   Measure            `json:"after"`
	// LimitsHit lists variables that ended at the edge of their range
	// without reaching the target: the target is unreachable or wrong
	// for this photo (check it by eye).
	LimitsHit []string    `json:"limits_hit"`
	Skin      *SkinReport `json:"skin,omitempty"`
	Renders   int         `json:"renders"`
}

// Measure is what the solver measures on a render.
type Measure struct {
	Frame Frame `json:"frame"`
	Skin  *Skin `json:"skin,omitempty"`
}

// solver state
type solver struct {
	src     *raster.Image
	style   map[string]json.RawMessage
	v       map[string]float64
	skin    []int
	neutral []int // fixed neutral pixels of src (see NeutralIndex)
	renders int
}

// tone variables solved per photo, and their search ranges.
var ranges = map[string][2]float64{
	"exposure": {-2, 3}, "temp": {-90, 40}, "tint": {-50, 30}, "highlights": {-80, 0},
	"whites": {-30, 50}, "blacks": {-60, 25}, "skinHue": {-15, 60}, "skinSat": {-50, 30}, "contrast": {-40, 60},
}

func (s *solver) params(v map[string]float64) map[string]json.RawMessage {
	p := maps.Clone(s.style)
	num := func(k string) float64 {
		var f float64
		if raw, ok := p[k]; ok {
			_ = json.Unmarshal(raw, &f)
		}
		return f
	}
	set := func(k string, f float64) { p[k], _ = json.Marshal(math.Round(f*100) / 100) }
	for _, k := range []string{"exposure", "temp", "tint", "highlights", "whites", "blacks", "contrast"} {
		if x, ok := v[k]; ok {
			set(k, x)
		}
	}
	clampHSL := func(f float64) float64 { return math.Round(min(max(f, -100), 100)) }
	if h := v["skinHue"]; h != 0 {
		set("hsl_orange_hue", clampHSL(num("hsl_orange_hue")+h))
		set("hsl_red_hue", clampHSL(num("hsl_red_hue")+0.6*h))
	}
	if sa := v["skinSat"]; sa != 0 {
		set("hsl_orange_sat", clampHSL(num("hsl_orange_sat")+sa))
		set("hsl_red_sat", clampHSL(num("hsl_red_sat")+sa))
	}
	return p
}

func (s *solver) measure(v map[string]float64) (Measure, error) {
	p := render.NewParams()
	b, _ := json.Marshal(s.params(v))
	if err := p.SetJSON(b); err != nil {
		return Measure{}, err
	}
	img := &raster.Image{W: s.src.W, H: s.src.H, Pix: slices.Clone(s.src.Pix)}
	out, err := render.Render(img, p)
	if err != nil {
		return Measure{}, err
	}
	s.renders++
	m := Measure{Frame: MeasureFrame(out)}
	if s.neutral != nil {
		m.Frame.A, m.Frame.B = MeasureNeutral(out, s.neutral)
	}
	if s.skin != nil {
		sk := MeasureSkin(out, s.skin)
		m.Skin = &sk
	}
	return m, nil
}

// solveVar finds x in the variable's range with f(measure(x)) = 0, f
// increasing in x, by bisection. Without a crossing it keeps the end of
// the range closest to the target and reports the limit.
func (s *solver) solveVar(name string, f func(Measure) float64) (hitLimit bool, err error) {
	lo, hi := ranges[name][0], ranges[name][1]
	eval := func(x float64) (float64, error) {
		v := maps.Clone(s.v)
		v[name] = x
		m, err := s.measure(v)
		if err != nil {
			return 0, err
		}
		return f(m), nil
	}
	flo, err := eval(lo)
	if err != nil {
		return false, err
	}
	fhi, err := eval(hi)
	if err != nil {
		return false, err
	}
	switch {
	case flo >= 0 && fhi >= 0:
		s.v[name] = lo
		return flo > 0 && name != "highlights", nil
	case flo <= 0 && fhi <= 0:
		s.v[name] = hi
		// For highlights, staying at 0 because nothing clips is success.
		return fhi < 0 && name != "highlights", nil
	}
	for i := 0; i < 8; i++ {
		mid := (lo + hi) / 2
		fm, err := eval(mid)
		if err != nil {
			return false, err
		}
		if fm < 0 {
			lo, flo = mid, fm
		} else {
			hi, fhi = mid, fm
		}
	}
	// Linear interpolation inside the last bracket.
	x := lo
	if fhi != flo {
		x = lo + (hi-lo)*(-flo)/(fhi-flo)
	}
	s.v[name] = x
	return false, nil
}

// Auto solves exposure, white balance, white and black points (and skin
// hue/saturation when a face is known) for one photo so that a render of
// the look hits its targets. img is the analysis-sized linear image (a
// long edge of 400..1024 px is plenty and keeps the ~150 renders under a
// second or two). The result is deterministic.
func Auto(img *raster.Image, opt AutoOptions) (*AutoResult, error) {
	name := opt.Look
	if name == "" {
		name = "natural"
	}
	look, ok := Looks[name]
	if !ok {
		return nil, fmt.Errorf("unknown look %q (built in: %v)", name, LookNames())
	}
	T := look.Targets
	mergeNonZero(&T, opt.Targets)
	style := map[string]json.RawMessage{}
	for k, v := range look.Style {
		style[k], _ = json.Marshal(v)
	}
	maps.Copy(style, opt.Style)

	// The ~150 candidate renders run on a small proxy: the measures are
	// frame and skin statistics, which are stable at this size, and the
	// solve gets ~7x cheaper than at the 1024 px analysis size. Before
	// and after are still measured on img.
	proxy := img
	if max(img.W, img.H) > autoProxyDim {
		proxy = geom.Fit(img, autoProxyDim, "")
	}
	s := &solver{src: proxy, style: style, v: map[string]float64{}}
	s.neutral = NeutralIndex(ToRGBA(proxy))
	rgba := ToRGBA(img)
	var fullSkin []int
	res := &AutoResult{Look: name, Targets: T, LimitsHit: []string{}}
	if opt.Face != nil {
		res.Skin = &SkinReport{Box: *opt.Face, Source: "given"}
	} else if opt.DetectSkin {
		if box, share, ok := DetectSkin(rgba); ok {
			res.Skin = &SkinReport{Box: box, Source: "detected", Share: round3(share)}
		}
	}
	if res.Skin != nil {
		fullSkin = SkinIndex(rgba, res.Skin.Box)
		s.skin = fullSkin
		if proxy != img {
			s.skin = SkinIndex(ToRGBA(proxy), res.Skin.Box)
		}
		if len(s.skin) < 20 {
			s.skin, fullSkin, res.Skin = nil, nil, nil
		}
	}
	before := Measure{Frame: roundFrame(MeasureFrame(rgba))}
	if s.skin != nil {
		sk := roundSkin(MeasureSkin(rgba, fullSkin))
		before.Skin = &sk
		res.Skin.Skin = sk
	}
	res.Before = before

	// Start from the look's own tone values, so fixed keys are kept and
	// unsolved keys keep the style.
	for _, k := range []string{"highlights", "shadows", "blacks", "whites", "contrast"} {
		if raw, ok := style[k]; ok {
			var f float64
			_ = json.Unmarshal(raw, &f)
			s.v[k] = f
		}
	}
	fixed := func(k string) bool { return slices.Contains(look.Fixed, k) }
	hasSkin := s.skin != nil
	type step struct {
		name string
		f    func(Measure) float64
		skin bool
	}
	exposure := step{"exposure", func(m Measure) float64 { return m.Frame.P50 - T.FrameL }, false}
	if hasSkin {
		exposure.f = func(m Measure) float64 { return m.Skin.L - T.SkinL }
	}
	temp := step{"temp", func(m Measure) float64 { return m.Frame.B - T.B }, false}
	tint := step{"tint", func(m Measure) float64 { return m.Frame.A - T.A }, false}
	if hasSkin {
		// More magenta (tint +) pulls skin hue toward red, i.e. down.
		tint.f = func(m Measure) float64 { return -HueDiff(m.Skin.Hue, T.SkinHue) }
	}
	steps := []step{
		exposure, temp, tint,
		{"highlights", func(m Measure) float64 {
			c := m.Frame.Clip
			if m.Skin != nil {
				c = max(c, m.Skin.Clip)
			}
			return c - T.Clip
		}, false},
		{"whites", func(m Measure) float64 { return m.Frame.P99 - T.P99 }, false},
		{"blacks", func(m Measure) float64 { return m.Frame.P01 - T.P01 }, false},
		{"skinHue", func(m Measure) float64 { return HueDiff(m.Skin.Hue, T.SkinHue) }, true},
		{"skinSat", func(m Measure) float64 { return m.Skin.Sat - T.SkinSat }, true},
	}
	if T.Spread > 0 {
		steps = append(steps, step{"contrast", func(m Measure) float64 { return m.Frame.Spread - T.Spread }, false})
	}
	steps = append(steps, exposure)
	limits := map[string]bool{}
	run := func(st step) error {
		if fixed(st.name) || (st.skin && !hasSkin) {
			return nil
		}
		hit, err := s.solveVar(st.name, st.f)
		limits[st.name] = hit
		return err
	}
	for _, st := range steps {
		if err := run(st); err != nil {
			return nil, err
		}
	}
	// Second round for what interacts: white balance, skin, exposure.
	for _, st := range steps {
		// Highlights too: whites and blacks, solved after them, can push
		// highlights back into clipping.
		if slices.Contains([]string{"temp", "tint", "highlights", "skinHue", "skinSat", "exposure"}, st.name) {
			if err := run(st); err != nil {
				return nil, err
			}
		}
	}
	s.src, s.skin, s.neutral = img, fullSkin, NeutralIndex(rgba)
	after, err := s.measure(s.v)
	if err != nil {
		return nil, err
	}
	after.Frame = roundFrame(after.Frame)
	if after.Skin != nil {
		sk := roundSkin(*after.Skin)
		after.Skin = &sk
	}
	res.After = after
	res.Renders = s.renders
	res.Solved = map[string]float64{}
	for k, v := range s.v {
		res.Solved[k] = math.Round(v*100) / 100
	}
	res.Params = map[string]any{}
	for k, raw := range s.params(s.v) {
		var v any
		_ = json.Unmarshal(raw, &v)
		res.Params[k] = v
	}
	for k, hit := range limits {
		if hit {
			res.LimitsHit = append(res.LimitsHit, k)
		}
	}
	sort.Strings(res.LimitsHit)
	return res, nil
}

// autoProxyDim is the long edge of the image the solver renders.
const autoProxyDim = 384

func mergeNonZero(dst *Targets, o Targets) {
	b, _ := json.Marshal(o)
	_ = json.Unmarshal(b, dst)
}
