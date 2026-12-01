package raw

import "math/bits"

// crxBand decodes the rows of one subband of a (tile, plane).
//
// Two row buffers of w+2 entries alternate as the current row C and the
// previous row P; entries 0 and w+1 are padding read by the predictors.
// The first row's P is all zero. High bands also keep, per column, the
// Rice parameter reached there on the previous row.
type crxBand struct {
	w, h int
	row  int // rows decoded so far
	br   crxBits

	k  uint // Rice parameter
	s  int  // run state
	x  []int32
	y  []int32
	kh []uint8 // per-column Rice parameters (high bands)

	m      int32 // rounding step, 0 for exact residuals
	mShift uint8

	empty      bool
	predictive bool

	// Dequantisation (wavelet bands only).
	quant   bool
	perLine bool // a quantiser update precedes each row
	qpMiss  bool // the tile announces a QP map that was not decoded
	kq      uint8
	q       int32 // scalar quantiser
	scale   int32
	qMult   uint32
	qBase   int32
	qpStart int          // offset of the band's level table in qp.tab
	qp      *crxQPTables // QP map of the tile, nil if none
	geo     *crxBandGeo
	out     []int32 // dequantised row
	qpMul   []int32 // QP multipliers of the current row, per table column
}

// crxSlab hands out row buffers from one allocation, so that a
// worker allocates its memory once per image, not per (tile, plane).
type crxSlab struct {
	i32 []int32
	u8  []uint8
}

// ints returns n int32s, not cleared.
func (s *crxSlab) ints(n int) []int32 {
	r := s.i32[:n:n]
	s.i32 = s.i32[n:]
	return r
}

// zints returns n zeroed int32s.
func (s *crxSlab) zints(n int) []int32 {
	r := s.ints(n)
	clear(r)
	return r
}

// zbytes returns n zeroed bytes.
func (s *crxSlab) zbytes(n int) []uint8 {
	r := s.u8[:n:n]
	s.u8 = s.u8[n:]
	clear(r)
	return r
}

// crxBandMem returns the int32 and byte counts a band takes from the
// slab.
func crxBandMem(g *crxBandGeo, wavelet, qp bool) (ints, bytes int) {
	ints = 2 * (g.w + 2)
	if wavelet {
		ints += g.w
		if qp {
			ints += crxQPMulLen(g)
		}
	}
	return ints, g.w + 2
}

// crxQPMulLen bounds the number of QP table columns a band row spans.
func crxQPMulLen(g *crxBandGeo) int { return g.w>>g.qShift + 2 }

// init prepares the decoder of band i of plane p of tile t, with buffers
// from mem.
func (d *crxBand) init(mem *crxSlab, t *crxTile, p *crxPlaneInfo, i int, wavelet bool) {
	info := &p.bands[i]
	g := &t.geo[i]
	*d = crxBand{w: g.w, h: g.h, geo: g, empty: info.data == nil, br: newCRXBits(info.data)}
	d.predictive = i == 0 && p.predictive
	if p.round != 0 {
		d.m = 1 << (p.round - 1)
		d.mShift = uint8(p.round)
	}
	d.x, d.y = mem.zints(d.w+2), mem.zints(d.w+2)
	d.kh = mem.zbytes(d.w + 2)
	if !wavelet {
		return
	}
	d.quant = true
	d.out = mem.zints(d.w) // stays zero for an empty band
	d.q = info.q
	d.scale = crxScale(d.q)
	if !t.hasQP {
		d.perLine = info.perLineQ
		return
	}
	d.qp = t.qp
	if d.qp == nil {
		d.qpMiss = true
		return
	}
	d.qMult, d.qBase = info.qMult, info.qBase
	d.qpMul = mem.ints(crxQPMulLen(g))
	lv := 0
	if i > 0 {
		lv = (i - 1) / 3
	}
	d.qpStart = d.qp.start[lv]
}

// next returns the next row of the band, dequantised for a wavelet band.
// The slice is valid until the following call.
func (d *crxBand) next() ([]int32, error) {
	if d.empty {
		if d.quant {
			return d.out, nil // stays zero
		}
		return d.x[1 : d.w+1], nil
	}
	if d.row >= d.h {
		return nil, crxErr("subband row %d of %d", d.row+1, d.h)
	}
	if d.perLine {
		u := d.br.codeQ(uint(d.kq))
		d.q += crxSigned(u)
		kq := crxUpdK(uint(d.kq), u) // at most 9 from 7
		d.kq = uint8(kq)
		if kq > 7 {
			return nil, crxErr("quantiser parameter out of range")
		}
		d.scale = crxScale(d.q)
	}
	var row []int32
	var bad bool
	if d.row&1 == 0 {
		row, bad = d.decodeRow(d.y, d.x)
	} else {
		row, bad = d.decodeRow(d.x, d.y)
	}
	if bad {
		return nil, crxErr("bad run length")
	}
	if d.br.eof {
		return nil, crxErr("subband data truncated")
	}
	r := d.row
	d.row++
	if !d.quant {
		return row, nil
	}
	return d.dequant(row, r)
}

