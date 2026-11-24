package raw

import (
	"errors"
	"math/rand"
	"testing"
)

// ljpegEncoder writes lossless JPEG streams for round-trip tests. It
// follows T.81 directly: ljpegCanonical Huffman codes from code lengths (Annex
// C), prediction per Annex H, byte stuffing per F.1.2.3.
type ljpegEncoder struct {
	prec, pred, pt int
	restartRows    int
	lens           [][17]int // per component: code length of each SSSS
}

type ljpegCode struct {
	code uint32
	n    uint
}

// ljpegCanonical returns BITS, HUFFVAL and the code of every symbol.
func ljpegCanonical(lens [17]int) (counts [16]uint8, vals []uint8, codes [17]ljpegCode) {
	for l := 1; l <= 16; l++ {
		for s, sl := range lens {
			if sl == l {
				counts[l-1]++
				vals = append(vals, uint8(s))
			}
		}
	}
	code, k := uint32(0), 0
	for l := 1; l <= 16; l++ {
		for i := 0; i < int(counts[l-1]); i++ {
			codes[vals[k]] = ljpegCode{code, uint(l)}
			code++
			k++
		}
		code <<= 1
	}
	return
}

type ljpegBitWriter struct {
	out  []byte
	acc  uint64
	nacc uint
}

func (w *ljpegBitWriter) put(v uint32, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		w.acc = w.acc<<1 | uint64(v>>uint(i)&1)
		w.nacc++
		if w.nacc == 8 {
			b := byte(w.acc)
			w.out = append(w.out, b)
			if b == 0xFF {
				w.out = append(w.out, 0)
			}
			w.acc, w.nacc = 0, 0
		}
	}
}

func (w *ljpegBitWriter) flush() {
	for w.nacc != 0 {
		w.put(1, 1)
	}
}

func (e *ljpegEncoder) encode(pix []uint16, width, height, nc int) []byte {
	out := []byte{0xFF, 0xD8}
	seg := func(m byte, b []byte) {
		out = append(out, 0xFF, m, byte((len(b)+2)>>8), byte(len(b)+2))
		out = append(out, b...)
	}
	sof := []byte{byte(e.prec), byte(height >> 8), byte(height), byte(width >> 8), byte(width), byte(nc)}
	for c := 0; c < nc; c++ {
		sof = append(sof, byte(c+1), 0x11, 0)
	}
	seg(0xC3, sof)
	codes := make([][17]ljpegCode, nc)
	for c := 0; c < nc; c++ {
		counts, vals, cd := ljpegCanonical(e.lens[c])
		codes[c] = cd
		seg(0xC4, append(append([]byte{byte(c)}, counts[:]...), vals...))
	}
	if e.restartRows > 0 {
		ri := e.restartRows * width
		seg(0xDD, []byte{byte(ri >> 8), byte(ri)})
	}
	sos := []byte{byte(nc)}
	for c := 0; c < nc; c++ {
		sos = append(sos, byte(c+1), byte(c<<4))
	}
	sos = append(sos, byte(e.pred), 0, byte(e.pt))
	seg(0xDA, sos)
	bw := &ljpegBitWriter{}
	w := width * nc
	rst := 0
	first := true
	for y := 0; y < height; y++ {
		if e.restartRows > 0 && y > 0 && y%e.restartRows == 0 {
			bw.flush()
			bw.out = append(bw.out, 0xFF, 0xD0+byte(rst&7))
			rst++
			first = true
		}
		for i := 0; i < w; i++ {
			c := i % nc
			x := int32(pix[y*w+i] >> e.pt)
			var p int32
			switch {
			case first && i < nc:
				p = 1 << (e.prec - e.pt - 1)
			case first:
				p = int32(pix[y*w+i-nc] >> e.pt)
			case i < nc:
				p = int32(pix[(y-1)*w+i] >> e.pt)
			default:
				p = ljpegPredict(e.pred, int32(pix[y*w+i-nc]>>e.pt), int32(pix[(y-1)*w+i]>>e.pt), int32(pix[(y-1)*w+i-nc]>>e.pt))
			}
			d := int32(int16(uint16(x - p))) // difference modulo 2^16
			ssss := ljpegSSSS(d)
			hc := codes[c][min(ssss, 16)]
			bw.put(hc.code, hc.n)
			if ssss > 0 && ssss < 16 {
				v := d
				if d < 0 {
					v = d + (1 << ssss) - 1
				}
				bw.put(uint32(v), ssss)
			}
		}
		first = false
	}
	bw.flush()
	out = append(out, bw.out...)
	return append(out, 0xFF, 0xD9)
}

