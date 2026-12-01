package raw

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"testing"
)

// A test-only CRX encoder for lossless (no wavelet) bands, used to build
// synthetic samples that must decode back exactly. It mirrors the bit
// syntax of the decoder: Rice codes with escape, zero runs, the median
// predictor and the per-column Rice history of unpredicted bands.

type crxBitWriter struct {
	buf  []byte
	acc  uint64
	nacc uint
}

func (w *crxBitWriter) put(v uint32, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		w.acc = w.acc<<1 | uint64(v>>uint(i)&1)
		w.nacc++
		if w.nacc == 8 {
			w.buf = append(w.buf, byte(w.acc))
			w.acc, w.nacc = 0, 0
		}
	}
}

// bytes flushes with zero padding and appends 8 spare zero bytes (an
// encoder must not end a stream inside a code's zero prefix).
func (w *crxBitWriter) bytes() []byte {
	for w.nacc != 0 {
		w.put(0, 1)
	}
	return w.buf
}

func (w *crxBitWriter) code(u uint32, k uint) {
	if z := u >> k; z < crxEscT {
		w.put(0, uint(z))
		w.put(1, 1)
		w.put(u, k)
		return
	}
	w.put(0, crxEscT)
	w.put(1, 1)
	w.put(u, crxEscE)
}

func crxUnsigned(v int32) uint32 { return uint32(v<<1) ^ uint32(v>>31) }

// run encodes a run of n samples (0 ≤ n ≤ rem) and updates s like the
// decoder.
func (w *crxBitWriter) run(n, rem int, s *int) {
	if n == 0 {
		w.put(0, 1)
		return
	}
	w.put(1, 1)
	cur := 1
	for {
		switch {
		case cur+crxRunStep[*s] <= n:
			w.put(1, 1)
			cur += crxRunStep[*s]
			if *s < 31 {
				*s++
			}
			if cur == rem {
				return
			}
			continue
		case n == rem:
			w.put(1, 1) // overshoot: saturates at rem
			return
		}
		w.put(0, 1)
		break
	}
	w.put(uint32(n-cur), crxRunBits[*s])
	if *s > 0 {
		*s--
	}
}

