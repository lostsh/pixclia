// Package colour holds the colour-science building blocks used by the
// renderer: the sRGB transfer function, HSV and CIE Lab conversions and a
// natural cubic spline for tone curves.
package colour

import "math"

// SRGBToLinear applies the inverse sRGB transfer function (IEC 61966-2-1).
func SRGBToLinear(v float64) float64 {
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

// LinearToSRGB applies the forward sRGB transfer function.
func LinearToSRGB(v float64) float64 {
	if v <= 0.0031308 {
		return v * 12.92
	}
	return 1.055*math.Pow(v, 1/2.4) - 0.055
}

// Decode8 maps an 8-bit sRGB code value to linear light.
var Decode8 [256]float32

// Tables for fast float32 conversion on [0,1] with linear interpolation.
// 4096 segments keep the interpolation error below 0.01 of an 8-bit level.
const lutSize = 4096

var toGammaLUT, toLinearLUT [lutSize + 2]float32

func init() {
	for i := range Decode8 {
		Decode8[i] = float32(SRGBToLinear(float64(i) / 255))
	}
	for i := range toGammaLUT {
		x := float64(i) / lutSize
		toGammaLUT[i] = float32(LinearToSRGB(x))
		toLinearLUT[i] = float32(SRGBToLinear(x))
	}
}

func lookup(t *[lutSize + 2]float32, x float32) float32 {
	f := x * lutSize
	i := int(f)
	fr := f - float32(i)
	return t[i] + (t[i+1]-t[i])*fr
}

// ToGamma converts linear light to sRGB-encoded value. Negative input
// returns 0; values above 1 use the exact formula (rare, before clipping).
func ToGamma(x float32) float32 {
	if x <= 0 {
		return 0
	}
	if x >= 1 {
		return float32(LinearToSRGB(float64(x)))
	}
	return lookup(&toGammaLUT, x)
}

// ToLinear converts an sRGB-encoded value to linear light.
func ToLinear(x float32) float32 {
	if x <= 0 {
		return 0
	}
	if x >= 1 {
		return float32(SRGBToLinear(float64(x)))
	}
	return lookup(&toLinearLUT, x)
}

// Luma returns Rec.709 / sRGB relative luminance of linear RGB.
func Luma(r, g, b float32) float32 {
	return 0.2126*r + 0.7152*g + 0.0722*b
}
