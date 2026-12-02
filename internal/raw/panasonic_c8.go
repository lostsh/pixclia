package raw

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
)

// Panasonic RW2 decoder for RawFormat 8 (DC-GH6, GH7, G9M2, S5M2, ...).
// Written from a format description; numeric behaviour was checked
// against LibRaw by black-box comparison only.
//
// The mosaic is split into up to five vertical stripes, each a full-height
// band of columns with its own bitstream, described by IFD0 tags
// 0x0042-0x0048 (count, offsets, left columns, sizes in bits, widths,
// heights). A stripe is coded as a sequence of 2×2 cells, row pair by row
// pair, left to right; inside a cell the samples come in column order
// (top-left, bottom-left, top-right, bottom-right).
//
// Every sample is a prefix code (17 entries from tag 0x0040, matched on
// the top 16 bits of a 64-bit window, earliest entry first) whose index h
// is a magnitude category: h-s extra bits follow, where s is the
// quantisation shift of tag 0x0041. The difference is added to a per-slot
// predictor (the same slot of the previous cell, or of the first cell of
// the previous row pair at the start of a row pair, seeded from tags
// 0x003C-0x003F) and clamped to [0, Max] (tag 0x003B). Output values go
// through a piecewise tone curve (knees 0x003A, modes 0x0039), which is
// the identity on the files seen so far.
//
// The bitstream is read as 64-bit words; each byte is consumed least
// significant bit first, and the codes are read most significant bit
// first from that bit sequence, i.e. a word is the bit reversal of the
// little-endian u64. The reader keeps a 64-bit window that must lie fully
// inside the stripe's ceil(bits/64) words, which is the only end-of-data
// condition. Stripes are independent and are decoded in parallel.

// RawFormat 8 tags of IFD0.
const (
	tagPanaC8CurveMode = 0x39
	tagPanaC8CurveKnee = 0x3a
	tagPanaC8Max       = 0x3b
	tagPanaC8Init      = 0x3c // 0x3d TR, 0x3e BL, 0x3f BR
	tagPanaC8Codes     = 0x40
	tagPanaC8Quant     = 0x41
	tagPanaC8Stripes   = 0x42
	tagPanaC8StripeOff = 0x44
	tagPanaC8StripeLft = 0x45
	tagPanaC8StripeBit = 0x46
	tagPanaC8StripeW   = 0x47
	tagPanaC8StripeH   = 0x48
)

const (
	panaC8MaxStripes = 5
	panaC8Codes      = 17       // code table entries; index 17 is the escape
	panaC8MaxChunk   = 64 << 10 // words read at a time per stripe
)

// panaC8ChunkWords is the number of words read at a time per stripe
// (a variable so that tests can exercise the chunk boundaries).
var panaC8ChunkWords = panaC8MaxChunk

// errPanaC8 marks corrupt RawFormat 8 data.
var errPanaC8 = errors.New("Panasonic RawFormat 8: corrupt data")

// panaC8Stripe describes one stripe.
type panaC8Stripe struct {
	off           uint32 // file offset of the bitstream
	left          uint16 // first column
	bits          uint32 // bitstream length in bits
	width, height uint16
}

// panaC8Tags holds what the RawFormat 8 decoder needs from IFD0.
type panaC8Tags struct {
	curveMode   [6]uint32
	curveKnee   [6]uint16
	max         uint16
	init        [4]uint16 // TL, TR, BL, BR
	codeLen     [panaC8Codes]uint8
	codeBits    [panaC8Codes]uint16
	quant       [panaC8Codes]uint8
	stripeCount int
	stripes     [panaC8MaxStripes]panaC8Stripe
}

