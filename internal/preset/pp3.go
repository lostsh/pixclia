package preset

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lostsh/pixclia/internal/render"
)

// PP3 is a parsed RawTherapee processing profile: an INI file of
// [Section] blocks with Key=Value lines. Section and key order is kept
// for stable warnings.
type PP3 struct {
	Sections []string
	Values   map[string]map[string]string
	Keys     map[string][]string
}

// ParsePP3 reads the INI structure of a .pp3 file. Lines starting with '#'
// or ';' are comments. Keys and section names may contain spaces
// ("Black & White", "Compensation").
func ParsePP3(data []byte) (*PP3, error) {
	p := &PP3{Values: map[string]map[string]string{}, Keys: map[string][]string{}}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 1<<22)
	sec := ""
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("pp3: line %d: bad section header %q", lineNo, line)
			}
			sec = strings.TrimSpace(line[1 : len(line)-1])
			if _, ok := p.Values[sec]; !ok {
				p.Sections = append(p.Sections, sec)
				p.Values[sec] = map[string]string{}
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("pp3: line %d: want Key=Value, got %q", lineNo, line)
		}
		if sec == "" {
			return nil, fmt.Errorf("pp3: line %d: key outside a [section]", lineNo)
		}
		k = strings.TrimSpace(k)
		if _, dup := p.Values[sec][k]; !dup {
			p.Keys[sec] = append(p.Keys[sec], k)
		}
		p.Values[sec][k] = strings.TrimSpace(v)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(p.Sections) == 0 {
		return nil, fmt.Errorf("pp3: no [section] found; not a RawTherapee profile")
	}
	return p, nil
}

// pp3Silent sections describe the file or the image, not the edit.
var pp3Silent = map[string]bool{
	"Version": true, "General": true, "IPTC": true, "Exif": true, "MetaData": true,
}

// pp3Raw sections only matter when RawTherapee develops a raw file itself
// (demosaicing, raw black levels, input profiles). pixclia has its own
// raw development, so they are summarised in one warning.
var pp3Raw = map[string]bool{
	"RAW": true, "RAW Bayer": true, "RAW X-Trans": true, "Color Management": true,
	"HLRecovery": true, "RAW Preprocess WB": true,
}

// pp3Defaults are the neutral values of keys whose default is not 0 /
// false / an identity curve, from RawTherapee's "Neutral" profile. A key
// at its default is not reported as an active setting.
var pp3Defaults = map[string]string{
	"Exposure/Clip": "0.02", "Exposure/ShadowCompr": "50", "Exposure/CurveMode": "Standard",
	"Exposure/CurveMode2": "Standard", "Exposure/ClampOOG": "true",
	"Exposure/HighlightComprThreshold": "0",
	"Channel Mixer/Red":                "1000;0;0", "Channel Mixer/Green": "0;1000;0",
	"Channel Mixer/Blue":    "0;0;1000",
	"White Balance/Setting": "Camera", "White Balance/Green": "1", "White Balance/Equal": "1",
	"Luminance Curve/AvoidColorShift": "false", "Luminance Curve/LCredsk": "true",
	"Luminance Curve/RedAndSkinTonesProtection": "0",
	"Shadows & Highlights/HighlightTonalWidth":  "70", "Shadows & Highlights/ShadowTonalWidth": "30",
	"Shadows & Highlights/Radius":                    "40",
	"Coarse Transformation/Rotate":                   "0",
	"Common Properties for Transformations/AutoFill": "true",
	"Common Properties for Transformations/Method":   "log",
	"Vibrance/PastSatTog":                            "true", "Vibrance/AvoidColorShift": "true",
	"Vibrance/PSThreshold": "0;75",
	"Gradient/Feather":     "25", "Gradient/CenterX": "0", "Gradient/CenterY": "0",
	"Color appearance/Degree": "90", "LensProfile/LcMode": "none",
	"Film Simulation/Strength": "100",
}

// isPP3Neutral reports whether a value has no effect: its documented
// default, a zero, false, empty, or a curve of type 0 (linear).
func isPP3Neutral(sec, k, v string) bool {
	if d, ok := pp3Defaults[sec+"/"+k]; ok {
		if v == d {
			return true
		}
		if a, ok1 := parseNum(v); ok1 {
			if b, ok2 := parseNum(d); ok2 && a == b {
				return true
			}
		}
		return false
	}
	if v == "" || strings.EqualFold(v, "false") || v == "0;" || strings.HasPrefix(v, "0;") && strings.Trim(v, "0;.") == "" {
		return true
	}
	if n, ok := parseNum(v); ok {
		return n == 0
	}
	return false
}

