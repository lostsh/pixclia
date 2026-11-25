package develop

import "math"

// mat3 is a row-major 3×3 matrix.
type mat3 [3][3]float64

// sRGBToXYZ converts linear sRGB (IEC 61966-2-1 primaries, D65 white) to
// CIE XYZ with Y = 1 for white.
var sRGBToXYZ = mat3{
	{0.4124564, 0.3575761, 0.1804375},
	{0.2126729, 0.7151522, 0.0721750},
	{0.0193339, 0.1191920, 0.9503041},
}

// d65 is the XYZ of the D65 white point (Y = 1), as implied by sRGBToXYZ.
var d65 = [3]float64{0.95047, 1, 1.08883}

func (a mat3) mul(b mat3) mat3 {
	var r mat3
	for i := range 3 {
		for j := range 3 {
			for k := range 3 {
				r[i][j] += a[i][k] * b[k][j]
			}
		}
	}
	return r
}

func (a mat3) apply(v [3]float64) [3]float64 {
	var r [3]float64
	for i := range 3 {
		r[i] = a[i][0]*v[0] + a[i][1]*v[1] + a[i][2]*v[2]
	}
	return r
}

func (a mat3) det() float64 {
	return a[0][0]*(a[1][1]*a[2][2]-a[1][2]*a[2][1]) -
		a[0][1]*(a[1][0]*a[2][2]-a[1][2]*a[2][0]) +
		a[0][2]*(a[1][0]*a[2][1]-a[1][1]*a[2][0])
}

// inverse returns the inverse and whether the matrix is invertible.
func (a mat3) inverse() (mat3, bool) {
	d := a.det()
	if math.Abs(d) < 1e-12 || math.IsNaN(d) {
		return mat3{}, false
	}
	var r mat3
	r[0][0] = (a[1][1]*a[2][2] - a[1][2]*a[2][1]) / d
	r[0][1] = (a[0][2]*a[2][1] - a[0][1]*a[2][2]) / d
	r[0][2] = (a[0][1]*a[1][2] - a[0][2]*a[1][1]) / d
	r[1][0] = (a[1][2]*a[2][0] - a[1][0]*a[2][2]) / d
	r[1][1] = (a[0][0]*a[2][2] - a[0][2]*a[2][0]) / d
	r[1][2] = (a[0][2]*a[1][0] - a[0][0]*a[1][2]) / d
	r[2][0] = (a[1][0]*a[2][1] - a[1][1]*a[2][0]) / d
	r[2][1] = (a[0][1]*a[2][0] - a[0][0]*a[2][1]) / d
	r[2][2] = (a[0][0]*a[1][1] - a[0][1]*a[1][0]) / d
	return r, true
}

func (a mat3) isZero() bool { return a == mat3{} }

// camToSRGB builds the matrix taking white-balanced camera RGB to linear
// sRGB from a DNG-style XYZ→camera matrix xyzToCam.
//
// camFromSRGB = xyzToCam · sRGBToXYZ maps sRGB to camera RGB. Each row is
// scaled so that sRGB white (1,1,1) maps to camera (1,1,1): this is the
// "white normalisation", and it is exactly what white balance multipliers
// do to the camera data (they make the illuminant's white (1,1,1)). The
// inverse then maps white-balanced camera RGB to sRGB with camera white
// landing on sRGB white whatever the illuminant was. The row scales are the
// D65 ("daylight") multipliers, see daylightWB. It reports false if the
// matrix is degenerate.
func camToSRGB(xyzToCam mat3) (mat3, bool) {
	c := xyzToCam.mul(sRGBToXYZ)
	for i := range 3 {
		s := c[i][0] + c[i][1] + c[i][2]
		if !(s > 1e-9) {
			return mat3{}, false
		}
		for j := range 3 {
			c[i][j] /= s
		}
	}
	return c.inverse()
}

