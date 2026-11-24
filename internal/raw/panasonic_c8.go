// Panasonic RawFormat 8 decoder.
//
// Copyright (C) 2022 Alex Tutubalin, LibRaw LLC.
// Go port Copyright (C) 2026 pixclia authors.
//
// This file is a port of src/decoders/pana8.cpp and of the RawFormat 8 tag
// parsing in src/metadata/tiff.cpp from LibRaw 0.22.3
// (https://github.com/LibRaw/LibRaw). LibRaw is dual licensed LGPL-2.1 /
// CDDL-1.0; this file is used and distributed under the terms of the
// COMMON DEVELOPMENT AND DISTRIBUTION LICENSE (CDDL) Version 1.0 only
// (https://opensource.org/licenses/CDDL-1.0). It is NOT covered by
// pixclia's MIT licence. The Source Code Form of this file is available in
// the pixclia repository. See NOTICE.
//
// Changes from the original: translated to Go; each stripe is read into
// memory at once instead of through a windowed buffer; the stripe decode
// runs one goroutine per stripe. Shifts whose count can reach the operand
// width keep the original's x86 behaviour (count masked to 6 bits) so that
// output matches LibRaw bit for bit.
//
// No public description of this format exists, which is why it is ported
// rather than written from documentation (see CONTRIBUTING.md).

package raw

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"sync"
)

// panaC8Tags are the RawFormat 8 parameters from IFD0 tags 0x39-0x48.
type panaC8Tags struct {
	tag39          [6]uint32
	tag3A          [6]uint16
	tag3B          uint16
	initial        [4]uint16
	tag40a, tag40b [17]uint16
	tag41          [17]uint16
	stripeCount    int
	stripeOffset   [5]int64
	stripeLeft     [5]uint32
	stripeBits     [5]uint32 // compressed size in bits
	stripeWidth    [5]uint16
	stripeHeight   [5]uint16
}

// panaC8ReadTags parses the RawFormat 8 tags, with the same type and
// length checks as LibRaw.
func panaC8ReadTags(d *IFD) (*panaC8Tags, error) {
	t := &panaC8Tags{}
	o := d.T.Order
	und := func(tag uint16, n int) []byte {
		e, ok := d.Entries[tag]
		if !ok || e.Type != TUndefined || int(e.Count) != n {
			return nil
		}
		b, _ := d.Bytes(tag)
		return b
	}
	short := func(tag uint16) (uint16, bool) {
		e, ok := d.Entries[tag]
		if !ok || e.Type != TShort || e.Count != 1 {
			return 0, false
		}
		v, ok := d.Uint(tag)
		return uint16(v), ok
	}
	count := func(b []byte, max int) int {
		return min(int(o.Uint16(b)), max)
	}
	if b := und(0x39, 26); b != nil {
		for i := 0; i < count(b, 6); i++ {
			t.tag39[i] = o.Uint32(b[2+4*i:])
		}
	}
	if b := und(0x3a, 26); b != nil {
		for i := 0; i < count(b, 6); i++ {
			t.tag3A[i] = o.Uint16(b[2+4*i+2:])
		}
	}
	if v, ok := short(0x3b); ok {
		t.tag3B = v
	}
	for i := 0; i < 4; i++ {
		if v, ok := short(0x3c + uint16(i)); ok {
			t.initial[i] = v
		}
	}
	if b := und(0x40, 70); b != nil {
		for i := 0; i < count(b, 17); i++ {
			t.tag40a[i] = min(o.Uint16(b[2+4*i:]), 16)
			t.tag40b[i] = min(o.Uint16(b[2+4*i+2:]), 0xfff)
		}
	}
	if b := und(0x41, 36); b != nil {
		for i := 0; i < count(b, 17); i++ {
			t.tag41[i] = min(o.Uint16(b[2+2*i:]), 64)
		}
	}
	if v, ok := short(0x42); ok {
		t.stripeCount = min(int(v), 5)
	}
	if b := und(0x44, 50); b != nil {
		for i := 0; i < count(b, 5); i++ {
			t.stripeOffset[i] = int64(o.Uint32(b[2+4*i:]))
		}
	}
	if b := und(0x45, 50); b != nil {
		for i := 0; i < count(b, 5); i++ {
			t.stripeLeft[i] = o.Uint32(b[2+4*i:])
		}
	}
	if b := und(0x46, 50); b != nil {
		for i := 0; i < count(b, 5); i++ {
			t.stripeBits[i] = o.Uint32(b[2+4*i:])
		}
	}
	if b := und(0x47, 26); b != nil {
		for i := 0; i < count(b, 5); i++ {
			t.stripeWidth[i] = o.Uint16(b[2+2*i:])
		}
	}
	if b := und(0x48, 26); b != nil {
		for i := 0; i < count(b, 5); i++ {
			t.stripeHeight[i] = o.Uint16(b[2+2*i:])
		}
	}
	if t.stripeCount == 0 {
		return nil, fmt.Errorf("RawFormat 8 without stripes: %w", ErrUnsupported)
	}
	return t, nil
}

