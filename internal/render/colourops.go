package render

import (
	"cmp"
	"math"
	"slices"

	"github.com/lostsh/rawroom/internal/colour"
)

// whiteBalance returns linear-light channel gains for relative temp/tint
// (-1..1), built in log2 space: temp tilts red against blue (slightly
// more strongly when cooling) and moves green against the red/blue mean;
// tint mainly moves blue and red against green. Green (72% of
// luminance) is kept at gain 1, so luminance stays roughly constant.
// Coefficients were fitted to the reference tool's measured per-channel
// gains on real photos.
func whiteBalance(temp, tint float32) (gr, gg, gb float32) {
	rb := 3.25*temp - 1.15*tint // log2(R/B)
	if temp < 0 {
		rb -= 1.5 * temp * temp
	}
	gm := temp - tint // log2(G / sqrt(R·B))
	return fastExp2(rb/2 - gm), 1, fastExp2(-rb/2 - gm)
}

// saturate scales the colour of a linear-light pixel around its
// luminance (so luminance is unchanged).
// Vibrance weights the boost by how muted the pixel is, so already
// saturated colours are protected.
func saturate(r, g, b, sat, vib float32) (float32, float32, float32) {
	l := colour.Luma(r, g, b)
	f := 1 + sat
	if vib != 0 {
		// Saturation measured on perceptual (square-root) values:
		// 1 - sqrt(min)/sqrt(max).
		s := float32(0)
		if mx := max(r, g, b); mx > 1e-6 {
			s = 1 - float32(math.Sqrt(float64(max(min(r, g, b), 0)/mx)))
		}
		m := 1 - s
		if vib > 0 {
			f *= 1 + 2*vib*m*m
		} else {
			f *= 1 + vib*m
		}
	}
	f = max(f, 0)
	return l + (r-l)*f, l + (g-l)*f, l + (b-l)*f
}

// hslAdjust holds per-band hue/sat/lum adjustments (-1..1).
type hslAdjust struct {
	hue, sat, lum [8]float32
}

// bandWeights spreads a hue over the two neighbouring band centres with a
// smoothstep cross-fade, so the eight weights always sum to 1.
func bandWeights(h float32) (i, j int, wi, wj float32) {
	n := len(HSLBands)
	for k := 0; k < n; k++ {
		c0 := HSLBands[k].Centre
		c1 := HSLBands[(k+1)%n].Centre
		if k == n-1 {
			c1 += 360
		}
		hh := h
		if hh < c0 {
			hh += 360
		}
		if hh >= c0 && hh < c1 {
			t := smoothstep(0, 1, (hh-c0)/(c1-c0))
			return k, (k + 1) % n, 1 - t, t
		}
	}
	return 0, 0, 1, 0
}

// apply runs the HSL adjustment on a gamma-space pixel in HSV space.
// Effects fade in with saturation so neutral pixels are untouched. Hue
// ±1 = ±30°, sat scales HSV saturation (value is kept, so desaturating
// lifts the weaker channels), lum scales value by up to ±60%.
func (a *hslAdjust) apply(r, g, b float32) (float32, float32, float32) {
	h, s, v := colour.RGBToHSV(clamp01(r), clamp01(g), clamp01(b))
	protect := smoothstep(0.02, 0.15, s)
	if protect == 0 {
		return r, g, b
	}
	i, j, wi, wj := bandWeights(h)
	dh := (wi*a.hue[i] + wj*a.hue[j]) * 30 * protect
	ds := (wi*a.sat[i] + wj*a.sat[j]) * protect
	dl := (wi*a.lum[i] + wj*a.lum[j]) * protect
	return colour.HSVToRGB(h+dh, clamp01(s*(1+ds)), v*(1+0.6*dl))
}

// grading tints shadows / midtones / highlights (and the whole image)
// toward a hue with a luma-neutral offset, plus optional lightness.
type grading struct {
	off     [4][3]float32 // chroma offset per zone (shadow, mid, high, global)
	lum     [4]float32
	split   float32 // luma where shadows hand over to highlights
	overlap float32 // half-width of the transition
}

