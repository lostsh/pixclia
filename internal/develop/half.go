package develop

import (
	"math"

	"github.com/lostsh/rawroom/internal/raster"
)

// runHalf is the superpixel path: every bs×bs block of photosites (2×2 for
// Bayer, 3×3 for X-Trans), or (bs·k)² when MaxDim asks for a smaller
// image, becomes one output pixel whose channels are the means of the
// block's photosites of each colour. There is no interpolation at all, so
// it is artefact free and very fast; levels, white balance, clipping,
// colour and the curve are fused into the same single pass.
func (p *pipeline) runHalf() {
	im := p.im
	blk := p.blockSize() * p.k
	xmod := p.xmod()
	raster.ParallelRows(p.oh, func(y0, y1 int) {
		rs := make([]float32, 3*p.ow)
		gs, bs := rs[p.ow:2*p.ow], rs[2*p.ow:]
		rs = rs[:p.ow]
		for oy := y0; oy < y1; oy++ {
			for ox := range p.ow {
				var sum [3]float32
				var cnt [3]int
				for dy := range blk {
					y := oy*blk + dy
					row := im.Data[(p.cy+y)*im.W+p.cx:]
					pr := (y % p.ph) * p.pw
					x0 := ox * blk
					for x := x0; x < x0+blk; x++ {
						pos := pr + int(xmod[x])
						v := (float32(row[x]) - p.black[pos]) * p.scale[pos]
						v = clampf(v, p.clipP[pos])
						c := p.col[pos]
						sum[c] += v
						cnt[c]++
					}
				}
				rs[ox] = sum[0] / float32(max(cnt[0], 1))
				gs[ox] = sum[1] / float32(max(cnt[1], 1))
				bs[ox] = sum[2] / float32(max(cnt[2], 1))
			}
			c := float32(blk) / 2
			p.emit(rs, gs, bs, 0, oy, c, float32(blk), float32(oy*blk)+c)
		}
	})
}

// xmod returns x % pw for every crop column, to avoid a division per
// photosite.
func (p *pipeline) xmod() []uint8 {
	xm := make([]uint8, p.cw)
	for x := range xm {
		xm[x] = uint8(x % p.pw)
	}
	return xm
}

// runLinear develops already demosaiced (linear raw) data, box-averaging
// k×k pixels when a smaller output is allowed.
func (p *pipeline) runLinear() {
	im := p.im
	k := p.k
	inv := 1 / float32(k*k)
	raster.ParallelRows(p.oh, func(y0, y1 int) {
		rs := make([]float32, 3*p.ow)
		gs, bs := rs[p.ow:2*p.ow], rs[2*p.ow:]
		rs = rs[:p.ow]
		for oy := y0; oy < y1; oy++ {
			for ox := range p.ow {
				var sum [3]float32
				for dy := range k {
					row := im.Data[((p.cy+oy*k+dy)*im.W+p.cx+ox*k)*3:]
					for i := range 3 * k {
						c := i % 3
						v := (float32(row[i]) - p.black[c]) * p.scale[c]
						sum[c] += clampf(v, p.clipP[c])
					}
				}
				rs[ox], gs[ox], bs[ox] = sum[0]*inv, sum[1]*inv, sum[2]*inv
			}
			c := float32(k) / 2
			p.emit(rs, gs, bs, 0, oy, c, float32(k), float32(oy*k)+c)
		}
	})
}

// autoWB estimates white balance from the data (before any multiplier).
//
// It samples superpixels (at most ~250 000), ignores those with a
// saturated photosite (their colour is wrong) or that are nearly black
// (noise), and combines two classic estimates in log space (geometric
// mean of the multipliers):
//   - grey world: the scene averages to grey;
//   - white patch: the brightest 3 % of valid pixels are white.
//
// Each fails on its own kind of scene (a dominant colour; a bright
// coloured object), and averaging them is markedly more robust than
// either. It reports false when there are too few valid samples.
func (p *pipeline) autoWB() ([3]float64, bool) {
	im := p.im
	white := float64(im.White)
	var sc [36]float64
	for i := range sc {
		sc[i] = 1 / (white - float64(p.black[i]))
	}
	type px struct{ v [3]float32 }
	var samples []px
	bs := 1
	if !p.linearIn {
		bs = p.blockSize()
	}
	nx, ny := p.cw/bs, p.ch/bs
	step := max(1, int(math.Sqrt(float64(nx*ny)/250000)))
	for sy := 0; sy < ny; sy += step {
		for sx := 0; sx < nx; sx += step {
			var sum [3]float64
			var cnt [3]int
			ok := true
			for dy := range bs {
				y := sy*bs + dy
				for dx := range bs {
					x := sx*bs + dx
					var v float64
					var c uint8
					if p.linearIn {
						for ch := range 3 {
							v = (float64(im.Data[((p.cy+y)*im.W+p.cx+x)*3+ch]) - float64(p.black[ch])) * sc[ch]
							if v > 0.95 {
								ok = false
							}
							sum[ch] += v
							cnt[ch]++
						}
						continue
					}
					pos := (y%p.ph)*p.pw + x%p.pw
					v = (float64(im.Data[(p.cy+y)*im.W+p.cx+x]) - float64(p.black[pos])) * sc[pos]
					if v > 0.95 {
						ok = false
					}
					c = p.col[pos]
					sum[c] += v
					cnt[c]++
				}
			}
			if !ok || cnt[0] == 0 || cnt[1] == 0 || cnt[2] == 0 {
				continue
			}
			var s px
			for c := range 3 {
				s.v[c] = float32(sum[c] / float64(cnt[c]))
			}
			if s.v[1] < 0.003 || s.v[0] <= 0 || s.v[2] <= 0 {
				continue
			}
			samples = append(samples, s)
		}
	}
	if len(samples) < 64 {
		return [3]float64{}, false
	}
	// Grey world.
	var gw [3]float64
	var hist [1024]int
	for _, s := range samples {
		for c := range 3 {
			gw[c] += float64(s.v[c])
		}
		b := min(int((s.v[0]+s.v[1]+s.v[2])*(1024.0/3)), 1023)
		hist[b]++
	}
	// White patch: the brightest 3 %.
	need := max(len(samples)*3/100, 16)
	thr := 1023
	for acc := 0; thr > 0; thr-- {
		acc += hist[thr]
		if acc >= need {
			break
		}
	}
	var wp [3]float64
	for _, s := range samples {
		if min(int((s.v[0]+s.v[1]+s.v[2])*(1024.0/3)), 1023) >= thr {
			for c := range 3 {
				wp[c] += float64(s.v[c])
			}
		}
	}
	var m [3]float64
	for c := range 3 {
		m[c] = math.Sqrt((gw[1] / gw[c]) * (wp[1] / wp[c]))
	}
	if !(m[0] > 0 && m[2] > 0) || math.IsInf(m[0]+m[2], 0) {
		return [3]float64{}, false
	}
	m[1] = 1
	return m, true
}
