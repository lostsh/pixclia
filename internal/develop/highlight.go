package develop

import "github.com/lostsh/rawroom/internal/raster"

// Highlight reconstruction ("reconstruct", the default).
//
// After white balance each channel saturates at its own level clip[c] (the
// multiplier: green usually at 1, red and blue at 1.5-3). Where green is
// clipped but red and blue keep growing, a naive pipeline shows magenta
// highlights; clipping every channel at the lowest level ("clip") is
// neutral but flat and loses what red and blue still recorded. Guessing a
// clipped channel from the same pixel alone does not work either: in a
// bright blue sky with only green clipped, the pixel cannot tell whether
// green should be near red or near blue.
//
// The colour of a clipped highlight is best predicted by the colour of the
// bright, unclipped surroundings (the sky around the clipped part of the
// sky, the skin around a specular highlight). So:
//
//  1. Chroma grid. Superpixels are binned into cells of hlCell photosites.
//     Each cell accumulates the white-balanced RGB of its bright but
//     unclipped superpixels (every channel below hlUnclipped of its clip
//     level, brightness weighted), giving a local chromaticity
//     k = rgb/(r+g+b).
//
//  2. Diffusion. Cells without such pixels (inside large clipped areas)
//     take the mean of their filled neighbours, repeated until the grid is
//     full, then the grid is smoothed with a 3×3 binomial filter so cell
//     boundaries never show.
//
//  3. Per pixel, with clip weights w_c = smoothstep(fillLo, fillHi,
//     c/clip[c]) and the chromaticity k bilinearly interpolated from the
//     grid (blended toward neutral by min_c w_c: when every channel is
//     clipped the colour is unknown and white is the safe guess), the
//     brightness is estimated as
//
//     L = max( Σ(1−w_c)·c / Σ(1−w_c)·k_c ,  max_c w_c·c/k_c )
//
//     i.e. fitted to the unclipped channels, but at least as bright as
//     every clipped channel's lower bound. Each clipped channel becomes
//     c' = c + w_c·max(0, k_c·L − c).
//
// Unclipped pixels are untouched; clipped channels are only ever raised,
// toward the colour of their neighbourhood. The recovered values go above
// 1; the base curve's shoulder (whose white point is the highest clip
// level) rolls them into white.
const (
	fillLo      = 0.90
	fillHi      = 0.99
	hlUnclipped = 0.85
	hlCell      = 64 // photosites per grid cell side
)

// hlGrid is the chroma grid. k holds 3 values per cell.
type hlGrid struct {
	gw, gh int
	cell   float32 // in crop pixels
	k      []float32
}

// buildHighlightGrid scans the superpixels; it returns nil when nothing is
// clipped (the common case: reconstruction then costs nothing).
func (p *pipeline) buildHighlightGrid() *hlGrid {
	bs := 1
	if !p.linearIn {
		bs = p.blockSize()
	}
	cellSP := max(1, hlCell/bs) // superpixels per cell side
	nx, ny := p.cw/bs, p.ch/bs
	g := &hlGrid{gw: (nx + cellSP - 1) / cellSP, gh: (ny + cellSP - 1) / cellSP, cell: float32(cellSP * bs)}
	acc := make([]float64, 4*g.gw*g.gh) // r, g, b, weight
	clipped := make([]bool, g.gh)
	raster.ParallelRows(g.gh, func(r0, r1 int) {
		var sp [3]float32
		var cnt [3]int
		for gy := r0; gy < r1; gy++ {
			// Every other superpixel in each direction is plenty for
			// chroma statistics and a clipping test, at a quarter of
			// the cost.
			for sy := gy * cellSP; sy < min((gy+1)*cellSP, ny); sy += 2 {
				for sx := 0; sx < nx; sx += 2 {
					v := p.superpixel(sx, sy, bs, &sp, &cnt)
					tr, tg, tb := v[0]/p.clip[0], v[1]/p.clip[1], v[2]/p.clip[2]
					mx := max3(tr, tg, tb)
					if mx > fillLo {
						clipped[gy] = true
						continue
					}
					if mx < 0.05 || mx > hlUnclipped {
						continue
					}
					w := float64(mx * mx) // favour the brightest unclipped pixels
					a := acc[4*(gy*g.gw+sx/cellSP):]
					a[0] += w * float64(v[0])
					a[1] += w * float64(v[1])
					a[2] += w * float64(v[2])
					a[3] += w
				}
			}
		}
	})
	some := false
	for _, c := range clipped {
		some = some || c
	}
	if !some {
		return nil
	}
	n := g.gw * g.gh
	k := make([]float32, 3*n)
	have := make([]bool, n)
	for i := range n {
		a := acc[4*i:]
		if s := a[0] + a[1] + a[2]; a[3] > 0 && s > 0 {
			k[3*i], k[3*i+1], k[3*i+2] = float32(a[0]/s), float32(a[1]/s), float32(a[2]/s)
			have[i] = true
		}
	}
	// Diffuse into empty cells, one ring per iteration.
	next := make([]bool, n)
	for iter := 0; iter < g.gw+g.gh; iter++ {
		changed := false
		copy(next, have)
		for y := range g.gh {
			for x := range g.gw {
				i := y*g.gw + x
				if have[i] {
					continue
				}
				var s [3]float32
				m := 0
				for _, d := range [][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}, {-1, -1}, {1, 1}, {-1, 1}, {1, -1}} {
					xx, yy := x+d[0], y+d[1]
					if xx < 0 || yy < 0 || xx >= g.gw || yy >= g.gh || !have[yy*g.gw+xx] {
						continue
					}
					j := 3 * (yy*g.gw + xx)
					s[0] += k[j]
					s[1] += k[j+1]
					s[2] += k[j+2]
					m++
				}
				if m > 0 {
					k[3*i], k[3*i+1], k[3*i+2] = s[0]/float32(m), s[1]/float32(m), s[2]/float32(m)
					next[i] = true
					changed = true
				}
			}
		}
		have, next = next, have
		if !changed {
			break
		}
	}
	for i := range n {
		if !have[i] { // no unclipped pixel anywhere: neutral
			k[3*i], k[3*i+1], k[3*i+2] = 1.0/3, 1.0/3, 1.0/3
		}
	}
	// 3×3 binomial smoothing (edges clamped).
	sm := make([]float32, 3*n)
	for y := range g.gh {
		for x := range g.gw {
			var s [3]float32
			var ws float32
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					xx, yy := min(max(x+dx, 0), g.gw-1), min(max(y+dy, 0), g.gh-1)
					w := float32((2 - dx*dx) * (2 - dy*dy))
					j := 3 * (yy*g.gw + xx)
					s[0] += w * k[j]
					s[1] += w * k[j+1]
					s[2] += w * k[j+2]
					ws += w
				}
			}
			i := 3 * (y*g.gw + x)
			sm[i], sm[i+1], sm[i+2] = s[0]/ws, s[1]/ws, s[2]/ws
		}
	}
	g.k = sm
	return g
}

