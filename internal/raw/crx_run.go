package raw

import (
	"runtime"
	"sync"
	"sync/atomic"
)

// crxPlanePos is the (row, column) in the 2×2 CFA cell of each plane, per
// cfaLayout. Plane 0 is red, 3 blue, 1 the green on red rows.
var crxPlanePos = [4][4][2]int{
	{{0, 0}, {0, 1}, {1, 0}, {1, 1}},
	{{0, 1}, {0, 0}, {1, 1}, {1, 0}},
	{{1, 0}, {1, 1}, {0, 0}, {0, 1}},
	{{1, 1}, {1, 0}, {0, 1}, {0, 0}},
}

// crxPixelsPerWorker is the image size per extra goroutine (a variable
// so that tests can make tiny images run in parallel).
var crxPixelsPerWorker = 1 << 18

// crxWorker holds the decoder state of one goroutine, reused from one
// (tile, plane) to the next. All workers' memory comes from a few shared
// allocations made once per image.
type crxWorker struct {
	bands []crxBand
	wav   *crxWavelet // nil for lossless images
	mem   crxSlab     // row buffers for the largest tile
}

// memNeed returns the int32 and byte counts of row buffers one worker
// needs for the largest tile.
func (img *crxImage) memNeed() (ints, bytes int) {
	n := img.hdr.imageLevels
	for ti := range img.tiles {
		t := &img.tiles[ti]
		ti32, tb := 0, 0
		for k := range t.geo {
			bi, bb := crxBandMem(&t.geo[k], n > 0, t.qp != nil)
			ti32 += bi
			tb += bb
		}
		for l := 0; l < n; l++ {
			ti32 += crxLevelRows * t.levelW[l]
		}
		ints, bytes = max(ints, ti32), max(bytes, tb)
	}
	return ints, bytes
}

// decode decodes every (tile, plane) pair, in parallel, into out.
func (img *crxImage) decode(out []uint16) error {
	type unit struct {
		t, c int
		err  error
	}
	nPlanes := img.hdr.nPlanes
	units := make([]unit, 0, len(img.tiles)*nPlanes)
	skipped := false
	for ti := range img.tiles {
		for c := range img.tiles[ti].planes {
			if img.tiles[ti].planes[c].skip {
				skipped = true
				continue
			}
			units = append(units, unit{t: ti, c: c})
		}
	}
	if skipped {
		clear(out) // samples of stopped planes stay zero
	}
	// Small images are not worth a goroutine per plane.
	nw := min(runtime.GOMAXPROCS(0), len(units), max(1, img.hdr.fWidth*img.hdr.fHeight/crxPixelsPerWorker))
	if nw > 0 {
		n := img.hdr.imageLevels
		nSub := 3*n + 1
		ints, bytes := img.memNeed()
		// Each worker's share is padded by a cache line, so that the
		// state two workers write is never on the same line.
		const pad = 64
		si, sb, sn := ints+pad/4, bytes+pad, nSub+1
		i32 := make([]int32, nw*si)
		u8 := make([]uint8, nw*sb)
		bands := make([]crxBand, nw*sn)
		workers := make([]crxWorker, nw)
		var wavs []crxWavelet
		if n > 0 {
			wavs = make([]crxWavelet, 2*nw) // every other one is padding
		}
		for k := range workers {
			ws := &workers[k]
			ws.bands = bands[k*sn : k*sn+nSub : k*sn+nSub]
			ws.mem.i32 = i32[k*si : k*si+ints : k*si+ints]
			ws.mem.u8 = u8[k*sb : k*sb+bytes : k*sb+bytes]
			if n > 0 {
				ws.wav = &wavs[2*k]
			}
		}
		var next atomic.Int64
		work := func(ws *crxWorker) {
			for {
				i := int(next.Add(1) - 1)
				if i >= len(units) {
					return
				}
				u := &units[i]
				u.err = ws.decodeUnit(img, &img.tiles[u.t], u.c, out)
			}
		}
		var wg sync.WaitGroup
		for k := 1; k < nw; k++ {
			wg.Go(func() { work(&workers[k]) })
		}
		work(&workers[0])
		wg.Wait()
	}
	for i := range units {
		if units[i].err != nil {
			return units[i].err
		}
	}
	if img.hdr.encType == 3 {
		img.burst(out)
	}
	return nil
}