// ConvertPP3 maps a RawTherapee profile to pixclia parameters. dir is the
// profile's folder, used to resolve a relative film simulation CLUT. Most
// RawTherapee tools differ in algorithm from pixclia's sliders, so every
// mapping that is not one-to-one says so in a warning.
func ConvertPP3(data []byte, dir string) (*Result, error) {
	p, err := ParsePP3(data)
	if err != nil {
		return nil, err
	}
	b := newBuilder("")
	used := map[string]bool{} // "Section/Key"
	get := func(sec, k string) (string, bool) {
		v, ok := p.Values[sec][k]
		if ok {
			used[sec+"/"+k] = true
		}
		return v, ok
	}
	num := func(sec, k string) (float64, bool) {
		v, ok := get(sec, k)
		if !ok {
			return 0, false
		}
		n, okn := parseNum(v)
		if !okn {
			b.warn("[%s] %s=%q is not a number; ignored", sec, k, v)
		}
		return n, okn
	}
	consume := func(sec string, keys ...string) {
		for _, k := range keys {
			if _, ok := p.Values[sec][k]; ok {
				used[sec+"/"+k] = true
			}
		}
	}
	enabled := func(sec string) bool {
		v, ok := get(sec, "Enabled")
		return !ok || isTrue(v)
	}

	var raw []string
	for _, sec := range p.Sections {
		if pp3Silent[sec] {
			continue
		}
		if pp3Raw[sec] {
			raw = append(raw, sec)
			continue
		}
		if !enabled(sec) {
			b.neutral = append(b.neutral, "["+sec+"] (disabled)")
			for _, k := range p.Keys[sec] {
				used[sec+"/"+k] = true
			}
			continue
		}
		s := sec
		switch sec {
		case "Exposure":
			if v, ok := num(s, "Compensation"); ok {
				b.set("exposure", v, "Exposure/Compensation")
			}
			if v, ok := num(s, "Contrast"); ok && v != 0 {
				b.set("contrast", v, "Exposure/Contrast")
				b.warn("Exposure/Contrast=%g mapped to contrast=%g (RawTherapee's contrast curve differs from pixclia's; approximate)", v, v)
			}
			if v, ok := num(s, "Saturation"); ok {
				b.set("saturation", v, "Exposure/Saturation")
			}
			if v, ok := num(s, "Brightness"); ok && v != 0 {
				b.warn("unsupported: Exposure/Brightness=%g (RawTherapee brightness curve; use exposure or a tone curve)", v)
			}
			pp3ToneCurves(b, p, used)
		case "White Balance":
			setting, _ := get(s, "Setting")
			k, hasK := num(s, "Temperature")
			consume(s, "TemperatureBias", "StandardObserver", "Itcwb_thres", "Itcwb_precis",
				"Itcwb_size", "Itcwb_delta", "Itcwb_fgreen", "Itcwb_rgreen", "Itcwb_nopurple",
				"Itcwb_alg", "Itcwb_prim", "Itcwb_sampling", "CompatibilityVersion")
			switch {
			case setting == "" || setting == "Camera":
				// As shot: neutral for pixclia. Temperature is the camera's.
			case strings.HasPrefix(setting, "auto") || strings.HasPrefix(setting, "Auto"):
				b.warn("White Balance/Setting=%s not supported (no auto white balance)", setting)
			case hasK && k > 0:
				t := tempFromKelvin(k)
				b.set("temp", t, "White Balance/Temperature")
				b.warn("absolute white balance %s (%.0f K) approximated as temp=%.0f, assuming the photo was shot at 5500 K (pixclia has relative sliders only)", setting, k, t)
				if g, ok := num(s, "Green"); ok && g != 1 {
					b.set("tint", (1-g)*100, "White Balance/Green")
					b.warn("White Balance/Green=%g approximated as tint=%.0f", g, (1-g)*100)
				}
			}
			if setting == "Camera" || setting == "" {
				consume(s, "Green")
			}
		case "Vibrance":
			pastels, _ := num(s, "Pastels")
			sat, _ := num(s, "Saturated")
			b.set("vibrance", pastels, "Vibrance/Pastels")
			if sat != 0 && sat != pastels {
				b.warn("Vibrance/Saturated=%g not mapped (pixclia's vibrance follows Pastels=%g)", sat, pastels)
			}
			if pastels != 0 {
				b.warn("Vibrance/Pastels=%g mapped to vibrance (approximate: different algorithm)", pastels)
			}
			consume(s, "ProtectSkins", "SkinTonesCurve", "PastSatTog")
		case "Shadows & Highlights":
			if v, ok := num(s, "Highlights"); ok {
				b.set("highlights", -v, "Shadows & Highlights/Highlights")
			}
			if v, ok := num(s, "Shadows"); ok {
				b.set("shadows", v, "Shadows & Highlights/Shadows")
			}
			b.warn("[Shadows & Highlights] mapped to highlights/shadows (approximate: RawTherapee compresses with a tonal width and radius)")
			consume(s, "Lab")
		case "PCVignette":
			st, _ := num(s, "Strength")
			fe, okf := num(s, "Feather")
			ro, okr := num(s, "Roundness")
			b.set("vigAmount", -st*100/3, "PCVignette/Strength")
			if okf {
				b.set("vigFeather", fe, "PCVignette/Feather")
			}
			if okr {
				b.set("vigRoundness", (ro-50)*2, "PCVignette/Roundness")
			}
			b.warn("[PCVignette] Strength=%g stops approximated as vigAmount=%.0f (3 stops = -100)", st, -st*100/3)
		case "Film Simulation":
			name, _ := get(s, "ClutFilename")
			str, okS := num(s, "Strength")
			pp3FilmSim(b, name, dir)
			_, hasHald := b.res.Params["hald"]
			_, hasLut := b.res.Params["lut"]
			if okS && (hasHald || hasLut) {
				b.set("lutAmount", str, "Film Simulation/Strength")
			}
		case "Sharpening":
			method, _ := get(s, "Method")
			if method == "rld" {
				r, _ := num(s, "DeconvRadius")
				a, _ := num(s, "DeconvAmount")
				b.set("sharpRadius", r, "Sharpening/DeconvRadius")
				b.set("sharpAmount", a/2, "Sharpening/DeconvAmount")
				b.warn("[Sharpening] RL deconvolution approximated as unsharp mask: sharpRadius=%g, sharpAmount=%g", r, a/2)
			} else {
				r, okR := num(s, "Radius")
				a, _ := num(s, "Amount")
				if okR {
					b.set("sharpRadius", r, "Sharpening/Radius")
				}
				b.set("sharpAmount", a/5, "Sharpening/Amount")
				b.warn("[Sharpening] unsharp mask Amount=%g approximated as sharpAmount=%g (threshold, edge and halo settings not modelled)", a, a/5)
			}
			for _, k := range p.Keys[s] {
				used[s+"/"+k] = true
			}
		case "Directional Pyramid Denoising":
			l, _ := num(s, "Luma")
			c, _ := num(s, "Chroma")
			b.set("nrLuma", l, "Directional Pyramid Denoising/Luma")
			b.set("nrColor", c, "Directional Pyramid Denoising/Chroma")
			b.warn("[Directional Pyramid Denoising] Luma=%g, Chroma=%g mapped to nrLuma/nrColor (approximate: different denoiser; detail, method and curve settings not modelled)", l, c)
			for _, k := range p.Keys[s] {
				used[s+"/"+k] = true
			}
		case "Black & White":
			b.res.Params["bw"] = 1.0
			b.warn("[Black & White] mapped to bw=1 (luminance conversion; RawTherapee's channel mixer, filters and toning are not modelled)")
			for _, k := range p.Keys[s] {
				used[s+"/"+k] = true
			}
		case "Local Contrast":
			a, _ := num(s, "Amount")
			b.set("clarity", a*100, "Local Contrast/Amount")
			b.warn("[Local Contrast] Amount=%g approximated as clarity=%g (radius, darkness and lightness not modelled)", a, a*100)
			consume(s, "Radius", "Darkness", "Lightness")
		case "Dehaze":
			st, _ := num(s, "Strength")
			b.set("dehaze", st, "Dehaze/Strength")
			b.warn("[Dehaze] Strength=%g mapped to dehaze (approximate)", st)
			consume(s, "Depth", "ShowDepthMap", "Luminance", "Saturation", "BlackPoint")
		case "HSV Equalizer":
			pp3HSV(b, p, used)
		}
	}

	// Everything not consumed is reported.
	var groups []string
	for _, sec := range p.Sections {
		if pp3Silent[sec] || pp3Raw[sec] {
			continue
		}
		var active []string
		for _, k := range p.Keys[sec] {
			if used[sec+"/"+k] {
				continue
			}
			v := p.Values[sec][k]
			if k == "Enabled" || isPP3Neutral(sec, k, v) {
				continue
			}
			active = append(active, k+"="+v)
		}
		if len(active) > 0 {
			groups = append(groups, fmt.Sprintf("unsupported: [%s] %s", sec, strings.Join(active, ", ")))
		}
	}
	for _, g := range groups {
		b.warn("%s", g)
	}
	if len(raw) > 0 {
		b.warn("raw development / colour management sections ignored (pixclia develops raws itself and works in sRGB): %s", strings.Join(raw, ", "))
	}
	return b.finish(), nil
}