func newGrading(p *Params) *grading {
	gr := &grading{}
	any := false
	for z, name := range GradeZones {
		h := float32(p.Get("grade_" + name + "_hue"))
		s := float32(p.Get("grade_"+name+"_sat")) / 100
		l := float32(p.Get("grade_"+name+"_lum")) / 100
		if s == 0 && l == 0 {
			continue
		}
		any = true
		r, g, b := colour.HSVToRGB(h, 1, 1)
		y := colour.Luma(r, g, b)
		const strength = 0.25 // full saturation shifts channels by up to ~0.2
		gr.off[z] = [3]float32{(r - y) * s * strength, (g - y) * s * strength, (b - y) * s * strength}
		gr.lum[z] = l * 0.1
	}
	if !any {
		return nil
	}
	gr.split = 0.5 - float32(p.Get("grade_balance"))/100*0.3
	gr.overlap = 0.02 + float32(p.Get("grade_blend"))/100*0.26
	return gr
}

// weights returns the shadow, mid and highlight zone weights for a luma.
func (gr *grading) weights(l float32) (ws, wm, wh float32) {
	ws = 1 - smoothstep(0, gr.split+gr.overlap, l)
	wh = smoothstep(gr.split-gr.overlap, 1, l)
	if t := ws + wh; t > 1 {
		ws, wh = ws/t, wh/t
	}
	return ws, 1 - ws - wh, wh
}

func (gr *grading) apply(r, g, b float32) (float32, float32, float32) {
	ws, wm, wh := gr.weights(clamp01(colour.Luma(r, g, b)))
	w := [4]float32{ws, wm, wh, 1}
	for z := range w {
		o := gr.off[z]
		d := gr.lum[z]
		r += w[z] * (o[0] + d)
		g += w[z] * (o[1] + d)
		b += w[z] * (o[2] + d)
	}
	return r, g, b
}

// curveSet holds the combined (master then channel) tone curves as LUTs
// for red, green and blue.
type curveSet [3]lut1D

func newCurveSet(c Curves) (*curveSet, error) {
	if isIdentity(c.RGB) && isIdentity(c.R) && isIdentity(c.G) && isIdentity(c.B) {
		return nil, nil
	}
	master, err := splineFunc(c.RGB)
	if err != nil {
		return nil, err
	}
	cs := &curveSet{}
	for i, pts := range [][][2]float64{c.R, c.G, c.B} {
		ch, err := splineFunc(pts)
		if err != nil {
			return nil, err
		}
		cs[i] = makeLUT(func(x float64) float64 { return ch(master(x)) })
	}
	return cs, nil
}

func isIdentity(pts [][2]float64) bool {
	for _, p := range pts {
		if math.Abs(p[0]-p[1]) > 1e-9 {
			return false
		}
	}
	return true
}

// splineFunc returns a clamped natural spline through pts (identity when
// empty). When the points are non-decreasing the result is forced to be
// monotone, so spline overshoot cannot invert tones.
func splineFunc(pts [][2]float64) (func(float64) float64, error) {
	if len(pts) == 0 {
		return func(x float64) float64 { return x }, nil
	}
	s, err := colour.NewSpline(pts)
	if err != nil {
		return nil, err
	}
	sorted := slices.Clone(pts)
	slices.SortFunc(sorted, func(a, b [2]float64) int { return cmp.Compare(a[0], b[0]) })
	monotone := true
	for i := 1; i < len(sorted); i++ {
		if sorted[i][1] < sorted[i-1][1] {
			monotone = false
		}
	}
	if !monotone {
		return func(x float64) float64 { return math.Min(math.Max(s.Eval(x), 0), 1) }, nil
	}
	// Tabulate with a running maximum to remove any overshoot dips.
	t := make([]float64, lutN+1)
	run := math.Inf(-1)
	for i := range t {
		run = math.Max(run, s.Eval(float64(i)/lutN))
		t[i] = math.Min(math.Max(run, 0), 1)
	}
	return func(x float64) float64 {
		f := math.Min(math.Max(x, 0), 1) * lutN
		i := min(int(f), lutN-1)
		return t[i] + (t[i+1]-t[i])*(f-float64(i))
	}, nil
}
