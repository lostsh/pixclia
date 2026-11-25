package render

import (
	"math"

	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/raster"
)

// sharpen applies an unsharp mask to the luma of a gamma-space image.
// masking (0..1) restricts it to pixels whose local gradient is strong.
func sharpen(img *raster.Image, amount, radius, masking float32) {
	y := lumaPlane(img)
	blur := gaussianBlur(y, radius)
	gain := amount * 1.6
	thr := masking * 0.06 // gradient (luma units / pixel) below which sharpening fades
	raster.ParallelRows(img.H, func(y0, y1 int) {
		for py := y0; py < y1; py++ {
			for x := 0; x < img.W; x++ {
				i := py*img.W + x
				d := y.Pix[i] - blur.Pix[i]
				d = min(max(d, -0.12), 0.12) // limit halos
				if thr > 0 {
					gx := blur.At(x+1, py) - blur.At(x-1, py)
					gy := blur.At(x, py+1) - blur.At(x, py-1)
					g := float32(math.Sqrt(float64(gx*gx+gy*gy))) * 0.5
					d *= smoothstep(thr*0.5, thr*1.5, g)
				}
				d *= gain
				img.Pix[3*i] += d
				img.Pix[3*i+1] += d
				img.Pix[3*i+2] += d
			}
		}
	})
}

// lumaPlane extracts Rec.709 luma from an interleaved image.
func lumaPlane(img *raster.Image) *raster.Plane {
	p := raster.NewPlane(img.W, img.H)
	raster.ParallelRows(img.H, func(y0, y1 int) {
		for i := y0 * img.W; i < y1*img.W; i++ {
			p.Pix[i] = colour.Luma(img.Pix[3*i], img.Pix[3*i+1], img.Pix[3*i+2])
		}
	})
	return p
}

// vignette describes a post-crop vignette as a multiplier field.
type vignette struct {
	amount, inner, outer, power float32
	sx, sy                      float32 // coordinate scale per pixel
	cx, cy                      float32
}

// newVignette maps the sliders onto a superellipse distance d (1.0 at
// the frame edge on the axes). Roundness 0 is an ellipse following the
// frame, +1 a circle, -1 approaches a rounded rectangle. The fall-off is
// a smoothstep from d = 0.29 + 0.7·midpoint over a width of
// 0.05 + 1.05·feather (fitted to the reference tool's radial profile).
func newVignette(w, h int, amount, midpoint, feather, roundness float32) *vignette {
	v := &vignette{amount: amount, cx: float32(w) / 2, cy: float32(h) / 2}
	v.sx, v.sy = 1/v.cx, 1/v.cy
	if roundness > 0 { // blend toward a circle through the long edges
		circle := 1 / max(v.cx, v.cy)
		v.sx = lerp(v.sx, circle, roundness)
		v.sy = lerp(v.sy, circle, roundness)
	}
	v.power = 2
	if roundness < 0 {
		v.power = 2 - roundness*6
	}
	v.inner = 0.29 + 0.7*midpoint
	v.outer = v.inner + 0.05 + 1.05*feather
	return v
}

// weight returns how strongly pixel (x, y) is affected, 0..1.
func (v *vignette) weight(x, y int) float32 {
	u := math.Abs(float64((float32(x) + 0.5 - v.cx) * v.sx))
	w := math.Abs(float64((float32(y) + 0.5 - v.cy) * v.sy))
	var d float32
	if v.power == 2 {
		d = float32(math.Sqrt(u*u + w*w))
	} else {
		p := float64(v.power)
		d = float32(math.Pow(math.Pow(u, p)+math.Pow(w, p), 1/p))
	}
	return smoothstep(v.inner, v.outer, d)
}

// apply darkens (amount < 0) or brightens (amount > 0) a gamma-space
// pixel; at full weight -100 is almost black.
func (v *vignette) apply(r, g, b, w float32) (float32, float32, float32) {
	k := 1 + 0.95*v.amount*w
	if v.amount > 0 {
		k = 1 / (1 - 0.95*v.amount*w)
	}
	return r * k, g * k, b * k
}

// grain generates deterministic monochrome film grain from value noise.
type grain struct {
	amount, rough float32
	cell          float32 // grain size in pixels
}

func newGrain(w, h int, amount, size, rough float32) *grain {
	scale := float32(max(w, h)) / 3000 // grain size relative to the frame
	return &grain{amount: amount * 0.12, rough: rough, cell: max(1, (1+size*3)*scale)}
}

// at returns zero-mean noise in [-1, 1] at pixel (x, y): two octaves of
// smooth value noise, the second (finer) weighted by roughness.
func (g *grain) at(x, y int) float32 {
	fx, fy := float32(x)/g.cell, float32(y)/g.cell
	n := valueNoise(fx, fy, 1)
	if g.rough > 0 {
		n = n*(1-0.5*g.rough) + valueNoise(fx*2.3, fy*2.3, 2)*0.5*g.rough
	}
	return n
}

func valueNoise(x, y float32, seed uint32) float32 {
	x0, y0 := int32(math.Floor(float64(x))), int32(math.Floor(float64(y)))
	tx, ty := x-float32(x0), y-float32(y0)
	tx, ty = tx*tx*(3-2*tx), ty*ty*(3-2*ty)
	a := lerp(hashNoise(x0, y0, seed), hashNoise(x0+1, y0, seed), tx)
	b := lerp(hashNoise(x0, y0+1, seed), hashNoise(x0+1, y0+1, seed), tx)
	return lerp(a, b, ty)
}

// hashNoise maps lattice coordinates to a pseudo-random value in [-1, 1]
// using an integer avalanche hash (no shared RNG state between goroutines).
func hashNoise(x, y int32, seed uint32) float32 {
	h := uint32(x)*0x8da6b343 ^ uint32(y)*0xd8163841 ^ seed*0xcb1ab31f
	h ^= h >> 16
	h *= 0x7feb352d
	h ^= h >> 15
	h *= 0x846ca68b
	h ^= h >> 16
	return float32(h)/float32(math.MaxUint32)*2 - 1
}