// panaC8ReadTags reads and validates the RawFormat 8 tags of IFD0. A tag
// whose type or count is not the expected one is ignored (its fields stay
// 0); a payload outside the file and a missing stripe count are errors.
func panaC8ReadTags(d *IFD) (*panaC8Tags, error) {
	t := &panaC8Tags{}
	order := d.T.Order
	var err error

	// short returns the inline value of a SHORT tag with count 1.
	short := func(tag uint16) (uint16, bool) {
		b := panaC8Payload(d, tag, TShort, 1, &err)
		if b == nil {
			return 0, false
		}
		return order.Uint16(b), true
	}
	// slots returns the payload of an UNDEFINED tag of count bytes after
	// its u16 element count, and that count clamped to capacity.
	slots := func(tag uint16, count uint32, capacity int) ([]byte, int) {
		b := panaC8Payload(d, tag, TUndefined, count, &err)
		if b == nil {
			return nil, 0
		}
		return b[2:], min(int(order.Uint16(b)), capacity)
	}

	if p, n := slots(tagPanaC8CurveMode, 26, 6); p != nil {
		for k := range n {
			t.curveMode[k] = order.Uint32(p[4*k:])
		}
	}
	if p, n := slots(tagPanaC8CurveKnee, 26, 6); p != nil {
		for k := range n {
			t.curveKnee[k] = order.Uint16(p[4*k+2:]) // the second half
		}
	}
	if v, ok := short(tagPanaC8Max); ok {
		t.max = v
	}
	for q := range 4 {
		if v, ok := short(tagPanaC8Init + uint16(q)); ok {
			t.init[q] = v
		}
	}
	if p, n := slots(tagPanaC8Codes, 70, panaC8Codes); p != nil {
		for i := range n {
			t.codeLen[i] = uint8(min(order.Uint16(p[4*i:]), 16))
			t.codeBits[i] = min(order.Uint16(p[4*i+2:]), 0x0fff)
		}
	}
	if p, n := slots(tagPanaC8Quant, 36, panaC8Codes); p != nil {
		for i := range n {
			t.quant[i] = uint8(min(order.Uint16(p[2*i:]), 64))
		}
	}
	if v, ok := short(tagPanaC8Stripes); ok {
		t.stripeCount = int(min(v, panaC8MaxStripes))
	}
	if p, n := slots(tagPanaC8StripeOff, 50, panaC8MaxStripes); p != nil {
		for s := range n {
			t.stripes[s].off = order.Uint32(p[4*s:])
		}
	}
	if p, n := slots(tagPanaC8StripeLft, 50, panaC8MaxStripes); p != nil {
		for s := range n {
			t.stripes[s].left = uint16(order.Uint32(p[4*s:])) // truncated, as LibRaw does
		}
	}
	if p, n := slots(tagPanaC8StripeBit, 50, panaC8MaxStripes); p != nil {
		for s := range n {
			t.stripes[s].bits = order.Uint32(p[4*s:])
		}
	}
	if p, n := slots(tagPanaC8StripeW, 26, panaC8MaxStripes); p != nil {
		for s := range n {
			t.stripes[s].width = order.Uint16(p[2*s:])
		}
	}
	if p, n := slots(tagPanaC8StripeH, 26, panaC8MaxStripes); p != nil {
		for s := range n {
			t.stripes[s].height = order.Uint16(p[2*s:])
		}
	}
	if err != nil {
		return nil, err
	}
	if t.stripeCount == 0 {
		return nil, fmt.Errorf("%w: no stripes (tag 0x%04x)", errPanaC8, tagPanaC8Stripes)
	}
	return t, nil
}

// panaC8Payload returns the value bytes of tag when it has exactly the
// given type and count, nil otherwise. A payload that cannot be read sets
// *err.
func panaC8Payload(d *IFD, tag, typ uint16, count uint32, err *error) []byte {
	e, ok := d.Entries[tag]
	if !ok || e.Type != typ || e.Count != count {
		return nil
	}
	n := int64(count) * int64(typeSize[typ])
	if e.Offset < 0 || e.Offset > d.T.Size-n {
		if *err == nil {
			*err = fmt.Errorf("%w: tag 0x%04x payload at %d outside the file", errPanaC8, tag, e.Offset)
		}
		return nil
	}
	b := make([]byte, n)
	if _, rerr := d.T.R.ReadAt(b, e.Offset); rerr != nil {
		if *err == nil {
			*err = fmt.Errorf("%w: reading tag 0x%04x: %v", errPanaC8, tag, rerr)
		}
		return nil
	}
	return b
}

// panaC8Code is the decoding information for one code table index.
type panaC8Code struct {
	len   uint8  // prefix length
	shift uint8  // quantisation shift s
	rsh   uint8  // 64 - number of extra bits E (64: none)
	used  uint8  // len + E
	mask  uint32 // 0xffff, or 0 when there are no extra bits
	neg   int32  // added to the difference when the sign bit is 0
	bias  int32  // added to every difference
}

