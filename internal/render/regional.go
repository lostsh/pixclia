package render

import (
	"math"
	"slices"

	"github.com/lostsh/rawroom/internal/colour"
	"github.com/lostsh/rawroom/internal/raster"
)

// regionMap is a coarse, edge-aware estimate of the brightness of the
// region around each pixel. It stores, per grid cell, the mean log2
// luminance and the mean darkest channel (used by dehaze). The grid is
// smoothed with a bilateral filter and read back with joint bilateral
// upsampling guided by each pixel's own log luminance, so regions do not
// bleed across strong edges (no halos).
type regionMap struct {
	gw, gh int
	cell   float32   // pixels per cell
	logL   []float32 // mean log2 luminance per cell
	bright []float32 // the same as perceptual brightness (sRGB-encoded 2^logL)
	dark   []float32 // mean min(r,g,b) per cell, linear
}

const (
	regionCells  = 96  // cells on the long edge
	regionSigmaR = 1.0 // range sigma, in stops
)

// rangeWeight[i] = exp(-d²/(2σ²)) sampled at d² = i/rangeRes.
const rangeRes = 64

var rangeWeight = func() []float32 {
	t := make([]float32, 16*rangeRes+1)
	for i := range t {
		d2 := float64(i) / rangeRes
		t[i] = float32(math.Exp(-d2 / (2 * regionSigmaR * regionSigmaR)))
	}
	return t
}()

func rangeW(d float32) float32 {
	i := int(d * d * rangeRes)
	if i >= len(rangeWeight) {
		return 0
	}
	return rangeWeight[i]
}

func buildRegionMap(img *raster.Image) *regionMap {
	long := max(img.W, img.H)
	m := &regionMap{cell: float32(long) / regionCells}
	if m.cell < 1 {
		m.cell = 1
	}
	m.gw = int(math.Ceil(float64(float32(img.W) / m.cell)))
	m.gh = int(math.Ceil(float64(float32(img.H) / m.cell)))
	m.logL = make([]float32, m.gw*m.gh)
	m.dark = make([]float32, m.gw*m.gh)
	count := make([]float32, m.gw*m.gh)

	// Box-average pixels into cells; each worker owns whole grid rows.
	raster.ParallelRows(m.gh, func(g0, g1 int) {
		for gy := g0; gy < g1; gy++ {
			ya := int(float32(gy) * m.cell)
			yb := min(int(float32(gy+1)*m.cell), img.H)
			for y := ya; y < yb; y++ {
				row := img.Pix[3*y*img.W : 3*(y+1)*img.W]
				for x := 0; x < img.W; x++ {
					r, g, b := row[3*x], row[3*x+1], row[3*x+2]
					i := gy*m.gw + min(int(float32(x)/m.cell), m.gw-1)
					m.logL[i] += fastLog2(colour.Luma(r, g, b) + 1e-4)
					m.dark[i] += min(r, g, b)
					count[i]++
				}
			}
		}
	})
	for i, c := range count {
		if c > 0 {
			m.logL[i] /= c
			m.dark[i] /= c
		}
	}
	m.smooth()
	m.smooth()
	m.bright = make([]float32, len(m.logL))
	for i, l := range m.logL {
		m.bright[i] = colour.ToGamma(fastExp2(l))
	}
	return m
}

// smooth applies one bilateral filter pass (5x5 cells) to the grid.
func (m *regionMap) smooth() {
	const r = 2
	outL := make([]float32, len(m.logL))
	outD := make([]float32, len(m.dark))
	for gy := 0; gy < m.gh; gy++ {
		for gx := 0; gx < m.gw; gx++ {
			c := m.logL[gy*m.gw+gx]
			var sw, sl, sd float32
			for dy := -r; dy <= r; dy++ {
				y := gy + dy
				if y < 0 || y >= m.gh {
					continue
				}
				for dx := -r; dx <= r; dx++ {
					x := gx + dx
					if x < 0 || x >= m.gw {
						continue
					}
					i := y*m.gw + x
					ws := float32(math.Exp(-float64(dx*dx+dy*dy) / 2)) // sigma 1 cell
					w := ws * rangeW(m.logL[i]-c)
					sw += w
					sl += w * m.logL[i]
					sd += w * m.dark[i]
				}
			}
			outL[gy*m.gw+gx] = sl / sw
			outD[gy*m.gw+gx] = sd / sw
		}
	}
	m.logL, m.dark = outL, outD
}

// sample returns the regional log2 luminance, perceptual brightness and
// dark-channel value at pixel (x, y) whose own log2 luminance is l.
func (m *regionMap) sample(x, y int, l float32) (logR, bright, dark float32) {
	gx := (float32(x)+0.5)/m.cell - 0.5
	gy := (float32(y)+0.5)/m.cell - 0.5
	gx = min(max(gx, 0), float32(m.gw-1))
	gy = min(max(gy, 0), float32(m.gh-1))
	x0, y0 := int(gx), int(gy)
	x1, y1 := min(x0+1, m.gw-1), min(y0+1, m.gh-1)
	fx, fy := gx-float32(x0), gy-float32(y0)
	idx := [4]int{y0*m.gw + x0, y0*m.gw + x1, y1*m.gw + x0, y1*m.gw + x1}
	bw := [4]float32{(1 - fx) * (1 - fy), fx * (1 - fy), (1 - fx) * fy, fx * fy}
	var sw, sl, sb, sd float32
	for k, i := range idx {
		w := bw[k] * (rangeW(l-m.logL[i]) + 1e-3)
		sw += w
		sl += w * m.logL[i]
		sb += w * m.bright[i]
		sd += w * m.dark[i]
	}
	inv := 1 / sw
	return sl * inv, sb * inv, sd * inv
}

// percentileLogL returns the p-th percentile (0..1) of the cell values.
func (m *regionMap) percentileLogL(p float64) float32 {
	v := slices.Clone(m.logL)
	slices.Sort(v)
	return v[int(p*float64(len(v)-1))]
}