// pp3Curve parses a RawTherapee diagonal curve: "type;x;y;x;y;...;".
// Type 0 is linear, 1 spline, 4 Catmull-Rom (both through the points),
// 3 a NURBS control cage (the curve only approaches the points), 2
// parametric (slider values, not points).
func pp3Curve(v string) (typ int, pts [][2]float64, err error) {
	var nums []float64
	for _, f := range strings.Split(v, ";") {
		if strings.TrimSpace(f) == "" {
			continue
		}
		n, ok := parseNum(f)
		if !ok {
			return 0, nil, fmt.Errorf("bad number %q", f)
		}
		nums = append(nums, n)
	}
	if len(nums) == 0 {
		return 0, nil, nil
	}
	typ = int(nums[0])
	if typ == 0 || typ == 2 {
		return typ, nil, nil
	}
	nums = nums[1:]
	if len(nums)%2 != 0 || len(nums) < 4 {
		return typ, nil, fmt.Errorf("need x;y pairs, got %d numbers", len(nums))
	}
	for i := 0; i < len(nums); i += 2 {
		if nums[i] < 0 || nums[i] > 1 || nums[i+1] < 0 || nums[i+1] > 1 {
			return typ, nil, fmt.Errorf("point (%g, %g) outside 0..1", nums[i], nums[i+1])
		}
		pts = append(pts, [2]float64{nums[i], nums[i+1]})
	}
	return typ, pts, nil
}