// panaC8Diff returns the difference coded at the top of the window wd
// with code c.
func panaC8Diff(c *panaC8Code, wd uint64) int32 {
	v := wd << (c.len & 63)
	x := uint32(v>>(c.rsh&63)) & c.mask // the E extra bits, mod 2^16
	d := int32(x<<(c.shift&31)&0xffff) + c.bias
	return d + c.neg&(int32(v>>63)-1) // neg when the bit after the prefix is 0
}

// panaC8Tables is the shared, read-only state built once per image.
type panaC8Tables struct {
	// index maps the top idxBits bits of the window to h<<8 | used, where
	// h is the code index and used the number of bits the sample takes.
	// idxBits is the longest code length, which keeps the table small.
	index   [1 << 16]uint16 // only the first 1<<idxBits entries are used
	idxBits uint
	codes   [256]panaC8Code // 0..17 used; 256 entries avoid a bounds check
	curve   []uint16        // tone curve, nil when it is the identity
	max     int32
	init    [4]int32 // TL, TR, BL, BR
	// exact is set when a code can consume no bits at all, which only
	// corrupt tables allow; see panaC8Reader.window.
	exact bool
}

func panaC8BuildTables(t *panaC8Tags) *panaC8Tables {
	tb := &panaC8Tables{max: int32(t.max)}
	for q := range 4 {
		tb.init[q] = int32(t.init[q])
	}
	for h := range panaC8Codes + 1 {
		var l, s int
		if h < panaC8Codes {
			l, s = int(t.codeLen[h]), int(t.quant[h]&31)
		}
		e := max(0, h-s)
		c := panaC8Code{len: uint8(l), shift: uint8(s), rsh: uint8(64 - e), used: uint8(l + e)}
		if e > 0 {
			c.mask = 0xffff
		}
		if h > 0 {
			c.neg = -int32(1) << h
			if s == 0 {
				c.neg++
			}
		}
		if s > 0 {
			c.bias = int32(1) << (s - 1)
		}
		tb.codes[h] = c
		tb.exact = tb.exact || c.used == 0
	}

	// Code index: the smallest entry whose pattern matches the top bits,
	// entry 17 (escape) when none does; a zero-length entry matches
	// everything. Filling from the last entry down lets the earlier
	// entries overwrite.
	tb.idxBits = 1
	for _, l := range t.codeLen {
		tb.idxBits = max(tb.idxBits, uint(l))
	}
	for h := panaC8Codes; h >= 0; h-- {
		lo, hi := uint(0), uint(1)<<tb.idxBits
		if h < panaC8Codes {
			l := uint(t.codeLen[h])
			c := uint(t.codeBits[h]) & (1<<l - 1)
			sh := tb.idxBits - l
			lo, hi = c<<sh, (c+1)<<sh
		}
		for j := lo; j < hi; j++ {
			tb.index[j] = uint16(h)<<8 | uint16(tb.codes[h].used)
		}
	}
	tb.curve = panaC8Curve(t)
	return tb
}

// panaC8Curve builds the output tone curve, or returns nil if it is the
// identity.
func panaC8Curve(t *panaC8Tags) []uint16 {
	g := make([]uint16, 1<<16)
	identity := true
	knee := t.curveKnee
	for x := range uint32(1 << 16) {
		k := 5
		for i := 1; i <= 5; i++ {
			if x < uint32(knee[i]) {
				k = i - 1
				break
			}
		}
		d := x - uint32(knee[k]) // wraps when x < knee[k]
		var y uint32
		switch c := t.curveMode[k] & 31; {
		case c == 31:
			if k == 5 {
				y = 0xffff
			}
		case c == 15:
			y = 0
		case c >= 16:
			y = d << (c - 16)
		case c >= 1:
			y = (d + 1<<(c-1)) >> c
		default:
			y = d
		}
		y = min(y, uint32(t.max))
		g[x] = uint16(y)
		identity = identity && y == x
	}
	if identity {
		return nil
	}
	return g
}

