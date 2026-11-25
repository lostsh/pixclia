package develop

import (
	"math"

	"github.com/lostsh/pixclia/internal/raw"
)

// DNG camera profiles, written from the Adobe DNG Specification 1.7,
// chapter 6 ("Mapping Camera Color Space to CIE XYZ Space").
//
// A DNG carries one to three calibrations, each a ColorMatrix (XYZ →
// reference camera) measured under a known illuminant, optionally with a
// CameraCalibration (reference → this camera) and a ForwardMatrix
// (white-balanced camera → XYZ D50). The matrices for a scene are
// interpolated between the two calibrations bracketing the correlated
// colour temperature of the scene's white, linearly in inverse
// temperature (clamped outside the range). The white is known as a camera
// neutral (AsShotNeutral, or the neutral of the chosen white balance), so
// its chromaticity is found iteratively: guess D50, interpolate the
// matrices for its temperature, map the neutral to XYZ, repeat.
//
// Camera → XYZ D50 is then
//   - with ForwardMatrix: FM · D · (AB·CC)⁻¹, D = diag(1 / ((AB·CC)⁻¹ ·
//     neutral)), so the neutral maps to D50 white;
//   - without: Bradford(white → D50) · (AB·CC·CM)⁻¹.
//
// and XYZ D50 → linear sRGB adds a Bradford D50 → D65 adaptation.

type dngCal struct {
	t      float64 // kelvin, 0 if unknown
	cm, cc mat3    // cc is identity when absent
	fm     mat3    // zero when absent
}

// dngProfile is a parsed camera profile.
type dngProfile struct {
	cals  []dngCal
	ab    mat3 // AnalogBalance as a diagonal matrix
	hasFM bool
}

var identity3 = mat3{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}

// newDNGProfile returns the profile of im, or nil when im has no usable
// DNG calibration.
func newDNGProfile(im *raw.Image) *dngProfile {
	pr := &dngProfile{ab: identity3, hasFM: true}
	if a := im.AnalogBalance; a[0] > 0 && a[1] > 0 && a[2] > 0 {
		pr.ab = mat3{{a[0], 0, 0}, {0, a[1], 0}, {0, 0, a[2]}}
	}
	for _, c := range im.Calibrations {
		cm := mat3(c.ColorMatrix)
		if _, ok := cm.inverse(); !ok {
			continue
		}
		d := dngCal{t: c.Temperature, cm: cm, cc: identity3, fm: mat3(c.ForwardMatrix)}
		if cc := mat3(c.CameraCalibration); !cc.isZero() {
			if _, ok := cc.inverse(); ok {
				d.cc = cc
			}
		}
		if d.fm.isZero() {
			pr.hasFM = false
		}
		pr.cals = append(pr.cals, d)
	}
	if im.ProfileTables {
		// The ForwardMatrix of a profile with hue/sat or look tables is
		// fitted together with them (on the 7D Mark II sample it renders
		// far less saturated than the ColorMatrix: ΔE 7 against LibRaw
		// instead of 0.7). Without the tables, the ColorMatrix path is the
		// better colorimetric estimate.
		pr.hasFM = false
	}
	if len(pr.cals) == 0 {
		return nil
	}
	return pr
}

// interp returns CM, CC and FM for a white of temperature t (kelvin).
func (pr *dngProfile) interp(t float64) (cm, cc, fm mat3) {
	// The calibrations bracketing t (or the nearest one).
	lo, hi := -1, -1
	for i, c := range pr.cals {
		if c.t <= 0 {
			continue
		}
		if c.t <= t && (lo < 0 || c.t > pr.cals[lo].t) {
			lo = i
		}
		if c.t >= t && (hi < 0 || c.t < pr.cals[hi].t) {
			hi = i
		}
	}
	switch {
	case lo >= 0 && hi >= 0 && lo != hi:
		a, b := pr.cals[lo], pr.cals[hi]
		w := (1/t - 1/b.t) / (1/a.t - 1/b.t)
		return lerpMat(a.cm, b.cm, w), lerpMat(a.cc, b.cc, w), lerpMat(a.fm, b.fm, w)
	case lo >= 0:
		c := pr.cals[lo]
		return c.cm, c.cc, c.fm
	case hi >= 0:
		c := pr.cals[hi]
		return c.cm, c.cc, c.fm
	}
	c := pr.cals[len(pr.cals)-1]
	return c.cm, c.cc, c.fm
}

// lerpMat returns w·a + (1−w)·b.
func lerpMat(a, b mat3, w float64) mat3 {
	var r mat3
	for i := range 3 {
		for j := range 3 {
			r[i][j] = w*a[i][j] + (1-w)*b[i][j]
		}
	}
	return r
}

// xyzToCam returns AB·CC·CM for a white of chromaticity (x, y).
func (pr *dngProfile) xyzToCam(x, y float64) mat3 {
	cm, cc, _ := pr.interp(xyToCCT(x, y))
	return pr.ab.mul(cc).mul(cm)
}

