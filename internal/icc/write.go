package icc

import (
	"crypto/md5"
	"encoding/binary"
	"math"
	"sync"
	"unicode/utf16"
)

// SRGBProfile returns a compact ICC v4.3 display profile for sRGB (about
// 550 bytes) to embed in output files, so colour-managed viewers show the
// pixels as intended. The callers must not modify the slice.
//
// Version 4 is used because its parametricCurveType stores the exact sRGB
// curve in 32 bytes; a version 2 profile needs a sampled curv table that
// is either large or inexact near black. Every current browser, OS colour
// engine and littlecms read v4; old v2-only readers fall back to treating
// the image as sRGB, which is what it is.
func SRGBProfile() []byte {
	srgbOnce.Do(func() { srgbBytes = Build(SRGB, "sRGB (rawroom)") })
	return srgbBytes
}

// DisplayP3Profile returns a compact ICC v4.3 profile for Display P3 (DCI-P3
// primaries, D65, sRGB curve), as written by Apple devices.
func DisplayP3Profile() []byte {
	p3Once.Do(func() { p3Bytes = Build(DisplayP3, "Display P3 (rawroom)") })
	return p3Bytes
}

var (
	srgbOnce, p3Once   sync.Once
	srgbBytes, p3Bytes []byte
)

func putS15(b []byte, v float64) {
	binary.BigEndian.PutUint32(b, uint32(int32(math.Round(v*65536))))
}

func q15(v float64) int64 { return int64(math.Round(v * 65536)) }

// Build writes a v4.3 matrix/TRC display profile for space s with the
// sRGB transfer curve (the curve used by sRGB and Display P3). Colorants
// are the space's RGB → XYZ matrix adapted to the D50 PCS with Bradford,
// and the chad tag records that adaptation as ICC.1:2022 requires. After
// rounding to s15Fixed16 the colorants are nudged so that each row sums
// exactly to the encoded D50 white, so RGB (1,1,1) maps to the PCS white
// without a residual tint.
func Build(s Space, name string) []byte {
	white := s.White()
	adapt := Bradford(white, pcsD50)
	m := adapt.Mul(RGBToXYZ(s))
	var cq [3][3]int64
	for i := 0; i < 3; i++ {
		var sum int64
		big := 0
		for j := 0; j < 3; j++ {
			cq[i][j] = q15(m[i][j])
			sum += cq[i][j]
			if math.Abs(m[i][j]) > math.Abs(m[i][big]) {
				big = j
			}
		}
		cq[i][big] += q15(pcsD50[i]) - sum
	}

	type tag struct {
		sig  string
		data []byte
	}
	xyzTag := func(v [3]int64) []byte {
		b := make([]byte, 20)
		copy(b, "XYZ ")
		for i := 0; i < 3; i++ {
			binary.BigEndian.PutUint32(b[8+4*i:], uint32(int32(v[i])))
		}
		return b
	}
	chad := make([]byte, 8+36)
	copy(chad, "sf32")
	for i := 0; i < 9; i++ {
		putS15(chad[8+4*i:], adapt[i/3][i%3])
	}
	para := make([]byte, 12+5*4)
	copy(para, "para")
	binary.BigEndian.PutUint16(para[8:], 3)
	for i, v := range srgbCurve.Params[:5] {
		putS15(para[12+4*i:], v)
	}
	col := func(j int) [3]int64 { return [3]int64{cq[0][j], cq[1][j], cq[2][j]} }
	tags := []tag{
		{"desc", mluc(name)},
		{"cprt", mluc("No copyright, use freely (CC0)")},
		{"wtpt", xyzTag([3]int64{q15(pcsD50[0]), q15(pcsD50[1]), q15(pcsD50[2])})},
		{"chad", chad},
		{"rXYZ", xyzTag(col(0))},
		{"gXYZ", xyzTag(col(1))},
		{"bXYZ", xyzTag(col(2))},
		{"rTRC", para},
		{"gTRC", nil}, // shares rTRC's data
		{"bTRC", nil},
	}
	off := 128 + 4 + 12*len(tags)
	out := make([]byte, off, 1024)
	binary.BigEndian.PutUint32(out[128:], uint32(len(tags)))
	var shared [2]uint32
	for i, t := range tags {
		if t.data != nil {
			start := len(out)
			out = append(out, t.data...)
			for len(out)%4 != 0 {
				out = append(out, 0)
			}
			shared = [2]uint32{uint32(start), uint32(len(t.data))}
		}
		e := out[132+12*i:]
		copy(e, t.sig)
		binary.BigEndian.PutUint32(e[4:], shared[0])
		binary.BigEndian.PutUint32(e[8:], shared[1])
	}
	h := out[:128]
	binary.BigEndian.PutUint32(h[0:], uint32(len(out)))
	binary.BigEndian.PutUint32(h[8:], 0x04300000)
	copy(h[12:], "mntr")
	copy(h[16:], "RGB ")
	copy(h[20:], "XYZ ")
	// Creation date: fixed, so the bytes (and the profile ID) are
	// reproducible.
	for i, v := range []uint16{2026, 11, 27, 0, 0, 0} {
		binary.BigEndian.PutUint16(h[24+2*i:], v)
	}
	copy(h[36:], "acsp")
	binary.BigEndian.PutUint32(h[64:], 0) // perceptual
	for i := 0; i < 3; i++ {
		binary.BigEndian.PutUint32(h[68+4*i:], uint32(int32(q15(pcsD50[i]))))
	}
	// Profile ID: MD5 of the profile with flags, intent and ID zeroed
	// (ICC.1:2022 7.2.18). Those fields are already zero here.
	sum := md5.Sum(out)
	copy(h[84:], sum[:])
	return out
}

// mluc encodes an English multiLocalizedUnicodeType.
func mluc(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 28+2*len(u))
	copy(b, "mluc")
	binary.BigEndian.PutUint32(b[8:], 1)
	binary.BigEndian.PutUint32(b[12:], 12)
	copy(b[16:], "enUS")
	binary.BigEndian.PutUint32(b[20:], uint32(2*len(u)))
	binary.BigEndian.PutUint32(b[24:], 28)
	for i, c := range u {
		binary.BigEndian.PutUint16(b[28+2*i:], c)
	}
	return b
}
