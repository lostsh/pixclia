// Canon CRX (CR3) image decoder.
//
// This file is a Go port of src/decoders/crx.cpp from LibRaw 0.22.3:
//
//	Copyright (C) 2018-2019 Alexey Danilchenko
//	Copyright (C) 2019 Alex Tutubalin, LibRaw LLC
//	Go port Copyright (C) 2026 pixclia authors
//
// LibRaw is dual licensed under LGPL-2.1 or CDDL-1.0. This file is used and
// distributed under the COMMON DEVELOPMENT AND DISTRIBUTION LICENSE (CDDL)
// Version 1.0 only, and remains under CDDL-1.0 as a whole; it is NOT under
// the MIT licence of the rest of pixclia. You may not use this file except
// in compliance with the CDDL-1.0. A copy of the licence is available at
// https://opensource.org/license/cddl-1-0 and in the LibRaw distribution
// (LICENSE.CDDL). Software distributed under the CDDL is distributed on an
// "AS IS" basis, WITHOUT WARRANTY OF ANY KIND, either express or implied.
// See NOTICE at the repository root.
//
// Changes from the original: translated to Go; pointer arithmetic replaced
// by slice indices; the 64 KiB refilling stream reader replaced by a 64-bit
// cache over the in-memory sample (it yields the same bits, including the
// zero bits LibRaw returns past the end of a subband); tiles as well as
// planes are decoded in parallel goroutines. The arithmetic, including the
// quirks that make the output bit-exact with LibRaw, is kept as is.

package raw

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"runtime"
	"sync"
)

var errCRX = errors.New("corrupt CRX data")

// crxHeader is the CMP1 box: the image header of one CRX track.
type crxHeader struct {
	version                   uint16
	fWidth, fHeight           int
	tileWidth, tileHeight     int
	nBits, nPlanes, cfaLayout int
	encType, imageLevels      int
	hasTileCols, hasTileRows  int
	mdatHdrSize               int
	medianBits                int
}

// parseCrxHeader parses a CMP1 payload (the bytes after the box size and
// type) and validates it like LibRaw's crxParseImageHeader.
func parseCrxHeader(p []byte) (crxHeader, error) {
	var h crxHeader
	if len(p) < 32 {
		return h, fmt.Errorf("%w: CMP1 too short", errCRX)
	}
	be := binary.BigEndian
	h.version = be.Uint16(p[4:])
	h.fWidth = int(be.Uint32(p[8:]))
	h.fHeight = int(be.Uint32(p[12:]))
	h.tileWidth = int(be.Uint32(p[16:]))
	h.tileHeight = int(be.Uint32(p[20:]))
	h.nBits = int(p[24])
	h.nPlanes = int(p[25] >> 4)
	h.cfaLayout = int(p[25] & 0xF)
	h.encType = int(p[26] >> 4)
	h.imageLevels = int(p[26] & 0xF)
	h.hasTileCols = int(p[27] >> 7)
	h.hasTileRows = int((p[27] >> 6) & 1)
	h.mdatHdrSize = int(be.Uint32(p[28:]))
	h.medianBits = h.nBits
	if len(p) > 32 && p[32]>>7 != 0 && len(p) > 56 && h.nPlanes == 4 {
		if p[56]>>6&1 != 0 && len(p) > 84 {
			h.medianBits = int(p[84])
		}
	}

	bad := func(why string) (crxHeader, error) { return h, fmt.Errorf("%w: CMP1 %s", errCRX, why) }
	if (h.version != 0x100 && h.version != 0x200) || h.mdatHdrSize == 0 {
		return bad("version")
	}
	if h.encType == 1 {
		if h.nBits > 15 {
			return bad("bits")
		}
	} else {
		if h.encType != 0 && h.encType != 3 {
			return bad("encoding type")
		}
		if h.nBits > 14 {
			return bad("bits")
		}
	}
	if h.nPlanes == 1 {
		if h.cfaLayout != 0 || h.encType != 0 || h.nBits != 8 {
			return bad("single plane layout")
		}
	} else if h.nPlanes != 4 || h.fWidth&1 != 0 || h.fHeight&1 != 0 || h.tileWidth&1 != 0 ||
		h.tileHeight&1 != 0 || h.cfaLayout > 3 || h.nBits == 8 {
		return bad("plane layout")
	}
	if h.fWidth <= 0 || h.fHeight <= 0 || h.fWidth > MaxSide || h.fHeight > MaxSide {
		return bad("image size")
	}
	// Tiles of a few pixels would make millions of tiles (and per-tile
	// work); real files use a handful of tiles.
	if h.tileWidth <= 0 || h.tileHeight <= 0 || h.tileWidth > h.fWidth || h.tileHeight > h.fHeight ||
		((h.fWidth+h.tileWidth-1)/h.tileWidth)*((h.fHeight+h.tileHeight-1)/h.tileHeight) > 1024 {
		return bad("tile size")
	}
	if h.mdatHdrSize > 1<<20 {
		return bad("header size")
	}
	if h.imageLevels > 3 || h.hasTileCols > 1 || h.hasTileRows > 1 {
		return bad("levels")
	}
	return h, nil
}

// ---------------------------------------------------------------------------
// Bit stream

// crxBits reads a big-endian, MSB-first bit stream. Past the end of buf it
// returns zero bits, as LibRaw's reader does.
type crxBits struct {
	buf   []byte
	pos   int    // next byte of buf to load into cache
	cache uint64 // upcoming bits, MSB first; bits below n are zero or valid
	n     uint   // number of valid bits in cache
}

func (b *crxBits) init(buf []byte) { *b = crxBits{buf: buf} }

func (b *crxBits) refill() {
	if b.pos+8 <= len(b.buf) {
		v := binary.BigEndian.Uint64(b.buf[b.pos:])
		b.cache |= v >> b.n
		k := (63 - b.n) >> 3
		b.pos += int(k)
		b.n += k << 3
		return
	}
	for b.n <= 56 {
		var c byte
		if b.pos < len(b.buf) {
			c = b.buf[b.pos]
		}
		b.pos++
		b.cache |= uint64(c) << (56 - b.n)
		b.n += 8
	}
}

// get returns the next k bits (k <= 32).
func (b *crxBits) get(k uint32) uint32 {
	if b.n < uint(k) {
		b.refill()
	}
	v := uint32(b.cache >> (64 - k))
	b.cache <<= k
	b.n -= uint(k)
	return v
}

// zeros counts and consumes the zero bits before the next one bit, and the
// one bit itself.
func (b *crxBits) zeros() uint32 {
	var cnt uint32
	for {
		if b.n == 0 {
			b.refill()
		}
		lz := uint(bits.LeadingZeros64(b.cache))
		if lz < b.n {
			b.cache <<= lz + 1
			b.n -= lz + 1
			return cnt + uint32(lz)
		}
		cnt += uint32(b.n)
		b.cache, b.n = 0, 0
		if b.pos > len(b.buf)+8 {
			// Run off the end: corrupt data. LibRaw's result is undefined
			// here; return something bounded.
			return cnt
		}
	}
}

// golomb reads an adaptive Golomb-Rice code with parameter k, escaping to a
// raw escBits value after limit leading zeros.
func (b *crxBits) golomb(k int32, limit, escBits uint32) uint32 {
	// Fast path: prefix, stop bit and k suffix bits all in the cache.
	if b.n < 32 {
		b.refill()
	}
	lz := uint(bits.LeadingZeros64(b.cache))
	if lz < uint(limit) && lz+1+uint(k) <= b.n {
		v := uint32((b.cache << (lz + 1)) >> (64 - uint(k)))
		b.cache <<= lz + 1 + uint(k)
		b.n -= lz + 1 + uint(k)
		return uint32(lz)<<uint32(k) | v
	}
	return b.golombSlow(k, limit, escBits)
}

func (b *crxBits) golombSlow(k int32, limit, escBits uint32) uint32 {
	c := b.zeros()
	if c >= limit {
		return b.get(escBits)
	}
	if k != 0 {
		return b.get(uint32(k)) | c<<uint32(k)
	}
	return c
}

// ---------------------------------------------------------------------------
// Tables and small helpers

var crxExCoefNumTbl = [144]int32{
	1, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 1, 0, 0, 0,
	0, 1, 0, 0, 0, 0, 0, 1, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 1, 1, 1, 0, 0, 1, 0, 1, 0,
	0, 0, 1, 2, 2, 1, 0, 0, 1, 1, 1, 1, 0, 0, 1, 1, 1, 1, 0, 0, 1, 0, 1, 0, 0, 0, 1, 2, 2,
	1, 0, 0, 1, 1, 1, 1, 0, 0, 1, 1, 1, 1, 1, 1, 1, 0, 1, 0, 1, 0, 1, 2, 2, 2, 2, 1, 1, 1,
	1, 2, 2, 1, 1, 1, 1, 2, 2, 1, 1, 0, 1, 1, 1, 1, 1, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1}