// neutralToXY finds the chromaticity of the white whose camera response
// is the neutral n (DNG specification chapter 6, iterative).
func (pr *dngProfile) neutralToXY(n [3]float64) (x, y float64, ok bool) {
	x, y = 0.3457, 0.3585 // D50
	for i := range 50 {
		inv, good := pr.xyzToCam(x, y).inverse()
		if !good {
			return 0, 0, false
		}
		xyz := inv.apply(n)
		s := xyz[0] + xyz[1] + xyz[2]
		if !(s > 0) || !(xyz[1] > 0) {
			return 0, 0, false
		}
		nx, ny := xyz[0]/s, xyz[1]/s
		if math.Abs(nx-x)+math.Abs(ny-y) < 1e-9 {
			return nx, ny, true
		}
		if i < 40 {
			x, y = nx, ny
		} else {
			// Still moving: average, which settles an oscillation.
			x, y = (x+nx)/2, (y+ny)/2
		}
	}
	return x, y, true
}

// camToXYZD50 returns the matrix taking (not white-balanced) camera values
// to XYZ D50 for the camera neutral n.
func (pr *dngProfile) camToXYZD50(n [3]float64) (mat3, bool) {
	x, y, ok := pr.neutralToXY(n)
	if !ok {
		return mat3{}, false
	}
	cm, cc, fm := pr.interp(xyToCCT(x, y))
	abcc := pr.ab.mul(cc)
	if pr.hasFM {
		inv, ok := abcc.inverse()
		if !ok {
			return mat3{}, false
		}
		ref := inv.apply(n)
		if !(ref[0] > 0 && ref[1] > 0 && ref[2] > 0) {
			return mat3{}, false
		}
		d := mat3{{1 / ref[0], 0, 0}, {0, 1 / ref[1], 0}, {0, 0, 1 / ref[2]}}
		return fm.mul(d).mul(inv), true
	}
	inv, ok := abcc.mul(cm).inverse()
	if !ok {
		return mat3{}, false
	}
	return bradford(xyToXYZ(x, y), d50).mul(inv), true
}

// rgbFromCam returns the matrix taking white-balanced camera values (raw
// values multiplied by mul) to linear sRGB, normalised so that camera
// white (1,1,1) has luminance 1, as camToSRGB does for the D65 path.
func (pr *dngProfile) rgbFromCam(mul [3]float64) (mat3, bool) {
	n := [3]float64{1 / mul[0], 1 / mul[1], 1 / mul[2]}
	m, ok := pr.camToXYZD50(n)
	if !ok {
		return mat3{}, false
	}
	xyzToSRGB, _ := sRGBToXYZ.inverse()
	r := xyzToSRGB.mul(bradford(d50, d65)).mul(m).mul(mat3{{n[0], 0, 0}, {0, n[1], 0}, {0, 0, n[2]}})
	w := r.apply([3]float64{1, 1, 1})
	yw := sRGBToXYZ[1][0]*w[0] + sRGBToXYZ[1][1]*w[1] + sRGBToXYZ[1][2]*w[2]
	if !(yw > 1e-9) {
		return mat3{}, false
	}
	for i := range 3 {
		for j := range 3 {
			r[i][j] /= yw
		}
	}
	return r, true
}

// d50 is the XYZ of the ICC D50 white (Y = 1), the DNG profile connection
// space white.
var d50 = [3]float64{0.96422, 1, 0.82521}

// bradfordM is the Bradford cone response matrix (Lam 1985).
var bradfordM = mat3{
	{0.8951, 0.2664, -0.1614},
	{-0.7502, 1.7135, 0.0367},
	{0.0389, -0.0685, 1.0296},
}

// bradford returns the chromatic adaptation from white src to white dst
// (both XYZ).
func bradford(src, dst [3]float64) mat3 {
	s, d := bradfordM.apply(src), bradfordM.apply(dst)
	inv, _ := bradfordM.inverse()
	diag := mat3{{d[0] / s[0], 0, 0}, {0, d[1] / s[1], 0}, {0, 0, d[2] / s[2]}}
	return inv.mul(diag).mul(bradfordM)
}

// xyToCCT returns the correlated colour temperature of a chromaticity:
// the temperature of the nearest point of the Planckian locus in CIE 1960
// uv (the locus of cctToXY's planckXY, searched in mireds).
func xyToCCT(x, y float64) float64 {
	u, v := xyToUV(x, y)
	dist := func(mired float64) float64 {
		pu, pv := xyToUV(planckXY(1e6 / mired))
		return (pu-u)*(pu-u) + (pv-v)*(pv-v)
	}
	// Coarse scan over 1667-25000 K, then golden-section refinement.
	const lo, hi = 1e6 / 25000, 1e6 / 1667
	best, bd := lo, math.Inf(1)
	for m := lo; m <= hi; m += 5 {
		if d := dist(m); d < bd {
			best, bd = m, d
		}
	}
	a, b := max(lo, best-5), min(hi, best+5)
	const g = 0.6180339887498949
	for range 40 {
		c, d := b-g*(b-a), a+g*(b-a)
		if dist(c) < dist(d) {
			b = d
		} else {
			a = c
		}
	}
	return 1e6 / ((a + b) / 2)
}
