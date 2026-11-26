package icc

import (
	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/raster"
)

// Transform converts encoded RGB in a profile's space to linear sRGB:
// per-channel TRC, then a 3×3 matrix.
type Transform struct {
	TRC [3]*Curve
	M   [3][3]float32
	// MatrixIdentity is true when the primaries are sRGB's (or the
	// profile is grey), so only the curves need applying.
	MatrixIdentity bool
}

// ToLinearSRGB returns the conversion from the profile's encoded values
// to linear sRGB (D65).
func (p *Profile) ToLinearSRGB() *Transform {
	t := &Transform{TRC: p.TRC}
	m := p.ToLinearSRGBMatrix()
	t.MatrixIdentity = true
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			t.M[i][j] = float32(m[i][j])
			// 1e-4 is far below a 16-bit level after encoding.
			if d := m[i][j] - Identity3[i][j]; d > 1e-4 || d < -1e-4 {
				t.MatrixIdentity = false
			}
		}
	}
	return t
}

// Table returns the linear value of every code 0..max of channel c
// (max is 255 for 8-bit data, 65535 for 16-bit). Exact per code, so
// integer images need no interpolation.
func (t *Transform) Table(c, max int) []float32 {
	tab := make([]float32, max+1)
	for i := range tab {
		tab[i] = float32(t.TRC[c].Eval(float64(i) / float64(max)))
	}
	return tab
}

// ApplyMatrix multiplies every pixel of img (linear values in the
// profile's primaries) by the matrix. Negative results (colours outside
// the sRGB gamut, such as saturated Display P3 reds) are clipped to 0:
// pixclia's sliders assume non-negative light and the encoder would clip
// them anyway; values above 1 are kept as highlights.
func (t *Transform) ApplyMatrix(img *raster.Image) {
	if t.MatrixIdentity {
		return
	}
	m := t.M
	raster.ParallelRows(img.H, func(y0, y1 int) {
		p := img.Pix[3*y0*img.W : 3*y1*img.W]
		for i := 0; i < len(p); i += 3 {
			r, g, b := p[i], p[i+1], p[i+2]
			p[i] = max(0, m[0][0]*r+m[0][1]*g+m[0][2]*b)
			p[i+1] = max(0, m[1][0]*r+m[1][1]*g+m[1][2]*b)
			p[i+2] = max(0, m[2][0]*r+m[2][1]*g+m[2][2]*b)
		}
	})
}

// ConvertFromSRGBDecoded fixes an image that a decoder converted to
// linear light assuming sRGB (linear = sRGB EOTF(code)), when the file
// actually carries profile p. Each value is re-encoded with the sRGB
// curve, passed through the profile's TRC (tabulated on 4096 segments,
// below 0.01 of an 8-bit level of error) and the matrix. Nothing is done
// when p is sRGB.
func ConvertFromSRGBDecoded(img *raster.Image, p *Profile) {
	if p.IsSRGB() {
		return
	}
	t := p.ToLinearSRGB()
	const n = 4096
	var tabs [3][n + 2]float32
	for c := 0; c < 3; c++ {
		for i := range tabs[c] {
			tabs[c][i] = float32(t.TRC[c].Eval(float64(i) / n))
		}
	}
	raster.ParallelRows(img.H, func(y0, y1 int) {
		p := img.Pix[3*y0*img.W : 3*y1*img.W]
		for i := 0; i < len(p); i++ {
			e := min(colour.ToGamma(p[i]), 1) * n
			k := int(e)
			tab := &tabs[i%3]
			p[i] = tab[k] + (tab[k+1]-tab[k])*(e-float32(k))
		}
	})
	t.ApplyMatrix(img)
}