// encodeBand codes a w×h band (rows of samples) without rounding.
func encodeBand(rows [][]int32, predictive bool) []byte {
	h, w := len(rows), len(rows[0])
	var bw crxBitWriter
	var k uint
	s := 0
	P := make([]int32, w+2)
	C := make([]int32, w+2)
	kh := make([]uint8, w+2)
	runLen := func(row []int32, j int, v int32) int { // equal samples from j
		n := 0
		for j+n <= w && row[j+n-1] == v {
			n++
		}
		return n
	}
	for r := 0; r < h; r++ {
		copy(C[1:], rows[r])
		switch {
		case predictive && r == 0:
			C[0] = 0
			j := 1
			for j < w {
				pred := C[j-1]
				if pred == 0 {
					n := runLen(rows[r], j, 0)
					bw.run(n, w-j+1, &s)
					j += n
					if j > w {
						break
					}
				}
				u := crxUnsigned(C[j] - pred)
				bw.code(u, k)
				k = crxUpdK15(k, u)
				j++
			}
			if j == w {
				u := crxUnsigned(C[w] - C[w-1])
				bw.code(u, k)
				k = crxUpdK15(k, u)
			}
		case predictive:
			C[0] = P[1]
			j := 1
			for j < w {
				left, up, ur := C[j-1], P[j], P[j+1]
				if left != up || left != ur {
					u := crxUnsigned(C[j] - crxMED(left, up, P[j-1]))
					bw.code(u, k)
					k = crxUpdK15(k, lookAhead(u, up, ur))
					j++
					continue
				}
				n := runLen(rows[r], j, left)
				bw.run(n, w-j+1, &s)
				j += n
				if j <= w {
					u := crxUnsigned(C[j] - P[j])
					bw.code(u, k)
					v := u
					if j < w {
						v = lookAhead(u, P[j], P[j+1])
					}
					k = crxUpdK15(k, v)
					j++
				}
			}
			if j == w {
				u := crxUnsigned(C[w] - crxMED(C[w-1], P[w], P[w-1]))
				bw.code(u, k)
				k = crxUpdK15(k, u)
			}
		case r == 0:
			C[0] = 0
			j := 1
			for j < w {
				if C[j-1] != 0 {
					u := crxUnsigned(C[j])
					bw.code(u, k)
					k = crxUpdK15(k, u)
				} else {
					n := runLen(rows[r], j, 0)
					bw.run(n, w-j+1, &s)
					for i := j; i < j+n; i++ {
						kh[i] = 0
					}
					j += n
					if j > w {
						break
					}
					u := crxUnsigned(C[j]) - 1
					bw.code(u, k)
					k = crxUpdK15(k, u)
				}
				kh[j] = uint8(k)
				j++
			}
			if j == w {
				u := crxUnsigned(C[w])
				bw.code(u, k)
				k = crxUpdK15(k, u)
				kh[w] = uint8(k)
			}
		default:
			C[0] = 0
			hist := func(k uint, h uint8) uint {
				if int(h)-int(k) <= 1 {
					return min(k, 15)
				}
				return k + 1
			}
			j := 1
			done := false
			for j < w {
				if P[j+1]|P[j]|C[j-1] != 0 {
					u := crxUnsigned(C[j])
					bw.code(u, k)
					k = hist(crxUpdK(k, u), kh[j+1])
					kh[j] = uint8(k)
					j++
					continue
				}
				n := runLen(rows[r], j, 0)
				bw.run(n, w-j+1, &s)
				for i := j; i < j+n; i++ {
					kh[i] = 0
				}
				j += n
				if j == w {
					u := crxUnsigned(C[w]) - 1
					bw.code(u, k)
					k = crxUpdK15(k, u)
					kh[w] = uint8(k)
					done = true
					break
				}
				if j > w {
					done = true
					break
				}
				u := crxUnsigned(C[j]) - 1
				bw.code(u, k)
				k = hist(crxUpdK(k, u), kh[j+1])
				kh[j] = uint8(k)
				j++
			}
			if !done && j == w {
				u := crxUnsigned(C[w])
				bw.code(u, k)
				k = crxUpdK15(k, u)
				kh[w] = uint8(k)
			}
		}
		C[w+1] = 0
		P, C = C, P
	}
	return bw.bytes()
}

// synthCRX builds a lossless CRX sample: header and data for the planes
// of an image, with planes[c] the plane rasters (planeW×planeH).
type synthSpec struct {
	w, h, tw, th int // full image and tile size
	planes       int // 1 or 4
	bits, enc    int
	cfa          int
	predictive   bool
}

func (sp synthSpec) header() crxHeader {
	p := cmp1Payload(sp.w, sp.h, sp.tw, sp.th, sp.bits, sp.planes, sp.cfa, 0)
	p[26] = byte(sp.enc << 4)
	h, err := parseCrxHeader(p)
	if err != nil {
		panic(err)
	}
	return h
}

func synthCRX(sp synthSpec, planes [][][]int32) (crxHeader, []byte) {
	hdr := sp.header()
	pw, ph, tw, th := sp.w, sp.h, sp.tw, sp.th
	if sp.planes == 4 {
		pw, ph, tw, th = pw/2, ph/2, tw/2, th/2
	}
	cols, rows := (pw+tw-1)/tw, (ph+th-1)/th
	be := binary.BigEndian
	var head, body []byte
	for ty := 0; ty < rows; ty++ {
		for tx := 0; tx < cols; tx++ {
			x0, y0 := tx*tw, ty*th
			x1, y1 := min(x0+tw, pw), min(y0+th, ph)
			if tx == cols-1 {
				x1 = pw
			}
			if ty == rows-1 {
				y1 = ph
			}
			var streams [][]byte
			size := 0
			for c := range sp.planes {
				var rs [][]int32
				for y := y0; y < y1; y++ {
					rs = append(rs, planes[c][y][x0:x1])
				}
				st := encodeBand(rs, sp.predictive)
				streams = append(streams, st)
				size += len(st)
			}
			th := make([]byte, 12)
			be.PutUint16(th, crxTileMark)
			be.PutUint16(th[2:], 8)
			be.PutUint32(th[4:], uint32(size))
			be.PutUint16(th[8:], uint16(ty*cols+tx))
			head = append(head, th...)
			for c, st := range streams {
				ph := make([]byte, 12)
				be.PutUint16(ph, crxPlaneMark)
				be.PutUint16(ph[2:], 8)
				be.PutUint32(ph[4:], uint32(len(st)))
				ph[8] = byte(c << 4)
				if sp.predictive {
					ph[8] |= 8
				}
				bh := make([]byte, 12)
				be.PutUint16(bh, crxBandMark)
				be.PutUint16(bh[2:], 8)
				be.PutUint32(bh[4:], uint32(len(st)))
				head = append(append(head, ph...), bh...)
				body = append(body, st...)
			}
		}
	}
	hdr.mdatHdrSize = len(head)
	return hdr, append(head, body...)
}

