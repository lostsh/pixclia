// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.
//
// Adapted for rawroom from Go's image/jpeg/dct.go (BSD-3-Clause, see
// NOTICE): the integer LLM transforms are unchanged so that decoded pixels
// and encoded coefficients match image/jpeg exactly; rawroom added the
// zero-row shortcut, fused dequantisation / level shift / clamping, and
// the reduced-size inverse transforms used for DCT-domain scaling.

package jpegx

// The forward and inverse DCTs use the algorithm from Christoph Loeffler,
// Adriaan Lightenberg and George S. Mostchytz, "Practical Fast 1-D DCT
// Algorithms with 11 Multiplications", ICASSP 1989. See the Go source for
// the derivation and the fixed-point precision analysis.

// block is an 8x8 transform work area.
type block [64]int32

// dctBox implements a 3-multiply, 3-add rotation+scaling.
func dctBox(x0, x1, kcos, ksin int32) (y0, y1 int32) {
	ksum := kcos * (x0 + x1)
	y0 = ksum + (ksin-kcos)*x1
	y1 = ksum - (kcos+ksin)*x0
	return y0, y1
}

// 60-bit fixed-point constants; c(val, b) rounds one to b bits.
const (
	cos1          = 1130768441178740757 // cos 1*pi/16
	sin1          = 224923827593068887  // sin 1*pi/16
	cos3          = 958619196450722178  // cos 3*pi/16
	sin3          = 640528868967736374  // sin 3*pi/16
	sqrt2         = 1630477228166597777 // sqrt 2
	sqrt2_cos6    = 623956622067911264  // sqrt(2)*cos 6*pi/16
	sqrt2_sin6    = 1506364539328854985 // sqrt(2)*sin 6*pi/16
	sqrt2inv      = 815238614083298888  // 1/sqrt 2
	sqrt2inv_cos6 = 311978311033955632  // (1/sqrt 2)*cos 6*pi/16
	sqrt2inv_sin6 = 753182269664427492  // (1/sqrt 2)*sin 6*pi/16
)

func c(x uint64, bits int) int32 {
	return int32((x + (1 << (59 - bits))) >> (60 - bits))
}

// fdct is the forward DCT. Inputs are samples in [0,255]; outputs are
// 8 times the T.81 DCT coefficients (A.3.3), as in image/jpeg.
func fdct(b *block) {
	for i := range 8 {
		x0 := b[0*8+i]
		x1 := b[1*8+i]
		x2 := b[2*8+i]
		x3 := b[3*8+i]
		x4 := b[4*8+i]
		x5 := b[5*8+i]
		x6 := b[6*8+i]
		x7 := b[7*8+i]
		x0, x7 = x0+x7, x0-x7
		x1, x6 = x1+x6, x1-x6
		x2, x5 = x2+x5, x2-x5
		x3, x4 = x3+x4, x3-x4
		x4, x7 = dctBox(x4, x7, c(cos3, 18), c(sin3, 18))
		x5, x6 = dctBox(x5, x6, c(cos1, 18), c(sin1, 18))
		x0, x3 = x0+x3, x0-x3
		x1, x2 = x1+x2, x1-x2
		x2, x3 = dctBox(x2, x3, c(sqrt2_cos6, 18), c(sqrt2_sin6, 18))
		x0, x1 = x0+x1, x0-x1
		b[0*8+i] = (x0 - 128*8) << 18
		b[4*8+i] = x1 << 18
		b[2*8+i] = x2
		b[6*8+i] = x3
		x4, x6 = x4+x6, x4-x6
		x7, x5 = x7+x5, x7-x5
		x5 = (x5 >> 12) * c(sqrt2, 12)
		x6 = (x6 >> 12) * c(sqrt2, 12)
		x7, x4 = x7+x4, x7-x4
		b[1*8+i] = x7
		b[3*8+i] = x5
		b[5*8+i] = x6
		b[7*8+i] = x4
	}
	for i := range 8 {
		x := b[8*i : 8*i+8 : 8*i+8]
		x0 := x[0]
		x1 := x[1]
		x2 := x[2]
		x3 := x[3]
		x4 := x[4]
		x5 := x[5]
		x6 := x[6]
		x7 := x[7]
		x0, x7 = x0+x7, x0-x7
		x1, x6 = x1+x6, x1-x6
		x2, x5 = x2+x5, x2-x5
		x3, x4 = x3+x4, x3-x4
		x4, x7 = dctBox(x4>>14, x7>>14, c(cos3, 14), c(sin3, 14))
		x5, x6 = dctBox(x5>>14, x6>>14, c(cos1, 14), c(sin1, 14))
		x0, x3 = x0+x3, x0-x3
		x1, x2 = x1+x2, x1-x2
		x2, x3 = dctBox(x2>>14, x3>>14, c(sqrt2_cos6, 14), c(sqrt2_sin6, 14))
		x0, x1 = x0+x1, x0-x1
		x4, x6 = x4+x6, x4-x6
		x7, x5 = x7+x5, x7-x5
		x5 = (x5 >> 14) * c(sqrt2, 14)
		x6 = (x6 >> 14) * c(sqrt2, 14)
		x7, x4 = x7+x4, x7-x4
		x[0] = (x0 + 1<<17) >> 18
		x[1] = (x7 + 1<<17) >> 18
		x[2] = (x2 + 1<<17) >> 18
		x[3] = (x5 + 1<<17) >> 18
		x[4] = (x1 + 1<<17) >> 18
		x[5] = (x6 + 1<<17) >> 18
		x[6] = (x3 + 1<<17) >> 18
		x[7] = (x4 + 1<<17) >> 18
	}
}