// panaC8Decode decodes the raw data described by in (in.c8 is set) into
// data, a in.w*in.h mosaic in raster order, with the same values LibRaw
// puts in raw_image. Pixels no stripe covers are left untouched (0).
func panaC8Decode(in *rw2Info, data []uint16) error {
	if err := panaC8Check(in, data); err != nil {
		return err
	}
	t, n, w := in.c8, in.c8.stripeCount, in.w
	tb := panaC8BuildTables(t)
	errs := make([]error, n)
	decode := func(s int) {
		errs[s] = panaC8DecodeStripe(in.r, in.size, &t.stripes[s], tb, data, w)
		if errs[s] != nil {
			errs[s] = fmt.Errorf("stripe %d: %w", s, errs[s])
		}
	}
	if panaC8Disjoint(t.stripes[:n]) {
		arwParallel(n, func(lo, hi int) {
			for s := lo; s < hi; s++ {
				decode(s)
			}
		})
	} else {
		// Overlapping stripes (malformed): decode in order, so that the
		// last stripe wins deterministically.
		for s := range n {
			decode(s)
		}
	}
	return errors.Join(errs...)
}

// panaC8Check validates the stripe geometry of in against the image
// size and the file size.
func panaC8Check(in *rw2Info, data []uint16) error {
	t := in.c8
	w, h := in.w, in.h
	if t == nil || w <= 0 || h <= 0 || len(data) != w*h {
		return fmt.Errorf("%w: bad image size %d×%d", errPanaC8, w, h)
	}
	n := t.stripeCount
	if n < 1 || n > panaC8MaxStripes {
		return fmt.Errorf("%w: %d stripes", errPanaC8, n)
	}
	sum := 0
	for s, st := range t.stripes[:n] {
		switch {
		case int(st.height) != h:
			return fmt.Errorf("%w: stripe %d height %d, image %d", errPanaC8, s, st.height, h)
		case int(st.left)+int(st.width) > w:
			return fmt.Errorf("%w: stripe %d columns %d+%d beyond width %d", errPanaC8, s, st.left, st.width, w)
		case int64(st.off)+(int64(st.bits)+7)/8 > in.size:
			return fmt.Errorf("%w: stripe %d data %d+%d bits beyond the file", errPanaC8, s, st.off, st.bits)
		case st.width < 2 || st.height < 2:
			return fmt.Errorf("%w: stripe %d is %d×%d", errPanaC8, s, st.width, st.height)
		case st.bits <= 64:
			return fmt.Errorf("%w: stripe %d has %d bits", errPanaC8, s, st.bits)
		}
		sum += int(st.width)
	}
	if sum != w {
		return fmt.Errorf("%w: stripe widths add up to %d, image %d", errPanaC8, sum, w)
	}
	return nil
}

// panaC8Disjoint reports whether no two stripes share a column.
func panaC8Disjoint(st []panaC8Stripe) bool {
	for i := range st {
		for j := i + 1; j < len(st); j++ {
			a0, a1 := int(st[i].left), int(st[i].left)+int(st[i].width)
			b0, b1 := int(st[j].left), int(st[j].left)+int(st[j].width)
			if a0 < b1 && b0 < a1 {
				return false
			}
		}
	}
	return true
}

// panaC8Reader streams a stripe's 64-bit words from the file in chunks.
// The stream's bits are stored most significant first: word base+i is
// the big-endian u64 at buf[8i:] for i < cnt, and the two words after the
// chunk (0 past the end of the stripe) follow it, so that the 64 bits at
// any position in the chunk, and the window after them, can be loaded
// with unaligned reads.
type panaC8Reader struct {
	src   io.ReaderAt
	off   int64 // file offset of word 0
	size  int64 // file size: bytes at or past it read as 0
	q     int   // number of words in the stripe
	base  int
	cnt   int
	chunk int // words per chunk
	buf   []byte

	// State of the exact reader (see window).
	n     int // absolute word index
	r     int
	carry uint64
}

// fill loads the chunk starting at word k (< q).
func (rd *panaC8Reader) fill(k int) error {
	if rd.buf == nil {
		rd.chunk = max(1, min(panaC8ChunkWords, rd.q))
		rd.buf = make([]byte, 8*(rd.chunk+2))
	}
	cnt := min(rd.q-k, rd.chunk)
	b := rd.buf[:8*min(rd.q-k, cnt+2)]
	pos := rd.off + 8*int64(k)
	avail := min(int64(len(b)), max(0, rd.size-pos))
	if avail > 0 {
		got, err := rd.src.ReadAt(b[:avail], pos)
		if int64(got) < avail {
			if err == nil || err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return fmt.Errorf("reading data at %d: %w", pos, err)
		}
	}
	clear(rd.buf[avail:])
	// Bytes are filled least significant bit first: reversing all the bits
	// of the little-endian word puts the earliest bit on top.
	for i := 0; i < len(b); i += 8 {
		binary.BigEndian.PutUint64(b[i:], bits.Reverse64(binary.LittleEndian.Uint64(b[i:])))
	}
	rd.base, rd.cnt = k, cnt
	return nil
}