// decodeRow decodes one row into c, with p the previous row, and returns
// the samples c[1:w+1].
func (d *crxBand) decodeRow(c, p []int32) ([]int32, bool) {
	var bad bool
	switch {
	case !d.predictive && d.row == 0:
		bad = d.coefRow0(c, p)
	case !d.predictive:
		bad = d.coefRow(c, p)
	case d.m != 0 && d.row == 0:
		bad = d.roundRow0(c)
	case d.m != 0:
		bad = d.roundRow(c, p)
	case d.row == 0:
		bad = d.predRow0(c)
	default:
		bad = d.predRow(c, p)
	}
	return c[1 : d.w+1], bad
}

// crxMED is the median edge predictor of x from its left (a), upper (b)
// and upper-left (c) neighbours: a+b-c, clamped to [min(a,b), max(a,b)].
// Written to compile to conditional moves (its branches are not
// predictable).
func crxMED(a, b, c int32) int32 {
	d := b - c
	neg := d < 0
	r := a + d
	x := b
	if (a < b) == neg {
		x = a
	}
	if (c < a) != neg {
		r = x
	}
	return r
}

// lookAhead is the activity estimate (u + |2(up-right - up)|) / 2.
func lookAhead(u uint32, up, ur int32) uint32 {
	return (u + crxAbs(2*(ur-up))) >> 1
}

// predRow0 decodes the first row of a predicted band.
func (d *crxBand) predRow0(c []int32) bool {
	w := d.w
	c = c[:w+2]
	c[0] = 0
	bad := false
	j := 1
	for j < w {
		pred := c[j-1]
		if pred == 0 {
			n, b := d.br.run(&d.s, w-j+1)
			bad = bad || b
			clear(c[j : j+n])
			j += n
			if j > w {
				break
			}
		}
		u := d.br.code(d.k)
		c[j] = pred + crxSigned(u)
		d.k = crxUpdK15(d.k, u)
		j++
	}
	if j == w {
		u := d.br.code(d.k)
		c[w] = c[w-1] + crxSigned(u)
		d.k = crxUpdK15(d.k, u)
	}
	c[w+1] = c[w] + 1
	return bad
}

// predRow decodes a row after the first of a predicted band. This and
// coefRow are the hot loops: the bit accumulator is kept in locals and the
// common short code is read inline.
func (d *crxBand) predRow(c, p []int32) bool {
	w := d.w
	c, p = c[:w+2], p[:w+2]
	c[0] = p[1]
	br := &d.br
	acc, nb, k := br.acc, br.n, d.k
	bad := false
	j := 1
	left := c[0]
	for j < w {
		q := p[j-1 : j+2 : j+2]
		ul, up, ur := q[0], q[1], q[2]
		if left != up || left != ur {
			var u uint32
			z := uint(bits.LeadingZeros64(acc))
			if l := z + 1 + k; l <= nb && z < crxEscT {
				// Shift counts below 64 (z < 41, k ≤ 15) let the
				// compiler drop its overflow handling.
				t := acc << ((z + 1) & 63)
				u = uint32(z)<<(k&15) | uint32(t>>1>>((63-k)&63))
				acc = t << (k & 15)
				nb -= l
			} else {
				br.acc, br.n = acc, nb
				u = br.codeRefill(k)
				acc, nb = br.acc, br.n
			}
			left = crxMED(left, up, ul) + crxSigned(u)
			c[j] = left
			k = crxUpdK15(k, lookAhead(u, up, ur))
			j++
			continue
		}
		br.acc, br.n = acc, nb
		n, b := br.run(&d.s, w-j+1)
		bad = bad || b
		for i := j; i < j+n; i++ {
			c[i] = left
		}
		j += n
		if j <= w {
			up := p[j]
			u := br.code(k)
			c[j] = up + crxSigned(u)
			v := u
			if j < w {
				v = lookAhead(u, up, p[j+1])
			}
			k = crxUpdK15(k, v)
			j++
		}
		left = c[j-1]
		acc, nb = br.acc, br.n
	}
	br.acc, br.n = acc, nb
	if j == w {
		u := br.code(k)
		c[w] = crxMED(c[w-1], p[w], p[w-1]) + crxSigned(u)
		k = crxUpdK15(k, u)
	}
	d.k = k
	c[w+1] = c[w] + 1
	return bad
}

