package render

import (
	"math"

	"github.com/lostsh/rawroom/internal/colour"
	"github.com/lostsh/rawroom/internal/raster"
)

// denoise reduces colour noise (chroma) and luminance noise in place. It
// works on gamma-encoded luma Y' and colour differences Cb = B'-Y',
// Cr = R'-Y'. Both use a separable cross-bilateral filter guided by Y',
// so smoothing stops at brightness edges. Chroma is filtered at half
// resolution (camera JPEGs store chroma subsampled anyway), which makes
// it about eight times cheaper, and is upsampled bilinearly.
func denoise(img *raster.Image, chroma, luma float32) {
	w, h := img.W, img.H
	y := raster.NewPlane(w, h)
	cb := raster.NewPlane(w, h)
	cr := raster.NewPlane(w, h)
	raster.ParallelRows(h, func(y0, y1 int) {
		for i := y0 * w; i < y1*w; i++ {
			r := colour.ToGamma(img.Pix[3*i])
			g := colour.ToGamma(img.Pix[3*i+1])
			b := colour.ToGamma(img.Pix[3*i+2])
			l := colour.Luma(r, g, b)
			y.Pix[i], cb.Pix[i], cr.Pix[i] = l, b-l, r-l
		}
	})
	if chroma > 0 {
		yh, cbh, crh := halve(y), halve(cb), halve(cr)
		sigmaS := (1 + chroma*7) / 2 // pixels at full resolution, halved
		sigmaR := 0.04 + chroma*0.1  // gamma units of luma
		crossBilateral([]*raster.Plane{cbh, crh}, yh, sigmaS, sigmaR)
		upsample(cbh, cb)
		upsample(crh, cr)
	}
	if luma > 0 {
		orig := raster.NewPlane(w, h)
		copy(orig.Pix, y.Pix)
		sigmaS := 0.8 + luma*1.7
		sigmaR := 0.01 + luma*0.07
		crossBilateral([]*raster.Plane{y}, orig, sigmaS, sigmaR)
	}
	raster.ParallelRows(h, func(y0, y1 int) {
		for i := y0 * w; i < y1*w; i++ {
			l := y.Pix[i]
			r := l + cr.Pix[i]
			b := l + cb.Pix[i]
			g := (l - 0.2126*r - 0.0722*b) / 0.7152
			img.Pix[3*i] = colour.ToLinear(r)
			img.Pix[3*i+1] = colour.ToLinear(g)
			img.Pix[3*i+2] = colour.ToLinear(b)
		}
	})
}

// halve averages 2x2 blocks (odd edges repeat the last pixel).
func halve(p *raster.Plane) *raster.Plane {
	hw, hh := (p.W+1)/2, (p.H+1)/2
	out := raster.NewPlane(hw, hh)
	raster.ParallelRows(hh, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			ya, yb := 2*y, min(2*y+1, p.H-1)
			for x := 0; x < hw; x++ {
				xa, xb := 2*x, min(2*x+1, p.W-1)
				out.Pix[y*hw+x] = 0.25 * (p.Pix[ya*p.W+xa] + p.Pix[ya*p.W+xb] + p.Pix[yb*p.W+xa] + p.Pix[yb*p.W+xb])
			}
		}
	})
	return out
}

// upsample writes a bilinear 2x enlargement of half into full.
func upsample(half, full *raster.Plane) {
	raster.ParallelRows(full.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			sy := (float32(y)+0.5)/2 - 0.5
			for x := 0; x < full.W; x++ {
				full.Pix[y*full.W+x] = half.Bilinear((float32(x)+0.5)/2-0.5, sy)
			}
		}
	})
}

// crossBilateral filters the planes in place with weights
// exp(-d²/2σs²)·exp(-Δguide²/2σr²), as a horizontal then a vertical pass.
func crossBilateral(planes []*raster.Plane, guide *raster.Plane, sigmaS, sigmaR float32) {
	w, h := guide.W, guide.H
	r := int(math.Ceil(float64(2 * sigmaS)))
	ks := make([]float32, 2*r+1)
	for i := -r; i <= r; i++ {
		ks[i+r] = float32(math.Exp(-float64(i*i) / (2 * float64(sigmaS*sigmaS))))
	}
	// Range weight table indexed by (Δ/σr)² * res.
	const res = 32
	rw := make([]float32, 9*res+1)
	for i := range rw {
		rw[i] = float32(math.Exp(-float64(i) / res / 2))
	}
	weight := func(d float32) float32 {
		q := d / sigmaR
		i := int(q * q * res)
		if i >= len(rw) {
			return 0
		}
		return rw[i]
	}
	tmp := make([]*raster.Plane, len(planes))
	for k := range planes {
		tmp[k] = raster.NewPlane(w, h)
	}
	// Horizontal pass: planes -> tmp. Weights for one output pixel are
	// computed once and shared by all planes.
	raster.ParallelRows(h, func(y0, y1 int) {
		wt := make([]float32, 2*r+1)
		for y := y0; y < y1; y++ {
			g := guide.Pix[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				lo, hi := max(x-r, 0), min(x+r, w-1)
				var sw float32
				for i := lo; i <= hi; i++ {
					v := ks[i-x+r] * weight(g[i]-g[x])
					wt[i-lo] = v
					sw += v
				}
				inv := 1 / sw
				for k, p := range planes {
					row := p.Pix[y*w+lo : y*w+hi+1]
					var s float32
					for i, v := range row {
						s += wt[i] * v
					}
					tmp[k].Pix[y*w+x] = s * inv
				}
			}
		}
	})
	// Vertical pass: tmp -> planes, accumulating whole rows so memory is
	// read sequentially.
	raster.ParallelRows(h, func(y0, y1 int) {
		sw := make([]float32, w)
		wrow := make([]float32, w)
		for y := y0; y < y1; y++ {
			gc := guide.Pix[y*w : (y+1)*w]
			clear(sw)
			for _, p := range planes {
				clear(p.Pix[y*w : (y+1)*w])
			}
			for sy := max(y-r, 0); sy <= min(y+r, h-1); sy++ {
				ksv := ks[sy-y+r]
				gs := guide.Pix[sy*w : (sy+1)*w]
				for x := range wrow {
					v := ksv * weight(gs[x]-gc[x])
					wrow[x] = v
					sw[x] += v
				}
				for k, p := range planes {
					out := p.Pix[y*w : (y+1)*w]
					src := tmp[k].Pix[sy*w : (sy+1)*w]
					for x, v := range wrow {
						out[x] += v * src[x]
					}
				}
			}
			for _, p := range planes {
				row := p.Pix[y*w : (y+1)*w]
				for x := range row {
					row[x] /= sw[x]
				}
			}
		}
	})
}