// synthPlanes makes random plane rasters with flat areas, noise, steps
// and the occasional large value (for escapes).
func synthPlanes(rng *rand.Rand, n, w, h int, lo, hi int32) [][][]int32 {
	ps := make([][][]int32, n)
	for c := range ps {
		ps[c] = make([][]int32, h)
		for y := range h {
			row := make([]int32, w)
			for x := range row {
				switch r := rng.Intn(100); {
				case y < h/4 || x < w/5:
					row[x] = 0
				case y < h/2:
					row[x] = int32(x / 7 % 3)
				case r < 3:
					row[x] = lo + rng.Int31n(hi-lo+1)
				default:
					row[x] = int32(rng.Intn(40) - 20)
				}
				row[x] = min(max(row[x], lo), hi)
			}
			ps[c][y] = row
		}
	}
	return ps
}

// expected converts plane values like crxImage.put/burst.
func synthExpected(sp synthSpec, hdr crxHeader, planes [][][]int32) []uint16 {
	out := make([]uint16, sp.w*sp.h)
	for c := range planes {
		for y, row := range planes[c] {
			for x, v := range row {
				if sp.planes == 1 {
					out[y*sp.w+x] = uint16(min(max(128+v, 0), 255))
					continue
				}
				pos := crxPlanePos[sp.cfa][c]
				i := (2*y+pos[0])*sp.w + 2*x + pos[1]
				switch sp.enc {
				case 0:
					out[i] = uint16(min(max(int32(1)<<(sp.bits-1)+v, 0), int32(1)<<sp.bits-1))
				case 1:
					out[i] = uint16(min(max(v, -int32(1)<<(sp.bits-1)), int32(1)<<(sp.bits-1)-1))
				}
			}
		}
	}
	return out
}

var synthSpecs = []synthSpec{
	{w: 96, h: 64, tw: 96, th: 64, planes: 4, bits: 14, predictive: true},
	{w: 96, h: 64, tw: 96, th: 64, planes: 4, bits: 14},
	{w: 140, h: 140, tw: 48, th: 48, planes: 4, bits: 12, cfa: 2, predictive: true}, // 3×3 tiles, narrow last
	{w: 140, h: 140, tw: 48, th: 48, planes: 4, bits: 12, cfa: 1},
	{w: 120, h: 92, tw: 64, th: 92, planes: 4, bits: 15, enc: 1, cfa: 3, predictive: true},
	{w: 69, h: 47, tw: 23, th: 24, planes: 1, bits: 8, predictive: true}, // odd sizes
	{w: 69, h: 47, tw: 23, th: 24, planes: 1, bits: 8},
}

// crxAllParallel makes even tiny images use one goroutine per (tile,
// plane), so that the tests cover the parallel path.
func crxAllParallel(t *testing.T) {
	save := crxPixelsPerWorker
	crxPixelsPerWorker = 1
	t.Cleanup(func() { crxPixelsPerWorker = save })
}