// word returns word k, which must be in the chunk or right after it.
func (rd *panaC8Reader) word(k int) uint64 {
	return binary.BigEndian.Uint64(rd.buf[8*(k-rd.base):])
}

// advance loads the chunk holding the window at bit pos (relative to the
// current chunk), or fails if that window is not inside the stripe. It
// returns pos relative to the new chunk and the new limit.
func (rd *panaC8Reader) advance(pos int) (newPos, lim int, err error) {
	abs := 64*rd.base + pos
	if abs > 64*rd.q-64 {
		return 0, 0, errPanaC8End
	}
	if err := rd.fill(abs >> 6); err != nil {
		return 0, 0, err
	}
	return abs - 64*rd.base, rd.limit(), nil
}

// limit returns the last bit position, relative to the chunk, at which
// a window and the window after it are in the chunk and the window is in
// the stripe.
func (rd *panaC8Reader) limit() int {
	return min(64*(rd.q-rd.base)-64, 64*rd.cnt-1)
}

var errPanaC8End = fmt.Errorf("%w: data ends before the last sample", errPanaC8)

// window is the reference reader, used only for tables with zero-bit
// codes. It returns the 64-bit window for the next sample; consume must
// follow with the number of bits used. In normal operation the window is
// stream bits P..P+63 (P bits consumed so far), but a zero-bit sample
// decoded right after a 64-bit boundary makes the next window the OR of
// two words, a behaviour of the format's reference decoder that is
// reproduced here.
func (rd *panaC8Reader) window() (uint64, error) {
	need := 1
	if rd.r < 0 {
		need = 2
	}
	if rd.n+need > rd.q {
		return 0, errPanaC8End
	}
	if rd.n-rd.base >= rd.cnt {
		if err := rd.fill(rd.n); err != nil {
			return 0, err
		}
	}
	var wd uint64
	if rd.r < 0 {
		rd.r += 64
		wd = rd.word(rd.n)<<(64-rd.r) | rd.word(rd.n+1)>>rd.r
		rd.n++
	} else {
		wd = rd.word(rd.n)>>(rd.r&63) | rd.carry
		if rd.r == 0 {
			rd.r = 64
			rd.n++
		}
	}
	return wd, nil
}

func (rd *panaC8Reader) consume(wd uint64, used uint) {
	rd.carry = wd << used
	rd.r -= int(used)
}

