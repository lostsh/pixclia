// Copyright 2012 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.
//
// Adapted for rawroom from Go's image/jpeg/scan.go (BSD-3-Clause, see
// NOTICE): the successive-approximation refinement logic follows the Go
// implementation; rawroom rewrote it over its unstuffed bit reader so that
// restart intervals of a scan can be decoded concurrently.

package jpegx

// progScan decodes one scan into stored coefficients: progressive scans
// (G.1.2) and the scans of non-interleaved sequential images.
type progScan struct {
	d            *decoder
	sc           []scanComp
	ss, se       int
	ah, al       uint
	mcusX, mcusY int
	layout       []mcuBlock // nil for single-component scans
}

// decodeRange decodes MCUs [m0,m1), which start a restart interval (or
// the scan): DC predictors and the EOB run start at zero (F.2.1.3.1,
// G.1.2.2).
func (p *progScan) decodeRange(r *bitReader, m0, m1 int) {
	d := p.d
	var pred [4]int32
	eobrun := 0
	for m := m0; m < m1; m++ {
		mx, my := m%p.mcusX, m/p.mcusX
		if p.layout == nil {
			s := &p.sc[0]
			c := &d.comp[s.ci]
			o := (my*c.bw + mx) * 64
			p.block((*[64]int16)(c.coefs[o:o+64]), r, s.dc, s.ac, &pred[s.ci], &eobrun)
			continue
		}
		for i := range p.layout {
			b := &p.layout[i]
			c := &d.comp[b.comp]
			o := ((my*c.v+b.dy)*c.bw + mx*c.h + b.dx) * 64
			p.block((*[64]int16)(c.coefs[o:o+64]), r, b.dc, b.ac, &pred[b.comp], &eobrun)
		}
	}
}

func (p *progScan) block(blk *[64]int16, r *bitReader, dc, ac *huffTable, pred *int32, eobrun *int) {
	r.clamp()
	al := p.al
	if p.ah != 0 {
		p.refine(blk, r, ac, eobrun)
		return
	}
	if p.ss == 0 {
		*pred += r.receiveExtend(r.decode(dc))
		blk[0] = int16(*pred << al)
		if p.se == 0 {
			return
		}
	}
	if *eobrun > 0 {
		*eobrun--
		return
	}
	for k := max(p.ss, 1); k <= p.se; {
		rs := r.decode(ac)
		run, s := uint(rs>>4), rs&15
		if s == 0 {
			if run < 15 {
				*eobrun = 1<<run - 1
				if run > 0 {
					*eobrun += int(r.bits(run))
				}
				return
			}
			k += 16
			continue
		}
		k += int(run)
		if k > 63 {
			return
		}
		blk[unzig[k]] = int16(r.receiveExtend(s) << al)
		k++
	}
}

// refine handles a successive-approximation refinement scan (G.1.2.3).
func (p *progScan) refine(blk *[64]int16, r *bitReader, ac *huffTable, eobrun *int) {
	delta := int16(1) << p.al
	if p.ss == 0 {
		if r.bit() {
			blk[0] |= delta
		}
		return
	}
	k := p.ss
	if *eobrun == 0 {
	loop:
		for ; k <= p.se; k++ {
			var z int16
			rs := r.decode(ac)
			run, s := int(rs>>4), rs&15
			switch s {
			case 0:
				if run != 15 {
					*eobrun = 1 << run
					if run != 0 {
						*eobrun |= int(r.bits(uint(run)))
					}
					break loop
				}
			case 1:
				z = delta
				if !r.bit() {
					z = -z
				}
			default:
				return // corrupt
			}
			k = p.refineNonZeroes(blk, r, k, run, delta)
			if k > p.se {
				return
			}
			if z != 0 {
				blk[unzig[k]] = z
			}
		}
	}
	if *eobrun > 0 {
		*eobrun--
		p.refineNonZeroes(blk, r, k, -1, delta)
	}
}

// refineNonZeroes adds a correction bit to each non-zero coefficient from
// k on; with nz >= 0 it stops at the (nz+1)th zero coefficient.
func (p *progScan) refineNonZeroes(blk *[64]int16, r *bitReader, k, nz int, delta int16) int {
	for ; k <= p.se; k++ {
		u := unzig[k&63] & 63
		if blk[u] == 0 {
			if nz == 0 {
				break
			}
			nz--
			continue
		}
		if !r.bit() {
			continue
		}
		if blk[u] >= 0 {
			blk[u] += delta
		} else {
			blk[u] -= delta
		}
	}
	return k
}
