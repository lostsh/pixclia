package preset

import (
	"fmt"
	"math"
	"strings"
)

// Capture One styles (.costyle) are XML: an <SL Engine="..."> root holding
// <E K="key" V="value"/> entries, one per adjustment. Capture One does not
// publish the format, so the key names below come from inspecting public
// styles and are best effort; anything else that is not neutral is
// reported, so an unknown key is never silently dropped.

// coMetadata keys describe the style, not the edit.
var coMetadata = map[string]bool{
	"Name": true, "UUID": true, "Description": true, "StyleSource": true,
	"Author": true, "Copyright": true, "Version": true, "Engine": true,
}

// coDirect maps sliders that have a rawroom counterpart. scale converts
// the value; the "recovery" sliders work in the opposite direction to
// rawroom's highlights/whites sliders.
var coDirect = []struct {
	keys  []string
	param string
	scale float64
	exact bool
}{
	{[]string{"Exposure"}, "exposure", 1, true},
	{[]string{"Contrast"}, "contrast", 1, false},
	{[]string{"Saturation"}, "saturation", 1, false},
	{[]string{"HighlightRecovery", "Highlight", "HdrHighlight"}, "highlights", -1, false},
	{[]string{"ShadowRecovery", "Shadow", "HdrShadow"}, "shadows", 1, false},
	{[]string{"WhiteRecovery", "White", "HdrWhite"}, "whites", -1, false},
	{[]string{"BlackRecovery", "Black", "HdrBlack"}, "blacks", 1, false},
	{[]string{"Clarity", "ClarityAmount"}, "clarity", 1, false},
	{[]string{"ClarityStructure", "Structure"}, "texture", 1, false},
	{[]string{"Vibrance"}, "vibrance", 1, false},
}

// coBalance maps the colour balance wheels, stored as "r;g;b" gains.
var coBalance = map[string]string{
	"ColorBalance": "global", "ColorBalanceMaster": "global",
	"ColorBalanceShadow": "shadow", "ColorBalanceMidtone": "mid", "ColorBalanceHighlight": "high",
}

// coCurves maps the gradation curves, stored as "x,y;x,y;..." in 0..1.
var coCurves = map[string]string{
	"GradationCurve": "rgb", "GradationCurveRed": "r", "GradationCurveGreen": "g",
	"GradationCurveBlue": "b", "GradationCurveY": "luma",
}

// ParseCOStyle reads the key/value entries of a Capture One style. Nested
// structures (layers, masks) are listed in the second return value.
func ParseCOStyle(data []byte) (map[string]string, []string, []string, error) {
	root, err := parseXML(data)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("costyle: %w", err)
	}
	sl := root.find(func(n *node) bool { return n.name.Local == "SL" })
	if sl == nil {
		return nil, nil, nil, fmt.Errorf("costyle: no <SL> root; not a Capture One style")
	}
	kv := map[string]string{}
	var order, extra []string
	for _, c := range sl.children {
		if c.name.Local != "E" {
			extra = append(extra, fmt.Sprintf("<%s> (layers or masks; not supported)", c.name.Local))
			continue
		}
		var k, v string
		for _, a := range c.attr {
			switch a.Name.Local {
			case "K":
				k = a.Value
			case "V":
				v = a.Value
			}
		}
		if k == "" {
			continue
		}
		if _, dup := kv[k]; !dup {
			order = append(order, k)
		}
		kv[k] = strings.TrimSpace(v)
	}
	return kv, order, extra, nil
}

// ConvertCOStyle maps a Capture One style to rawroom parameters.
func ConvertCOStyle(data []byte) (*Result, error) {
	kv, order, extra, err := ParseCOStyle(data)
	if err != nil {
		return nil, err
	}
	b := newBuilder(kv["Name"])
	used := map[string]bool{}
	for _, d := range coDirect {
		for _, k := range d.keys {
			v, ok := kv[k]
			if !ok {
				continue
			}
			used[k] = true
			n, okn := parseNum(v)
			if !okn {
				b.warn("%s=%q is not a number; ignored", k, v)
				continue
			}
			b.set(d.param, n*d.scale, k)
			if !d.exact && n != 0 {
				b.warn("%s=%g mapped to %s=%g (Capture One's algorithm differs; approximate)", k, n, d.param, n*d.scale)
			}
			break
		}
	}
	if v, ok := kv["Brightness"]; ok {
		used["Brightness"] = true
		if n, okn := parseNum(v); !okn || n != 0 {
			b.warn("unsupported: Brightness=%s (Capture One midtone brightness; use exposure or a tone curve)", v)
		}
	}
	for _, k := range sortedKeys(coBalance) {
		zone := coBalance[k]
		v, ok := kv[k]
		if !ok {
			continue
		}
		used[k] = true
		g, err := numList(v, ";", 3)
		if err != nil {
			b.warn("%s=%q: %v; ignored", k, v, err)
			continue
		}
		h, s := gainsToGrade(g[0], g[1], g[2])
		if s > 0 {
			b.set("grade_"+zone+"_hue", h, k)
			b.set("grade_"+zone+"_sat", s, k)
			b.warn("%s=%s approximated as grade_%s hue=%g sat=%.0f", k, v, zone, h, s)
		}
	}

	// Curves, with levels folded into the rgb curve.
	pts := map[string][][2]float64{}
	for _, k := range sortedKeys(coCurves) {
		v, ok := kv[k]
		if !ok {
			continue
		}
		used[k] = true
		p, err := coCurve(v)
		if err != nil {
			b.warn("%s: %v; ignored", k, err)
			continue
		}
		pts[coCurves[k]] = p
	}
	if l, ok := pts["luma"]; ok {
		if _, has := pts["rgb"]; !has {
			pts["rgb"] = l
			b.warn("GradationCurveY (luma curve) applied as an rgb curve (approximate: it also changes saturation)")
		} else if !isIdentity(l) {
			b.warn("unsupported: GradationCurveY (luma curve) alongside GradationCurve; only the RGB curve is used")
		}
		delete(pts, "luma")
	}
	lv, hasLevels := coLevels(kv, used, b)
	if hasLevels {
		curve := pts["rgb"]
		out := make([][2]float64, 17)
		for i := range out {
			x := float64(i) / 16
			y := lv(x)
			if curve != nil {
				y = linInterp(curve, y)
			}
			out[i] = [2]float64{x, y}
		}
		pts["rgb"] = out
		b.warn("levels folded into the rgb curve (17 samples)")
	}
	for _, k := range []string{"rgb", "r", "g", "b"} {
		if p, ok := pts[k]; ok {
			b.curve(k, p)
		}
	}

	for _, k := range order {
		if used[k] || coMetadata[k] {
			continue
		}
		v := kv[k]
		if isCONeutral(v) {
			b.neutral = append(b.neutral, k)
		} else {
			b.warn("unsupported: %s=%s", k, v)
		}
	}
	for _, e := range extra {
		b.warn("unsupported: %s", e)
	}
	return b.finish(), nil
}

