package raw

import (
	"encoding/binary"
	"math/rand"
	"testing"
)

// naiveBits is a straightforward MSB-first bit reader returning zeros past
// the end, the reference for crxBits.
type naiveBits struct {
	buf []byte
	pos int // in bits
}

func (b *naiveBits) bit() uint32 {
	i := b.pos >> 3
	b.pos++
	if i >= len(b.buf) {
		return 0
	}
	return uint32(b.buf[i]>>(7-uint(b.pos-1)&7)) & 1
}

func (b *naiveBits) get(k uint32) uint32 {
	var v uint32
	for i := uint32(0); i < k; i++ {
		v = v<<1 | b.bit()
	}
	return v
}

func (b *naiveBits) zeros() uint32 {
	var n uint32
	for b.bit() == 0 {
		n++
	}
	return n
}

// oneAhead reports whether a one bit remains in the data.
func (b *naiveBits) oneAhead() bool {
	for p := b.pos; p < 8*len(b.buf); p++ {
		if b.buf[p>>3]>>(7-uint(p)&7)&1 != 0 {
			return true
		}
	}
	return false
}

func TestCrxBitsMatchesNaive(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for trial := 0; trial < 200; trial++ {
		data := make([]byte, 1+rng.Intn(300))
		for i := range data {
			// Sparse bytes give long zero runs.
			if rng.Intn(3) == 0 {
				data[i] = byte(rng.Intn(256))
			}
		}
		var fast crxBits
		fast.init(data)
		ref := naiveBits{buf: data}
		for op := 0; ref.pos < 8*len(data)-64; op++ {
			r := rng.Intn(3)
			if r != 0 && !ref.oneAhead() {
				break
			}
			switch r {
			case 0:
				k := uint32(rng.Intn(33))
				if a, b := fast.get(k), ref.get(k); a != b {
					t.Fatalf("trial %d op %d get(%d) = %d, want %d", trial, op, k, a, b)
				}
			case 1:
				if a, b := fast.zeros(), ref.zeros(); a != b {
					t.Fatalf("trial %d op %d zeros = %d, want %d", trial, op, a, b)
				}
			case 2:
				k := int32(rng.Intn(16))
				want := ref.zeros()
				if want >= 41 {
					want = ref.get(21)
				} else if k != 0 {
					want = ref.get(uint32(k)) | want<<uint32(k)
				}
				if got := fast.golomb(k, 41, 21); got != want {
					t.Fatalf("trial %d op %d golomb(%d) = %d, want %d", trial, op, k, got, want)
				}
			}
		}
	}
}

func TestCrxBitsPastEnd(t *testing.T) {
	var b crxBits
	b.init([]byte{0xA5})
	if v := b.get(8); v != 0xA5 {
		t.Fatalf("got %x", v)
	}
	if v := b.get(32); v != 0 {
		t.Fatalf("past end: got %x, want 0", v)
	}
	// zeros on an exhausted stream must terminate.
	b.zeros()
}

func TestCrxSmallHelpers(t *testing.T) {
	for c, want := range []int32{0, -1, 1, -2, 2, -3} {
		if got := crxSigned(uint32(c)); got != want {
			t.Errorf("crxSigned(%d) = %d, want %d", c, got, want)
		}
	}
	// K grows for large codes, shrinks for small ones, and is clamped.
	if k := crxPredictK(2, 40, 15); k != 4 {
		t.Errorf("predictK(2, 40) = %d", k)
	}
	if k := crxPredictK(3, 1, 15); k != 2 {
		t.Errorf("predictK(3, 1) = %d", k)
	}
	if k := crxPredictK(15, 1<<20, 15); k != 15 {
		t.Errorf("predictK clamp = %d", k)
	}
	if v := crxQStepValue(4 * 6); v != uint32(crxQStepTbl[0]>>2) {
		t.Errorf("qstep(24) = %d", v)
	}
	if v := crxQStepValue(7*6 + 1); v != uint32(crxQStepTbl[1]<<1) {
		t.Errorf("qstep(43) = %d", v)
	}
}

