package geom

import (
	"math"

	"github.com/lostsh/pixclia/internal/raster"
)

// StraightenSize returns the size of the largest axis-aligned rectangle
// with the aspect ratio of a w×h image that fits inside that image
// rotated by deg degrees. A corner (sx·w/2, sy·h/2) of the crop, turned
// back by the angle, must stay inside the original half-extents:
//
//	s·(w·cos a + h·sin a) ≤ w   and   s·(w·sin a + h·cos a) ≤ h
func StraightenSize(w, h int, deg float64) (int, int) {
	a := math.Abs(deg) * math.Pi / 180
	c, s := math.Cos(a), math.Sin(a)
	fw, fh := float64(w), float64(h)
	k := min(fw/(fw*c+fh*s), fh/(fw*s+fh*c))
	return max(1, int(math.Floor(fw*k))), max(1, int(math.Floor(fh*k)))
}

// cubic is the Catmull-Rom spline weight (a = -0.5): it interpolates
// (passes through the samples), so straightening by a tiny angle keeps
// the picture as sharp as possible.
func cubic(x float32) float32 {
	if x < 0 {
		x = -x
	}
	switch {
	case x < 1:
		return (1.5*x-2.5)*x*x + 1
	case x < 2:
		return ((-0.5*x+2.5)*x-4)*x + 2
	}
	return 0
}

// Straighten rotates the content by deg degrees clockwise around the
// centre, sampling bicubically, and crops to the largest rectangle of the
// same aspect ratio with no empty corners (StraightenSize).
func Straighten(img *raster.Image, deg float64) *raster.Image {
	if deg == 0 {
		return img
	}
	ow, oh := StraightenSize(img.W, img.H, deg)
	out := raster.NewImage(ow, oh)
	a := deg * math.Pi / 180
	// Output pixel (x, y) relative to the centre, rotated back by -a,
	// gives the source position. Content turning clockwise on screen
	// (y down) means sampling at the counter-clockwise position.
	cs, sn := float32(math.Cos(a)), float32(math.Sin(a))
	cxo, cyo := float32(ow)/2, float32(oh)/2
	cxi, cyi := float32(img.W)/2, float32(img.H)/2
	w, h := img.W, img.H
	raster.ParallelRows(oh, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			dy := float32(y) + 0.5 - cyo
			d := out.Pix[3*y*ow : 3*(y+1)*ow]
			for x := 0; x < ow; x++ {
				dx := float32(x) + 0.5 - cxo
				sx := cs*dx + sn*dy + cxi - 0.5
				sy := -sn*dx + cs*dy + cyi - 0.5
				ix, iy := int(math.Floor(float64(sx))), int(math.Floor(float64(sy)))
				fx, fy := sx-float32(ix), sy-float32(iy)
				var wx, wy [4]float32
				for k := 0; k < 4; k++ {
					wx[k] = cubic(fx - float32(k-1))
					wy[k] = cubic(fy - float32(k-1))
				}
				var r, g, b float32
				for j := 0; j < 4; j++ {
					yy := clampIdx(iy+j-1, h)
					row := img.Pix[3*yy*w:]
					var rr, gg, bb float32
					for i := 0; i < 4; i++ {
						p := 3 * clampIdx(ix+i-1, w)
						rr += row[p] * wx[i]
						gg += row[p+1] * wx[i]
						bb += row[p+2] * wx[i]
					}
					r += rr * wy[j]
					g += gg * wy[j]
					b += bb * wy[j]
				}
				d[3*x], d[3*x+1], d[3*x+2] = max(r, 0), max(g, 0), max(b, 0)
			}
		}
	})
	return out
}