// superpixel returns the white-balanced mean of each colour over the bs×bs
// block at superpixel (sx, sy) (bs = 1 for linear data).
func (p *pipeline) superpixel(sx, sy, bs int, sum *[3]float32, cnt *[3]int) [3]float32 {
	im := p.im
	*sum = [3]float32{}
	*cnt = [3]int{}
	for dy := range bs {
		y := sy*bs + dy
		for dx := range bs {
			x := sx*bs + dx
			if p.linearIn {
				o := ((p.cy+y)*im.W + p.cx + x) * 3
				for c := range 3 {
					sum[c] += clampf((float32(im.Data[o+c])-p.black[c])*p.scale[c], p.clipP[c])
					cnt[c]++
				}
				continue
			}
			pos := (y%p.ph)*p.pw + x%p.pw
			c := p.col[pos]
			sum[c] += clampf((float32(im.Data[(p.cy+y)*im.W+p.cx+x])-p.black[pos])*p.scale[pos], p.clipP[pos])
			cnt[c]++
		}
	}
	return [3]float32{sum[0] / float32(max(cnt[0], 1)), sum[1] / float32(max(cnt[1], 1)), sum[2] / float32(max(cnt[2], 1))}
}

// at returns the interpolated chromaticity at crop coordinates (x, y).
func (g *hlGrid) at(x, y float32) (float32, float32, float32) {
	fx := min(max(x/g.cell-0.5, 0), float32(g.gw-1))
	fy := min(max(y/g.cell-0.5, 0), float32(g.gh-1))
	x0, y0 := int(fx), int(fy)
	x1, y1 := min(x0+1, g.gw-1), min(y0+1, g.gh-1)
	ax, ay := fx-float32(x0), fy-float32(y0)
	var k [3]float32
	for c := range 3 {
		top := g.k[3*(y0*g.gw+x0)+c]*(1-ax) + g.k[3*(y0*g.gw+x1)+c]*ax
		bot := g.k[3*(y1*g.gw+x0)+c]*(1-ax) + g.k[3*(y1*g.gw+x1)+c]*ax
		k[c] = top*(1-ay) + bot*ay
	}
	return k[0], k[1], k[2]
}

// reconstruct applies step 3 to one pixel at crop coordinates (x, y).
func (g *hlGrid) reconstruct(r, gg, b, tr, tg, tb, x, y float32) (float32, float32, float32) {
	wr, wg, wb := smooth(tr), smooth(tg), smooth(tb)
	kr, kg, kb := g.at(x, y)
	all := min3(wr, wg, wb)
	const third = 1.0 / 3
	kr += all * (third - kr)
	kg += all * (third - kg)
	kb += all * (third - kb)
	kr, kg, kb = max(kr, 1e-3), max(kg, 1e-3), max(kb, 1e-3)
	L := max3(wr*r/kr, wg*gg/kg, wb*b/kb)
	if den := (1-wr)*kr + (1-wg)*kg + (1-wb)*kb; den > 1e-4 {
		if l := ((1-wr)*r + (1-wg)*gg + (1-wb)*b) / den; l > L {
			L = l
		}
	}
	r += wr * pos(kr*L-r)
	gg += wg * pos(kg*L-gg)
	b += wb * pos(kb*L-b)
	return r, gg, b
}
