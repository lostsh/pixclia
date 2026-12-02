package raw

// Inverse LeGall 5/3 wavelet of a CRX tile.
//
// Each level ℓ (0 = coarsest) rebuilds a Wℓ × Hℓ raster from four inputs:
// its low band LL (subband 0 for level 0, else the rows of level ℓ-1) and
// its high bands HL, LH and HH. Horizontal synthesis turns a (LL, HL) row
// pair into a vertically-low row Lv and an (LH, HH) pair into a
// vertically-high row Hv; vertical lifting then makes two output rows
// from each new (Lv, Hv) and the previous Hv.
//
// The level is a pull-driven pipeline with a ring of five rows, as in the
// reference decoder. Its bookkeeping is reproduced exactly because, in a
// tile with a tile below, the last rows it returns are stale ring entries
// rather than lifting results, and that is what the reference produces.

// crxSynthNeeds returns the low and high band row lengths read by the
// horizontal synthesis of a row of width w.
func crxSynthNeeds(w int, l, r bool) (lo, hi int) {
	m := 0 // interior steps
	if w > 3 {
		m = (w - 2) / 2
	}
	lo, hi = m+1, m+1
	if r || w&1 == 1 {
		lo++
	}
	if r {
		hi++
	}
	if l {
		hi++
	}
	return lo, hi
}

