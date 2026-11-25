package develop

import "math"

// Base tone curve.
//
// Raw data is scene-referred: mid grey sits a few stops below sensor
// saturation and highlights recovered by reconstruction go above 1. The
// base curve makes it display-referred (0..1) the way a camera's JPEG
// engine does, so the edit pipeline (package render) starts from a
// pleasant, familiar rendering rather than flat linear data.
//
// The curve is a Naka-Rushton (Michaelis-Menten with an exponent) function,
// a sigmoid in log exposure:
//
//	f(x) = a·x^c / (x^c + k)
//
// c sets the mid-tone contrast (the slope in log-log space at mid grey is
// about c·k/(m^c+k)), k and a are solved so that f(0.18) = 0.18 (mid grey
// is kept: sRGB-encoded 0.46) and f(white) = 1, where white is the largest
// scene value the pipeline can produce (raw saturation after exposure, or
// the reconstructed highlights above it). The shoulder therefore rolls off
// smoothly into white instead of clipping.
//
// It is applied in linear sRGB as a mix of two renderings:
//   - per channel, like a camera JPEG engine: bright saturated colours
//     desaturate toward white as they approach the shoulder, which is what
//     viewers expect from photographic highlights and keeps every channel
//     within 0..1 without a gamut clip;
//   - on luminance with the RGB ratios kept (and fitted into 0..1 by
//     desaturating toward the curved luminance): hues do not shift in the
//     mid-tones (skin does not turn yellow, skies do not turn cyan).
//
// The mix weight is curveLumaMix.
const (
	curveContrast = 1.18
	curveMid      = 0.18
	curveLumaMix  = 0.4
)

// baseCurve is f tabulated for fast evaluation. Entries are spaced by the
// top bits of the float32 representation of x (a piecewise-linear log
// scale: lutSteps per octave), so the table is accurate from deep shadows
// to the white point with a few thousand entries.
type baseCurve struct {
	lut     []float32
	base    uint32  // float bits >> lutShift of the first entry
	xmin    float32 // below: linear segment through 0
	slope0  float32 // f(xmin)/xmin
	xmax    float32 // at or above: 1
	linear  bool    // identity (Base: "linear")
	lumaMix float32
}

const lutShift = 16 // 7 mantissa bits: 128 entries per octave

func newBaseCurve(white float64, linear bool) *baseCurve {
	if linear {
		return &baseCurve{linear: true}
	}
	white = math.Max(white, 1)
	c, m := curveContrast, curveMid
	r := math.Pow(m/white, c)
	mc := math.Pow(m, c)
	k := (1 - m) * mc / (m - r)
	wc := math.Pow(white, c)
	a := (wc + k) / wc
	f := func(x float64) float64 {
		xc := math.Pow(x, c)
		return a * xc / (xc + k)
	}
	bc := &baseCurve{xmin: 1.0 / (1 << 14), xmax: float32(white), lumaMix: curveLumaMix}
	bc.slope0 = float32(f(float64(bc.xmin))) / bc.xmin
	bc.base = math.Float32bits(bc.xmin) >> lutShift
	top := math.Float32bits(bc.xmax)>>lutShift + 2
	bc.lut = make([]float32, top-bc.base+1)
	for i := range bc.lut {
		x := math.Float32frombits((bc.base + uint32(i)) << lutShift)
		bc.lut[i] = float32(math.Min(f(float64(x)), 1))
	}
	return bc
}

// at evaluates the curve (x ≥ 0 expected; negative gives 0).
func (bc *baseCurve) at(x float32) float32 {
	if x < bc.xmin {
		return pos(x) * bc.slope0
	}
	if x >= bc.xmax {
		return 1
	}
	bits := math.Float32bits(x)
	i := bits>>lutShift - bc.base
	fr := float32(bits&(1<<lutShift-1)) * (1.0 / (1 << lutShift))
	lo := bc.lut[i]
	return lo + fr*(bc.lut[i+1]-lo)
}