func TestCRXSynthetic(t *testing.T) {
	crxAllParallel(t)
	rng := rand.New(rand.NewSource(7))
	for i, sp := range synthSpecs {
		pw, ph := sp.w, sp.h
		if sp.planes == 4 {
			pw, ph = pw/2, ph/2
		}
		lo, hi := int32(-3000), int32(3000)
		if sp.planes == 1 {
			lo, hi = -140, 140
		}
		planes := synthPlanes(rng, sp.planes, pw, ph, lo, hi)
		hdr, data := synthCRX(sp, planes)
		want := synthExpected(sp, hdr, planes)
		for _, procs := range []int{1, 8} {
			prev := runtime.GOMAXPROCS(procs)
			out := make([]uint16, sp.w*sp.h)
			err := crxDecode(hdr, data, out)
			runtime.GOMAXPROCS(prev)
			if err != nil {
				t.Fatalf("spec %d procs %d: %v", i, procs, err)
			}
			for j := range out {
				if out[j] != want[j] {
					t.Fatalf("spec %d procs %d: sample (%d, %d) = %d, want %d", i, procs, j%sp.w, j/sp.w, out[j], want[j])
				}
			}
		}
	}
}

// TestCRXEmptyBandStopsPlane: in a lossless image an empty band stops its
// plane from that tile on, without an error; the samples stay zero.
func TestCRXEmptyBandStopsPlane(t *testing.T) {
	sp := synthSpecs[2]
	planes := synthPlanes(rand.New(rand.NewSource(3)), 4, sp.w/2, sp.h/2, -100, 100)
	hdr, data := synthCRX(sp, planes)
	img, err := crxParse(hdr, data)
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild with plane 1 of tile 4 empty: zero its band size.
	off := 0
	for ti := range img.tiles {
		off += 12
		for c := range 4 {
			if ti == 4 && c == 1 {
				binary.BigEndian.PutUint32(data[off+12+4:], 0)
			}
			off += 24
		}
	}
	out := make([]uint16, sp.w*sp.h)
	for i := range out {
		out[i] = 0xdead
	}
	if err := crxDecode(hdr, data, out); err != nil {
		t.Fatal(err)
	}
	img, _ = crxParse(hdr, data)
	pos := crxPlanePos[sp.cfa][1]
	for ti, tl := range img.tiles {
		v := out[(2*tl.top+pos[0])*sp.w+2*tl.left+pos[1]]
		if (ti >= 4) != (v == 0) {
			t.Errorf("tile %d plane 1: first sample %d", ti, v)
		}
	}
}

func TestCRXBurst(t *testing.T) {
	sp := synthSpec{w: 64, h: 48, tw: 64, th: 48, planes: 4, bits: 14, enc: 3, predictive: true}
	planes := synthPlanes(rand.New(rand.NewSource(5)), 4, 32, 24, -20000, 20000)
	hdr, data := synthCRX(sp, planes)
	hdr.medianBits = 12
	out := make([]uint16, sp.w*sp.h)
	if err := crxDecode(hdr, data, out); err != nil {
		t.Fatal(err)
	}
	for y := range 24 {
		for x := range 32 {
			p := [4]int32{}
			for c := range 4 {
				p[c] = int32(int16(planes[c][y][x]))
			}
			mu, top := int32(1)<<11<<10, int32(4095)
			cl := func(v int32) uint16 { return uint16(min(max(v, 0), top)) }
			g := mu + 1024*p[0] - 168*p[1] - 585*p[3]
			ga := (int64(g) + 512) >> 9
			if g < 0 {
				ga = -((-int64(g) + 512) >> 9 &^ 1)
			} else {
				ga &^= 1
			}
			want := [4]uint16{cl((mu + 1024*p[0] + 1510*p[3] + 512) >> 10), cl((p[2] + int32(ga) + 1) >> 1),
				cl((int32(ga) - p[2] + 1) >> 1), cl((mu + 1024*p[0] + 1927*p[1] + 512) >> 10)}
			for c := range 4 {
				if got := out[(2*y+crxPlanePos[0][c][0])*64+2*x+crxPlanePos[0][c][1]]; got != want[c] {
					t.Fatalf("(%d, %d) plane %d: %d, want %d", x, y, c, got, want[c])
				}
			}
		}
	}
}

