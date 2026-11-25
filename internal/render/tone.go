package render

import "math"

// exposureCurve returns the per-channel exposure function for ev stops
// (linear light). Darkening is a plain gain. Brightening uses a
// generalised Reinhard shoulder y = Gx / (1 + (G^p - 1) x^p)^(1/p): slope
// G in the shadows, and the brightest input 1.0 maps exactly onto 1.0, so
// highlights roll off instead of clipping. Because the shoulder already
// compresses the midtones, the toe gain G is 2^(1.42·ev), which puts
// mid-grey close to +ev stops (constants calibrated against the reference
// tool's measured response on a grey ramp).
func exposureCurve(ev float32) func(float32) float32 {
	if ev == 0 {
		return func(x float32) float32 { return x }
	}
	if ev < 0 {
		gain := fastExp2(1.1 * ev)
		return func(x float32) float32 { return x * gain }
	}
	g := math.Exp2(1.42 * float64(ev))
	const p = 1.15
	gp := math.Pow(g, p) - 1
	f := func(x float64) float64 {
		if x <= 0 {
			return 0
		}
		return g * x / math.Pow(1+gp*math.Pow(x, p), 1/p)
	}
	// Tabulate on [0, 4]: white-balance gains can push channels above 1.
	const span = 4
	table := makeLUT(func(u float64) float64 { return f(u * span) })
	return func(x float32) float32 {
		if x > span {
			return float32(f(float64(x)))
		}
		return table.at(x / span)
	}
}

// contrastCurve maps gamma-space values. Positive c is a normalised
// logistic S-curve around mid-grey (endpoints fixed, mid slope ≈
// (k/4)/tanh(k/4)); negative c compresses the range linearly toward
// mid-grey, lifting blacks and dimming whites (a faded look).
func contrastCurve(c float64) func(float64) float64 {
	if c < 0 {
		s := 1 + 0.17*c
		return func(x float64) float64 { return 0.5 + (x-0.5)*s }
	}
	k := c * 7
	if k < 1e-4 {
		return func(x float64) float64 { return x }
	}
	sig := func(t float64) float64 { return 1 / (1 + math.Exp(-t)) }
	lo, hi := sig(-k/2), sig(k/2)
	return func(x float64) float64 { return (sig(k*(x-0.5)) - lo) / (hi - lo) }
}

// whitesBlacks is a levels adjustment in gamma space. Positive whites
// lowers the input white point (brightens, may clip); negative whites
// lowers the output white. Positive blacks raises the output black;
// negative blacks raises the input black point (crushes shadows).
func whitesBlacks(w, b float64) func(float64) float64 {
	return func(x float64) float64 {
		if w > 0 {
			x /= 1 - 0.23*w
		} else {
			x *= 1 + 0.12*w
		}
		if b > 0 {
			bp := 0.157 * b
			x = bp + x*(1-bp)
		} else {
			bp := -0.17 * b
			x = (x - bp) / (1 - bp)
		}
		return x
	}
}