// ljpegSSSS is SSSS for a difference: the bit length of |d|, 16 for -32768.
func ljpegSSSS(d int32) uint {
	if d < 0 {
		d = -d
	}
	n := uint(0)
	for d > 0 {
		n++
		d >>= 1
	}
	return n
}

// Code lengths for SSSS 0..16: a skewed table with codes up to 16 bits to
// exercise the slow path, and a flat one.
var (
	ljpegSkewLens = [17]int{2, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 16}
	ljpegFlatLens = [17]int{5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 6}
)

func ljpegTestImage(rng *rand.Rand, n, prec int, smooth bool) []uint16 {
	pix := make([]uint16, n)
	maxv := 1<<prec - 1
	v := maxv / 2
	for i := range pix {
		if smooth {
			v += rng.Intn(65) - 32
			v = max(0, min(maxv, v))
		} else {
			v = rng.Intn(maxv + 1)
		}
		pix[i] = uint16(v)
	}
	return pix
}

func TestLJPEGRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for pred := 1; pred <= 7; pred++ {
		for _, nc := range []int{1, 2, 3, 4} {
			for _, prec := range []int{8, 12, 14, 16} {
				for _, smooth := range []bool{true, false} {
					w, h := 37, 11
					pix := ljpegTestImage(rng, w*h*nc, prec, smooth)
					lens := make([][17]int, nc)
					for c := range lens {
						lens[c] = ljpegSkewLens
						if c%2 == 1 {
							lens[c] = ljpegFlatLens
						}
					}
					e := &ljpegEncoder{prec: prec, pred: pred, lens: lens}
					if pred == 3 && nc == 2 {
						e.restartRows = 3
					}
					data := e.encode(pix, w, h, nc)
					j, got, err := DecodeLJPEG(data)
					if err != nil {
						t.Fatalf("pred %d nc %d prec %d: %v", pred, nc, prec, err)
					}
					if j.Width != w || j.Height != h || j.Components != nc || j.Predictor != pred {
						t.Fatalf("header %+v", j)
					}
					for i := range pix {
						if got[i] != pix[i] {
							t.Fatalf("pred %d nc %d prec %d smooth %v: sample %d = %d, want %d", pred, nc, prec, smooth, i, got[i], pix[i])
						}
					}
				}
			}
		}
	}
}

func TestLJPEGPointTransform(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	w, h := 20, 6
	pix := ljpegTestImage(rng, w*h, 12, true)
	for i := range pix {
		pix[i] &^= 3
	}
	e := &ljpegEncoder{prec: 12, pred: 4, pt: 2, lens: [][17]int{ljpegSkewLens}}
	_, got, err := DecodeLJPEG(e.encode(pix, w, h, 1))
	if err != nil {
		t.Fatal(err)
	}
	for i := range pix {
		if got[i] != pix[i] {
			t.Fatalf("sample %d = %d, want %d", i, got[i], pix[i])
		}
	}
}

func TestLJPEGErrors(t *testing.T) {
	if _, err := ParseLJPEG([]byte{1, 2, 3}); !errors.Is(err, ErrLJPEG) {
		t.Errorf("garbage: %v", err)
	}
	// Baseline JPEG SOF0 is not lossless.
	b := []byte{0xFF, 0xD8, 0xFF, 0xC0, 0, 8, 8, 0, 1, 0, 1, 1}
	if _, err := ParseLJPEG(b); !errors.Is(err, ErrUnsupported) {
		t.Errorf("SOF0: %v", err)
	}
	// Truncated entropy data decodes (to garbage) without panicking.
	rng := rand.New(rand.NewSource(3))
	pix := ljpegTestImage(rng, 64*8, 14, false)
	data := (&ljpegEncoder{prec: 14, pred: 1, lens: [][17]int{ljpegSkewLens}}).encode(pix, 64, 8, 1)
	if _, _, err := DecodeLJPEG(data[:len(data)/2]); err != nil {
		t.Errorf("truncated: %v", err)
	}
}

func BenchmarkLJPEG(b *testing.B) {
	rng := rand.New(rand.NewSource(4))
	w, h := 1024, 256
	pix := ljpegTestImage(rng, w*h*2, 14, true)
	data := (&ljpegEncoder{prec: 14, pred: 1, lens: [][17]int{ljpegFlatLens, ljpegFlatLens}}).encode(pix, w, h, 2)
	j, err := ParseLJPEG(data)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(pix) * 2))
	for b.Loop() {
		if err := j.DecodeRows(func(int, []uint16) {}); err != nil {
			b.Fatal(err)
		}
	}
}