// decodeUnit decodes plane c of tile t.
func (ws *crxWorker) decodeUnit(img *crxImage, t *crxTile, c int, out []uint16) error {
	p := &t.planes[c]
	n := img.hdr.imageLevels
	mem := ws.mem
	bands := ws.bands
	for i := range bands {
		bands[i].init(&mem, t, p, i, n > 0)
	}
	if n == 0 {
		for y := 0; y < t.h; y++ {
			row, err := bands[0].next()
			if err != nil {
				return err
			}
			img.put(out, t, c, y, row)
		}
		return nil
	}
	ws.wav.init(&mem, t, bands, n)
	top, err := ws.wav.start()
	if err != nil {
		return err
	}
	for y := 0; y < t.h; y++ {
		row, err := top.pull()
		if err != nil {
			return err
		}
		img.put(out, t, c, y, row)
	}
	return nil
}

// put stores row y of plane c of tile t in the mosaic.
func (img *crxImage) put(out []uint16, t *crxTile, c, y int, row []int32) {
	h := &img.hdr
	if h.nPlanes == 1 {
		o := out[(t.top+y)*h.fWidth+t.left:]
		o = o[:len(row)]
		for i, v := range row {
			o[i] = uint16(min(max(128+v, 0), 255))
		}
		return
	}
	pos := crxPlanePos[h.cfaLayout&3][c&3]
	o := out[(2*(t.top+y)+pos[0])*h.fWidth+2*t.left+pos[1]:]
	o = o[:2*len(row)-1]
	switch h.encType {
	case 0:
		off, top := int32(1)<<(h.nBits-1), int32(1)<<h.nBits-1
		for i, v := range row {
			o[2*i] = uint16(min(max(off+v, 0), top))
		}
	case 1:
		lo, hi := -int32(1)<<(h.nBits-1), int32(1)<<(h.nBits-1)-1
		for i, v := range row {
			o[2*i] = uint16(min(max(v, lo), hi))
		}
	default: // 3: plane values, converted by burst
		for i, v := range row {
			o[2*i] = uint16(v)
		}
	}
}

// burst undoes the colour transform of encType 3: plane 0 carries luma,
// planes 1 and 3 colour differences and plane 2 the green difference.
// The decoded planes are in out, truncated to 16 bits, at their CFA
// positions.
func (img *crxImage) burst(out []uint16) {
	h := &img.hdr
	pos := crxPlanePos[h.cfaLayout&3]
	mb := uint(h.medianBits)
	mu := int32(1) << (mb - 1) << 10
	top := int32(1)<<mb - 1
	clamp := func(v int32) uint16 { return uint16(min(max(v, 0), top)) }
	rows := func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			cell := out[2*y*h.fWidth : 2*(y+1)*h.fWidth]
			var at [4]int
			for c := range at {
				at[c] = pos[c][0]*h.fWidth + pos[c][1]
			}
			for x := 0; x < img.planeW; x++ {
				o := cell[2*x:]
				p0 := int32(int16(o[at[0]]))
				p1 := int32(int16(o[at[1]]))
				p2 := int32(int16(o[at[2]]))
				p3 := int32(int16(o[at[3]]))
				g := mu + 1024*p0 - 168*p1 - 585*p3
				if g < 0 {
					g = -int32((uint32(-g) + 512) >> 9 &^ 1)
				} else {
					g = int32((uint32(g) + 512) >> 9 &^ 1)
				}
				o[at[0]] = clamp((mu + 1024*p0 + 1510*p3 + 512) >> 10)
				o[at[1]] = clamp((p2 + g + 1) >> 1)
				o[at[2]] = clamp((g - p2 + 1) >> 1)
				o[at[3]] = clamp((mu + 1024*p0 + 1927*p1 + 512) >> 10)
			}
		}
	}
	n := min(runtime.GOMAXPROCS(0), img.planeH)
	var wg sync.WaitGroup
	for i := range n {
		y0, y1 := img.planeH*i/n, img.planeH*(i+1)/n
		wg.Go(func() { rows(y0, y1) })
	}
	wg.Wait()
}