// panaC8Param is the decoding state derived from the tags (pana8_param_t).
type panaC8Param struct {
	tag3A      [6]uint32
	tag39      [6]uint32
	tag3B      uint32
	initial    [4]uint32
	huffCoeff  [18]uint32
	huff1      [17]uint64
	huff2      [17]uint64
	gamma      []uint16 // nil when the curve is the identity
	extraHuff  []uint8  // nil when codes can be longer than 16 bits
	noGamma    bool
	rangeShift uint32
}

// shl64 and shr64 shift with the count masked to 6 bits, like x86.
func shl64(v uint64, n uint32) uint64 { return v << (n & 63) }
func shr64(v uint64, n uint32) uint64 { return v >> (n & 63) }

func newPanaC8Param(t *panaC8Tags) *panaC8Param {
	p := &panaC8Param{noGamma: true}
	for i := 0; i < 6; i++ {
		p.tag3A[i] = uint32(t.tag3A[i])
		p.tag39[i] = t.tag39[i]
	}
	p.tag3B = uint32(t.tag3B)
	for i := 0; i < 4; i++ {
		p.initial[i] = uint32(t.initial[i])
	}
	for i := 0; i < 17; i++ {
		p.huffCoeff[i] = uint32(t.tag41[i])<<24 | uint32(t.tag40a[i])<<16 | uint32(t.tag40b[i])
	}

	gamma := make([]uint16, 0x10000)
	for i := uint32(0); i < 0x10000; i++ {
		v := p.gammaCurve(i)
		gamma[i] = uint16(v)
		if v != i {
			p.noGamma = false
		}
	}
	if !p.noGamma {
		p.gamma = gamma
	}

	maxLen := uint32(0)
	for h := 0; h < 17; h++ {
		hc := p.huffCoeff[h]
		hlow := hc >> 16 & 0x1f
		var mask int16
		if hc&0x1f0000 != 0 {
			h7 := hc >> 16 & 7
			if hlow-1 >= 7 {
				hdiff := h7 - hlow
				mask = 0
				for {
					mask = mask<<8 | 0xff
					hdiff += 8
					if hdiff == 0 {
						break
					}
				}
			}
			for ; h7 != 0; h7-- {
				mask = 2*mask + 1
			}
		}
		code := uint16(hc & uint32(int32(mask)))
		if maxLen < hlow {
			maxLen = hlow
		}
		p.huff2[h] = shl64(0xffff, 64-hlow)
		p.huff1[h] = shl64(uint64(code), 64-hlow)
	}
	if maxLen < 17 {
		p.extraHuff = make([]uint8, 0x10000)
		for j := uint64(0); j < 0x10000; j++ {
			p.extraHuff[j] = uint8(p.dbit(j << 48))
		}
	}
	return p
}

func (p *panaC8Param) dbit(a uint64) uint32 {
	for i := 0; i < 16; i++ {
		if a&p.huff2[i] == p.huff1[i] {
			return uint32(i)
		}
	}
	if p.huff2[16]&a == p.huff1[16] {
		return 0x10
	}
	return 0x11
}