// panaC8DecodeStripe decodes one stripe into data (stride w).
func panaC8DecodeStripe(src io.ReaderAt, size int64, st *panaC8Stripe, tb *panaC8Tables, data []uint16, w int) error {
	q := int((uint64(st.bits) + 63) / 64)
	rd := &panaC8Reader{src: src, off: int64(st.off), size: size, q: q}
	if err := rd.fill(0); err != nil {
		return err
	}
	if tb.exact {
		return panaC8DecodeExact(rd, st, tb, data, w)
	}
	var (
		// pos is the number of bits consumed, relative to the current
		// chunk, and win the 64-bit window at pos. The window must lie in
		// the q words; up to lim, the window after it is also in the
		// chunk, and up to lim-99 the same holds for the four samples of
		// a cell (a sample uses at most 33 bits).
		pos   = 0
		win   = rd.word(0)
		lim   = rd.limit()
		buf   = rd.buf
		idxSh = 64 - tb.idxBits
		maxV  = tb.max
		cells = int(st.width) / 2
		left  = int(st.left)
		e, n  uint16
		o     int
		err   error
		// Predictors: the first cell of the previous row pair.
		first = tb.init
	)
	// Each sample: look up the code at the top of win, then shift win by
	// the bits used and fill it from the next window, which an unaligned
	// load gives with at least 57 valid bits (a sample uses at most 33).
	// That load only depends on pos, so it overlaps the lookup.
	for y := range int(st.height) / 2 {
		rows := data[2*y*w+left : (2*y+1)*w+left+2*cells]
		a, b, c, d := first[0], first[1], first[2], first[3]
		for g := 0; g < cells; g++ {
			if pos > lim-3*33 {
				// Near the end of the chunk or of the stripe: check every
				// sample.
				p := [4]int32{a, b, c, d}
				if pos, lim, win, err = rd.cell(pos, lim, win, &p, tb); err != nil {
					return err
				}
				a, b, c, d = p[0], p[1], p[2], p[3]
			} else {
				// Samples come in the order TL (a), BL (c), TR (b), BR (d).
				e = tb.index[win>>idxSh&0xffff]
				n = e & 0xff
				a = max(0, min(a+panaC8Diff(&tb.codes[uint8(e>>8)], win), maxV))
				o = pos>>3 + 8
				win = win<<n | binary.BigEndian.Uint64(buf[o:o+8])<<(pos&7)>>(64-n)
				pos += int(n)
				e = tb.index[win>>idxSh&0xffff]
				n = e & 0xff
				c = max(0, min(c+panaC8Diff(&tb.codes[uint8(e>>8)], win), maxV))
				o = pos>>3 + 8
				win = win<<n | binary.BigEndian.Uint64(buf[o:o+8])<<(pos&7)>>(64-n)
				pos += int(n)
				e = tb.index[win>>idxSh&0xffff]
				n = e & 0xff
				b = max(0, min(b+panaC8Diff(&tb.codes[uint8(e>>8)], win), maxV))
				o = pos>>3 + 8
				win = win<<n | binary.BigEndian.Uint64(buf[o:o+8])<<(pos&7)>>(64-n)
				pos += int(n)
				e = tb.index[win>>idxSh&0xffff]
				n = e & 0xff
				d = max(0, min(d+panaC8Diff(&tb.codes[uint8(e>>8)], win), maxV))
				o = pos>>3 + 8
				win = win<<n | binary.BigEndian.Uint64(buf[o:o+8])<<(pos&7)>>(64-n)
				pos += int(n)
			}
			if g == 0 {
				first = [4]int32{a, b, c, d}
			}
			rows[2*g], rows[2*g+1] = uint16(a), uint16(b)
			rows[w+2*g], rows[w+2*g+1] = uint16(c), uint16(d)
		}
		if tb.curve != nil {
			for _, r := range [2][]uint16{rows[:2*cells], rows[w:]} {
				for i, v := range r {
					r[i] = tb.curve[v]
				}
			}
		}
	}
	return nil
}

// cell decodes the four samples of a cell like panaC8DecodeStripe, with
// the end-of-data and chunk checks before every sample. pred holds the
// predictors (TL, TR, BL, BR) and receives the values.
func (rd *panaC8Reader) cell(pos, lim int, win uint64, pred *[4]int32, tb *panaC8Tables) (int, int, uint64, error) {
	var err error
	for _, slot := range [4]int{0, 2, 1, 3} {
		if pos > lim {
			if pos, lim, err = rd.advance(pos); err != nil {
				return 0, 0, 0, err
			}
		}
		e := tb.index[win>>(64-tb.idxBits)]
		n := e & 0xff
		pred[slot] = max(0, min(pred[slot]+panaC8Diff(&tb.codes[uint8(e>>8)], win), tb.max))
		o := pos>>3 + 8
		win = win<<n | binary.BigEndian.Uint64(rd.buf[o:o+8])<<(pos&7)>>(64-n)
		pos += int(n)
	}
	return pos, lim, win, nil
}

// panaC8DecodeExact is panaC8DecodeStripe for code tables with zero-bit
// codes, through the reference reader.
func panaC8DecodeExact(rd *panaC8Reader, st *panaC8Stripe, tb *panaC8Tables, data []uint16, w int) error {
	first := tb.init // TL, TR, BL, BR
	cells, left := int(st.width)/2, int(st.left)
	for y := range int(st.height) / 2 {
		pred := first
		for g := range cells {
			for _, slot := range [4]int{0, 2, 1, 3} { // stream order TL, BL, TR, BR
				wd, err := rd.window()
				if err != nil {
					return err
				}
				e := tb.index[wd>>(64-tb.idxBits)]
				rd.consume(wd, uint(e&0xff))
				v := pred[slot] + panaC8Diff(&tb.codes[uint8(e>>8)], wd)
				pred[slot] = max(0, min(v, tb.max))
			}
			if g == 0 {
				first = pred
			}
			for slot, v := range pred {
				out := uint16(v)
				if tb.curve != nil {
					out = tb.curve[out]
				}
				data[(2*y+slot>>1)*w+left+2*g+slot&1] = out
			}
		}
	}
	return nil
}