// rounded applies a residual in steps of the rounding step m.
func (d *crxBand) rounded(pred int32, u uint32) int32 {
	s := crxSigned(u)
	return pred + 2*d.m*s + (s >> 31)
}

// roundRow0 decodes the first row of a predicted band with rounding.
func (d *crxBand) roundRow0(c []int32) bool {
	w := d.w
	c = c[:w+2]
	c[0] = 0
	bad := false
	j := 1
	for j < w {
		left := c[j-1]
		pred := left
		if crxAbs(left) <= uint32(d.m) {
			n, b := d.br.run(&d.s, w-j+1)
			bad = bad || b
			for i := j; i < j+n; i++ {
				c[i] = left
			}
			j += n
			if j > w {
				break
			}
			pred = 0
		}
		u := d.br.code(d.k)
		c[j] = d.rounded(pred, u)
		d.k = crxUpdK15(d.k, u)
		j++
	}
	if j == w {
		u := d.br.code(d.k)
		c[w] = d.rounded(c[w], u)
		d.k = crxUpdK15(d.k, u)
	}
	c[w+1] = c[w] + 1
	return bad
}

// roundRow decodes a row after the first of a predicted band with
// rounding.
func (d *crxBand) roundRow(c, p []int32) bool {
	w := d.w
	c, p = c[:w+2], p[:w+2]
	m := d.m
	p[0] = p[1]
	c[0] = p[1]
	bad := false
	flat := false // the previous symbol saw an edge above-right
	// sym decodes position j with prediction pred, with or without the
	// look-ahead activity estimate.
	sym := func(j int, pred int32, look bool) {
		u := d.br.code(d.k)
		c[j] = d.rounded(pred, u)
		v := u
		if look {
			up, ur := p[j], p[j+1]
			var q int32
			if g := ur - up; g > 0 {
				q = (g + m - 1) >> d.mShift
			} else {
				q = -((up - ur + m) >> d.mShift)
			}
			v = (u + 2*crxAbs(q)) >> 1
		}
		d.k = crxUpdK15(d.k, v)
	}
	j := 1
	for j < w {
		left, up, ul, ur := c[j-1], p[j], p[j-1], p[j+1]
		switch {
		case crxAbs(ur-up) > uint32(m):
			sym(j, crxMED(left, up, ul), true)
			flat = true
			j++
		case flat || crxAbs(ul-left) > uint32(m):
			sym(j, crxMED(left, up, ul), true)
			flat = false
			j++
		default:
			n, b := d.br.run(&d.s, w-j+1)
			bad = bad || b
			for i := j; i < j+n; i++ {
				c[i] = left
			}
			j += n
			if j < w {
				sym(j, p[j], true)
				flat = crxAbs(p[j+1]-p[j]) > uint32(m)
				j++
			} else if j == w {
				sym(j, p[j], false)
				j++
			}
		}
	}
	if j == w {
		sym(w, crxMED(c[w-1], p[w], p[w-1]), false)
	}
	c[w+1] = c[w] + 1
	return bad
}

// coefRow0 decodes the first row of a band without prediction.
func (d *crxBand) coefRow0(c, p []int32) bool {
	w := d.w
	c, kh := c[:w+2], d.kh[:w+2]
	c[0], p[0] = 0, 0
	bad := false
	j := 1
	for j < w {
		if c[j-1] != 0 {
			u := d.br.code(d.k)
			c[j] = crxSigned(u)
			d.k = crxUpdK15(d.k, u)
		} else {
			n, b := d.br.run(&d.s, w-j+1)
			bad = bad || b
			clear(c[j : j+n])
			clear(kh[j : j+n])
			j += n
			if j > w {
				break
			}
			u := d.br.code(d.k)
			c[j] = crxSigned(u + 1)
			d.k = crxUpdK15(d.k, u)
		}
		kh[j] = uint8(d.k)
		j++
	}
	if j == w {
		u := d.br.code(d.k)
		c[w] = crxSigned(u)
		d.k = crxUpdK15(d.k, u)
		kh[w] = uint8(d.k)
	}
	c[w+1] = 0
	return bad
}