func (p *panaC8Param) gammaCurve(idx uint32) uint32 {
	const gammaBase = 0
	v2 := idx & 0x1ffff
	if idx&0x10000 != 0 {
		v2 = idx | 0xffff0000
	}
	v3 := int32(gammaBase + v2)
	v4 := uint32(min(v3, 0xffff))
	if v4&0x80000000 != 0 {
		v4 = 0
	}
	v5 := 0
	if v4 >= 0xffff&p.tag3A[1] {
		v5 = 1
		if v4 >= 0xffff&p.tag3A[2] {
			v5 = 2
			if v4 >= 0xffff&p.tag3A[3] {
				v5 = 3
				if v4 >= 0xffff&p.tag3A[4] {
					v5 = int(((uint64(v4) | 0x500000000) - uint64(0xffff&p.tag3A[5])) >> 32)
				}
			}
		}
	}
	v6 := p.tag3A[v5]
	v7 := p.tag39[v5]
	v8 := v4 - uint32(uint16(v6))
	v9 := v7 & 0x1f
	if v9 == 31 {
		res := uint32(0xffff)
		if v5 != 5 {
			res = p.tag3A[v5+1] >> 16 & 0xffff
		}
		return min(res, p.tag3B)
	}
	if v7&0x10 == 0 {
		if v9 == 15 {
			return min(v6>>16&0xffff, p.tag3B)
		} else if v9 != 0 {
			v8 = (v8 + 1<<(v9-1)) >> v9
		}
	} else {
		v8 <<= v7 & 0xf
	}
	return min(v8+(v6>>16&0xffff), p.tag3B)
}

// c8Code holds the per-Huffman-index constants of decodeStripe.
type c8Code struct {
	length   uint32 // code length
	rsh, lsh uint32
	clearLow bool
	negAdd   int32
	delta2   int32
	tail     uint64
}

// c8Slot maps the position in a group of four codes to the CFA slot.
var c8Slot = [4]int{0, 2, 1, 3}

