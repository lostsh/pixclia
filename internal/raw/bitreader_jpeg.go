package raw

import (
	"encoding/binary"
	"errors"
)

// jpegBits reads the entropy-coded segment of a JPEG scan most significant
// bit first (ITU-T T.81 F.2.2.5), removing the 0x00 stuffed after every 0xFF
// data byte (F.1.2.3).
//
// The bits not yet consumed sit at the top of a 64-bit accumulator. Refills
// load eight bytes at once when they contain no 0xFF, which is nearly always
// true, and fall back to a byte loop otherwise. At a marker (0xFF followed by
// anything but 0x00) or at the end of the data the reader feeds zero bits
// and does not advance, so a truncated stream decodes to garbage rather than
// panicking; restart() then skips the marker.
type jpegBits struct {
	data   []byte
	pos    int    // next byte of data to load into acc
	acc    uint64 // unconsumed bits, MSB aligned; bits below n are zero
	n      uint   // number of valid bits in acc
	marker bool   // a marker or the end of data stopped the last refill
}

func newJPEGBits(data []byte) jpegBits { return jpegBits{data: data} }

const (
	jpegOnes64 = 0x0101010101010101
	jpegHigh64 = 0x8080808080808080
)

// fill tops the accumulator up to at least 57 valid bits.
func (b *jpegBits) fill() {
	if b.pos+8 <= len(b.data) {
		w := binary.BigEndian.Uint64(b.data[b.pos:])
		// A byte of w is 0xFF exactly when the same byte of ^w is zero.
		x := ^w
		if (x-jpegOnes64)&^x&jpegHigh64 == 0 {
			k := (64 - b.n) >> 3
			b.acc |= w >> b.n
			b.n += k << 3
			b.pos += int(k)
			if b.n < 64 {
				b.acc &= ^uint64(0) << (64 - b.n)
			}
			return
		}
	}
	b.fillSlow()
}

func (b *jpegBits) fillSlow() {
	for b.n <= 56 {
		var c byte
		if b.marker || b.pos >= len(b.data) {
			b.marker = true
		} else if c = b.data[b.pos]; c != 0xFF {
			b.pos++
		} else if b.pos+1 < len(b.data) && b.data[b.pos+1] == 0 {
			b.pos += 2
		} else {
			b.marker = true
			c = 0
		}
		b.acc |= uint64(c) << (56 - b.n)
		b.n += 8
	}
}

// bits consumes and returns the next k bits (0 <= k <= 16). The caller
// must have ensured n >= k.
func (b *jpegBits) bits(k uint) uint32 {
	if k == 0 {
		return 0
	}
	v := uint32(b.acc >> (64 - k))
	b.acc <<= k
	b.n -= k
	return v
}

// restart discards buffered bits and skips the next RSTn marker
// (T.81 F.2.2.5 / E.2.4), resynchronising on a byte boundary.
func (b *jpegBits) restart() error {
	b.acc, b.n, b.marker = 0, 0, false
	for b.pos+1 < len(b.data) {
		if b.data[b.pos] == 0xFF {
			m := b.data[b.pos+1]
			if m >= 0xD0 && m <= 0xD7 {
				b.pos += 2
				return nil
			}
			if m != 0 && m != 0xFF {
				break
			}
		}
		b.pos++
	}
	return errors.New("ljpeg: restart marker not found")
}

// jpegFastBits is the size of the direct lookup index. Codes of this length
// or shorter are decoded with one table load; longer codes (rare in raw
// files) take the ljpegCanonical slow path.
const jpegFastBits = 13

// jpegHuff is a decoding table for one DHT table (T.81 Annex C), extended
// for lossless JPEG so that a fast entry can also hold the difference value
// itself when the code and its SSSS extra bits both fit in jpegFastBits.
//
// A fast entry packs: bits 0-4 the number of bits to consume, bit 5 set when
// the entry is complete (diff in the top 16 bits as an int16), otherwise the
// top bits hold SSSS and the caller reads the extra bits. Zero means the
// code is longer than jpegFastBits (or invalid).
type jpegHuff struct {
	fast [1 << jpegFastBits]uint32
	// Canonical decoding (T.81 F.2.2.3) for long codes.
	maxcode [18]int32 // largest code of each length, -1 if none
	valptr  [17]int32 // index in vals of the first code of each length
	mincode [17]int32
	vals    []uint8
}

const jpegComplete = 1 << 5

