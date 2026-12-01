package develop

import (
	"sync"

	"github.com/lostsh/rawroom/internal/raster"
)

// Full-resolution development works in two passes:
//
//  1. levels: black subtraction, scaling to the white level, white balance
//     and clipping, from the uint16 data into a float32 mosaic of the crop;
//  2. tiles: the mosaic is cut into tileSize² tiles. Each tile is copied
//     with a border (mirrored at the image edges, which keeps the CFA
//     phase) into per-worker buffers that stay in cache, demosaiced there
//     (so the algorithms never test for edges), and each finished row goes
//     through finishRow into the output.
var tileSize = 176 // a variable so tests can check tiling is seamless

// tile holds one worker's buffers. Planes are w×h with stride s = w.
type tile struct {
	s, w, h int
	lc      [2][2]uint8 // Bayer colours at local (x&1, y&1) -> lc[y&1][x&1]
	ph      [2]int      // local origin's offset in the CFA period (x, y), generic path
	c       []float32   // mosaic
	r, g, b []float32   // output planes (also scratch)
	t1      []float32   // scratch
	buf     []float32   // backing store of the planes
	n       int         // capacity of each plane
}

func (t *tile) alloc(w, h int) {
	t.s, t.w, t.h = w, w, h
	n := w * h
	if t.n < n {
		// Size for the largest tile so the buffers are allocated once.
		t.n = max(n, (tileSize+2*rcdBorder)*(tileSize+2*rcdBorder))
		t.buf = make([]float32, 5*t.n)
	}
	b, m := t.buf, t.n
	t.c, t.r, t.g, t.b, t.t1 = b[:n:m], b[m:m+n:2*m], b[2*m:2*m+n:3*m], b[3*m:3*m+n:4*m], b[4*m:4*m+n]
}

var tilePool sync.Pool

func (p *pipeline) runFull() {
	plane := p.levels()
	algo, border := p.algorithm()
	ntx := (p.cw + tileSize - 1) / tileSize
	nty := (p.ch + tileSize - 1) / tileSize
	raster.ParallelRows(ntx*nty, func(t0, t1 int) {
		t, _ := tilePool.Get().(*tile)
		if t == nil {
			t = new(tile)
		}
		for ti := t0; ti < t1; ti++ {
			tx0, ty0 := (ti%ntx)*tileSize, (ti/ntx)*tileSize
			tw, th := min(tileSize, p.cw-tx0), min(tileSize, p.ch-ty0)
			p.loadTile(t, plane, tx0, ty0, tw, th, border)
			algo(t, border)
			p.clampTile(t, border, tw, th)
			for y := range th {
				o := (y+border)*t.s + border
				p.emit(t.r[o:o+tw], t.g[o:o+tw], t.b[o:o+tw],
					tx0, ty0+y, float32(tx0), 1, float32(ty0+y))
			}
		}
		tilePool.Put(t)
	})
}

// algorithm picks the demosaic function and the tile border it needs.
func (p *pipeline) algorithm() (func(*tile, int), int) {
	if !p.bayer {
		return demosaicGeneric(p), 2
	}
	switch p.demosaic {
	case "bilinear":
		return demosaicBilinear, 2
	case "mhc":
		return demosaicMHC, 2
	default:
		return demosaicRCD, rcdBorder
	}
}

// levels returns the crop as float32: (raw − black)·mul/(white − black),
// clipped to [0, clip].
func (p *pipeline) levels() []float32 {
	im := p.im
	plane := make([]float32, p.cw*p.ch)
	xmod := p.xmod()
	raster.ParallelRows(p.ch, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			src := im.Data[(p.cy+y)*im.W+p.cx : (p.cy+y)*im.W+p.cx+p.cw]
			dst := plane[y*p.cw : (y+1)*p.cw]
			pr := (y % p.ph) * p.pw
			if p.bayer {
				b0, s0, c0 := p.black[pr], p.scale[pr], p.clipP[pr]
				b1, s1, c1 := p.black[pr+1], p.scale[pr+1], p.clipP[pr+1]
				x := 0
				for ; x+1 < len(src); x += 2 {
					dst[x] = clampf((float32(src[x])-b0)*s0, c0)
					dst[x+1] = clampf((float32(src[x+1])-b1)*s1, c1)
				}
				if x < len(src) {
					dst[x] = clampf((float32(src[x])-b0)*s0, c0)
				}
				continue
			}
			for x, v := range src {
				pos := pr + int(xmod[x])
				dst[x] = clampf((float32(v)-p.black[pos])*p.scale[pos], p.clipP[pos])
			}
		}
	})
	return plane
}

// reflect maps a coordinate outside [0, n) back inside while keeping its
// position in the CFA period: mirroring for Bayer (x → −x keeps parity),
// shifting by whole periods otherwise.
func reflect(x, n, period int, mirror bool) int {
	if x >= 0 && x < n {
		return x
	}
	if mirror {
		if x < 0 {
			x = -x
		}
		if x >= n {
			x = 2*(n-1) - x
		}
	} else {
		if x < 0 {
			x += period * ((-x + period - 1) / period)
		}
		if x >= n {
			x -= period * ((x - n + period) / period)
		}
	}
	for x < 0 {
		x += period
	}
	for x >= n {
		x -= period
	}
	return max(x, 0)
}

func (p *pipeline) loadTile(t *tile, plane []float32, tx0, ty0, tw, th, border int) {
	w, h := tw+2*border, th+2*border
	t.alloc(w, h)
	gx0, gy0 := tx0-border, ty0-border
	pmod := func(v, m int) int { return ((v % m) + m) % m }
	t.ph = [2]int{pmod(gx0, p.pw), pmod(gy0, p.ph)}
	if p.bayer {
		for y := range 2 {
			for x := range 2 {
				t.lc[y][x] = p.col[pmod(gy0+y, 2)*2+pmod(gx0+x, 2)]
			}
		}
	}
	period := max(p.pw, p.ph)
	// columns fully inside the image
	in0 := max(0, -gx0)
	in1 := min(w, p.cw-gx0)
	for ly := range h {
		gy := reflect(gy0+ly, p.ch, period, p.bayer)
		src := plane[gy*p.cw : (gy+1)*p.cw]
		dst := t.c[ly*t.s : ly*t.s+w]
		if in1 > in0 {
			copy(dst[in0:in1], src[gx0+in0:gx0+in1])
		}
		for lx := 0; lx < in0; lx++ {
			dst[lx] = src[reflect(gx0+lx, p.cw, period, p.bayer)]
		}
		for lx := max(in1, 0); lx < w; lx++ {
			dst[lx] = src[reflect(gx0+lx, p.cw, period, p.bayer)]
		}
	}
}

// clampTile keeps demosaiced values within [0, clip] per channel:
// interpolators with sharpening terms can overshoot near edges and
// saturation.
func (p *pipeline) clampTile(t *tile, border, tw, th int) {
	cr, cg, cb := p.clip[0], p.clip[1], p.clip[2]
	for y := range th {
		o := (y+border)*t.s + border
		r, g, b := t.r[o:o+tw], t.g[o:o+tw], t.b[o:o+tw]
		for x := range r {
			r[x] = clampf(r[x], cr)
			g[x] = clampf(g[x], cg)
			b[x] = clampf(b[x], cb)
		}
	}
}