// decodeStripe decodes one stripe (pana8_param_t::DecodeC8). words is the
// stripe's data as bit-reversed 64-bit words; dst is the output image of
// row width stride, the stripe starting at column left.
func (p *panaC8Param) decodeStripe(words []uint64, width, height int, dst []uint16, stride, left int) bool {
	halfW, halfH := width>>1, height>>1
	if halfW == 0 || halfH == 0 || len(words) < 2 {
		return false
	}
	datamax := int32(p.tag3B >> p.rangeShift)
	var start [4]uint32
	for i := range start {
		start[i] = p.initial[i] & 0xffff
	}
	jobsz := uint32(len(words))
	qword := func(i uint32) uint64 {
		if i < jobsz {
			return words[i]
		}
		return 0
	}
	// Everything in the per-pixel arithmetic of the original that depends
	// only on the Huffman index, precomputed.
	var codes [18]c8Code
	for h := range codes {
		hc := p.huffCoeff[h]
		v37 := int32(hc >> 24 & 0x1f)
		c := &codes[h]
		c.length = hc >> 16 & 0x1f
		c.rsh = uint32((uint8(v37) - uint8(h)) & 63)
		c.lsh = hc >> 24 & 63 & 31
		c.clearLow = int32(h)-v37 <= 0
		if h != 0 {
			c.negAdd = int32(-1) << uint32(h)
			if uint8(v37) == 0 {
				c.negAdd++
			}
		}
		if uint8(v37) != 0 {
			c.delta2 = 1 << (v37 - 1)
		}
		if int32(h) > v37 {
			c.tail = uint64(uint32(int32(h) - v37))
		}
	}
	doubleW := 4 * halfW
	outline := make([]uint32, doubleW) // halfW groups of 4
	lineBase := start
	var (
		bittail    int64
		bitportion int32
		inqword    uint32
	)
	for row := 0; row < halfH; row++ {
		cur := lineBase
		for col := 0; col < doubleW; col++ {
			var pixbits uint64
			if bitportion < 0 {
				next := inqword + 1
				if int(inqword)+1 >= int(jobsz) {
					return false
				}
				bitportion += 64
				q, qn := qword(inqword), qword(next)
				pixbits = shr64(qn, uint32(bitportion)) | shl64(q, uint32(64-int32(uint8(bitportion))))
				if inqword < jobsz {
					inqword = next
				}
			} else {
				if inqword >= jobsz {
					return false
				}
				pixbits = shr64(qword(inqword), uint32(bitportion)) | uint64(bittail)
				if bitportion == 0 {
					bitportion = 64
					inqword++
				}
			}
			var hidx int32
			if p.extraHuff != nil {
				hidx = int32(p.extraHuff[pixbits>>48&0xffff])
			} else {
				hidx = int32(p.dbit(pixbits))
				datamax = int32(p.tag3B)
			}
			c := &codes[hidx]
			v38 := int64(pixbits << c.length)
			v39 := int32(uint16(uint64(v38)>>c.rsh)) << c.lsh
			if c.clearLow {
				v39 = int32(uint32(v39) & 0xffff0000)
			}
			var delta1 int32
			switch {
			case v38 < 0:
				delta1 = int32(uint16(v39))
			case hidx != 0:
				delta1 = int32(uint16(v39)) + c.negAdd
			}
			slot := c8Slot[col&3]
			gi := 4*(col>>2) + slot
			val := int32(cur[slot]) + delta1 + c.delta2
			if val < 0 {
				val = 0
			} else if val > datamax {
				val = datamax
			}
			outline[gi] = uint32(val)
			bittail = v38 << c.tail
			bitportion = int32(uint32(bitportion) - c.length - uint32(c.tail))
			if col&3 == 3 {
				copy(cur[:], outline[gi-3:gi+1])
				if col == 3 {
					lineBase = cur
				}
			}
		}
		r0 := dst[(2*row)*stride+left:]
		r1 := dst[(2*row+1)*stride+left:]
		for col := 0; col+1 < width; col += 2 {
			g := outline[2*col:]
			a, b, c, d := uint16(g[0]), uint16(g[1]), uint16(g[2]), uint16(g[3])
			if p.gamma != nil {
				a, b, c, d = p.gamma[a], p.gamma[b], p.gamma[c], p.gamma[d]
			}
			r0[col], r0[col+1], r1[col], r1[col+1] = a, b, c, d
		}
	}
	return true
}

// panaC8Decode decodes all stripes of a RawFormat 8 file, in parallel.
func panaC8Decode(in *rw2Info, data []uint16) error {
	t := in.c8
	n := min(t.stripeCount, 5)
	total := 0
	for i := 0; i < n; i++ {
		if int(t.stripeHeight[i]) != in.h || int(t.stripeLeft[i])+int(t.stripeWidth[i]) > in.w ||
			t.stripeOffset[i] < 0 || t.stripeOffset[i]+int64((t.stripeBits[i]+7)/8) > in.size {
			return fmt.Errorf("RawFormat 8: bad stripe %d", i)
		}
		total += int(t.stripeWidth[i])
	}
	if total != in.w {
		return fmt.Errorf("RawFormat 8: stripes cover %d of %d columns", total, in.w)
	}
	p := newPanaC8Param(t)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			nbytes := int((t.stripeBits[i] + 7) / 8)
			buf := make([]byte, (nbytes+7)&^7)
			if _, err := in.r.ReadAt(buf[:nbytes], t.stripeOffset[i]); err != nil {
				errs[i] = fmt.Errorf("RawFormat 8 stripe %d: %w", i, err)
				return
			}
			words := make([]uint64, len(buf)/8)
			for j := range words {
				// invertBits: each byte bit-reversed, first byte most
				// significant, i.e. the little-endian word reversed.
				words[j] = bits.Reverse64(binary.LittleEndian.Uint64(buf[8*j:]))
			}
			if !p.decodeStripe(words, int(t.stripeWidth[i]), int(t.stripeHeight[i]), data, in.w, int(t.stripeLeft[i])) {
				errs[i] = fmt.Errorf("RawFormat 8 stripe %d: corrupt data", i)
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