// newJPEGHuff builds a table from the 16 code-length counts and the symbol
// values of a DHT segment.
func newJPEGHuff(counts [16]uint8, vals []uint8) (*jpegHuff, error) {
	h := &jpegHuff{vals: vals}
	total := 0
	for _, c := range counts {
		total += int(c)
	}
	if total > len(vals) || total > 256 {
		return nil, errors.New("ljpeg: bad Huffman table")
	}
	code, k := int32(0), 0
	for l := 1; l <= 16; l++ {
		n := int(counts[l-1])
		if int(code)+n > 1<<l { // checked before the fast table is filled
			return nil, errors.New("ljpeg: over-subscribed Huffman table")
		}
		h.valptr[l] = int32(k)
		h.mincode[l] = code
		for i := 0; i < n; i++ {
			sym := vals[k]
			if l <= jpegFastBits {
				h.setFast(uint32(code), uint(l), sym)
			}
			code++
			k++
		}
		if n > 0 {
			h.maxcode[l] = code - 1
		} else {
			h.maxcode[l] = -1
		}
		if code > 1<<l {
			return nil, errors.New("ljpeg: over-subscribed Huffman table")
		}
		code <<= 1
	}
	h.maxcode[17] = 1 << 30 // sentinel: stop the slow path
	return h, nil
}

// setFast fills every fast entry whose index starts with the l-bit code.
func (h *jpegHuff) setFast(code uint32, l uint, ssss uint8) {
	shift := jpegFastBits - l
	first := code << shift
	for i := uint32(0); i < 1<<shift; i++ {
		idx := first | i
		var e uint32
		if ssss <= 15 && l+uint(ssss) <= jpegFastBits {
			extra := (idx >> (shift - uint(ssss))) & (1<<ssss - 1)
			d := jpegExtend(int32(extra), uint(ssss))
			e = uint32(l+uint(ssss)) | jpegComplete | uint32(uint16(int16(d)))<<16
		} else {
			e = uint32(l) | uint32(ssss)<<16
		}
		h.fast[idx] = e
	}
}

// extend converts SSSS extra bits to a signed difference (T.81 F.2.2.1,
// Figure F.12).
func jpegExtend(v int32, ssss uint) int32 {
	if ssss == 0 {
		return 0
	}
	if v < 1<<(ssss-1) {
		return v - (1 << ssss) + 1
	}
	return v
}

// diffs decodes len(out) lossless difference values (T.81 H.2.2): each is
// a Huffman-coded SSSS category followed by SSSS extra bits, category 16
// meaning 32768 with no extra bits. Sample i uses table t[i%nc].
//
// This is the hot loop of every lossless JPEG decode, so the accumulator
// lives in local variables (the compiler keeps them in registers) and is
// only written back around the rare refills and slow-path codes.
func (b *jpegBits) diffs(out []int32, t *[4]*jpegHuff, nc int) {
	acc, n := b.acc, b.n
	c := 0
	for i := range out {
		h := t[c]
		if c++; c == nc {
			c = 0
		}
		if n < 32 {
			b.acc, b.n = acc, n
			b.fill()
			acc, n = b.acc, b.n
		}
		e := h.fast[acc>>(64-jpegFastBits)]
		if e&jpegComplete != 0 {
			acc <<= e & 31
			n -= uint(e & 31)
			out[i] = int32(int16(e >> 16))
			continue
		}
		b.acc, b.n = acc, n
		out[i] = b.diffSlow(h, e)
		acc, n = b.acc, b.n
	}
	b.acc, b.n = acc, n
}

// diffSlow finishes decoding a difference whose fast entry e was not
// complete: a long code, or a short code with many extra bits. At least 32
// bits are buffered.
func (b *jpegBits) diffSlow(h *jpegHuff, e uint32) int32 {
	var ssss uint
	if e != 0 {
		b.acc <<= e & 31
		b.n -= uint(e & 31)
		ssss = uint(e >> 16)
	} else {
		ssss = b.slowSymbol(h)
	}
	if ssss >= 16 {
		return 32768
	}
	return jpegExtend(int32(b.bits(ssss)), ssss)
}

// slowSymbol decodes a code longer than jpegFastBits bit by bit.
func (b *jpegBits) slowSymbol(h *jpegHuff) uint {
	code := int32(b.bits(jpegFastBits))
	l := jpegFastBits
	for {
		// Codes of length l are consecutive from mincode[l]; anything
		// smaller would have matched a shorter code.
		if h.maxcode[l] >= 0 && code <= h.maxcode[l] && code >= h.mincode[l] {
			return uint(h.vals[h.valptr[l]+code-h.mincode[l]])
		}
		l++
		if l > 16 {
			return 0 // invalid code: decode as a zero difference
		}
		code = code<<1 | int32(b.bits(1))
	}
}