// TestCRXSynthH checks the horizontal synthesis against a forward 5/3
// lifting with mirrored edges.
func TestCRXSynthH(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for w := 6; w < 40; w++ {
		x := make([]int32, w)
		for i := range x {
			x[i] = rng.Int31n(20000) - 10000
		}
		at := func(i int) int32 { // mirror
			if i < 0 {
				i = -i
			}
			if i >= w {
				i = 2*(w-1) - i
			}
			return x[i]
		}
		nh, nl := w/2, (w+1)/2
		hi := make([]int32, nh)
		for i := range hi {
			hi[i] = at(2*i+1) - ((at(2*i) + at(2*i+2)) >> 1)
		}
		hat := func(i int) int32 {
			if i < 0 {
				i = -i - 1
			}
			if i >= nh {
				i = 2*nh - 1 - i
			}
			return hi[i]
		}
		lo := make([]int32, nl)
		for i := range lo {
			lo[i] = x[2*i] + ((hat(i-1) + hat(i) + 2) >> 2)
		}
		got := make([]int32, w)
		crxSynthH(got, lo, hi, false, false)
		for i := range x {
			if got[i] != x[i] {
				t.Fatalf("w=%d: x[%d] = %d, want %d", w, i, got[i], x[i])
			}
		}
	}
}

// crxDecodeSafe runs crxDecode and turns a panic into a test failure.
func crxDecodeSafe(t *testing.T, what string, hdr crxHeader, data []byte, out []uint16) error {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s: panic %v", what, r)
		}
	}()
	return crxDecode(hdr, data, out)
}

func TestCRXTruncatedAndFlipped(t *testing.T) {
	crxAllParallel(t)
	rng := rand.New(rand.NewSource(11))
	for i, sp := range synthSpecs[:5] {
		planes := synthPlanes(rng, sp.planes, sp.w/2, sp.h/2, -3000, 3000)
		hdr, data := synthCRX(sp, planes)
		out := make([]uint16, sp.w*sp.h)
		for n := 0; n < len(data); n += 1 + len(data)/97 {
			if err := crxDecodeSafe(t, "truncated", hdr, data[:n], out); err == nil {
				t.Errorf("spec %d: truncated to %d of %d bytes accepted", i, n, len(data))
			} else if !errors.Is(err, errCRX) {
				t.Errorf("spec %d: error %v does not wrap errCRX", i, err)
			}
		}
		for range 300 {
			d := append([]byte(nil), data...)
			for range 1 + rng.Intn(4) {
				j := rng.Intn(len(d))
				d[j] ^= 1 << rng.Intn(8)
			}
			crxDecodeSafe(t, "bit flip", hdr, d, out)
		}
	}
}

// TestCRXHeaderMutations decodes synthetic and wavelet samples under
// mutated CMP1 and header-area fields: errors are fine, panics and huge
// allocations are not.
func TestCRXHeaderMutations(t *testing.T) {
	sp := synthSpecs[2]
	planes := synthPlanes(rand.New(rand.NewSource(2)), 4, sp.w/2, sp.h/2, -100, 100)
	hdr, data := synthCRX(sp, planes)
	vals := []int{-1 << 31, -1, 0, 1, 2, 21, 22, 44, 23, 255, 1 << 15, 1<<16 + 2, 1 << 30, 1<<31 - 1}
	fields := []*int{&hdr.fWidth, &hdr.fHeight, &hdr.tileWidth, &hdr.tileHeight, &hdr.nBits,
		&hdr.nPlanes, &hdr.cfaLayout, &hdr.encType, &hdr.imageLevels, &hdr.medianBits, &hdr.version, &hdr.mdatHdrSize}
	small := make([]uint16, 4096)
	for fi, f := range fields {
		save := *f
		for _, v := range vals {
			*f = v
			out := small
			if n := int64(hdr.fWidth) * int64(hdr.fHeight); n > 0 && n <= 1<<20 {
				out = make([]uint16, n)
			}
			crxDecodeSafe(t, "header field", hdr, data, out)
			_ = fi
		}
		*f = save
	}
	// Header area words, one at a time.
	be := binary.BigEndian
	for off := 0; off+4 <= hdr.mdatHdrSize; off += 2 {
		for _, v := range []uint32{0, 1, 0xffffffff, 0x80000000, 0xff11, 0xff13} {
			d := append([]byte(nil), data...)
			be.PutUint32(d[off:], v)
			crxDecodeSafe(t, "header area", hdr, d, make([]uint16, sp.w*sp.h))
		}
	}
	// The CMP1 payload itself.
	p := cmp1Payload(sp.w, sp.h, sp.tw, sp.th, 12, 4, 0, 0)
	for off := 0; off < len(p); off++ {
		for _, b := range []byte{0, 1, 0x7f, 0x80, 0xff} {
			q := append([]byte(nil), p...)
			q[off] = b
			if h, err := parseCrxHeader(q); err == nil && int64(h.fWidth)*int64(h.fHeight) <= 1<<20 {
				crxDecodeSafe(t, "CMP1", h, data, make([]uint16, h.fWidth*h.fHeight))
			}
		}
	}
	if _, err := parseCrxHeader(p[:39]); err == nil {
		t.Error("short CMP1 accepted")
	}
}