// idct is the inverse DCT of dequantised coefficients b (natural order);
// the result is in sample units before the +128 level shift.
func idct(b *block) {
	for i := range 8 {
		x := b[8*i : 8*i+8 : 8*i+8]
		x0 := x[0]
		x7 := x[1]
		x2 := x[2]
		x5 := x[3]
		x1 := x[4]
		x6 := x[5]
		x3 := x[6]
		x4 := x[7]
		if x7|x2|x5|x1|x6|x3|x4 == 0 {
			// Every butterfly below then passes x0<<17 through unchanged
			// (the zero terms contribute exactly 0), so this shortcut is
			// bit-exact with the full row transform.
			v := x0 << 17
			x[0], x[1], x[2], x[3], x[4], x[5], x[6], x[7] = v, v, v, v, v, v, v, v
			continue
		}
		x0 <<= 17
		x1 <<= 17
		x0, x1 = x0+x1, x0-x1
		x2, x3 = dctBox(x2, x3, c(sqrt2inv_cos6, 18), -c(sqrt2inv_sin6, 18))
		x1, x2 = x1+x2, x1-x2
		x0, x3 = x0+x3, x0-x3
		x4 <<= 7
		x7 <<= 7
		x7, x4 = x7+x4, x7-x4
		x6 = x6 * c(sqrt2inv, 8)
		x5 = x5 * c(sqrt2inv, 8)
		x7, x5 = x7+x5, x7-x5
		x4, x6 = x4+x6, x4-x6
		x4, x7 = dctBox(x4>>2, x7>>2, c(cos3, 12), -c(sin3, 12))
		x5, x6 = dctBox(x5>>2, x6>>2, c(cos1, 12), -c(sin1, 12))
		x0, x7 = x0+x7, x0-x7
		x1, x6 = x1+x6, x1-x6
		x2, x5 = x2+x5, x2-x5
		x3, x4 = x3+x4, x3-x4
		x[0] = x0
		x[1] = x1
		x[2] = x2
		x[3] = x3
		x[4] = x4
		x[5] = x5
		x[6] = x6
		x[7] = x7
	}
	for i := range 8 {
		x0 := b[0*8+i]
		x7 := b[1*8+i]
		x2 := b[2*8+i]
		x5 := b[3*8+i]
		x1 := b[4*8+i]
		x6 := b[5*8+i]
		x3 := b[6*8+i]
		x4 := b[7*8+i]
		x0 += 1 << 19
		x0, x1 = (x0+x1)>>2, (x0-x1)>>2
		x2, x3 = dctBox(x2>>13, x3>>13, c(sqrt2inv_cos6, 12), -c(sqrt2inv_sin6, 12))
		x1, x2 = x1+x2, x1-x2
		x0, x3 = x0+x3, x0-x3
		x7, x4 = x7+x4, x7-x4
		x5 = (x5 >> 13) * c(sqrt2inv, 14)
		x6 = (x6 >> 13) * c(sqrt2inv, 14)
		x7, x5 = x7+x5, x7-x5
		x4, x6 = x4+x6, x4-x6
		x4, x7 = dctBox(x4>>14, x7>>14, c(cos3, 12), -c(sin3, 12))
		x5, x6 = dctBox(x5>>14, x6>>14, c(cos1, 12), -c(sin1, 12))
		x0, x7 = x0+x7, x0-x7
		x1, x6 = x1+x6, x1-x6
		x2, x5 = x2+x5, x2-x5
		x3, x4 = x3+x4, x3-x4
		b[0*8+i] = x0 >> 18
		b[1*8+i] = x1 >> 18
		b[2*8+i] = x2 >> 18
		b[3*8+i] = x3 >> 18
		b[4*8+i] = x4 >> 18
		b[5*8+i] = x5 >> 18
		b[6*8+i] = x6 >> 18
		b[7*8+i] = x7 >> 18
	}
}