var crxQStepTbl = [8]int32{0x28, 0x2D, 0x33, 0x39, 0x40, 0x48}

var crxJS = [32]int32{1, 1, 1, 1, 2, 2, 2, 2, 4, 4, 4,
	4, 8, 8, 8, 8, 0x10, 0x10, 0x20, 0x20, 0x40, 0x40,
	0x80, 0x80, 0x100, 0x200, 0x400, 0x800, 0x1000, 0x2000, 0x4000, 0x8000}

var crxJ = [32]uint32{0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3,
	4, 4, 5, 5, 6, 6, 7, 7, 8, 9, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F}

const (
	crxTilesRight  = 1
	crxTilesLeft   = 2
	crxTilesBottom = 4
	crxTilesTop    = 8
)

func crxAbs(x int32) int32 { return (x ^ (x >> 31)) - (x >> 31) }

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func crxConstrain(x, lo, hi int32) int32 {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

// crxSigned maps the unsigned code 0,1,2,3,4... to 0,-1,1,-2,2...
func crxSigned(c uint32) int32 { return -int32(c&1) ^ int32(c>>1) }

func crxPrediction(left, top, deltaH, deltaV int32) int32 {
	switch ((b2i(deltaV < 0) ^ b2i(deltaH < 0)) << 1) + (b2i(left < top) ^ b2i(deltaH < 0)) {
	case 0, 1:
		return left + deltaH
	case 2:
		return left
	}
	return top
}

func crxPredictK(prevK, code, maxVal int32) int32 {
	// Codes are never negative and K stays well below 32, so unsigned
	// shifts give LibRaw's results without Go's shift-range checks.
	k := uint(prevK) & 31
	c := uint32(code)
	q := c >> k
	nk := prevK - b2i(c < (uint32(1)<<k)>>1) + b2i(q > 2) + b2i(q > 5)
	if maxVal == 0 || nk < maxVal {
		return nk
	}
	return maxVal
}

// crxShr emulates a C right shift by a count that may be out of range,
// which x86 masks to 5 bits (the behaviour LibRaw gets in practice).
func crxShr(v int32, s int32) int32 { return v >> (uint32(s) & 31) }

// ---------------------------------------------------------------------------
// Subband line decoding (adaptive Golomb-Rice with run mode, JPEG-LS like)

type crxBandParam struct {
	bs              crxBits
	width, height   int32
	roundedBitsMask int32
	roundedBits     int32
	curLine         int32
	buf             []int32 // two lines of width+2, lineBuf0 and lineBuf1
	np              []int32 // per-column K parameters (non-progressive mode)
	l0, l1, l2      int     // lineBuf0, lineBuf1 (in buf), lineBuf2 (in np)
	sParam, kParam  int32
	supportsPartial bool
}

func (p *crxBandParam) code() uint32 { return p.bs.golomb(p.kParam, 41, 21) }

// runLength reads the length of a run of repeated symbols, at most length.
// ok is false for a run that overflows the line.
func (p *crxBandParam) runLength(length int32) (n int32, ok bool) {
	if p.bs.get(1) == 0 {
		return 0, true
	}
	n = 1
	for p.bs.get(1) != 0 {
		n += crxJS[p.sParam]
		if n > length {
			n = length
			break
		}
		if p.sParam < 31 {
			p.sParam++
		}
		if n == length {
			break
		}
	}
	if n < length {
		if crxJ[p.sParam] != 0 {
			n += int32(p.bs.get(crxJ[p.sParam]))
		}
		if p.sParam > 0 {
			p.sParam--
		}
		if n > length {
			return n, false
		}
	}
	return n, true
}

func (p *crxBandParam) symbolL1(doMedian, notEOL bool) {
	r0 := p.buf[p.l0 : p.l0+2] // lineBuf0[0..1]: previous line
	r1 := p.buf[p.l1 : p.l1+2] // lineBuf1[0..1]: current line
	var pred int32
	if doMedian {
		// Median edge predictor (as in LOCO-I) from left, top-left and top.
		left, topLeft, top := r1[0], r0[0], r0[1]
		delta := top - topLeft
		pred = top
		neg := delta < 0
		if (topLeft < left) != neg {
			if (left < top) != neg {
				pred = top
			} else {
				pred = left
			}
		} else {
			pred = left + delta
		}
	} else {
		pred = r0[1]
	}
	c := p.code()
	r1[1] = pred + crxSigned(c)
	if notEOL {
		nd := (p.buf[p.l0+2] - r0[1]) << 1
		c = (c + uint32(crxAbs(nd))) >> 1
		p.l0++
	}
	p.kParam = crxPredictK(p.kParam, int32(c), 15)
	p.l1++
}

// decodeLineL1 is the hot loop of lossless files. It is symbolL1 and the
// run mode of LibRaw's crxDecodeLine with the bit reader state and the
// line positions kept in local variables, which the Go compiler keeps in
// registers; the rare paths go through the methods.
func (p *crxBandParam) decodeLineL1() error {
	buf := p.buf
	bs := &p.bs
	l0, l1 := p.l0, p.l1
	kp := p.kParam
	cache, n := bs.cache, bs.n
	length := p.width
	buf[l1] = buf[l0+1]
	for length > 1 {
		r0 := buf[l0 : l0+3 : l0+3] // previous line: top-left, top, top-right
		r1 := buf[l1 : l1+2 : l1+2] // current line: left, output
		med, eol := true, true
		if r1[0] == r0[1] && r1[0] == r0[2] {
			// Run mode: a run of copies of the left sample.
			bs.cache, bs.n = cache, n
			nSyms, ok := p.runLength(length)
			cache, n = bs.cache, bs.n
			if !ok {
				return errCRX
			}
			length -= nSyms
			l0 += int(nSyms)
			for ; nSyms > 0; nSyms-- {
				buf[l1+1] = buf[l1]
				l1++
			}
			if length <= 0 {
				length--
				continue
			}
			med, eol = false, length > 1
			r0 = buf[l0 : l0+3 : l0+3]
			r1 = buf[l1 : l1+2 : l1+2]
		}
		pred := r0[1]
		if med {
			// Median edge predictor (LOCO-I) from left, top-left and top.
			left, topLeft, top := r1[0], r0[0], r0[1]
			delta := top - topLeft
			neg := delta < 0
			if (topLeft < left) != neg {
				if (left < top) == neg {
					pred = left
				}
			} else {
				pred = left + delta
			}
		}
		if n < 32 {
			bs.cache, bs.n = cache, n
			bs.refill()
			cache, n = bs.cache, bs.n
		}
		var c uint32 // Golomb-Rice code, inlined fast path of crxBits.golomb
		lz := uint(bits.LeadingZeros64(cache))
		if k := uint(kp); lz < 41 && lz+1+k <= n {
			c = uint32(lz)<<k | uint32((cache<<(lz+1))>>(64-k))
			cache <<= lz + 1 + k
			n -= lz + 1 + k
		} else {
			bs.cache, bs.n = cache, n
			c = bs.golombSlow(kp, 41, 21)
			cache, n = bs.cache, bs.n
		}
		r1[1] = pred + crxSigned(c)
		if eol {
			nd := (r0[2] - r0[1]) << 1
			c = (c + uint32(crxAbs(nd))) >> 1
			l0++
		}
		kp = crxPredictK(kp, int32(c), 15)
		l1++
		length--
	}
	bs.cache, bs.n = cache, n
	p.l0, p.l1, p.kParam = l0, l1, kp
	if length == 1 {
		p.symbolL1(true, false)
	}
	buf[p.l1+1] = buf[p.l1] + 1
	return nil
}

func (p *crxBandParam) symbolL1Rounded(doSym, doCode bool) {
	b := p.buf
	l0, l1 := p.l0, p.l1
	sym := b[l0+1]
	if doSym {
		deltaH := b[l0+1] - b[l0]
		s2 := b[l1]
		s0 := deltaH + s2
		s3 := b[l0+1]
		switch ((b2i(b[l0] < b[l1]) ^ b2i(deltaH < 0)) << 1) + (b2i(b[l1] < b[l0+1]) ^ b2i(deltaH < 0)) {
		case 0, 1:
			sym = s0
		case 2:
			sym = s2
		default:
			sym = s3
		}
	}
	c := p.code()
	code := crxSigned(c)
	b[l1+1] = p.roundedBitsMask*2*code + (code >> 31) + sym
	if doCode {
		if b[l0+2] > b[l0+1] {
			code = (b[l0+2] - b[l0+1] + p.roundedBitsMask - 1) >> p.roundedBits
		} else {
			code = -((b[l0+1] - b[l0+2] + p.roundedBitsMask) >> p.roundedBits)
		}
		p.kParam = crxPredictK(p.kParam, int32((c+2*uint32(crxAbs(code)))>>1), 15)
	} else {
		p.kParam = crxPredictK(p.kParam, int32(c), 15)
	}
	p.l1++
}

func (p *crxBandParam) decodeLineRounded() error {
	b := p.buf
	valueReached := false
	b[p.l0] = b[p.l0+1]
	b[p.l1] = b[p.l0+1]
	length := p.width
	for ; length > 1; length-- {
		if crxAbs(b[p.l0+2]-b[p.l0+1]) > p.roundedBitsMask {
			p.symbolL1Rounded(true, true)
			p.l0++
			valueReached = true
		} else if valueReached || crxAbs(b[p.l0]-b[p.l1]) > p.roundedBitsMask {
			p.symbolL1Rounded(true, true)
			p.l0++
			valueReached = false
		} else {
			nSyms, ok := p.runLength(length)
			if !ok {
				return errCRX
			}
			length -= nSyms
			p.l0 += int(nSyms)
			for ; nSyms > 0; nSyms-- {
				b[p.l1+1] = b[p.l1]
				p.l1++
			}
			if length > 1 {
				p.symbolL1Rounded(false, true)
				p.l0++
				valueReached = crxAbs(b[p.l0+1]-b[p.l0]) > p.roundedBitsMask
			} else if length == 1 {
				p.symbolL1Rounded(false, false)
			}
		}
	}
	if length == 1 {
		p.symbolL1Rounded(true, false)
	}
	b[p.l1+1] = b[p.l1] + 1
	return nil
}

func (p *crxBandParam) decodeLineNoRefPrevLine() error {
	b, np := p.buf, p.np
	l1, l2 := p.l1, p.l2
	w := p.width
	i := int32(0)
	for ; i < w-1; i++ {
		if b[p.l0+int(i)+2]|b[p.l0+int(i)+1]|b[l1+int(i)] != 0 {
			// Inlined fast path of crxBits.golomb: this is the hot loop of
			// the wavelet subbands of C-RAW files.
			bs := &p.bs
			if bs.n < 32 {
				bs.refill()
			}
			var c uint32
			lz := uint(bits.LeadingZeros64(bs.cache))
			if k := uint(p.kParam); lz < 41 && lz+1+k <= bs.n {
				c = uint32(lz)<<k | uint32((bs.cache<<(lz+1))>>(64-k))
				bs.cache <<= lz + 1 + k
				bs.n -= lz + 1 + k
			} else {
				c = bs.golombSlow(p.kParam, 41, 21)
			}
			b[l1+int(i)+1] = crxSigned(c)
			p.kParam = crxPredictK(p.kParam, int32(c), 0)
			if np[l2+int(i)+1]-p.kParam <= 1 {
				if p.kParam >= 15 {
					p.kParam = 15
				}
			} else {
				p.kParam++
			}
		} else {
			nSyms := int32(0)
			if p.bs.get(1) != 0 {
				nSyms = 1
				if i != w-1 {
					for p.bs.get(1) != 0 {
						nSyms += crxJS[p.sParam]
						if i+nSyms > w {
							nSyms = w - i
							break
						}
						if p.sParam < 31 {
							p.sParam++
						}
						if i+nSyms == w {
							break
						}
					}
					if i+nSyms < w {
						if crxJ[p.sParam] != 0 {
							nSyms += int32(p.bs.get(crxJ[p.sParam]))
						}
						if p.sParam > 0 {
							p.sParam--
						}
					}
					if i+nSyms > w {
						return errCRX
					}
				}
			} else if i > w {
				return errCRX
			}
			if nSyms > 0 {
				clear(b[l1+int(i)+1 : l1+int(i+nSyms)+1])
				clear(np[l2+int(i) : l2+int(i+nSyms)])
				i += nSyms
			}
			if i >= w-1 {
				if i == w-1 {
					c := p.code()
					b[l1+int(i)+1] = crxSigned(c + 1)
					p.kParam = crxPredictK(p.kParam, int32(c), 15)
					np[l2+int(i)] = p.kParam
				}
				continue
			}
			c := p.code()
			b[l1+int(i)+1] = crxSigned(c + 1)
			p.kParam = crxPredictK(p.kParam, int32(c), 0)
			if np[l2+int(i)+1]-p.kParam <= 1 {
				if p.kParam >= 15 {
					p.kParam = 15
				}
			} else {
				p.kParam++
			}
		}
		np[l2+int(i)] = p.kParam
	}
	if i == w-1 {
		c := p.code()
		b[l1+int(i)+1] = crxSigned(c)
		p.kParam = crxPredictK(p.kParam, int32(c), 15)
		np[l2+int(i)] = p.kParam
	}
	return nil
}

func (p *crxBandParam) decodeTopLine() error {
	b := p.buf
	b[p.l1] = 0
	length := p.width
	for ; length > 1; length-- {
		if b[p.l1] != 0 {
			b[p.l1+1] = b[p.l1]
		} else {
			if p.bs.get(1) != 0 {
				nSyms := int32(1)
				for p.bs.get(1) != 0 {
					nSyms += crxJS[p.sParam]
					if nSyms > length {
						nSyms = length
						break
					}
					if p.sParam < 31 {
						p.sParam++
					}
					if nSyms == length {
						break
					}
				}
				if nSyms < length {
					if crxJ[p.sParam] != 0 {
						nSyms += int32(p.bs.get(crxJ[p.sParam]))
					}
					if p.sParam > 0 {
						p.sParam--
					}
					if nSyms > length {
						return errCRX
					}
				}
				length -= nSyms
				for ; nSyms > 0; nSyms-- {
					b[p.l1+1] = b[p.l1]
					p.l1++
				}
				if length <= 0 {
					break
				}
			}
			b[p.l1+1] = 0
		}
		c := p.code()
		b[p.l1+1] += crxSigned(c)
		p.kParam = crxPredictK(p.kParam, int32(c), 15)
		p.l1++
	}
	if length == 1 {
		b[p.l1+1] = b[p.l1]
		c := p.code()
		b[p.l1+1] += crxSigned(c)
		p.kParam = crxPredictK(p.kParam, int32(c), 15)
		p.l1++
	}
	b[p.l1+1] = b[p.l1] + 1
	return nil
}

func (p *crxBandParam) decodeTopLineRounded() error {
	b := p.buf
	b[p.l1] = 0
	length := p.width
	for ; length > 1; length-- {
		if crxAbs(b[p.l1]) > p.roundedBitsMask {
			b[p.l1+1] = b[p.l1]
		} else {
			nSyms, ok := p.runLength(length)
			if !ok {
				return errCRX
			}
			length -= nSyms
			for ; nSyms > 0; nSyms-- {
				b[p.l1+1] = b[p.l1]
				p.l1++
			}
			if length <= 0 {
				break
			}
			b[p.l1+1] = 0
		}
		c := p.code()
		s := crxSigned(c)
		b[p.l1+1] += p.roundedBitsMask*2*s + (s >> 31)
		p.kParam = crxPredictK(p.kParam, int32(c), 15)
		p.l1++
	}
	if length == 1 {
		c := p.code()
		s := crxSigned(c)
		b[p.l1+1] += p.roundedBitsMask*2*s + (s >> 31)
		p.kParam = crxPredictK(p.kParam, int32(c), 15)
		p.l1++
	}
	b[p.l1+1] = b[p.l1] + 1
	return nil
}

func (p *crxBandParam) decodeTopLineNoRefPrevLine() error {
	b, np := p.buf, p.np
	b[p.l0] = 0
	b[p.l1] = 0
	length := p.width
	for ; length > 1; length-- {
		if b[p.l1] != 0 {
			c := p.code()
			b[p.l1+1] = crxSigned(c)
			p.kParam = crxPredictK(p.kParam, int32(c), 15)
		} else {
			nSyms, ok := p.runLength(length)
			if !ok {
				return errCRX
			}
			length -= nSyms
			for ; nSyms > 0; nSyms-- {
				np[p.l2] = 0
				b[p.l1+1] = 0
				p.l1++
				p.l2++
			}
			if length <= 0 {
				break
			}
			c := p.code()
			b[p.l1+1] = crxSigned(c + 1)
			p.kParam = crxPredictK(p.kParam, int32(c), 15)
		}
		np[p.l2] = p.kParam
		p.l2++
		p.l1++
	}
	if length == 1 {
		c := p.code()
		b[p.l1+1] = crxSigned(c)
		p.kParam = crxPredictK(p.kParam, int32(c), 15)
		np[p.l2] = p.kParam
		p.l1++
	}
	b[p.l1+1] = 0
	return nil
}

// decodeLine decodes the next line of the subband into out.
func (p *crxBandParam) decodeLine(out []int32) error {
	if p.curLine >= p.height {
		return errCRX
	}
	lineLength := int(p.width) + 2
	var err error
	switch {
	case p.curLine == 0:
		p.sParam, p.kParam = 0, 0
		p.l0, p.l1, p.l2 = 0, lineLength, 0
		if p.supportsPartial {
			if p.roundedBitsMask <= 0 {
				err = p.decodeTopLine()
			} else {
				p.roundedBits = 1
				if p.roundedBitsMask&^1 != 0 {
					for p.roundedBitsMask>>p.roundedBits != 0 {
						p.roundedBits++
					}
				}
				err = p.decodeTopLineRounded()
			}
		} else {
			err = p.decodeTopLineNoRefPrevLine()
		}
	default:
		if p.curLine&1 != 0 {
			p.l1, p.l0 = 0, lineLength
		} else {
			p.l0, p.l1 = 0, lineLength
		}
		p.l2 = 0
		switch {
		case !p.supportsPartial:
			err = p.decodeLineNoRefPrevLine()
		case p.roundedBitsMask <= 0:
			err = p.decodeLineL1()
		default:
			err = p.decodeLineRounded()
		}
	}
	if err != nil {
		return err
	}
	// The decoded line starts one past the start of lineBuf1 as it was
	// before decoding (the decoders advance l1).
	start := lineLength
	if p.curLine != 0 && p.curLine&1 != 0 {
		start = 0
	}
	copy(out[:p.width], p.buf[start+1:])
	p.curLine++
	return nil
}

// ---------------------------------------------------------------------------
// Image structure

type crxSubband struct {
	bp              *crxBandParam
	buf             []int32 // line buffer; extends to the end of the plane's band slab, like C memory
	width, height   int32
	qParam, kParam  int32
	qStepBase       int32
	qStepMult       uint32
	supportsPartial bool
	dataSize        int64
	dataOffset      int64
	rowStartAddOn   int32
	rowEndAddOn     int32
	colStartAddOn   int32
	colEndAddOn     int32
	levelShift      int32
}

type crxWavelet struct {
	sb0, sb1, sb2, sb3 []int32
	lineBuf            [8][]int32
	curLine, curH      int32
	fltTapH            int32
	height, width      int32
}

type crxComp struct {
	bands           []crxSubband
	wvlt            []crxWavelet
	dataOffset      int64
	compSize        int32
	supportsPartial bool
	roundedBitsMask int32
	tileFlag        int32
}

type crxQStep struct {
	tbl           []uint32
	width, height int32
}

type crxTile struct {
	comps          []crxComp
	tileFlag       int32
	dataOffset     int64
	tileSize       int32
	width, height  int32
	hasQPData      bool
	qStep          []crxQStep
	mdatQPDataSize uint32
	mdatExtraSize  uint16
	row, col       int // position of the tile in plane coordinates
}

type crxImage struct {
	nPlanes                 int
	planeWidth, planeHeight int
	medianBits              int
	subbandCount            int
	levels                  int
	nBits                   int
	encType                 int
	tileCols, tileRows      int
	version                 uint16
	tiles                   []crxTile
	data                    []byte // the image sample, from its first byte
	mdatOffset              int    // offset in data of the tile data (after the header)
	out                     []uint16
	outBase                 [4]int // offset in out of each plane's first sample
	planeBuf                []int16
}

// crxDecode decodes a CRX image sample. data is the whole sample (the
// bytes stsz/co64 point at), out receives hdr.fWidth*hdr.fHeight values:
// for four-plane images the planes are interleaved back into the CFA mosaic
// according to hdr.cfaLayout.
func crxDecode(hdr crxHeader, data []byte, out []uint16) error {
	if len(data) < hdr.mdatHdrSize {
		return fmt.Errorf("%w: sample shorter than its header", errCRX)
	}
	if len(out) < hdr.fWidth*hdr.fHeight {
		return fmt.Errorf("%w: output buffer too small", errCRX)
	}
	if hdr.nPlanes == 4 {
		hdr.fWidth >>= 1
		hdr.fHeight >>= 1
		hdr.tileWidth >>= 1
		hdr.tileHeight >>= 1
	}
	img := &crxImage{data: data, out: out}
	if err := img.setup(&hdr, data[:hdr.mdatHdrSize]); err != nil {
		return err
	}
	if err := img.decodeAll(); err != nil {
		return err
	}
	if img.encType == 3 {
		parallelRows(img.planeHeight, img.convertPlaneLineE3)
	}
	return nil
}

func (img *crxImage) setup(hdr *crxHeader, hdrBuf []byte) error {
	img.planeWidth = hdr.fWidth
	img.planeHeight = hdr.fHeight
	if hdr.tileWidth < 0x16 || hdr.tileHeight < 0x16 || img.planeWidth > 0x7FFF || img.planeHeight > 0x7FFF {
		return fmt.Errorf("%w: tile geometry", errCRX)
	}
	img.tileCols = (img.planeWidth + hdr.tileWidth - 1) / hdr.tileWidth
	img.tileRows = (img.planeHeight + hdr.tileHeight - 1) / hdr.tileHeight
	if img.tileCols > 0xFF || img.tileRows > 0xFF ||
		img.planeWidth-hdr.tileWidth*(img.tileCols-1) < 0x16 ||
		img.planeHeight-hdr.tileHeight*(img.tileRows-1) < 0x16 {
		return fmt.Errorf("%w: tile geometry", errCRX)
	}
	img.levels = hdr.imageLevels
	img.subbandCount = 3*img.levels + 1
	img.nPlanes = hdr.nPlanes
	img.nBits = hdr.nBits
	img.encType = hdr.encType
	img.mdatOffset = hdr.mdatHdrSize
	img.medianBits = hdr.medianBits
	img.version = hdr.version

	if img.encType == 3 && img.nPlanes == 4 && img.nBits > 8 {
		img.planeBuf = make([]int16, img.planeHeight*img.planeWidth*img.nPlanes)
	}
	rowSize := 2 * img.planeWidth
	if img.nPlanes == 1 {
		img.outBase[0] = 0
	} else {
		switch hdr.cfaLayout {
		case 0: // R G / G B
			img.outBase = [4]int{0, 1, rowSize, rowSize + 1}
		case 1: // G R / B G
			img.outBase = [4]int{1, 0, rowSize + 1, rowSize}
		case 2: // G B / R G
			img.outBase = [4]int{rowSize, rowSize + 1, 0, 1}
		case 3: // B G / G R
			img.outBase = [4]int{rowSize + 1, rowSize, 1, 0}
		}
	}
	return img.readImageHeaders(hdr, hdrBuf)
}

func (img *crxImage) readImageHeaders(hdr *crxHeader, p []byte) error {
	nTiles := img.tileRows * img.tileCols
	if nTiles == 0 {
		return errCRX
	}
	img.tiles = make([]crxTile, nTiles)
	for cur := range img.tiles {
		t := &img.tiles[cur]
		if (cur+1)%img.tileCols != 0 {
			t.width = int32(hdr.tileWidth)
			if img.tileCols > 1 {
				t.tileFlag = crxTilesRight
				if cur%img.tileCols != 0 {
					t.tileFlag |= crxTilesLeft
				}
			}
		} else {
			t.width = int32(img.planeWidth - hdr.tileWidth*(img.tileCols-1))
			if img.tileCols > 1 {
				t.tileFlag = crxTilesLeft
			}
		}
		if cur < nTiles-img.tileCols {
			t.height = int32(hdr.tileHeight)
			if img.tileRows > 1 {
				t.tileFlag |= crxTilesBottom
				if cur >= img.tileCols {
					t.tileFlag |= crxTilesTop
				}
			}
		} else {
			t.height = int32(img.planeHeight - hdr.tileHeight*(img.tileRows-1))
			if img.tileRows > 1 {
				t.tileFlag |= crxTilesTop
			}
		}
		t.col = (cur % img.tileCols) * hdr.tileWidth
		t.row = (cur / img.tileCols) * hdr.tileHeight
		t.comps = make([]crxComp, img.nPlanes)
		for c := range t.comps {
			comp := &t.comps[c]
			comp.supportsPartial = true
			comp.tileFlag = t.tileFlag
			comp.bands = make([]crxSubband, img.subbandCount)
			for b := range comp.bands {
				comp.bands[b].qParam = 4
			}
		}
	}

	be := binary.BigEndian
	var tileOffset int64
	for cur := range img.tiles {
		t := &img.tiles[cur]
		if len(p) < 4 {
			return errCRX
		}
		sign, size := be.Uint16(p), int(be.Uint16(p[2:]))
		if (sign != 0xFF01 || size != 8) && (sign != 0xFF11 || (size != 8 && size != 16)) {
			return fmt.Errorf("%w: tile header", errCRX)
		}
		if len(p) < size+4 {
			return errCRX
		}
		tail := be.Uint16(p[10:])
		if (size == 8 && tail != 0) || (size == 16 && tail != 0x4000) {
			return fmt.Errorf("%w: tile header", errCRX)
		}
		if int(be.Uint16(p[8:])) != cur {
			return fmt.Errorf("%w: tile number", errCRX)
		}
		t.tileSize = int32(be.Uint32(p[4:]))
		t.dataOffset = tileOffset
		if size == 16 {
			if be.Uint16(p[18:]) != 0 {
				return fmt.Errorf("%w: tile header", errCRX)
			}
			t.hasQPData = true
			t.mdatQPDataSize = be.Uint32(p[12:])
			t.mdatExtraSize = be.Uint16(p[16:])
		}
		p = p[size+4:]
		tileOffset += int64(uint32(t.tileSize))

		var compOffset int64
		for c := range t.comps {
			comp := &t.comps[c]
			if len(p) < 0xC {
				return errCRX
			}
			sign, size := be.Uint16(p), be.Uint16(p[2:])
			if (sign != 0xFF02 && sign != 0xFF12) || size != 8 {
				return fmt.Errorf("%w: plane header", errCRX)
			}
			if int(p[8]>>4) != c || p[9] != 0 || p[10] != 0 || p[11] != 0 {
				return fmt.Errorf("%w: plane header", errCRX)
			}
			comp.compSize = int32(be.Uint32(p[4:]))
			roundedBits := int32(p[8]>>1) & 3
			comp.supportsPartial = p[8]&8 != 0
			comp.dataOffset = compOffset
			comp.tileFlag = t.tileFlag
			compOffset += int64(uint32(comp.compSize))
			p = p[0xC:]
			comp.roundedBitsMask = 0
			if roundedBits != 0 {
				if img.levels != 0 || !comp.supportsPartial {
					return fmt.Errorf("%w: rounded bits", errCRX)
				}
				comp.roundedBitsMask = 1 << (roundedBits - 1)
			}
			var err error
			if p, err = img.readSubbandHeaders(comp, p); err != nil {
				return err
			}
			img.processSubbands(t, comp)
		}
	}

	if img.version != 0x200 {
		return nil
	}
	for cur := range img.tiles {
		t := &img.tiles[cur]
		if !t.hasQPData {
			continue
		}
		if err := img.readQP(t); err != nil {
			return err
		}
	}
	return nil
}

func (img *crxImage) readSubbandHeaders(comp *crxComp, p []byte) ([]byte, error) {
	be := binary.BigEndian
	var subbandOffset int64
	for cur := range comp.bands {
		band := &comp.bands[cur]
		if len(p) < 4 {
			return p, errCRX
		}
		sign, size := be.Uint16(p), int(be.Uint16(p[2:]))
		if len(p) < size+4 {
			return p, errCRX
		}
		if (sign != 0xFF03 || size != 8) && (sign != 0xFF13 || size != 16) {
			return p, fmt.Errorf("%w: subband header", errCRX)
		}
		subbandSize := int64(int32(be.Uint32(p[4:])))
		if cur != int(p[8]&0xF0)>>4 {
			return p, fmt.Errorf("%w: subband number", errCRX)
		}
		band.dataOffset = subbandOffset
		band.kParam = 0
		if sign == 0xFF03 {
			bitData := be.Uint32(p[8:])
			band.dataSize = subbandSize - int64(bitData&0x7FFFF)
			band.supportsPartial = bitData&0x8000000 != 0
			band.qParam = int32((bitData >> 19) & 0xFF)
			band.qStepBase = 0
			band.qStepMult = 0
		} else {
			if be.Uint16(p[8:])&0xFFF != 0 {
				return p, fmt.Errorf("%w: partial subband", errCRX)
			}
			if be.Uint16(p[18:]) != 0 {
				return p, fmt.Errorf("%w: subband header", errCRX)
			}
			band.supportsPartial = false
			band.qParam = 0
			band.dataSize = subbandSize - int64(be.Uint16(p[16:]))
			band.qStepBase = int32(be.Uint32(p[12:]))
			band.qStepMult = uint32(be.Uint16(p[10:]))
		}
		subbandOffset += subbandSize
		p = p[size+4:]
	}
	return p, nil
}

func (img *crxImage) setupSubbandIdx(band *crxSubband, level, colStartIdx, bandWidthExCoef, rowStartIdx, bandHeightExCoef int32) {
	if img.version == 0x200 {
		band.rowStartAddOn = rowStartIdx
		band.rowEndAddOn = bandHeightExCoef
		band.colStartAddOn = colStartIdx
		band.colEndAddOn = bandWidthExCoef
		band.levelShift = 3 - level
	} else {
		band.rowStartAddOn, band.rowEndAddOn = 0, 0
		band.colStartAddOn, band.colEndAddOn = 0, 0
		band.levelShift = 0
	}
}

// processSubbands computes the subband sizes of one plane of a tile. Tiles
// overlap their neighbours by a few wavelet coefficients (exCoef) so that
// the transform is seamless across tile borders.
func (img *crxImage) processSubbands(t *crxTile, comp *crxComp) {
	bi := img.subbandCount - 1
	bands := comp.bands
	bandHeight := t.height
	bandWidth := t.width
	var bandWidthExCoef, bandHeightExCoef int32
	if img.levels != 0 {
		rowExCoef := crxExCoefNumTbl[0x30*(img.levels-1)+6*int(t.width&7):]
		colExCoef := crxExCoefNumTbl[0x30*(img.levels-1)+6*int(t.height&7):]
		for level := 0; level < img.levels; level++ {
			widthOdd := bandWidth & 1
			heightOdd := bandHeight & 1
			bandWidth = (widthOdd + bandWidth) >> 1
			bandHeight = (heightOdd + bandHeight) >> 1

			var wEx0, wEx1, hEx0, hEx1, colStartIdx, rowStartIdx int32
			if t.tileFlag&crxTilesRight != 0 {
				wEx0 = rowExCoef[2*level]
				wEx1 = rowExCoef[2*level+1]
			}
			if t.tileFlag&crxTilesLeft != 0 {
				wEx0++
				colStartIdx = 1
			}
			if t.tileFlag&crxTilesBottom != 0 {
				hEx0 = colExCoef[2*level]
				hEx1 = colExCoef[2*level+1]
			}
			if t.tileFlag&crxTilesTop != 0 {
				hEx0++
				rowStartIdx = 1
			}
			lv := int32(level + 1)
			b := &bands[bi]
			b.width = bandWidth + wEx0 - widthOdd
			b.height = bandHeight + hEx0 - heightOdd
			img.setupSubbandIdx(b, lv, colStartIdx, wEx0-colStartIdx, rowStartIdx, hEx0-rowStartIdx)

			b = &bands[bi-1]
			b.width = bandWidth + wEx1
			b.height = bandHeight + hEx0 - heightOdd
			img.setupSubbandIdx(b, lv, 0, wEx1, rowStartIdx, hEx0-rowStartIdx)

			b = &bands[bi-2]
			b.width = bandWidth + wEx0 - widthOdd
			b.height = bandHeight + hEx1
			img.setupSubbandIdx(b, lv, colStartIdx, wEx0-colStartIdx, 0, hEx1)

			bi -= 3
		}
		if t.tileFlag&crxTilesRight != 0 {
			bandWidthExCoef = rowExCoef[2*img.levels-1]
		}
		if t.tileFlag&crxTilesBottom != 0 {
			bandHeightExCoef = colExCoef[2*img.levels-1]
		}
	}
	b := &bands[bi]
	b.width = bandWidthExCoef + bandWidth
	b.height = bandHeightExCoef + bandHeight
	if img.levels != 0 {
		img.setupSubbandIdx(b, int32(img.levels), 0, bandWidthExCoef, 0, bandHeightExCoef)
	}
}

// readQP decodes the per-tile quantisation table of version 0x200 C-RAW
// files (one QP per 8x2 block of the full-resolution plane).
func (img *crxImage) readQP(t *crxTile) error {
	var bs crxBits
	start := int64(img.mdatOffset) + t.dataOffset
	bs.init(sliceAt(img.data, start, int64(t.mdatQPDataSize)))

	qpWidth := int((t.width >> 3) + b2i(t.width&7 != 0))
	qpHeight := int((t.height >> 1) + (t.height & 1))
	totalQP := qpHeight * qpWidth
	qpTable := make([]int32, totalQP+2*(qpWidth+2))
	lineBuf := qpTable[totalQP:]
	var kParam int32
	cur := 0
	for row := 0; row < qpHeight; row++ {
		line0, line1 := lineBuf, lineBuf[qpWidth+2:]
		if row&1 != 0 {
			line0, line1 = line1, line0
		}
		if row != 0 {
			crxDecodeGolombNormal(&bs, qpWidth, line0, line1, &kParam)
		} else {
			crxDecodeGolombTop(&bs, qpWidth, line1, &kParam)
		}
		for col := 0; col < qpWidth; col++ {
			qpTable[cur] = line1[col+1] + 4
			cur++
		}
	}
	return img.makeQStep(t, qpTable[:totalQP])
}

func crxReadQP(bs *crxBits, k int32) uint32 { return bs.golomb(k, 23, 8) }

func crxDecodeGolombTop(bs *crxBits, width int, lb []int32, kParam *int32) {
	lb[0] = 0
	i := 0
	for ; width > 0; width-- {
		lb[i+1] = lb[i]
		qp := crxReadQP(bs, *kParam)
		lb[i+1] += crxSigned(qp)
		*kParam = crxPredictK(*kParam, int32(qp), 7)
		i++
	}
	lb[i+1] = lb[i] + 1
}

func crxDecodeGolombNormal(bs *crxBits, width int, lb0, lb1 []int32, kParam *int32) {
	i0, i1 := 0, 0
	lb1[0] = lb0[1]
	deltaH := lb0[1] - lb0[0]
	for width > 0 {
		width--
		lb1[i1+1] = crxPrediction(lb1[i1], lb0[i0+1], deltaH, lb0[i0]-lb1[i1])
		qp := crxReadQP(bs, *kParam)
		lb1[i1+1] += crxSigned(qp)
		if width != 0 {
			deltaH = lb0[i0+2] - lb0[i0+1]
			*kParam = crxPredictK(*kParam, int32((qp+2*uint32(crxAbs(deltaH)))>>1), 7)
			i0++
		} else {
			*kParam = crxPredictK(*kParam, int32(qp), 7)
		}
		i1++
	}
	lb1[i1+1] = lb1[i1] + 1
}

func crxQStepValue(q int32) uint32 {
	if q/6 >= 6 {
		return uint32(crxQStepTbl[q%6] << ((uint32(q/6-6) & 0x1f) & 31))
	}
	return uint32(crxShr(crxQStepTbl[max(0, q%6)], 6-q/6))
}

func (img *crxImage) makeQStep(t *crxTile, qpTable []int32) error {
	if img.levels > 3 || img.levels < 1 {
		return fmt.Errorf("%w: QP levels", errCRX)
	}
	qpWidth := int((t.width >> 3) + b2i(t.width&7 != 0))
	qpHeight := int((t.height >> 1) + (t.height & 1))
	qpHeight4 := int((t.height >> 2) + b2i(t.height&3 != 0))
	qpHeight8 := int((t.height >> 3) + b2i(t.height&7 != 0))
	t.qStep = make([]crxQStep, img.levels)
	q := 0
	if img.levels == 3 {
		tbl := make([]uint32, qpHeight8*qpWidth)
		t.qStep[q] = crxQStep{tbl: tbl, width: int32(qpWidth), height: int32(qpHeight8)}
		n := 0
		for row := 0; row < qpHeight8; row++ {
			r0 := qpWidth * min(4*row, qpHeight-1)
			r1 := qpWidth * min(4*row+1, qpHeight-1)
			r2 := qpWidth * min(4*row+2, qpHeight-1)
			r3 := qpWidth * min(4*row+3, qpHeight-1)
			for col := 0; col < qpWidth; col++ {
				v := qpTable[r0+col] + qpTable[r1+col] + qpTable[r2+col] + qpTable[r3+col]
				v = (b2i(v < 0)*3 + v) >> 2
				tbl[n] = crxQStepValue(v)
				n++
			}
		}
		q++
	}
	if img.levels >= 2 {
		tbl := make([]uint32, qpHeight4*qpWidth)
		t.qStep[q] = crxQStep{tbl: tbl, width: int32(qpWidth), height: int32(qpHeight4)}
		n := 0
		for row := 0; row < qpHeight4; row++ {
			r0 := qpWidth * min(2*row, qpHeight-1)
			r1 := qpWidth * min(2*row+1, qpHeight-1)
			for col := 0; col < qpWidth; col++ {
				v := (qpTable[r0+col] + qpTable[r1+col]) / 2
				tbl[n] = crxQStepValue(v)
				n++
			}
		}
		q++
	}
	tbl := make([]uint32, qpHeight*qpWidth)
	t.qStep[q] = crxQStep{tbl: tbl, width: int32(qpWidth), height: int32(qpHeight)}
	for i := range tbl {
		tbl[i] = crxQStepValue(qpTable[i])
	}
	return nil
}

// sliceAt returns data[off:off+n], clipped to data.
func sliceAt(data []byte, off, n int64) []byte {
	if off < 0 || off > int64(len(data)) || n <= 0 {
		return nil
	}
	end := off + n
	if end > int64(len(data)) || end < off {
		end = int64(len(data))
	}
	return data[off:end]
}

// ---------------------------------------------------------------------------
// Per tile and plane decoding

// setupSubbandData allocates the line buffers of one plane of one tile and
// positions the subband bit streams. Buffers live in two slabs laid out like
// LibRaw's single allocation, and each buffer slice runs to the end of its
// slab, so that the few places where the C code touches a neighbouring
// buffer behave identically.
func (img *crxImage) setupSubbandData(comp *crxComp, t *crxTile, tileMdatOffset int64) {
	bands := comp.bands
	total := 0
	for i := range bands {
		total += int(bands[i].width)
	}
	slab := make([]int32, total)
	off := 0
	for i := range bands {
		bands[i].buf = slab[off:]
		off += int(bands[i].width)
	}

	if img.levels != 0 {
		lines := 0
		for level := 0; level < img.levels; level++ {
			if level < img.levels-1 {
				lines += 8 * int(bands[3*(level+1)+2].width)
			} else {
				lines += 8 * int(t.width)
			}
		}
		lslab := make([]int32, lines)
		comp.wvlt = make([]crxWavelet, img.levels)
		comp.wvlt[0].sb0 = bands[0].buf
		off := 0
		for level := 0; level < img.levels; level++ {
			w := &comp.wvlt[level]
			band := 3*level + 1
			var tw int32
			if level >= img.levels-1 {
				w.height = t.height
				tw = t.width
			} else {
				w.height = bands[band+3].height
				tw = bands[band+4].width
			}
			w.width = tw
			for k := range w.lineBuf {
				w.lineBuf[k] = lslab[off+k*int(tw):]
			}
			off += 8 * int(tw)
			w.sb1 = bands[band].buf
			w.sb2 = bands[band+1].buf
			w.sb3 = bands[band+2].buf
		}
	}

	for i := range bands {
		b := &bands[i]
		if b.dataSize == 0 {
			continue
		}
		partial := comp.supportsPartial && i == 0
		var mask int32
		if partial {
			mask = comp.roundedBitsMask
		}
		bp := &crxBandParam{
			width:           b.width,
			height:          b.height,
			roundedBitsMask: mask,
			supportsPartial: partial,
			buf:             make([]int32, 2*int(b.width)+4),
		}
		if !partial {
			bp.np = make([]int32, int(b.width)+2)
		}
		start := int64(img.mdatOffset) + tileMdatOffset + b.dataOffset
		bp.bs.init(sliceAt(img.data, start, b.dataSize))
		b.bp = bp
	}
}

func (img *crxImage) updateQparam(b *crxSubband) error {
	c := b.bp.bs.golomb(b.kParam, 23, 8)
	b.qParam += crxSigned(c)
	b.kParam = crxPredictK(b.kParam, int32(c), 0)
	if b.kParam > 7 {
		return fmt.Errorf("%w: QP parameter", errCRX)
	}
	return nil
}

func crxSubbandRow(b *crxSubband, row int32) int32 {
	if row < b.rowStartAddOn {
		return 0
	}
	if row < b.height-b.rowEndAddOn {
		return row - b.rowEndAddOn
	}
	return b.height - b.rowEndAddOn - b.rowStartAddOn - 1
}

// decodeLineIQ decodes the next line of a subband and dequantises it.
func (img *crxImage) decodeLineIQ(b *crxSubband, qs *crxQStep) error {
	w := int(b.width)
	if b.dataSize == 0 {
		clear(b.buf[:w])
		return nil
	}
	if b.supportsPartial && qs == nil {
		if err := img.updateQparam(b); err != nil {
			return err
		}
	}
	if err := b.bp.decodeLine(b.buf); err != nil {
		return err
	}
	if w <= 0 {
		return nil
	}
	buf := b.buf[:w]
	if qs != nil {
		tbl := qs.tbl[int(qs.width)*int(crxSubbandRow(b, b.bp.curLine-1)):]
		quant := func(q uint32) int32 {
			v := int32(uint32(b.qStepBase) + (q*b.qStepMult)>>3)
			return crxConstrain(v, 1, 0x168000)
		}
		cs, ce := int(b.colStartAddOn), w-int(b.colEndAddOn)
		for i := 0; i < cs; i++ {
			buf[i] *= quant(tbl[0])
		}
		// One QP covers 1<<levelShift consecutive coefficients.
		step := 1 << uint(b.levelShift)
		for i, j := cs, 0; i < ce; j++ {
			q := quant(tbl[j])
			for end := min(i+step, ce); i < end; i++ {
				buf[i] *= q
			}
		}
		last := (ce - cs - 1) >> b.levelShift
		for i := ce; i < w; i++ {
			buf[i] *= quant(tbl[last])
		}
	} else {
		var qScale int32
		if b.qParam/6 >= 6 {
			qScale = crxQStepTbl[b.qParam%6] * (1 << (uint32(b.qParam/6+26) & 31))
		} else {
			qScale = crxShr(crxQStepTbl[max(0, b.qParam%6)], 6-b.qParam/6)
		}
		if qScale != 1 {
			for i := range buf {
				buf[i] *= qScale
			}
		}
	}
	return nil
}

// crxHoriz runs the horizontal inverse LeGall 5/3 lifting step on one line:
// low-pass coefficients lo and high-pass coefficients hi into dst.
// alwaysTail reproduces the variant that writes the trailing sample even for
// even widths.
func crxHoriz(dst, lo, hi []int32, width, tileFlag int32, alwaysTail bool) {
	if width <= 1 {
		dst[0] = lo[0]
		return
	}
	i0, i1 := 0, 0
	if tileFlag&crxTilesLeft != 0 {
		dst[0] = lo[0] - ((hi[0] + hi[1] + 2) >> 2)
		i1++
	} else {
		dst[0] = lo[0] - ((hi[0] + 1) >> 1)
	}
	i0++
	o := 0
	n := int(width-3+1) / 2 // iterations of for (i = 0; i < width-3; i += 2)
	if width-3 <= 0 {
		n = 0
	}
	if n > 0 {
		lo := lo[i0 : i0+n]
		hi := hi[i1 : i1+n+1]
		d := dst[:2*n+1]
		for j := range lo {
			delta := lo[j] - ((hi[j] + hi[j+1] + 2) >> 2)
			d[2*j+1] = hi[j] + ((delta + d[2*j]) >> 1)
			d[2*j+2] = delta
		}
		i0 += n
		i1 += n
		o = 2 * n
	}
	switch {
	case tileFlag&crxTilesRight != 0:
		delta := lo[i0] - ((hi[i1] + hi[i1+1] + 2) >> 2)
		dst[o+1] = hi[i1] + ((delta + dst[o]) >> 1)
		if alwaysTail || width&1 != 0 {
			dst[o+2] = delta
		}
	case width&1 != 0:
		delta := lo[i0] - ((hi[i1] + 1) >> 1)
		dst[o+1] = hi[i1] + ((delta + dst[o]) >> 1)
		dst[o+2] = delta
	default:
		dst[o+1] = hi[i1] + dst[o]
	}
}

// release drops the buffers of a decoded tile plane so the garbage
// collector can reuse them while other planes are still decoding.
func (comp *crxComp) release() {
	comp.wvlt = nil
	for i := range comp.bands {
		comp.bands[i].buf, comp.bands[i].bp = nil, nil
	}
}

func (comp *crxComp) getLine(level int) []int32 {
	w := &comp.wvlt[level]
	r := w.lineBuf[(w.fltTapH-w.curH+5)%5+3]
	w.curH--
	return r
}

func qStepAt(qStep []crxQStep, level int) *crxQStep {
	if qStep == nil {
		return nil
	}
	return &qStep[level]
}

func (img *crxImage) idwtDecode(comp *crxComp, level int, qStep []crxQStep) error {
	w := &comp.wvlt[level]
	if w.curH != 0 {
		return nil
	}
	sb := comp.bands[3*level:]
	qs := qStepAt(qStep, level)
	if w.height-3 <= w.curLine && comp.tileFlag&crxTilesBottom == 0 {
		if w.height&1 != 0 {
			if level != 0 {
				if err := img.idwtDecode(comp, level-1, qStep); err != nil {
					return err
				}
			} else if err := img.decodeLineIQ(&sb[0], qs); err != nil {
				return err
			}
			if err := img.decodeLineIQ(&sb[1], qs); err != nil {
				return err
			}
		}
		return nil
	}
	if level != 0 {
		if err := img.idwtDecode(comp, level-1, qStep); err != nil {
			return err
		}
	} else if err := img.decodeLineIQ(&sb[0], qs); err != nil {
		return err
	}
	for k := 1; k <= 3; k++ {
		if err := img.decodeLineIQ(&sb[k], qs); err != nil {
			return err
		}
	}
	return nil
}

func (img *crxImage) idwtTransform(comp *crxComp, level int) error {
	w := &comp.wvlt[level]
	if w.curH != 0 {
		return nil
	}
	width := int(w.width)
	if w.curLine >= w.height-3 {
		if comp.tileFlag&crxTilesBottom != 0 {
			return nil
		}
		if w.height&1 != 0 {
			if level != 0 {
				if comp.wvlt[level-1].curH == 0 {
					if err := img.idwtTransform(comp, level-1); err != nil {
						return err
					}
				}
				w.sb0 = comp.getLine(level - 1)
			}
			h0 := w.lineBuf[w.fltTapH+3]
			h1 := w.lineBuf[(w.fltTapH+1)%5+3]
			h2 := w.lineBuf[(w.fltTapH+2)%5+3]
			l0 := w.lineBuf[0]
			l1 := w.lineBuf[1]
			w.lineBuf[1] = w.lineBuf[2]
			w.lineBuf[2] = l1
			crxHoriz(l0, w.sb0, w.sb1, w.width, comp.tileFlag, false)
			l0 = w.lineBuf[0][:width]
			l1 = w.lineBuf[1][:width]
			h0, h1, h2 = h0[:width], h1[:width], h2[:width]
			for i := range l0 {
				delta := l0[i] - ((l1[i] + 1) >> 1)
				h1[i] = l1[i] + ((delta + h0[i]) >> 1)
				h2[i] = delta
			}
			w.curH += 3
			w.curLine += 3
			w.fltTapH = (w.fltTapH + 3) % 5
		} else {
			l2 := w.lineBuf[2]
			h0 := w.lineBuf[w.fltTapH+3][:width]
			h1 := w.lineBuf[(w.fltTapH+1)%5+3][:width]
			// LibRaw assigns lineBuf[2] from the already overwritten
			// lineBuf[1], leaving both pointing at the same buffer.
			w.lineBuf[1] = l2
			w.lineBuf[2] = w.lineBuf[1]
			l2 = l2[:width]
			for i := range h1 {
				h1[i] = h0[i] + l2[i]
			}
			w.curH += 2
			w.curLine += 2
			w.fltTapH = (w.fltTapH + 2) % 5
		}
		return nil
	}

	if level != 0 {
		if comp.wvlt[level-1].curH == 0 {
			if err := img.idwtTransform(comp, level-1); err != nil {
				return err
			}
		}
		w.sb0 = comp.getLine(level - 1)
	}
	l0 := w.lineBuf[0]
	l1 := w.lineBuf[1]
	h0 := w.lineBuf[w.fltTapH+3]
	h1 := w.lineBuf[(w.fltTapH+1)%5+3]
	h2 := w.lineBuf[(w.fltTapH+2)%5+3]
	w.lineBuf[1] = w.lineBuf[2]
	w.lineBuf[2] = l1

	crxHoriz(l0, w.sb0, w.sb1, w.width, comp.tileFlag, false)
	crxHoriz(l1, w.sb2, w.sb3, w.width, comp.tileFlag, false)

	a := w.lineBuf[0][:width]
	b := w.lineBuf[1][:width]
	c := w.lineBuf[2][:width]
	h0, h1, h2 = h0[:width], h1[:width], h2[:width]
	for i := range a {
		delta := a[i] - ((c[i] + b[i] + 2) >> 2)
		h1[i] = b[i] + ((delta + h0[i]) >> 1)
		h2[i] = delta
	}
	if w.curLine >= w.height-3 && w.height&1 != 0 {
		w.curH += 3
		w.curLine += 3
		w.fltTapH = (w.fltTapH + 3) % 5
	} else {
		w.curH += 2
		w.curLine += 2
		w.fltTapH = (w.fltTapH + 2) % 5
	}
	return nil
}

func (img *crxImage) idwtInit(comp *crxComp, levels int, qStep []crxQStep) error {
	for curLevel, curBand := 0, 0; curLevel < levels; curLevel, curBand = curLevel+1, curBand+3 {
		qs := qStepAt(qStep, curLevel)
		w := &comp.wvlt[curLevel]
		bands := comp.bands
		if curLevel != 0 {
			w.sb0 = comp.getLine(curLevel - 1)
		} else if err := img.decodeLineIQ(&bands[curBand], qs); err != nil {
			return err
		}
		h0 := w.lineBuf[w.fltTapH+3]
		width := int(w.width)
		if w.height > 1 {
			for k := 1; k <= 3; k++ {
				if err := img.decodeLineIQ(&bands[curBand+k], qs); err != nil {
					return err
				}
			}
			l0 := w.lineBuf[0]
			l1 := w.lineBuf[1]
			l2 := w.lineBuf[2]
			if comp.tileFlag&crxTilesTop != 0 {
				crxHoriz(l0, w.sb0, w.sb1, w.width, comp.tileFlag, false)
				crxHoriz(w.lineBuf[1], w.sb2, w.sb3, w.width, comp.tileFlag, false)
				if err := img.decodeLineIQ(&bands[curBand+3], qs); err != nil {
					return err
				}
				if err := img.decodeLineIQ(&bands[curBand+2], qs); err != nil {
					return err
				}
				crxHoriz(l2, w.sb2, w.sb3, w.width, comp.tileFlag, false)
				for i := 0; i < width; i++ {
					h0[i] = l0[i] - ((l1[i] + l2[i] + 2) >> 2)
				}
			} else {
				crxHoriz(l0, w.sb0, w.sb1, w.width, comp.tileFlag, false)
				crxHoriz(w.lineBuf[2], w.sb2, w.sb3, w.width, comp.tileFlag, false)
				for i := 0; i < width; i++ {
					h0[i] = l0[i] - ((l2[i] + 1) >> 1)
				}
			}
			if err := img.idwtDecode(comp, curLevel, qStep); err != nil {
				return err
			}
			if err := img.idwtTransform(comp, curLevel); err != nil {
				return err
			}
		} else {
			if err := img.decodeLineIQ(&bands[curBand+1], qs); err != nil {
				return err
			}
			crxHoriz(h0, w.sb0, w.sb1, w.width, comp.tileFlag, true)
			w.curLine++
			w.curH++
			w.fltTapH = (w.fltTapH + 1) % 5
		}
	}
	return nil
}

// convertPlaneLine stores one decoded line of a plane.
func (img *crxImage) convertPlaneLine(row, col, plane int, line []int32) {
	switch {
	case img.encType == 1:
		maxVal := int32(1)<<(img.nBits-1) - 1
		minVal := -maxVal - 1
		out := img.out[img.outBase[plane]+4*img.planeWidth*row+2*col:]
		for i, v := range line {
			out[2*i] = uint16(int16(crxConstrain(v, minVal, maxVal)))
		}
	case img.encType == 3:
		off := plane*img.planeWidth*img.planeHeight + img.planeWidth*row + col
		pb := img.planeBuf[off : off+len(line)]
		for i, v := range line {
			pb[i] = int16(v)
		}
	case img.nPlanes == 4:
		median := int32(1) << (img.nBits - 1)
		maxVal := int32(1)<<img.nBits - 1
		base := img.outBase[plane] + 4*img.planeWidth*row + 2*col
		out := img.out[base : base+2*len(line)-1]
		for i, v := range line {
			out[2*i] = uint16(crxConstrain(median+v, 0, maxVal))
		}
	case img.nPlanes == 1:
		median := int32(1) << (img.nBits - 1)
		maxVal := int32(1)<<img.nBits - 1
		off := img.planeWidth*row + col
		out := img.out[off : off+len(line)]
		for i, v := range line {
			out[i] = uint16(crxConstrain(median+v, 0, maxVal))
		}
	}
}

// convertPlaneLineE3 converts one row of the intermediate planes of
// encoding type 3 (raw burst "roll" files) to RGGB.
func (img *crxImage) convertPlaneLineE3(row int) {
	planeSize := img.planeWidth * img.planeHeight
	p0 := img.planeBuf[row*img.planeWidth:]
	p1 := p0[planeSize:]
	p2 := p1[planeSize:]
	p3 := p2[planeSize:]
	median := int32(1<<(img.medianBits-1)) << 10
	maxVal := int32(1)<<img.medianBits - 1
	off := 4 * img.planeWidth * row
	out := img.out
	for i := 0; i < img.planeWidth; i++ {
		a, b, c, d := int32(p0[i]), int32(p1[i]), int32(p2[i]), int32(p3[i])
		gr := median + (a << 10) - 168*b - 585*d
		if gr < 0 {
			gr = -(((crxAbs(gr) + 512) >> 9) &^ 1)
		} else {
			gr = ((crxAbs(gr) + 512) >> 9) &^ 1
		}
		val := (median + (a << 10) + 1510*d + 512) >> 10
		out[img.outBase[0]+off+2*i] = uint16(crxConstrain(val, 0, maxVal))
		val = (c + gr + 1) >> 1
		out[img.outBase[1]+off+2*i] = uint16(crxConstrain(val, 0, maxVal))
		val = (gr - c + 1) >> 1
		out[img.outBase[2]+off+2*i] = uint16(crxConstrain(val, 0, maxVal))
		val = (median + (a << 10) + 1927*b + 512) >> 10
		out[img.outBase[3]+off+2*i] = uint16(crxConstrain(val, 0, maxVal))
	}
}

// decodeTilePlane decodes one plane of one tile. Every (tile, plane) pair
// has its own bit streams, buffers and output area, so pairs run in
// parallel.
func (img *crxImage) decodeTilePlane(t *crxTile, plane int) error {
	comp := &t.comps[plane]
	tileMdatOffset := t.dataOffset + int64(t.mdatQPDataSize) + int64(t.mdatExtraSize) + comp.dataOffset
	img.setupSubbandData(comp, t, tileMdatOffset)
	defer comp.release()

	if img.levels != 0 {
		if err := img.idwtInit(comp, img.levels, t.qStep); err != nil {
			return err
		}
		for i := 0; i < int(t.height); i++ {
			if err := img.idwtDecode(comp, img.levels-1, t.qStep); err != nil {
				return err
			}
			if err := img.idwtTransform(comp, img.levels-1); err != nil {
				return err
			}
			line := comp.getLine(img.levels - 1)
			img.convertPlaneLine(t.row+i, t.col, plane, line[:t.width])
		}
		return nil
	}
	b := &comp.bands[0]
	for i := 0; i < int(t.height); i++ {
		if err := b.bp.decodeLine(b.buf); err != nil {
			return err
		}
		img.convertPlaneLine(t.row+i, t.col, plane, b.buf[:t.width])
	}
	return nil
}

func (img *crxImage) decodeAll() error {
	type job struct {
		t     *crxTile
		plane int
	}
	var jobs []job
	for plane := 0; plane < img.nPlanes; plane++ {
		for i := range img.tiles {
			t := &img.tiles[i]
			// LibRaw stops decoding a plane at the first tile of a
			// lossless image whose only subband is empty; the remaining
			// tiles of that plane are left untouched.
			if img.levels == 0 && t.comps[plane].bands[0].dataSize == 0 {
				break
			}
			jobs = append(jobs, job{t, plane})
		}
	}
	workers := min(runtime.GOMAXPROCS(0), len(jobs))
	errs := make([]error, len(jobs))
	var next int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := next
				next++
				mu.Unlock()
				if i >= len(jobs) {
					return
				}
				errs[i] = img.safeDecode(jobs[i].t, jobs[i].plane)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// safeDecode turns an out-of-range access caused by corrupt data into an
// error instead of crashing the process.
func (img *crxImage) safeDecode(t *crxTile, plane int) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errCRX, r)
		}
	}()
	return img.decodeTilePlane(t, plane)
}

// parallelRows calls f(row) for every row in [0, n) on all CPUs.
func parallelRows(n int, f func(row int)) {
	workers := min(runtime.GOMAXPROCS(0), n)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for r := w; r < n; r += workers {
				f(r)
			}
		}(w)
	}
	wg.Wait()
}