// waveletSample builds a wavelet sample whose subbands hold random
// coefficients coded with the test encoder, at the sizes the tile
// geometry gives, with old (version 1) or new (version 2, QP map)
// headers. With empty set, every subband is empty.
func waveletSample(rng *rand.Rand, w, h, tw, th, levels int, qp, empty bool) (crxHeader, []byte) {
	p := cmp1Payload(w, h, tw, th, 14, 4, 0, levels)
	if qp {
		binary.BigEndian.PutUint16(p[4:], 0x200)
	}
	hdr, err := parseCrxHeader(p)
	if err != nil {
		panic(err)
	}
	pw, ph, ptw, pth := w/2, h/2, tw/2, th/2
	cols, rows := (pw+ptw-1)/ptw, (ph+pth-1)/pth
	be := binary.BigEndian
	var head, body []byte
	nSub := 3*levels + 1
	for ty := range rows {
		for tx := range cols {
			t := crxTile{w: ptw, h: pth, l: tx > 0, r: tx < cols-1, t: ty > 0, b: ty < rows-1}
			if tx == cols-1 {
				t.w = pw - ptw*(cols-1)
			}
			if ty == rows-1 {
				t.h = ph - pth*(rows-1)
			}
			if err := t.geometry(levels); err != nil {
				panic(err)
			}
			var qpData []byte
			if qp {
				qpData = make([]byte, (t.w+7)/8*(t.h+1)/2+64)
				for i := range qpData {
					qpData[i] = 0x55 // short codes: a QP map of small values
				}
			}
			var tileHead, tileBody []byte
			for c := range 4 {
				var bandHead, planeBody []byte
				for i := range nSub {
					g := t.geo[i]
					var st []byte
					if !empty {
						rs := make([][]int32, g.h)
						for y := range rs {
							rs[y] = make([]int32, g.w)
							for x := range rs[y] {
								if i == 0 || rng.Intn(3) == 0 {
									rs[y][x] = int32(rng.Intn(61) - 30)
								}
							}
						}
						st = encodeBand(rs, i == 0)
					}
					var bh []byte
					if qp {
						bh = make([]byte, 20)
						be.PutUint16(bh, crxBandMarkNew)
						be.PutUint16(bh[2:], 16)
						be.PutUint16(bh[8:], uint16(i<<12))
						be.PutUint16(bh[10:], uint16(rng.Intn(64)))
						be.PutUint32(bh[12:], uint32(rng.Intn(4096)))
					} else {
						bh = make([]byte, 12)
						be.PutUint16(bh, crxBandMark)
						be.PutUint16(bh[2:], 8)
						// No per-line quantiser: the encoder does not
						// write its updates.
						be.PutUint32(bh[8:], uint32(i)<<28|uint32(30+rng.Intn(20))<<19)
					}
					be.PutUint32(bh[4:], uint32(len(st)))
					bandHead = append(bandHead, bh...)
					planeBody = append(planeBody, st...)
				}
				ph := make([]byte, 12)
				be.PutUint16(ph, crxPlaneMark)
				be.PutUint16(ph[2:], 8)
				be.PutUint32(ph[4:], uint32(len(planeBody)))
				ph[8] = byte(c<<4 | 8)
				tileHead = append(append(tileHead, ph...), bandHead...)
				tileBody = append(tileBody, planeBody...)
			}
			hd := make([]byte, 12)
			if qp {
				hd = make([]byte, 20)
				be.PutUint16(hd, crxTileMarkQP)
				be.PutUint16(hd[10:], 0x4000)
				be.PutUint32(hd[12:], uint32(len(qpData)))
			} else {
				be.PutUint16(hd, crxTileMark)
			}
			be.PutUint16(hd[2:], uint16(len(hd)-4))
			be.PutUint32(hd[4:], uint32(len(qpData)+len(tileBody)))
			be.PutUint16(hd[8:], uint16(ty*cols+tx))
			head = append(append(head, hd...), tileHead...)
			body = append(append(body, qpData...), tileBody...)
		}
	}
	hdr.mdatHdrSize = len(head)
	return hdr, append(head, body...)
}