// pp3ToneCurves maps [Exposure] Curve and Curve2, applied one after the
// other in RawTherapee, to pixclia's rgb curve. When both are set they are
// composed by sampling 17 points (piecewise linear between the control
// points), which loses some smoothness.
func pp3ToneCurves(b *builder, p *PP3, used map[string]bool) {
	var curves [][][2]float64
	for i, k := range []string{"Curve", "Curve2"} {
		v, ok := p.Values["Exposure"][k]
		if !ok {
			continue
		}
		used["Exposure/"+k] = true
		mode := p.Values["Exposure"][[]string{"CurveMode", "CurveMode2"}[i]]
		used["Exposure/"+[]string{"CurveMode", "CurveMode2"}[i]] = true
		typ, pts, err := pp3Curve(v)
		if err != nil {
			b.warn("Exposure/%s: %v; ignored", k, err)
			continue
		}
		switch typ {
		case 0:
			continue
		case 2:
			b.warn("unsupported: Exposure/%s is a parametric curve (%s); use a point curve", k, v)
			continue
		case 3:
			b.warn("Exposure/%s is a NURBS (control cage) curve; its control points are used as curve points (approximate)", k)
		case 1, 4:
		default:
			b.warn("unsupported: Exposure/%s curve type %d", k, typ)
			continue
		}
		if mode != "" && mode != "Standard" {
			b.warn("Exposure/%s mode %s approximated as a standard per-channel RGB curve", k, mode)
		}
		curves = append(curves, pts)
	}
	switch len(curves) {
	case 1:
		b.curve("rgb", curves[0])
	case 2:
		pts := make([][2]float64, 17)
		for i := range pts {
			x := float64(i) / 16
			pts[i] = [2]float64{x, linInterp(curves[1], linInterp(curves[0], x))}
		}
		b.curve("rgb", pts)
		b.warn("Exposure/Curve and Curve2 composed into one rgb curve (17 samples, approximate)")
	}
}