// coefRow decodes a row after the first of a band without prediction.
func (d *crxBand) coefRow(c, p []int32) bool {
	w := d.w
	c, p, kh := c[:w+2], p[:w+2], d.kh[:w+2]
	br := &d.br
	acc, nb, k := br.acc, br.n, d.k
	bad := false
	// hist adjusts the Rice parameter to the one reached on the
	// previous row one column to the right.
	hist := func(k uint, h uint8) uint {
		r := min(k, 15)
		if int(h)-int(k) > 1 {
			r = k + 1
		}
		return r
	}
	j := 1
	for j < w {
		if p[j+1]|p[j]|c[j-1] != 0 {
			var u uint32
			z := uint(bits.LeadingZeros64(acc))
			if l := z + 1 + k; l <= nb && z < crxEscT {
				// Shift counts below 64 (z < 41, k ≤ 15) let the
				// compiler drop its overflow handling.
				t := acc << ((z + 1) & 63)
				u = uint32(z)<<(k&15) | uint32(t>>1>>((63-k)&63))
				acc = t << (k & 15)
				nb -= l
			} else {
				br.acc, br.n = acc, nb
				u = br.codeRefill(k)
				acc, nb = br.acc, br.n
			}
			c[j] = crxSigned(u)
			k = hist(crxUpdK(k, u), kh[j+1])
			kh[j] = uint8(k)
			j++
			continue
		}
		br.acc, br.n = acc, nb
		n, b := br.run(&d.s, w-j+1)
		bad = bad || b
		clear(c[j : j+n])
		clear(kh[j : j+n])
		j += n
		if j == w {
			u := br.code(k)
			c[w] = crxSigned(u + 1)
			k = crxUpdK15(k, u)
			kh[w] = uint8(k)
			d.k = k
			return bad
		}
		if j > w {
			d.k = k
			return bad
		}
		u := br.code(k)
		c[j] = crxSigned(u + 1)
		k = hist(crxUpdK(k, u), kh[j+1])
		kh[j] = uint8(k)
		j++
		acc, nb = br.acc, br.n
	}
	br.acc, br.n = acc, nb
	if j == w {
		u := br.code(k)
		c[w] = crxSigned(u)
		k = crxUpdK15(k, u)
		kh[w] = uint8(k)
	}
	d.k = k
	return bad
}

// crxSteps are the quantiser steps of one octave.
var crxSteps = [6]uint32{0x28, 0x2D, 0x33, 0x39, 0x40, 0x48}

// crxStep is the dequantisation step of quantiser q: six steps per
// doubling, 1.0 at q = 36 in units of 1/40.
func crxStep(q int32) uint32 {
	qd, qm := q/6, q%6
	if qd >= 6 {
		return crxSteps[qm] << (uint32(qd-6) & 31)
	}
	return crxSteps[max(0, qm)] >> (uint32(6-qd) & 31)
}

func crxScale(q int32) int32 { return int32(crxStep(q)) }

// dequant scales row r of the band into d.out.
func (d *crxBand) dequant(row []int32, r int) ([]int32, error) {
	out := d.out[:len(row)]
	if d.qp == nil {
		if d.qpMiss {
			return nil, crxErr("missing QP map")
		}
		s := d.scale
		for i, v := range row {
			out[i] = v * s
		}
		return out, nil
	}
	g := d.geo
	var tr int
	switch {
	case r < g.rowStart:
	case r < g.h-g.rowEnd:
		tr = r - g.rowEnd
	default:
		tr = g.h - g.rowEnd - g.rowStart - 1
	}
	base := d.qpStart + d.qp.w*tr
	// Band columns map to table columns in three spans: before colStart
	// (column 0), then one table column per 1<<qShift band columns, then
	// from w-colEnd on, the last column of the middle span. The row's
	// multipliers for table columns 0..last are computed once.
	last := (g.w - g.colEnd - g.colStart - 1) >> g.qShift
	tab := d.qp.tab
	if last < 0 || last >= len(d.qpMul) || base < 0 || base+last >= len(tab) {
		return nil, crxErr("QP map index out of range")
	}
	mul := d.qpMul[:last+1]
	qm, qb := d.qMult, uint32(d.qBase)
	for i, t := range tab[base : base+last+1] {
		mul[i] = min(max(int32(qb+t*qm>>3), 1), 0x168000)
	}
	w := len(row)
	e1 := min(g.colStart, w)
	e2 := max(e1, min(w-g.colEnd, w))
	m := mul[0]
	for i := 0; i < e1; i++ {
		out[i] = row[i] * m
	}
	// The middle span starts at colStart (e1, unless the band is
	// narrower), in blocks of 1<<qShift columns sharing a multiplier.
	a, tc := e1, 0
	switch step := 1 << uint(g.qShift); step {
	case 4:
		for ; a+4 <= e2; a, tc = a+4, tc+1 {
			m := mul[tc]
			o, r := (*[4]int32)(out[a:]), (*[4]int32)(row[a:])
			o[0], o[1], o[2], o[3] = r[0]*m, r[1]*m, r[2]*m, r[3]*m
		}
	case 2:
		for ; a+2 <= e2; a, tc = a+2, tc+1 {
			m := mul[tc]
			o, r := (*[2]int32)(out[a:]), (*[2]int32)(row[a:])
			o[0], o[1] = r[0]*m, r[1]*m
		}
	default:
		for ; a+step <= e2; a, tc = a+step, tc+1 {
			m := mul[tc]
			for i := a; i < a+step; i++ {
				out[i] = row[i] * m
			}
		}
	}
	if a < e2 {
		m := mul[tc]
		for i := a; i < e2; i++ {
			out[i] = row[i] * m
		}
	}
	m = mul[last]
	for i := e2; i < w; i++ {
		out[i] = row[i] * m
	}
	return out, nil
}