// clamp8 level-shifts an IDCT output and clamps it to a byte.
func clamp8(v int32) uint8 {
	v += 128
	if uint32(v) > 255 {
		return uint8(^(v >> 31))
	}
	return uint8(v)
}

// idctDC returns the sample value of a block whose only non-zero
// coefficient is DC (already dequantised). It equals what idct produces
// for such a block: (d<<17 + 1<<19) >> 20.
func idctDC(d int32) uint8 { return clamp8((d + 4) >> 3) }

// idct8 dequantises blk (natural order) with q, inverse transforms it and
// writes the 8x8 samples to dst with the given stride. k is one past the
// last coded zig-zag index (1: DC only).
func idct8(blk *[64]int16, q *[64]int32, k int, dst []byte, stride int) {
	if k <= 1 {
		v := idctDC(int32(blk[0]) * q[0])
		for y := 0; y < 8; y++ {
			row := dst[y*stride : y*stride+8 : y*stride+8]
			row[0], row[1], row[2], row[3], row[4], row[5], row[6], row[7] = v, v, v, v, v, v, v, v
		}
		return
	}
	var b block
	for i := range b {
		b[i] = int32(blk[i]) * q[i]
	}
	idct(&b)
	for y := 0; y < 8; y++ {
		row := dst[y*stride : y*stride+8 : y*stride+8]
		s := b[y*8 : y*8+8 : y*8+8]
		row[0] = clamp8(s[0])
		row[1] = clamp8(s[1])
		row[2] = clamp8(s[2])
		row[3] = clamp8(s[3])
		row[4] = clamp8(s[4])
		row[5] = clamp8(s[5])
		row[6] = clamp8(s[6])
		row[7] = clamp8(s[7])
	}
}

// Reduced outputs for DCT-domain scaling. A truncated low-frequency
// inverse transform over-sharpens and aliases (measured on a camera JPEG,
// its error against a box filter of the full decode was ~50x libjpeg's),
// so the 1/2 and 1/4 paths run the fast full transform and box-average its
// samples. The result equals a box-filtered full decode; the savings come
// from the smaller planes, colour conversion and output, and from DC-only
// blocks, which skip the transform.

// idctFull transforms a block into s (level-shifted, clamped samples).
func idctFull(blk *[64]int16, q *[64]int32, s *[64]uint8) {
	var b block
	for i := range b {
		b[i] = int32(blk[i]) * q[i]
	}
	idct(&b)
	for i := range s {
		s[i] = clamp8(b[i])
	}
}

// idct4 writes a 4x4 (half-scale) block.
func idct4(blk *[64]int16, q *[64]int32, k int, dst []byte, stride int) {
	if k <= 1 {
		v := idctDC(int32(blk[0]) * q[0])
		for y := 0; y < 4; y++ {
			row := dst[y*stride : y*stride+4 : y*stride+4]
			row[0], row[1], row[2], row[3] = v, v, v, v
		}
		return
	}
	var s [64]uint8
	idctFull(blk, q, &s)
	for y := 0; y < 4; y++ {
		row := dst[y*stride : y*stride+4 : y*stride+4]
		a := s[16*y : 16*y+8 : 16*y+8]
		b := s[16*y+8 : 16*y+16 : 16*y+16]
		for x := 0; x < 4; x++ {
			row[x] = uint8((uint32(a[2*x]) + uint32(a[2*x+1]) + uint32(b[2*x]) + uint32(b[2*x+1]) + 2) >> 2)
		}
	}
}

// idct2 writes a 2x2 (quarter-scale) block.
func idct2(blk *[64]int16, q *[64]int32, k int, dst []byte, stride int) {
	if k <= 1 {
		v := idctDC(int32(blk[0]) * q[0])
		dst[0], dst[1], dst[stride], dst[stride+1] = v, v, v, v
		return
	}
	var s [64]uint8
	idctFull(blk, q, &s)
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			sum := uint32(8)
			for j := 0; j < 4; j++ {
				o := (4*y+j)*8 + 4*x
				r := s[o : o+4 : o+4]
				sum += uint32(r[0]) + uint32(r[1]) + uint32(r[2]) + uint32(r[3])
			}
			dst[y*stride+x] = uint8(sum >> 4)
		}
	}
}

// idct1 writes the single sample of a 1/8-scale block.
func idct1(blk *[64]int16, q *[64]int32, k int, dst []byte, stride int) {
	dst[0] = idctDC(int32(blk[0]) * q[0])
}
