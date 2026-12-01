package preset

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lostsh/rawroom/internal/render"
)

// Import reads a preset file and converts it, choosing the parser by
// extension: Lightroom/ACR .xmp and .lrtemplate, RawTherapee .pp3,
// Capture One .costyle and darktable .dtstyle. It is the single entry
// point for the CLI, so a new format needs no change there.
func Import(path string) (*Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var res *Result
	switch strings.ToLower(filepath.Ext(path)) {
	case ".lrtemplate":
		var s *Settings
		if s, err = ParseLRTemplate(data); err == nil {
			res = Convert(s)
		}
	case ".pp3":
		res, err = ConvertPP3(data, filepath.Dir(path))
	case ".costyle":
		res, err = ConvertCOStyle(data)
	case ".dtstyle":
		res, err = ConvertDTStyle(data)
	case ".xmp":
		var s *Settings
		if s, err = ParseXMP(data); err == nil {
			res = Convert(s)
		}
	default:
		return nil, fmt.Errorf("%s: unknown preset format (want .xmp, .lrtemplate, .pp3, .costyle or .dtstyle)", path)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return res, nil
}

// builder collects parameters and warnings for the non-Adobe formats with
// the same discipline as Convert: values are clamped to rawroom's ranges
// (with a warning), defaults are dropped, and every approximation is said.
type builder struct {
	res     *Result
	neutral []string
}

func newBuilder(name string) *builder {
	return &builder{res: &Result{Name: name, Params: map[string]any{}}}
}

func (b *builder) warn(f string, a ...any) {
	b.res.Warnings = append(b.res.Warnings, fmt.Sprintf(f, a...))
}

// set stores a scalar parameter; from names the source setting for
// messages.
func (b *builder) set(param string, v float64, from string) {
	lo, hi, def, ok := render.Range(param)
	if !ok {
		panic("preset: unknown param " + param)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		b.warn("%s: not a finite number; ignored", from)
		return
	}
	if v < lo || v > hi {
		c := math.Min(math.Max(v, lo), hi)
		b.warn("%s=%g is outside rawroom's %s range [%g, %g]; clamped to %g", from, v, param, lo, hi, c)
		v = c
	}
	v = math.Round(v*1000) / 1000
	if v != def {
		b.res.Params[param] = v
	} else {
		delete(b.res.Params, param)
	}
}

// curve stores a tone curve (key rgb, r, g or b) unless it is the
// identity. Points are clamped to 0..1, sorted by x, and repeated x values
// dropped, because the renderer's spline needs increasing x.
func (b *builder) curve(key string, pts [][2]float64) {
	if len(pts) < 2 {
		return
	}
	out := make([][2]float64, 0, len(pts))
	for _, p := range pts {
		x := math.Round(math.Min(math.Max(p[0], 0), 1)*1e5) / 1e5
		y := math.Round(math.Min(math.Max(p[1], 0), 1)*1e5) / 1e5
		out = append(out, [2]float64{x, y})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	dedup := out[:1]
	for _, p := range out[1:] {
		if p[0] > dedup[len(dedup)-1][0] {
			dedup = append(dedup, p)
		}
	}
	identity := true
	for _, p := range dedup {
		identity = identity && math.Abs(p[0]-p[1]) < 1e-6
	}
	c, _ := b.res.Params["curves"].(map[string][][2]float64)
	if identity || len(dedup) < 2 {
		if c != nil {
			delete(c, key)
			if len(c) == 0 {
				delete(b.res.Params, "curves")
			}
		}
		return
	}
	if c == nil {
		c = map[string][][2]float64{}
		b.res.Params["curves"] = c
	}
	c[key] = dedup
}

// finish drops grading hues without saturation (no effect, keeps the
// output minimal) and appends the list of settings at neutral values.
func (b *builder) finish() *Result {
	for _, z := range render.GradeZones {
		if _, ok := b.res.Params["grade_"+z+"_sat"]; !ok {
			delete(b.res.Params, "grade_"+z+"_hue")
		}
	}
	if len(b.neutral) > 0 {
		sort.Strings(b.neutral)
		b.warn("unsupported but at neutral value or disabled (no effect): %s", strings.Join(b.neutral, ", "))
	}
	return b.res
}

// gainsToGrade turns RGB gains (1, 1, 1 is neutral) into a colour-grading
// hue in degrees and a saturation in 0..100. The hue is that of the gain
// vector read as a colour; the saturation is its spread, scaled so that a
// spread of 0.5 (for example 1.25, 1, 0.75) is full strength. This is an
// approximation: rawroom's grading tints toward a hue, it does not
// multiply channels.
func gainsToGrade(r, g, bl float64) (hue, sat float64) {
	mx := math.Max(r, math.Max(g, bl))
	mn := math.Min(r, math.Min(g, bl))
	d := mx - mn
	if d <= 1e-9 {
		return 0, 0
	}
	switch mx {
	case r:
		hue = 60 * math.Mod((g-bl)/d, 6)
	case g:
		hue = 60 * ((bl-r)/d + 2)
	default:
		hue = 60 * ((r-g)/d + 4)
	}
	if hue < 0 {
		hue += 360
	}
	return math.Round(hue), math.Min(100, d*200)
}

// tempFromKelvin converts an absolute white balance to rawroom's relative
// temp slider the same way Convert does for Lightroom: a shift from an
// assumed 5500 K shot, one unit per mired.
func tempFromKelvin(k float64) float64 { return 1e6/5500 - 1e6/k }
