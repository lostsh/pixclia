package icc

import (
	"fmt"
	"math"
)

// Mat3 is a 3×3 matrix applied to column vectors: out = M·in.
type Mat3 [3][3]float64

// Mul returns m·n.
func (m Mat3) Mul(n Mat3) Mat3 {
	var o Mat3
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			o[i][j] = m[i][0]*n[0][j] + m[i][1]*n[1][j] + m[i][2]*n[2][j]
		}
	}
	return o
}

// Apply returns m·v.
func (m Mat3) Apply(v [3]float64) [3]float64 {
	return [3]float64{
		m[0][0]*v[0] + m[0][1]*v[1] + m[0][2]*v[2],
		m[1][0]*v[0] + m[1][1]*v[1] + m[1][2]*v[2],
		m[2][0]*v[0] + m[2][1]*v[1] + m[2][2]*v[2],
	}
}

// Inv returns the inverse of m (the zero matrix when m is singular).
func (m Mat3) Inv() Mat3 {
	a, b, c := m[0][0], m[0][1], m[0][2]
	d, e, f := m[1][0], m[1][1], m[1][2]
	g, h, k := m[2][0], m[2][1], m[2][2]
	A, B, C := e*k-f*h, -(d*k - f*g), d*h-e*g
	det := a*A + b*B + c*C
	if det == 0 {
		return Mat3{}
	}
	s := 1 / det
	return Mat3{
		{A * s, -(b*k - c*h) * s, (b*f - c*e) * s},
		{B * s, (a*k - c*g) * s, -(a*f - c*d) * s},
		{C * s, -(a*h - b*g) * s, (a*e - b*d) * s},
	}
}

// Identity3 is the identity matrix.
var Identity3 = Mat3{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}

// Space is an RGB colour space defined by primaries and a white point.
// Its matrices relate linear (not transfer-encoded) RGB to CIE XYZ with
// Y = 1 for white.
type Space int

const (
	// SRGB is IEC 61966-2-1 (the same primaries as Rec. 709), D65.
	SRGB Space = iota
	// DisplayP3 is Apple's Display P3: DCI-P3 primaries, D65 white, sRGB
	// transfer curve. iPhone photos are tagged with it.
	DisplayP3
	// AdobeRGB is Adobe RGB (1998), D65.
	AdobeRGB
	// ProPhoto is ROMM RGB (ISO 22028-2), D50 white.
	ProPhoto
	// Rec2020 is ITU-R BT.2020, D65.
	Rec2020
)

type spaceDef struct {
	name     string
	xy       [3][2]float64 // r, g, b chromaticities
	whiteXY  [2]float64
	whiteXYZ [3]float64 // overrides whiteXY when set
}

// D65 and D50 as chromaticities (CIE 15 / the specifications of each
// space use these four-digit values).
var (
	xyD65 = [2]float64{0.3127, 0.3290}
	xyD50 = [2]float64{0.3457, 0.3585}
)

var spaces = [...]spaceDef{
	SRGB:      {"sRGB", [3][2]float64{{0.64, 0.33}, {0.30, 0.60}, {0.15, 0.06}}, xyD65, [3]float64{}},
	DisplayP3: {"Display P3", [3][2]float64{{0.680, 0.320}, {0.265, 0.690}, {0.150, 0.060}}, xyD65, [3]float64{}},
	AdobeRGB:  {"Adobe RGB (1998)", [3][2]float64{{0.64, 0.33}, {0.21, 0.71}, {0.15, 0.06}}, xyD65, [3]float64{}},
	// ProPhoto's white is the ICC PCS D50 (0.9642, 1, 0.8249) rather than
	// the four-digit chromaticity, so the matrix matches the ProPhoto ICC
	// profiles that Lightroom and Photoshop embed, and ISO 22028-2.
	ProPhoto: {"ProPhoto RGB", [3][2]float64{{0.7347, 0.2653}, {0.1596, 0.8404}, {0.0366, 0.0001}}, xyD50, pcsD50},
	Rec2020:  {"Rec. 2020", [3][2]float64{{0.708, 0.292}, {0.170, 0.797}, {0.131, 0.046}}, xyD65, [3]float64{}},
}

func (s Space) String() string {
	if int(s) < len(spaces) {
		return spaces[s].name
	}
	return fmt.Sprintf("Space(%d)", int(s))
}

func xyToXYZ(xy [2]float64) [3]float64 {
	return [3]float64{xy[0] / xy[1], 1, (1 - xy[0] - xy[1]) / xy[1]}
}

// White returns the XYZ white point of s (Y = 1).
func (s Space) White() [3]float64 {
	if w := spaces[s].whiteXYZ; w != ([3]float64{}) {
		return w
	}
	return xyToXYZ(spaces[s].whiteXY)
}

// RGBToXYZ returns the matrix from linear RGB in s to XYZ relative to the
// space's own white (D65, or D50 for ProPhoto). It is derived from the
// primaries the usual way (SMPTE RP 177): the primaries' XYZ columns are
// scaled so that RGB (1,1,1) lands on the white point.
func RGBToXYZ(s Space) Mat3 {
	d := spaces[s]
	var p Mat3
	for c := 0; c < 3; c++ {
		v := xyToXYZ(d.xy[c])
		for i := 0; i < 3; i++ {
			p[i][c] = v[i]
		}
	}
	w := s.White()
	k := p.Inv().Apply(w)
	for i := 0; i < 3; i++ {
		for c := 0; c < 3; c++ {
			p[i][c] *= k[c]
		}
	}
	return p
}

// XYZToRGB is the inverse of RGBToXYZ.
func XYZToRGB(s Space) Mat3 { return RGBToXYZ(s).Inv() }

// bradfordM is the Bradford cone response matrix (Lam 1985, as used by
// ICC.1 Annex E and most CMMs).
var bradfordM = Mat3{
	{0.8951, 0.2664, -0.1614},
	{-0.7502, 1.7135, 0.0367},
	{0.0389, -0.0685, 1.0296},
}

// Bradford returns the chromatic adaptation matrix from XYZ under white
// src to XYZ under white dst.
func Bradford(src, dst [3]float64) Mat3 {
	s := bradfordM.Apply(src)
	d := bradfordM.Apply(dst)
	scale := Mat3{{d[0] / s[0], 0, 0}, {0, d[1] / s[1], 0}, {0, 0, d[2] / s[2]}}
	return bradfordM.Inv().Mul(scale).Mul(bradfordM)
}

// Matrix returns the matrix converting linear RGB in from to linear RGB
// in to. When the white points differ (ProPhoto's D50 against the D65
// spaces) the colours are adapted with Bradford, so white maps to white.
func Matrix(from, to Space) Mat3 {
	m := RGBToXYZ(from)
	if wf, wt := from.White(), to.White(); !near3(wf, wt, 1e-12) {
		m = Bradford(wf, wt).Mul(m)
	}
	return XYZToRGB(to).Mul(m)
}

func near3(a, b [3]float64, tol float64) bool {
	for i := range a {
		if math.Abs(a[i]-b[i]) > tol {
			return false
		}
	}
	return true
}
