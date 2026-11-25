package render

import "math"

// fastLog2 approximates log2(x) for x > 0 with ~1e-6 absolute error. The
// exponent comes from the float bits; the mantissa m in [sqrt(1/2), sqrt(2))
// uses the series ln(m) = 2*atanh(t), t = (m-1)/(m+1), |t| < 0.172.
func fastLog2(x float32) float32 {
	if x <= 0 {
		return -126
	}
	bits := math.Float32bits(x)
	e := int32(bits>>23&0xFF) - 127
	m := math.Float32frombits(bits&0x007FFFFF | 0x3F800000) // [1, 2)
	if m > math.Sqrt2 {
		m *= 0.5
		e++
	}
	t := (m - 1) / (m + 1)
	t2 := t * t
	ln := 2 * t * (1 + t2*(1.0/3+t2*(1.0/5+t2*(1.0/7))))
	return float32(e) + ln*math.Log2E
}

// fastExp2 approximates 2^x with ~3e-6 relative error: integer part via the
// float exponent, fractional part via a degree-5 Taylor series of e^y
// centred on the interval (|y| <= ln2/2).
func fastExp2(x float32) float32 {
	if x < -126 {
		return 0
	}
	if x > 126 {
		x = 126
	}
	i := int32(x) // truncates toward zero; make it a floor
	if x < float32(i) {
		i--
	}
	y := (x - float32(i) - 0.5) * math.Ln2
	p := 1 + y*(1+y*(1.0/2+y*(1.0/6+y*(1.0/24+y*(1.0/120)))))
	scale := math.Float32frombits(uint32(i+127) << 23)
	return p * scale * math.Sqrt2
}

// smoothstep is the cubic Hermite step: 0 below e0, 1 above e1.
func smoothstep(e0, e1, x float32) float32 {
	t := clamp01((x - e0) / (e1 - e0))
	return t * t * (3 - 2*t)
}

// clamp01 uses plain comparisons: the min/max builtins must handle NaN
// and compile to noticeably slower code in hot loops.
func clamp01(x float32) float32 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

func lerp(a, b, t float32) float32 { return a + (b-a)*t }

// lut1D is a uniformly sampled function on [0,1], read with linear
// interpolation (inputs are clamped).
type lut1D []float32

const lutN = 4096

func makeLUT(f func(x float64) float64) lut1D {
	t := make(lut1D, lutN+2)
	for i := range t {
		t[i] = float32(f(float64(i) / lutN))
	}
	return t
}

func (t lut1D) at(x float32) float32 {
	f := clamp01(x) * lutN
	i := int(f)
	return t[i] + (t[i+1]-t[i])*(f-float32(i))
}