// TestCrxHoriz checks the horizontal 5/3 lifting step on a lone tile
// against a direct evaluation of the LeGall 5/3 synthesis equations.
func TestCrxHoriz(t *testing.T) {
	lo := []int32{10, 20, 30, 40}
	hi := []int32{1, -2, 3, 4}
	dst := make([]int32, 8)
	crxHoriz(dst, lo, hi, 8, 0, false)
	// even samples: x[2i] = lo[i] - floor((hi[i-1] + hi[i] + 2) / 4),
	// mirrored at the left edge; odd: x[2i+1] = hi[i] + floor((x[2i] + x[2i+2]) / 2).
	x0 := lo[0] - (hi[0]+1)>>1
	x2 := lo[1] - (hi[0]+hi[1]+2)>>2
	x4 := lo[2] - (hi[1]+hi[2]+2)>>2
	x6 := lo[3] - (hi[2]+hi[3]+2)>>2
	want := []int32{x0, hi[0] + (x0+x2)>>1, x2, hi[1] + (x2+x4)>>1, x4, hi[2] + (x4+x6)>>1, x6, hi[3] + x6}
	for i := range want {
		if dst[i] != want[i] {
			t.Fatalf("dst = %v, want %v", dst, want)
		}
	}
}

// cmp1Payload builds a CMP1 payload (after the box header).
func cmp1Payload(w, h, tw, th, bitsPerSample, planes, cfa, levels int) []byte {
	p := make([]byte, 0x30+4)
	be := binary.BigEndian
	be.PutUint16(p[0:], 0xff00)
	be.PutUint16(p[2:], 0x30)
	be.PutUint16(p[4:], 0x100)
	be.PutUint32(p[8:], uint32(w))
	be.PutUint32(p[12:], uint32(h))
	be.PutUint32(p[16:], uint32(tw))
	be.PutUint32(p[20:], uint32(th))
	p[24] = byte(bitsPerSample)
	p[25] = byte(planes<<4 | cfa)
	p[26] = byte(levels)
	be.PutUint32(p[28:], 0x70)
	return p
}

func TestParseCrxHeader(t *testing.T) {
	h, err := parseCrxHeader(cmp1Payload(5568, 3708, 5568, 3708, 14, 4, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if h.fWidth != 5568 || h.fHeight != 3708 || h.nBits != 14 || h.nPlanes != 4 || h.mdatHdrSize != 0x70 || h.medianBits != 14 {
		t.Errorf("header %+v", h)
	}
	bad := [][]byte{
		cmp1Payload(5568, 3708, 5568, 3708, 16, 4, 0, 0), // too many bits
		cmp1Payload(5567, 3708, 5567, 3708, 14, 4, 0, 0), // odd width
		cmp1Payload(5568, 3708, 6000, 3708, 14, 4, 0, 0), // tile wider than image
		cmp1Payload(5568, 3708, 5568, 3708, 14, 4, 4, 0), // bad CFA layout
		cmp1Payload(5568, 3708, 5568, 3708, 14, 4, 0, 4), // too many levels
		make([]byte, 16), // truncated
	}
	for i, p := range bad {
		if _, err := parseCrxHeader(p); err == nil {
			t.Errorf("case %d: expected an error", i)
		}
	}
}

// TestCrxDecodeRejectsGarbage makes sure corrupt headers produce errors,
// not panics.
func TestCrxDecodeRejectsGarbage(t *testing.T) {
	h, err := parseCrxHeader(cmp1Payload(64, 64, 64, 64, 14, 4, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(2))
	for i := 0; i < 50; i++ {
		data := make([]byte, 0x70+rng.Intn(4096))
		rng.Read(data)
		out := make([]uint16, 64*64)
		_ = crxDecode(h, data, out) // must not panic
	}
	// A valid header block over random entropy-coded data decodes (to
	// noise) or errors, without crashing.
	data := make([]byte, 0x70+4096)
	rng.Read(data)
	hdr := data[:0x70]
	clear(hdr)
	be := binary.BigEndian
	be.PutUint16(hdr[0:], 0xFF01)
	be.PutUint16(hdr[2:], 8)
	be.PutUint32(hdr[4:], 4096)
	p := hdr[12:]
	for plane := 0; plane < 4; plane++ {
		be.PutUint16(p[0:], 0xFF02)
		be.PutUint16(p[2:], 8)
		be.PutUint32(p[4:], 1024)
		p[8] = byte(plane<<4 | 8)
		p = p[12:]
		be.PutUint16(p[0:], 0xFF03)
		be.PutUint16(p[2:], 8)
		be.PutUint32(p[4:], 1024)
		be.PutUint32(p[8:], 0x8000000)
		p = p[12:]
	}
	out := make([]uint16, 64*64)
	_ = crxDecode(h, data, out)
}