// whiteMultipliers returns the white balance multipliers (G = 1) that make
// a light of chromaticity XYZ neutral, given the XYZ→camera matrix: the
// camera's response to that light is xyzToCam·XYZ and each channel is
// scaled by its inverse.
func whiteMultipliers(xyzToCam mat3, xyz [3]float64) ([3]float64, bool) {
	cam := xyzToCam.apply(xyz)
	if !(cam[0] > 0 && cam[1] > 0 && cam[2] > 0) {
		return [3]float64{}, false
	}
	return [3]float64{cam[1] / cam[0], 1, cam[1] / cam[2]}, true
}

// xyToXYZ converts a chromaticity to XYZ with Y = 1.
func xyToXYZ(x, y float64) [3]float64 {
	return [3]float64{x / y, 1, (1 - x - y) / y}
}

// cctToXY returns the chromaticity of a white light of correlated colour
// temperature t (kelvin) and tint (-100..100). As with the temperature
// slider of common raw editors, the values describe the light being
// corrected: a positive tint assumes a greener light, so the corrected
// image turns more magenta.
//
// Below 4000 K it follows the Planckian locus (Kang et al. 2002 cubic
// approximation, valid 1667-25000 K), above 5000 K the CIE daylight locus
// (CIE 15:2004, valid 4000-25000 K), blending the two in CIE 1960 uv in
// between so the mapping is continuous. Tint moves perpendicular to the
// Planckian locus in uv by Duv = tint·0.0002 (tint 100 ≈ Duv 0.02,
// about the range of common editors).
func cctToXY(t, tint float64) (x, y float64) {
	t = math.Min(math.Max(t, 1700), 25000)
	locus := func(t float64) (u, v float64) {
		px, py := planckXY(t)
		pu, pv := xyToUV(px, py)
		if t <= 4000 {
			return pu, pv
		}
		dx, dy := daylightXY(t)
		du, dv := xyToUV(dx, dy)
		if t >= 5000 {
			return du, dv
		}
		f := (t - 4000) / 1000
		return pu + f*(du-pu), pv + f*(dv-pv)
	}
	u, v := locus(t)
	if tint != 0 {
		// Normal to the Planckian locus, pointing toward green (+v).
		u1, v1 := xyToUV(planckXY(t - 10))
		u2, v2 := xyToUV(planckXY(t + 10))
		nu, nv := v2-v1, -(u2 - u1)
		if nv < 0 {
			nu, nv = -nu, -nv
		}
		n := math.Hypot(nu, nv)
		duv := tint * 0.0002
		u += duv * nu / n
		v += duv * nv / n
	}
	return uvToXY(u, v)
}

func planckXY(t float64) (x, y float64) {
	t2, t3 := t*t, t*t*t
	if t <= 4000 {
		x = -0.2661239e9/t3 - 0.2343589e6/t2 + 0.8776956e3/t + 0.179910
	} else {
		x = -3.0258469e9/t3 + 2.1070379e6/t2 + 0.2226347e3/t + 0.240390
	}
	x2, x3 := x*x, x*x*x
	switch {
	case t <= 2222:
		y = -1.1063814*x3 - 1.34811020*x2 + 2.18555832*x - 0.20219683
	case t <= 4000:
		y = -0.9549476*x3 - 1.37418593*x2 + 2.09137015*x - 0.16748867
	default:
		y = 3.0817580*x3 - 5.87338670*x2 + 3.75112997*x - 0.37001483
	}
	return x, y
}

func daylightXY(t float64) (x, y float64) {
	t = math.Max(t, 4000)
	t2, t3 := t*t, t*t*t
	if t <= 7000 {
		x = -4.6070e9/t3 + 2.9678e6/t2 + 0.09911e3/t + 0.244063
	} else {
		x = -2.0064e9/t3 + 1.9018e6/t2 + 0.24748e3/t + 0.237040
	}
	return x, -3*x*x + 2.870*x - 0.275
}

func xyToUV(x, y float64) (u, v float64) {
	d := -2*x + 12*y + 3
	return 4 * x / d, 6 * y / d
}

func uvToXY(u, v float64) (x, y float64) {
	d := 2*u - 8*v + 4
	return 3 * u / d, 2 * v / d
}
