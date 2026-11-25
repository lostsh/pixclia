package develop

// Bayer demosaicing on a tile. Each function fills t.r, t.g, t.b over the
// tile's inner region [border, w−border) × [border, h−border) from the
// mosaic t.c, using the local colour layout t.lc.

// planes returns the output planes indexed by CFA colour.
func (t *tile) planes() [3][]float32 { return [3][]float32{t.r, t.g, t.b} }

// demosaicBilinear averages the nearest photosites of each missing colour.
// It is the classic baseline: fast, but it blurs and creates colour
// fringes ("zipper") along edges.
func demosaicBilinear(t *tile, border int) {
	s, c, pl := t.s, t.c, t.planes()
	for y := border; y < t.h-border; y++ {
		for x := border; x < t.w-border; x++ {
			i := y*s + x
			own := t.lc[y&1][x&1]
			pl[own][i] = c[i]
			switch own {
			case 1:
				hc := t.lc[y&1][(x+1)&1] // colour of the horizontal neighbours
				vc := 2 - hc
				pl[hc][i] = 0.5 * (c[i-1] + c[i+1])
				pl[vc][i] = 0.5 * (c[i-s] + c[i+s])
			default:
				pl[1][i] = 0.25 * (c[i-1] + c[i+1] + c[i-s] + c[i+s])
				pl[2-own][i] = 0.25 * (c[i-s-1] + c[i-s+1] + c[i+s-1] + c[i+s+1])
			}
		}
	}
}

// demosaicMHC is the gradient-corrected linear interpolation of Malvar, He
// and Cutler ("High-quality linear interpolation for demosaicing of
// Bayer-patterned color images", ICASSP 2004): bilinear interpolation
// plus a fraction of the Laplacian of the colour actually sampled at the
// pixel, with the 5×5 filter coefficients of the paper. Cheap, and much
// sharper than bilinear with fewer fringes.
func demosaicMHC(t *tile, border int) {
	s, c, pl := t.s, t.c, t.planes()
	for y := border; y < t.h-border; y++ {
		for x := border; x < t.w-border; x++ {
			i := y*s + x
			own := t.lc[y&1][x&1]
			v := c[i]
			pl[own][i] = v
			n, so, e, w := c[i-s], c[i+s], c[i+1], c[i-1]
			n2, s2, e2, w2 := c[i-2*s], c[i+2*s], c[i+2], c[i-2]
			d := c[i-s-1] + c[i-s+1] + c[i+s-1] + c[i+s+1]
			if own == 1 {
				hc := t.lc[y&1][(x+1)&1]
				pl[hc][i] = (5*v + 4*(e+w) - (e2 + w2) - d + 0.5*(n2+s2)) * 0.125
				pl[2-hc][i] = (5*v + 4*(n+so) - (n2 + s2) - d + 0.5*(e2+w2)) * 0.125
			} else {
				ring := n2 + s2 + e2 + w2
				pl[1][i] = (4*v + 2*(n+so+e+w) - ring) * 0.125
				pl[2-own][i] = (6*v + 2*d - 1.5*ring) * 0.125
			}
		}
	}
}

// demosaicGeneric handles any CFA (X-Trans 6×6 in practice): each missing
// colour is the weighted mean of the photosites of that colour in the 3×3
// neighbourhood (orthogonal weight 2, diagonal 1), widened to 5×5 when the
// 3×3 has none. It is a robust fallback, not a high-quality X-Trans
// demosaic.
func demosaicGeneric(p *pipeline) func(*tile, int) {
	type tap struct {
		dx int8
		dy int8
		w  float32
	}
	// taps[phy][phx][colour]
	var taps [6][6][3][]tap
	colAt := func(x, y int) uint8 { return p.col[((y%p.ph+p.ph)%p.ph)*p.pw+(x%p.pw+p.pw)%p.pw] }
	for py := range p.ph {
		for px := range p.pw {
			for c := uint8(0); c < 3; c++ {
				var list []tap
				for _, r := range []int{1, 2} {
					for dy := -r; dy <= r; dy++ {
						for dx := -r; dx <= r; dx++ {
							if (dx == 0 && dy == 0) || colAt(px+dx, py+dy) != c {
								continue
							}
							w := float32(1)
							if dx == 0 || dy == 0 {
								w = 2
							}
							if r == 2 {
								w = 1 / float32(dx*dx+dy*dy)
							}
							list = append(list, tap{dx: int8(dx), dy: int8(dy), w: w})
						}
					}
					if len(list) > 0 {
						break
					}
				}
				var sum float32
				for _, tp := range list {
					sum += tp.w
				}
				for k := range list {
					list[k].w /= sum
				}
				taps[py][px][c] = list
			}
		}
	}
	return func(t *tile, border int) {
		s, c, pl := t.s, t.c, t.planes()
		for y := border; y < t.h-border; y++ {
			py := (y + t.ph[1]) % p.ph
			for x := border; x < t.w-border; x++ {
				px := (x + t.ph[0]) % p.pw
				i := y*s + x
				own := p.col[py*p.pw+px]
				for ch := uint8(0); ch < 3; ch++ {
					if ch == own {
						pl[ch][i] = c[i]
						continue
					}
					var v float32
					for _, tp := range taps[py][px][ch] {
						v += tp.w * c[i+int(tp.dy)*s+int(tp.dx)]
					}
					pl[ch][i] = v
				}
			}
		}
	}
}