// codeQ reads a quantiser update or QP map code: escape after 23 zeros,
// to 8 bits.
func (b *crxBits) codeQ(k uint) uint32 {
	return b.codeSlow(k, crxEscTQ, crxEscEQ)
}

// crxQPTables holds the QP step tables of a tile, one per wavelet level,
// coarsest first, stored back to back as the reference decoder does (a
// table row index may run into the previous level's table).
type crxQPTables struct {
	w     int    // columns
	start [3]int // offset of each level's table
	tab   []uint32
}

// decodeQPMap decodes the QP map of tile t: a ceil(w/8) × ceil(h/2)
// raster coded like a predicted band, then derives the step tables of
// the n wavelet levels.
func decodeQPMap(data []byte, t *crxTile, n int) (*crxQPTables, error) {
	if n < 1 || n > 3 {
		return nil, crxErr("QP map without wavelet")
	}
	qw, qh := (t.w+7)/8, (t.h+1)/2
	br := newCRXBits(data)
	scratch := make([]int32, qw*qh+2*(qw+2))
	qp, pp, cc := scratch[:qw*qh], scratch[qw*qh:qw*qh+qw+2], scratch[qw*qh+qw+2:]
	var k uint
	for r := 0; r < qh; r++ {
		c, p := cc, pp
		if r&1 == 1 {
			c, p = pp, cc
		}
		if r == 0 {
			c[0] = 0
			for x := 1; x <= qw; x++ {
				u := br.codeQ(k)
				c[x] = c[x-1] + crxSigned(u)
				k = min(crxUpdK(k, u), 7)
			}
		} else {
			c[0] = p[1]
			for x := 1; x <= qw; x++ {
				a, b, cl := c[x-1], p[x], p[x-1]
				d := b - cl
				var pred int32
				switch {
				case (cl-a < 0) == (d < 0):
					pred = a + d
				case (a < b) == (d < 0):
					pred = a
				default:
					pred = b
				}
				u := br.codeQ(k)
				c[x] = pred + crxSigned(u)
				v := u
				if x < qw {
					v = (u + 2*crxAbs(p[x+1]-p[x])) >> 1
				}
				k = min(crxUpdK(k, v), 7)
			}
		}
		c[qw+1] = c[qw] + 1
		if br.eof {
			return nil, crxErr("QP map truncated")
		}
		for x := 0; x < qw; x++ {
			qp[r*qw+x] = c[x+1] + 4
		}
	}

	at := func(y, x int) int32 { return qp[min(y, qh-1)*qw+x] }
	rows := [3]int{}
	for l := 0; l < n; l++ {
		// Level l is n-1-l steps coarser than the finest.
		rows[l] = (t.h + (2 << (n - 1 - l)) - 1) >> (n - l)
	}
	tabs := &t.qpTables
	*tabs = crxQPTables{w: qw}
	total := 0
	for l := 0; l < n; l++ {
		tabs.start[l] = total
		total += rows[l] * qw
	}
	tabs.tab = make([]uint32, total)
	for l := 0; l < n; l++ {
		f := 1 << (n - 1 - l) // QP rows averaged per table row
		dst := tabs.tab[tabs.start[l]:]
		for y := 0; y < rows[l]; y++ {
			for x := 0; x < qw; x++ {
				var s int32
				for i := 0; i < f; i++ {
					s += at(f*y+i, x)
				}
				dst[y*qw+x] = crxStep(s / int32(f))
			}
		}
	}
	return tabs, nil
}