// linInterp evaluates a piecewise-linear curve through sorted points,
// constant outside them.
func linInterp(pts [][2]float64, x float64) float64 {
	if x <= pts[0][0] {
		return pts[0][1]
	}
	for i := 1; i < len(pts); i++ {
		if x <= pts[i][0] {
			a, c := pts[i-1], pts[i]
			if c[0] == a[0] {
				return c[1]
			}
			return a[1] + (c[1]-a[1])*(x-a[0])/(c[0]-a[0])
		}
	}
	return pts[len(pts)-1][1]
}

// pp3FilmSim maps the film simulation CLUT. RawTherapee stores the name
// relative to its own CLUT folder, which pixclia cannot know, so the file
// is used only when it resolves as given or next to the profile.
func pp3FilmSim(b *builder, name, dir string) {
	if name == "" {
		b.warn("[Film Simulation] enabled without ClutFilename; ignored")
		return
	}
	cands := []string{name}
	if !filepath.IsAbs(name) {
		cands = append(cands, filepath.Join(dir, name))
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			switch strings.ToLower(filepath.Ext(c)) {
			case ".png":
				b.res.Params["hald"] = c
			case ".cube":
				b.res.Params["lut"] = c
			default:
				b.warn("[Film Simulation] %s: only PNG HaldCLUTs and .cube files are supported; convert it and set hald/lut", c)
			}
			return
		}
	}
	b.warn("[Film Simulation] CLUT %q not found (RawTherapee resolves it in its CLUT folder); set hald=<path to the PNG> yourself", name)
}

// pp3HSV approximates the HSV equalizer. Its three curves are "flat"
// curves (type;x;y;left;right;... with y = 0.5 neutral) over hue x in 0..1
// (red at 0). They are sampled at pixclia's eight band centres with
// periodic linear interpolation; y-0.5 of ±0.5 becomes ±100. RawTherapee
// interpolates smoothly and its hue shift range differs, so this is
// approximate.
func pp3HSV(b *builder, p *PP3, used map[string]bool) {
	any := false
	for _, c := range []struct{ key, suffix string }{{"HCurve", "hue"}, {"SCurve", "sat"}, {"VCurve", "lum"}} {
		v, ok := p.Values["HSV Equalizer"][c.key]
		if !ok {
			continue
		}
		used["HSV Equalizer/"+c.key] = true
		var nums []float64
		bad := false
		for _, f := range strings.Split(v, ";") {
			if strings.TrimSpace(f) == "" {
				continue
			}
			n, okn := parseNum(f)
			if !okn {
				bad = true
				break
			}
			nums = append(nums, n)
		}
		if bad || len(nums) == 0 {
			b.warn("HSV Equalizer/%s=%q not understood; ignored", c.key, v)
			continue
		}
		if int(nums[0]) == 0 || len(nums) < 5 {
			continue
		}
		nums = nums[1:]
		if len(nums)%4 != 0 {
			b.warn("HSV Equalizer/%s: want x;y;left;right groups; ignored", c.key)
			continue
		}
		var pts [][2]float64
		for i := 0; i < len(nums); i += 4 {
			pts = append(pts, [2]float64{nums[i], nums[i+1]})
		}
		sort.Slice(pts, func(i, j int) bool { return pts[i][0] < pts[j][0] })
		for _, band := range render.HSLBands {
			y := periodicInterp(pts, float64(band.Centre)/360)
			if d := (y - 0.5) * 200; math.Abs(d) >= 0.5 {
				b.set("hsl_"+band.Name+"_"+c.suffix, d, "HSV Equalizer/"+c.key)
				any = true
			}
		}
	}
	if any {
		b.warn("[HSV Equalizer] curves sampled at the eight HSL band centres (approximate)")
	}
}

// periodicInterp evaluates a closed piecewise-linear curve on [0, 1)
// that wraps around (hue).
func periodicInterp(pts [][2]float64, x float64) float64 {
	if len(pts) == 1 {
		return pts[0][1]
	}
	for i := 0; i < len(pts); i++ {
		a := pts[i]
		c := pts[(i+1)%len(pts)]
		cx := c[0]
		if i == len(pts)-1 {
			cx++
		}
		xx := x
		if xx < a[0] {
			xx++
		}
		if xx >= a[0] && xx <= cx {
			if cx == a[0] {
				return a[1]
			}
			return a[1] + (c[1]-a[1])*(xx-a[0])/(cx-a[0])
		}
	}
	return pts[0][1]
}
