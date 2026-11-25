package render

import (
	"math"

	"github.com/lostsh/pixclia/internal/raster"
)

// gaussianBlur returns a blurred copy of p. Small radii use an exact
// separable Gaussian kernel; large radii use three successive box blurs
// (running sums, O(1) per pixel whatever the radius), which converge to a
// Gaussian by the central limit theorem.
func gaussianBlur(p *raster.Plane, sigma float32) *raster.Plane {
	out := raster.NewPlane(p.W, p.H)
	copy(out.Pix, p.Pix)
	if sigma <= 0 {
		return out
	}
	tmp := raster.NewPlane(p.W, p.H)
	if sigma < 4 {
		k := gaussKernel(sigma)
		convolveRows(out, tmp, k)
		convolveCols(tmp, out, k)
		return out
	}
	for _, r := range boxRadii(sigma, 3) {
		boxRows(out, tmp, r)
		boxCols(tmp, out, r)
	}
	return out
}

func gaussKernel(sigma float32) []float32 {
	r := int(math.Ceil(float64(3 * sigma)))
	k := make([]float32, 2*r+1)
	var sum float32
	for i := -r; i <= r; i++ {
		v := float32(math.Exp(-float64(i*i) / (2 * float64(sigma*sigma))))
		k[i+r] = v
		sum += v
	}
	for i := range k {
		k[i] /= sum
	}
	return k
}

// boxRadii gives n box radii whose combined variance matches sigma^2
// (each box of width w = 2r+1 has variance (w^2-1)/12).
func boxRadii(sigma float32, n int) []int {
	wIdeal := math.Sqrt(12*float64(sigma*sigma)/float64(n) + 1)
	wl := int(wIdeal)
	if wl%2 == 0 {
		wl--
	}
	wu := wl + 2
	mIdeal := (12*float64(sigma*sigma) - float64(n*wl*wl) - 4*float64(n*wl) - 3*float64(n)) / (-4*float64(wl) - 4)
	m := int(math.Round(mIdeal))
	radii := make([]int, n)
	for i := range radii {
		if i < m {
			radii[i] = (wl - 1) / 2
		} else {
			radii[i] = (wu - 1) / 2
		}
	}
	return radii
}

func convolveRows(src, dst *raster.Plane, k []float32) {
	r := len(k) / 2
	w := src.W
	raster.ParallelRows(src.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			row := src.Pix[y*w : (y+1)*w]
			out := dst.Pix[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				var s float32
				if x >= r && x+r < w {
					for i, kv := range k {
						s += kv * row[x-r+i]
					}
				} else {
					for i, kv := range k {
						s += kv * row[min(max(x-r+i, 0), w-1)]
					}
				}
				out[x] = s
			}
		}
	})
}

// convolveCols runs the vertical pass row by row so memory is read
// sequentially.
func convolveCols(src, dst *raster.Plane, k []float32) {
	r := len(k) / 2
	w, h := src.W, src.H
	raster.ParallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			out := dst.Pix[y*w : (y+1)*w]
			clear(out)
			for i, kv := range k {
				sy := min(max(y-r+i, 0), h-1)
				row := src.Pix[sy*w : (sy+1)*w]
				for x, v := range row {
					out[x] += kv * v
				}
			}
		}
	})
}

func boxRows(src, dst *raster.Plane, r int) {
	w := src.W
	inv := 1 / float32(2*r+1)
	raster.ParallelRows(src.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			row := src.Pix[y*w : (y+1)*w]
			out := dst.Pix[y*w : (y+1)*w]
			at := func(i int) float32 { return row[min(max(i, 0), w-1)] }
			var s float32
			for i := -r; i <= r; i++ {
				s += at(i)
			}
			for x := 0; x < w; x++ {
				out[x] = s * inv
				s += at(x+r+1) - at(x-r)
			}
		}
	})
}

// boxCols keeps one running sum per column and walks down the image, so
// each worker handles a vertical strip of columns.
func boxCols(src, dst *raster.Plane, r int) {
	w, h := src.W, src.H
	inv := 1 / float32(2*r+1)
	raster.ParallelRows(w, func(x0, x1 int) { // "rows" here are columns
		n := x1 - x0
		sum := make([]float32, n)
		row := func(y int) []float32 {
			y = min(max(y, 0), h-1)
			return src.Pix[y*w+x0 : y*w+x1]
		}
		for i := -r; i <= r; i++ {
			for j, v := range row(i) {
				sum[j] += v
			}
		}
		for y := 0; y < h; y++ {
			out := dst.Pix[y*w+x0 : y*w+x1]
			add, sub := row(y+r+1), row(y-r)
			for j := range out {
				out[j] = sum[j] * inv
				sum[j] += add[j] - sub[j]
			}
		}
	})
}