// crxSynthH is the horizontal inverse lifting: x[2i] from the low band
// minus the neighbouring high coefficients, x[2i+1] from the high band
// plus the mean of its even neighbours. Without a neighbour the edge is
// mirrored; toward one, the band's extra coefficients are used (with a
// left neighbour hi[0] is the coefficient before the tile).
func crxSynthH(x, lo, hi []int32, l, r bool) {
	w := len(x)
	if w <= 1 {
		if w == 1 {
			x[0] = lo[0]
		}
		return
	}
	if l {
		x[0] = lo[0] - ((hi[0] + hi[1] + 2) >> 2)
		hi = hi[1:]
	} else {
		x[0] = lo[0] - ((hi[0] + 1) >> 1)
	}
	m := 0
	if w > 3 {
		m = (w - 2) / 2
	}
	lo, hi = lo[:m+2-btoi(!r && w&1 == 0)], hi[:m+1+btoi(r)]
	prev := x[0]
	for i := 0; i < m; i++ {
		h0, h1 := hi[i], hi[i+1]
		e := lo[i+1] - ((h0 + h1 + 2) >> 2)
		x[2*i+1] = h0 + ((prev + e) >> 1)
		x[2*i+2] = e
		prev = e
	}
	e := 2 * m
	switch {
	case r:
		d := lo[m+1] - ((hi[m] + hi[m+1] + 2) >> 2)
		x[e+1] = hi[m] + ((x[e] + d) >> 1)
		if w&1 == 1 {
			x[e+2] = d
		}
	case w&1 == 1:
		d := lo[m+1] - ((hi[m] + 1) >> 1)
		x[e+1] = hi[m] + ((x[e] + d) >> 1)
		x[e+2] = d
	default:
		x[e+1] = x[e] + hi[m]
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// crxLevel is the reconstruction pipeline of one wavelet level.
type crxLevel struct {
	w, h       int
	t, b       bool // tile has a neighbour above, below
	l, r       bool
	ring       [5][]int32
	head       int // ring index of the last row made (kept mod 5)
	ready      int // rows made but not yet pulled (may go negative)
	c          int // index of that last row
	hv, hvNew  []int32
	lv         []int32
	ll         *crxBand  // level 0: subband 0
	below      *crxLevel // other levels: the coarser level
	hl, lh, hh *crxBand
}

func mod5(i int) int { return ((i % 5) + 5) % 5 }

// llRow returns the next low band row.
func (v *crxLevel) llRow() ([]int32, error) {
	if v.below == nil {
		return v.ll.next()
	}
	return v.below.pull()
}

// pull returns the next row of the level.
func (v *crxLevel) pull() ([]int32, error) {
	if v.ready == 0 {
		if err := v.advance(); err != nil {
			return nil, err
		}
	}
	row := v.ring[mod5(v.head-v.ready)]
	v.ready--
	return row, nil
}

// lowRow computes Lv from the next LL and HL rows.
func (v *crxLevel) lowRow() error {
	ll, err := v.llRow()
	if err != nil {
		return err
	}
	hl, err := v.hl.next()
	if err != nil {
		return err
	}
	crxSynthH(v.lv, ll, hl, v.l, v.r)
	return nil
}

// highRow computes a Hv row into dst from the next LH and HH rows.
func (v *crxLevel) highRow(dst []int32) error {
	lh, err := v.lh.next()
	if err != nil {
		return err
	}
	hh, err := v.hh.next()
	if err != nil {
		return err
	}
	crxSynthH(dst, lh, hh, v.l, v.r)
	return nil
}

// advance makes the next rows of the level.
func (v *crxLevel) advance() error {
	x0 := v.ring[v.head]
	x1 := v.ring[mod5(v.head+1)]
	x2 := v.ring[mod5(v.head+2)]
	switch {
	case v.c < v.h-3:
		if err := v.lowRow(); err != nil {
			return err
		}
		if err := v.highRow(v.hvNew); err != nil {
			return err
		}
		lv, hv, hn := v.lv[:len(x0)], v.hv[:len(x0)], v.hvNew[:len(x0)]
		x1, x2 = x1[:len(x0)], x2[:len(x0)]
		for i := range x0 {
			e := lv[i] - ((hv[i] + hn[i] + 2) >> 2)
			x2[i] = e
			x1[i] = hv[i] + ((x0[i] + e) >> 1)
		}
		v.hv, v.hvNew = v.hvNew, v.hv
		v.head, v.ready, v.c = mod5(v.head+2), v.ready+2, v.c+2
	case !v.b && v.h&1 == 1:
		if err := v.lowRow(); err != nil {
			return err
		}
		lv, hv := v.lv[:len(x0)], v.hv[:len(x0)]
		x1, x2 = x1[:len(x0)], x2[:len(x0)]
		for i := range x0 {
			e := lv[i] - ((hv[i] + 1) >> 1)
			x2[i] = e
			x1[i] = hv[i] + ((x0[i] + e) >> 1)
		}
		v.head, v.ready, v.c = mod5(v.head+3), v.ready+3, v.c+3
	case !v.b:
		hv := v.hv[:len(x0)]
		x1 = x1[:len(x0)]
		for i := range x0 {
			x1[i] = x0[i] + hv[i]
		}
		v.head, v.ready, v.c = mod5(v.head+2), v.ready+2, v.c+2
	default:
		// A tile below: the reference reconstructs nothing more but still
		// consumes one row of every input.
		return v.consume()
	}
	return nil
}

// consume reads (and discards) the inputs of one step.
func (v *crxLevel) consume() error {
	var err error
	if v.below == nil {
		_, err = v.ll.next()
	} else {
		err = v.below.inputOnly()
	}
	if err != nil {
		return err
	}
	for _, b := range []*crxBand{v.hl, v.lh, v.hh} {
		if _, err := b.next(); err != nil {
			return err
		}
	}
	return nil
}

// inputOnly consumes the inputs the next advance would read, if one were
// due, without changing the level's state.
func (v *crxLevel) inputOnly() error {
	if v.ready != 0 {
		return nil
	}
	switch {
	case v.c < v.h-3 || v.b:
		return v.consume()
	case v.h&1 == 1:
		var err error
		if v.below == nil {
			_, err = v.ll.next()
		} else {
			err = v.below.inputOnly()
		}
		if err != nil {
			return err
		}
		_, err = v.hl.next()
		return err
	}
	return nil
}

// prime makes the first row of the level and advances once.
func (v *crxLevel) prime() error {
	var ll []int32
	if v.below == nil {
		var err error
		if ll, err = v.ll.next(); err != nil {
			return err
		}
	} else {
		u := v.below
		ll = u.ring[mod5(u.head-u.ready)]
		u.ready--
	}
	hl, err := v.hl.next()
	if err != nil {
		return err
	}
	crxSynthH(v.lv, ll, hl, v.l, v.r)
	if err := v.highRow(v.hv); err != nil {
		return err
	}
	x0 := v.ring[0]
	lv := v.lv[:len(x0)]
	if !v.t {
		hv := v.hv[:len(x0)]
		for i := range x0 {
			x0[i] = lv[i] - ((hv[i] + 1) >> 1)
		}
	} else {
		// With a tile above, the first band rows are the row before the
		// tile, Hv[-1] (in v.hv), and the second pair is Hv[0]. The
		// reference reads Hv[0] shifted by an even offset, wrapping onto
		// the outputs just computed.
		if err := v.highRow(v.hvNew); err != nil {
			return err
		}
		hm, h0 := v.hv[:len(x0)], v.hvNew[:len(x0)]
		w := len(x0)
		sh := 0
		if w > 3 {
			sh = 2 * ((w - 2) / 2)
		}
		for i := range x0 {
			var e int32
			if i+sh < w {
				e = h0[i+sh]
			} else {
				e = x0[i+sh-w]
			}
			x0[i] = lv[i] - ((hm[i] + e + 2) >> 2)
		}
		v.hv, v.hvNew = v.hvNew, v.hv
	}
	v.head, v.ready, v.c = 0, 0, 0
	return v.advance()
}

// crxWavelet is the inverse transform of a (tile, plane).
type crxWavelet struct {
	levels [3]crxLevel
	n      int
}

// crxLevelRows is the number of rows of a level's width it holds: the
// ring of five, Lv and two Hv.
const crxLevelRows = 8

// init sets up the levels of tile t. Their rows need no clearing: every
// ring slot, Lv and Hv row is written before it is read (levels are at
// least 6 rows high, see geometry).
func (w *crxWavelet) init(mem *crxSlab, t *crxTile, bands []crxBand, n int) {
	w.n = n
	for l := 0; l < n; l++ {
		v := &w.levels[l]
		*v = crxLevel{w: t.levelW[l], h: t.levelH[l], l: t.l, r: t.r, t: t.t, b: t.b}
		for i := range v.ring {
			v.ring[i] = mem.ints(v.w)
		}
		v.hv, v.hvNew, v.lv = mem.ints(v.w), mem.ints(v.w), mem.ints(v.w)
		if l == 0 {
			v.ll = &bands[0]
		} else {
			v.below = &w.levels[l-1]
		}
		v.hl, v.lh, v.hh = &bands[3*l+1], &bands[3*l+2], &bands[3*l+3]
	}
}

// start primes the levels and returns the top level.
func (w *crxWavelet) start() (*crxLevel, error) {
	for l := 0; l < w.n; l++ {
		if err := w.levels[l].prime(); err != nil {
			return nil, err
		}
	}
	return &w.levels[w.n-1], nil
}