// isCONeutral reports values that have no effect: zero, empty, false,
// unit gains or an identity curve.
func isCONeutral(v string) bool {
	if v == "" || strings.EqualFold(v, "false") {
		return true
	}
	if n, ok := parseNum(v); ok {
		return n == 0
	}
	if g, err := numList(v, ";", 3); err == nil {
		return g[0] == 1 && g[1] == 1 && g[2] == 1
	}
	if p, err := coCurve(v); err == nil {
		return isIdentity(p)
	}
	return false
}

func isIdentity(p [][2]float64) bool {
	for _, q := range p {
		if math.Abs(q[0]-q[1]) > 1e-6 {
			return false
		}
	}
	return true
}

// numList parses n numbers separated by sep.
func numList(v, sep string, n int) ([]float64, error) {
	f := strings.Split(strings.Trim(v, sep+" "), sep)
	if len(f) != n {
		return nil, fmt.Errorf("want %d numbers", n)
	}
	out := make([]float64, n)
	for i, s := range f {
		x, ok := parseNum(s)
		if !ok {
			return nil, fmt.Errorf("bad number %q", s)
		}
		out[i] = x
	}
	return out, nil
}

// coCurve parses "x,y;x,y;..." points in 0..1.
func coCurve(v string) ([][2]float64, error) {
	var pts [][2]float64
	for _, pair := range strings.Split(strings.Trim(v, "; "), ";") {
		xy, err := numList(pair, ",", 2)
		if err != nil {
			return nil, fmt.Errorf("bad point %q", pair)
		}
		if xy[0] < 0 || xy[0] > 1 || xy[1] < 0 || xy[1] > 1 {
			return nil, fmt.Errorf("point (%g, %g) outside 0..1", xy[0], xy[1])
		}
		pts = append(pts, [2]float64{xy[0], xy[1]})
	}
	if len(pts) < 2 {
		return nil, fmt.Errorf("need at least two points")
	}
	return pts, nil
}

// coLevels reads the RGB levels as a function, from either one "Levels"
// entry "inLow;inHigh;gamma;outLow;outHigh" or separate LevelsInputLow,
// LevelsInputHigh, LevelsMidtone (gamma), LevelsOutputLow and
// LevelsOutputHigh entries. Values above 1 are taken as 0..255 code
// values. It reports false when no levels are set or they are neutral.
func coLevels(kv map[string]string, used map[string]bool, b *builder) (func(float64) float64, bool) {
	lv := [5]float64{0, 1, 1, 0, 1}
	found := false
	if v, ok := kv["Levels"]; ok {
		used["Levels"] = true
		l, err := numList(v, ";", 5)
		if err != nil {
			b.warn("Levels=%q: %v; ignored", v, err)
		} else {
			copy(lv[:], l)
			found = true
		}
	}
	for i, k := range []string{"LevelsInputLow", "LevelsInputHigh", "LevelsMidtone", "LevelsOutputLow", "LevelsOutputHigh"} {
		if v, ok := kv[k]; ok {
			used[k] = true
			if n, okn := parseNum(v); okn {
				lv[i] = n
				found = true
			} else {
				b.warn("%s=%q is not a number; ignored", k, v)
			}
		}
	}
	if !found {
		return nil, false
	}
	for _, i := range []int{0, 1, 3, 4} {
		if lv[i] > 1 {
			lv[i] /= 255
		}
	}
	inLo, inHi, gamma, outLo, outHi := lv[0], lv[1], lv[2], lv[3], lv[4]
	if inLo == 0 && inHi == 1 && gamma == 1 && outLo == 0 && outHi == 1 {
		return nil, false
	}
	if inHi <= inLo || gamma <= 0 {
		b.warn("levels (%g, %g, gamma %g) invalid; ignored", inLo, inHi, gamma)
		return nil, false
	}
	return func(x float64) float64 {
		t := math.Min(math.Max((x-inLo)/(inHi-inLo), 0), 1)
		return outLo + (outHi-outLo)*math.Pow(t, 1/gamma)
	}, true
}
