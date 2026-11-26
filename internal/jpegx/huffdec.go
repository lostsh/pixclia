package jpegx

import (
	"bytes"
	"encoding/binary"
)

// fastBits is the width of the Huffman lookahead tables. Ten bits resolve
// almost every code in camera JPEGs in one lookup while two tables per
// class (luma, chroma) still fit in the L1 cache.
const fastBits = 10

// huffTable is a decoding table for one DHT entry (ITU-T T.81 C, F.2.2.3).
type huffTable struct {
	// fast maps the next fastBits bits to len<<8 | symbol, or 0 when the
	// code is longer than fastBits.
	fast [1 << fastBits]uint16
	// fastAC is, for AC tables, a lookup that decodes the run/size symbol
	// and its extra bits together when both fit in fastBits:
	// value<<16 | run<<8 | total length. 0 means "use the slow path".
	fastAC [1 << fastBits]int32
	// maxcode[l] is the largest code of length l (-1 when none) and
	// valptr[l] the index in vals of a code of length l minus that code's
	// value (F.2.2.3, Figure F.16).
	maxcode [18]int32
	valptr  [17]int32
	vals    [256]uint8
}

// build derives the table from the BITS (counts per length) and HUFFVAL
// lists of a DHT segment (Annex C).
func (t *huffTable) build(counts *[16]uint8, vals []uint8) error {
	*t = huffTable{}
	n := 0
	for _, c := range counts {
		n += int(c)
	}
	if n == 0 || n > 256 || n != len(vals) {
		return FormatError("bad Huffman table")
	}
	copy(t.vals[:], vals)
	code, k := int32(0), int32(0)
	for l := 1; l <= 16; l++ {
		c := int32(counts[l-1])
		if code+c > 1<<l { // over-subscribed: check before filling fast
			return FormatError("bad Huffman table")
		}
		t.valptr[l] = k - code
		for i := int32(0); i < c; i++ {
			if l <= fastBits {
				shift := uint(fastBits - l)
				base := int(code) << shift
				e := uint16(l)<<8 | uint16(vals[k])
				for j := 0; j < 1<<shift; j++ {
					t.fast[base+j] = e
				}
			}
			code++
			k++
		}
		if code > 1<<l {
			return FormatError("bad Huffman table")
		}
		if c == 0 {
			t.maxcode[l] = -1
		} else {
			t.maxcode[l] = code - 1
		}
		code <<= 1
	}
	t.maxcode[17] = 1 << 30 // sentinel, never reached for valid codes
	// Combined AC lookups: for each lookahead whose code and magnitude bits
	// both fit, precompute the coefficient value.
	for i := range t.fast {
		e := t.fast[i]
		if e == 0 {
			continue
		}
		l := int(e >> 8)
		rs := int(e & 0xff)
		s := rs & 15
		if s == 0 || l+s > fastBits {
			continue
		}
		extra := int32(i>>(fastBits-l-s)) & (1<<s - 1)
		v := extend(extra, uint(s))
		t.fastAC[i] = v<<16 | int32(rs>>4)<<8 | int32(l+s)
	}
	return nil
}

// extend converts s magnitude bits to a signed value (F.2.2.1, EXTEND).
func extend(v int32, s uint) int32 {
	if v < 1<<(s-1) {
		v += -1<<s + 1
	}
	return v
}

// slow decodes a code longer than fastBits from the left-aligned bits w.
// Invalid codes decode as symbol 0 (EOB / zero DC difference) so corrupt
// data degrades like libjpeg rather than failing the whole image.
func (t *huffTable) slow(w uint64) (sym uint8, l uint) {
	for l = fastBits + 1; l <= 16; l++ {
		code := int32(w >> (64 - l))
		if code <= t.maxcode[l] {
			return t.vals[uint8(t.valptr[l]+code)], l
		}
	}
	return 0, 16
}

// unzig maps zig-zag order to natural order (T.81 Figure A.6).
var unzig = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10,
	17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34,
	27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36,
	29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46,
	53, 60, 61, 54, 47, 55, 62, 63,
}

// bitPad is the number of zero bytes after the entropy data. A block can
// consume at most 64*(16+16) bits, so a reader that is clamped at the end
// of the data before each block never reads past the padding.
const bitPad = 320

// bitReader reads an entropy-coded segment that has already been
// unstuffed (0xFF00 → 0xFF, markers removed). Without stuffing, the next
// 57+ bits are always one unaligned 8-byte load away, which is what makes
// the decoder fast: no per-byte marker checks in the inner loop.
type bitReader struct {
	buf     []byte // data followed by bitPad zero bytes
	pos     uint   // bit position
	end     uint   // bit length of the real data
	overrun bool   // the data ended early (truncated file)
}

// clamp keeps the position within the padded buffer. Called once per
// block so the per-symbol loads need no checks beyond Go's own.
func (r *bitReader) clamp() {
	if r.pos > r.end {
		r.pos = r.end
		r.overrun = true
	}
}

func (r *bitReader) peek() uint64 {
	p := r.pos
	return binary.BigEndian.Uint64(r.buf[p>>3:]) << (p & 7)
}

func (r *bitReader) bits(n uint) uint32 {
	if n == 0 {
		return 0
	}
	v := uint32(r.peek() >> (64 - n))
	r.pos += n
	return v
}

func (r *bitReader) bit() bool {
	v := r.peek() >> 63
	r.pos++
	return v != 0
}

// decode reads one Huffman symbol.
func (r *bitReader) decode(t *huffTable) uint8 {
	w := r.peek()
	e := t.fast[w>>(64-fastBits)]
	if e != 0 {
		r.pos += uint(e >> 8)
		return uint8(e)
	}
	s, l := t.slow(w)
	r.pos += l
	return s
}