// TestCRXWaveletGrids runs the wavelet engine on 1–3 levels and 1–3 × 1–3
// tile grids of valid streams: they must decode (including the stale rows
// of tiles with a tile below, whose extension rows are consumed), with the
// same result on one or eight threads; damaged copies must fail cleanly.
func TestCRXWaveletGrids(t *testing.T) {
	crxAllParallel(t)
	rng := rand.New(rand.NewSource(9))
	for levels := 1; levels <= 3; levels++ {
		for _, g := range [][4]int{{88, 88, 88, 88}, {176, 88, 88, 88}, {184, 140, 92, 48}, {150, 150, 50, 50}, {98, 46, 50, 46}, {2 * 91, 2 * 97, 2 * 23, 2 * 25}} {
			for _, qp := range []bool{false, true} {
				hdr, data := waveletSample(rng, g[0], g[1], g[2], g[3], levels, qp, false)
				outs := [2][]uint16{}
				var errs [2]error
				for i, procs := range []int{1, 8} {
					prev := runtime.GOMAXPROCS(procs)
					outs[i] = make([]uint16, g[0]*g[1])
					errs[i] = crxDecodeSafe(t, "wavelet", hdr, data, outs[i])
					runtime.GOMAXPROCS(prev)
				}
				if fmt.Sprint(errs[0]) != fmt.Sprint(errs[1]) {
					t.Fatalf("levels %d grid %v: errors differ: %v / %v", levels, g, errs[0], errs[1])
				}
				if err := errs[0]; err != nil {
					// In a grid of several tile rows the QP table row of a
					// tile with a tile below can fall before the tables
					// (undefined in the reference): rejected.
					if qp && g[3] < g[1] && strings.Contains(err.Error(), "QP map index") {
						t.Logf("levels %d grid %v: %v", levels, g, err)
						continue
					}
					t.Fatalf("levels %d grid %v qp %v: %v", levels, g, qp, err)
				}
				if hashU16(outs[0]) != hashU16(outs[1]) {
					t.Fatalf("levels %d grid %v: GOMAXPROCS changes the output", levels, g)
				}
				for range 20 {
					d := append([]byte(nil), data[:rng.Intn(len(data))]...)
					crxDecodeSafe(t, "wavelet truncated", hdr, d, outs[0])
					d = append([]byte(nil), data...)
					d[rng.Intn(len(d))] ^= byte(1 << rng.Intn(8))
					crxDecodeSafe(t, "wavelet flipped", hdr, d, outs[0])
				}
			}
		}
	}
}

// TestCRXEmptyWavelet: all subbands empty decodes to the mid value.
func TestCRXEmptyWavelet(t *testing.T) {
	hdr, data := waveletSample(rand.New(rand.NewSource(1)), 176, 88, 88, 88, 3, false, true)
	out := make([]uint16, 176*88)
	if err := crxDecode(hdr, data, out); err != nil {
		t.Fatal(err)
	}
	for i, v := range out {
		if v != 1<<13 {
			t.Fatalf("sample %d = %d", i, v)
		}
	}
}

func TestCRXOutputSize(t *testing.T) {
	hdr, data := synthCRX(synthSpecs[0], synthPlanes(rand.New(rand.NewSource(1)), 4, 48, 32, -5, 5))
	if err := crxDecode(hdr, data, make([]uint16, 10)); !errors.Is(err, errCRX) {
		t.Errorf("wrong output size: %v", err)
	}
}
