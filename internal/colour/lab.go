package colour

import "math"

// D65 reference white in XYZ (Y = 1).
const (
	whiteX = 0.95047
	whiteY = 1.0
	whiteZ = 1.08883
)

// LinearToLab converts linear sRGB (D65) to CIE L*a*b*.
func LinearToLab(r, g, b float64) (l, a, bb float64) {
	x := 0.4124564*r + 0.3575761*g + 0.1804375*b
	y := 0.2126729*r + 0.7151522*g + 0.0721750*b
	z := 0.0193339*r + 0.1191920*g + 0.9503041*b
	fx, fy, fz := labF(x/whiteX), labF(y/whiteY), labF(z/whiteZ)
	return 116*fy - 16, 500 * (fx - fy), 200 * (fy - fz)
}

// LabToLinear is the inverse of LinearToLab.
func LabToLinear(l, a, bb float64) (r, g, b float64) {
	fy := (l + 16) / 116
	fx := fy + a/500
	fz := fy - bb/200
	x, y, z := whiteX*labFInv(fx), whiteY*labFInv(fy), whiteZ*labFInv(fz)
	r = 3.2404542*x - 1.5371385*y - 0.4985314*z
	g = -0.9692660*x + 1.8760108*y + 0.0415560*z
	b = 0.0556434*x - 0.2040259*y + 1.0572252*z
	return
}

const labEps = 216.0 / 24389.0
const labKappa = 24389.0 / 27.0

func labF(t float64) float64 {
	if t > labEps {
		return math.Cbrt(t)
	}
	return (labKappa*t + 16) / 116
}

func labFInv(f float64) float64 {
	if f3 := f * f * f; f3 > labEps {
		return f3
	}
	return (116*f - 16) / labKappa
}

// DeltaE76 is the Euclidean distance between two Lab colours.
func DeltaE76(l1, a1, b1, l2, a2, b2 float64) float64 {
	return math.Sqrt((l1-l2)*(l1-l2) + (a1-a2)*(a1-a2) + (b1-b2)*(b1-b2))
}