// receiveExtend reads s magnitude bits and sign-extends them.
func (r *bitReader) receiveExtend(s uint8) int32 {
	if s == 0 {
		return 0
	}
	s &= 15
	return extend(int32(r.bits(uint(s))), uint(s))
}

// The block decoders keep the bit stream in a register: acc holds n valid
// bits, left aligned, topped up 32 bits at a time from bp. Compared with
// reloading from the bit position for every symbol, this takes a memory
// load off the critical path (position -> load -> table lookup -> next
// position), which is what bounds serial Huffman decoding.

// decodeBlock decodes one sequential-mode block (F.2.2) into blk, which
// must be zero, in natural order and not dequantised. pred is the DC
// predictor. It returns one past the zig-zag index of the last coded
// coefficient (1 when only DC is present), which picks the IDCT path.
func (r *bitReader) decodeBlock(blk *[64]int16, dc, ac *huffTable, pred *int32) int {
	r.clamp()
	buf := r.buf
	p := r.pos
	acc := binary.BigEndian.Uint64(buf[p>>3:]) << (p & 7)
	n := 64 - (p & 7)
	bp := p>>3 + 8
	var s, l uint
	if e := dc.fast[acc>>(64-fastBits)]; e != 0 {
		s, l = uint(e&0xff), uint(e>>8)
	} else {
		var s8 uint8
		s8, l = dc.slow(acc)
		s = uint(s8)
	}
	acc <<= l
	n -= l
	if s != 0 {
		s &= 15
		*pred += extend(int32(acc>>(64-s)), s)
		acc <<= s
		n -= s
	}
	blk[0] = int16(*pred)
	k := 1
	for k < 64 {
		if n < 32 {
			acc |= uint64(binary.BigEndian.Uint32(buf[bp:])) << (32 - n)
			bp += 4
			n += 32
		}
		idx := acc >> (64 - fastBits)
		if f := ac.fastAC[idx]; f != 0 {
			k += int(f>>8) & 15
			blk[unzig[k&63]&63] = int16(f >> 16)
			l = uint(f & 0xff)
			acc <<= l
			n -= l
			k++
			continue
		}
		var rs uint8
		if e := ac.fast[idx]; e != 0 {
			rs, l = uint8(e), uint(e>>8)
		} else {
			rs, l = ac.slow(acc)
		}
		acc <<= l
		n -= l
		s = uint(rs & 15)
		if s == 0 {
			if rs != 0xf0 {
				break // EOB
			}
			k += 16
			continue
		}
		k += int(rs >> 4)
		blk[unzig[k&63]&63] = int16(extend(int32(acc>>(64-s)), s))
		acc <<= s
		n -= s
		k++
	}
	r.pos = bp*8 - n
	return min(k, 64)
}

// skipBlock decodes the DC coefficient of a sequential block and skips
// its AC coefficients; used for 1/8-scale decoding where only DC matters.
func (r *bitReader) skipBlock(dc, ac *huffTable, pred *int32) int32 {
	r.clamp()
	buf := r.buf
	p := r.pos
	acc := binary.BigEndian.Uint64(buf[p>>3:]) << (p & 7)
	n := 64 - (p & 7)
	bp := p>>3 + 8
	var s, l uint
	if e := dc.fast[acc>>(64-fastBits)]; e != 0 {
		s, l = uint(e&0xff), uint(e>>8)
	} else {
		var s8 uint8
		s8, l = dc.slow(acc)
		s = uint(s8)
	}
	acc <<= l
	n -= l
	if s != 0 {
		s &= 15
		*pred += extend(int32(acc>>(64-s)), s)
		acc <<= s
		n -= s
	}
	for k := 1; k < 64; {
		if n < 32 {
			acc |= uint64(binary.BigEndian.Uint32(buf[bp:])) << (32 - n)
			bp += 4
			n += 32
		}
		idx := acc >> (64 - fastBits)
		if f := ac.fastAC[idx]; f != 0 {
			k += int(f>>8)&15 + 1
			l = uint(f & 0xff)
			acc <<= l
			n -= l
			continue
		}
		var rs uint8
		if e := ac.fast[idx]; e != 0 {
			rs, l = uint8(e), uint(e>>8)
		} else {
			rs, l = ac.slow(acc)
		}
		l += uint(rs & 15)
		acc <<= l
		n -= l
		if rs&15 == 0 {
			if rs != 0xf0 {
				break
			}
			k += 16
			continue
		}
		k += int(rs>>4) + 1
	}
	r.pos = bp*8 - n
	return *pred
}

// unstuff copies the entropy-coded segment that starts at data[pos] into
// dst (reset to length 0), removing stuffed zero bytes and RSTn markers.
// rst receives the offset in dst at which each restart interval after the
// first begins (intervals are byte aligned). end is the index of the
// marker that terminates the segment, or len(data).
func unstuff(dst []byte, rst []int, data []byte, pos int) (out []byte, rsts []int, end int) {
	dst = dst[:0]
	rst = rst[:0]
	for {
		i := bytes.IndexByte(data[pos:], 0xff)
		if i < 0 {
			dst = append(dst, data[pos:]...)
			end = len(data)
			break
		}
		dst = append(dst, data[pos:pos+i]...)
		pos += i
		if pos+1 >= len(data) {
			end = len(data)
			break
		}
		m := data[pos+1]
		switch {
		case m == 0x00:
			dst = append(dst, 0xff)
			pos += 2
			continue
		case m >= 0xd0 && m <= 0xd7:
			rst = append(rst, len(dst))
			pos += 2
			continue
		case m == 0xff: // fill byte before a marker
			pos++
			continue
		}
		end = pos
		break
	}
	return dst, rst, end
}
