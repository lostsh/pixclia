package raw

import (
	"encoding/binary"
	"math/bits"
)

// crxBits reads a CRX bitstream most significant bit first. The bits not
// yet consumed sit at the top of a 64-bit accumulator, refilled eight
// bytes at a time. Past the end of the data it reads zero bits, except
// that a prefix of zeros may not run off the end: that sets eof, which
// the row decoders check once per row (decoding up to there only produces
// garbage values, never a fault).
type crxBits struct {
	data []byte
	pos  int    // next byte to load
	acc  uint64 // unconsumed bits, MSB aligned; bits below n are zero
	n    uint   // valid bits in acc
	eof  bool   // a code ran past the end of the data
}

func newCRXBits(data []byte) crxBits { return crxBits{data: data} }

// refill tops the accumulator up to at least 57 bits while data remains.
func (b *crxBits) refill() {
	if b.pos+8 <= len(b.data) {
		w := binary.BigEndian.Uint64(b.data[b.pos:])
		b.acc |= w >> b.n
		k := (64 - b.n) >> 3
		b.pos += int(k)
		b.n += k << 3
		b.acc &= ^uint64(0) << (64 - b.n)
		return
	}
	for b.n <= 56 && b.pos < len(b.data) {
		b.acc |= uint64(b.data[b.pos]) << (56 - b.n)
		b.pos++
		b.n += 8
	}
}

// get returns the next k ≤ 32 bits.
func (b *crxBits) get(k uint) uint32 {
	if b.n < k {
		b.refill()
		if b.n < k { // past the end: zeros
			v := uint32(b.acc >> (64 - k))
			b.acc, b.n = 0, 0
			return v
		}
	}
	v := uint32(b.acc >> (64 - k))
	b.acc <<= k
	b.n -= k
	return v
}

func (b *crxBits) bit() uint32 {
	if b.n == 0 {
		b.refill()
		if b.n == 0 {
			return 0
		}
	}
	v := uint32(b.acc >> 63)
	b.acc <<= 1
	b.n--
	return v
}

// zeros counts and consumes the zero bits before the next one bit, and
// the one bit.
func (b *crxBits) zeros() uint32 {
	var z uint32
	for {
		if b.acc != 0 {
			lz := uint(bits.LeadingZeros64(b.acc))
			b.acc <<= lz + 1
			b.n -= lz + 1
			return z + uint32(lz)
		}
		z += uint32(b.n)
		b.n = 0
		if b.pos >= len(b.data) {
			b.eof = true
			return z
		}
		b.refill()
	}
}

// Escape threshold and width of the Rice codes: coefficients and
// residuals, and quantiser updates and QP maps.
const (
	crxEscT, crxEscE   = 41, 21
	crxEscTQ, crxEscEQ = 23, 8
)

// code reads an adaptive Rice code with parameter k ≤ 15: a unary prefix
// z, then k bits, or 21 bits after a prefix of 41 or more. The fast path
// handles a code lying entirely in the accumulator.
func (b *crxBits) code(k uint) uint32 {
	z := uint(bits.LeadingZeros64(b.acc)) // 64 if acc is empty
	if l := z + 1 + k; l <= b.n && z < crxEscT {
		v := uint32(z)<<k | uint32(b.acc<<(z+1)>>(64-k))
		b.acc <<= l
		b.n -= l
		return v
	}
	return b.codeRefill(k)
}

func (b *crxBits) codeRefill(k uint) uint32 {
	b.refill()
	acc, n := b.acc, b.n
	z := uint(bits.LeadingZeros64(acc))
	if z < crxEscT && z+1+k <= n {
		b.acc = acc << (z + 1 + k)
		b.n = n - (z + 1 + k)
		return uint32(z)<<k | uint32(acc<<(z+1)>>(64-k))
	}
	return b.codeSlow(k, crxEscT, crxEscE)
}

func (b *crxBits) codeSlow(k uint, t uint32, e uint) uint32 {
	z := b.zeros()
	if b.eof {
		return 0
	}
	if z >= t {
		return b.get(e)
	}
	return z<<k | b.get(k)
}

func b2u(b bool) uint {
	var x uint
	if b {
		x = 1
	}
	return x
}

// crxUpdK adapts a Rice parameter to the magnitude v of the last value.
func crxUpdK(k uint, v uint32) uint {
	t := v >> (k & 31) // k ≤ 17
	return k + b2u(t > 2) + b2u(t > 5) - b2u(v < uint32(1)<<(k&31)>>1)
}

func crxUpdK15(k uint, v uint32) uint {
	return min(crxUpdK(k, v), 15)
}

// crxSigned maps 0, 1, 2, 3, 4… to 0, -1, 1, -2, 2…
func crxSigned(u uint32) int32 { return int32(u>>1) ^ -int32(u&1) }

// crxAbs is |x| as an unsigned value (|-2^31| = 2^31).
func crxAbs(x int32) uint32 {
	m := x >> 31
	return uint32((x ^ m) - m)
}

// Run lengths: after a one bit, each further one bit adds crxRunStep[s]
// and raises s; a zero bit ends the run and is followed by crxRunBits[s]
// bits of remainder.
var crxRunStep = [32]int{1, 1, 1, 1, 2, 2, 2, 2, 4, 4, 4, 4, 8, 8, 8, 8,
	16, 16, 32, 32, 64, 64, 128, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768}
var crxRunBits = [32]uint{0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3,
	4, 4, 5, 5, 6, 6, 7, 7, 8, 9, 10, 11, 12, 13, 14, 15}

// run reads a run length of at most rem ≥ 1 samples, updating the run
// state s. A coded length beyond rem sets bad.
func (b *crxBits) run(s *int, rem int) (n int, bad bool) {
	if b.bit() == 0 {
		return 0, false
	}
	st := *s & 31
	n = 1
	for {
		if b.bit() == 0 {
			break
		}
		n += crxRunStep[st]
		if n > rem {
			*s = st
			return rem, false
		}
		if st < 31 {
			st++
		}
		if n == rem {
			*s = st
			return n, false
		}
	}
	if k := crxRunBits[st]; k > 0 {
		n += int(b.get(k))
	}
	if st > 0 {
		st--
	}
	*s = st
	if n > rem {
		return rem, true
	}
	return n, false
}
