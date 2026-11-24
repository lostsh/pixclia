package raw

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"testing"
)

func TestSonyCurve(t *testing.T) {
	c := sonyCurve([]uint32{8000, 10400, 12900, 14100})
	// Knots at 2000, 2600, 3225, 3525, 4095 with slopes 1, 2, 4, 8, 16.
	for _, tc := range []struct{ i, v int }{
		{0, 0}, {2000, 2000}, {2001, 2002}, {2600, 3200}, {3225, 5700}, {3525, 8100}, {4095, 17220},
	} {
		if int(c[tc.i]) != tc.v {
			t.Errorf("curve[%d] = %d, want %d", tc.i, c[tc.i], tc.v)
		}
	}
}

// sonyPackBlock builds a 16-byte ARW2 block (LSB-first 128-bit word).
func sonyPackBlock(max, min, imax, imin int, deltas [14]int) []byte {
	var lo, hi uint64
	pos := uint(0)
	put := func(v uint64, n uint) {
		for i := uint(0); i < n; i++ {
			bit := v >> i & 1
			if pos < 64 {
				lo |= bit << pos
			} else {
				hi |= bit << (pos - 64)
			}
			pos++
		}
	}
	put(uint64(max), 11)
	put(uint64(min), 11)
	put(uint64(imax), 4)
	put(uint64(imin), 4)
	for _, d := range deltas {
		put(uint64(d), 7)
	}
	b := make([]byte, 16)
	binary.LittleEndian.PutUint64(b, lo)
	binary.LittleEndian.PutUint64(b[8:], hi)
	return b
}

func TestSonyARW2Row(t *testing.T) {
	var deltas [14]int
	for i := range deltas {
		deltas[i] = i * 9 // < 128
	}
	// max-min = 900: the smallest sh with 900 < 0x80<<sh is 3.
	even := sonyPackBlock(1000, 100, 3, 7, deltas)
	odd := sonyPackBlock(50, 40, 0, 15, deltas) // sh 0
	src := append(append([]byte{}, even...), odd...)
	var ident [4096]uint16
	for i := range ident {
		ident[i] = uint16(i)
	}
	dst := make([]uint16, 32)
	sonyARW2Row(src, dst, &ident)

	k := 0
	for i := 0; i < 16; i++ {
		var want int
		switch i {
		case 3:
			want = 1000
		case 7:
			want = 100
		default:
			want = deltas[k]<<3 + 100
			k++
		}
		if want > 0x7ff {
			want = 0x7ff
		}
		if int(dst[2*i]) != 2*want {
			t.Errorf("even photosite %d = %d, want %d", i, dst[2*i], 2*want)
		}
	}
	k = 0
	for i := 0; i < 16; i++ {
		var want int
		switch i {
		case 0:
			want = 50
		case 15:
			want = 40
		default:
			want = deltas[k] + 40
			k++
		}
		if int(dst[2*i+1]) != 2*want {
			t.Errorf("odd photosite %d = %d, want %d", i, dst[2*i+1], 2*want)
		}
	}
}

// sonyLJPEGWriter is a tiny lossless JPEG encoder for tests: one Huffman
// table in which every SSSS category 0..16 has a 5-bit code.
type sonyLJPEGWriter struct {
	out   bytes.Buffer
	acc   uint64
	nbits uint
}

func (w *sonyLJPEGWriter) bits(v uint32, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		w.acc = w.acc<<1 | uint64(v>>uint(i)&1)
		w.nbits++
		if w.nbits == 8 {
			b := byte(w.acc)
			w.out.WriteByte(b)
			if b == 0xFF {
				w.out.WriteByte(0)
			}
			w.acc, w.nbits = 0, 0
		}
	}
}

func (w *sonyLJPEGWriter) diff(d int) {
	if d == 32768 || d == -32768 {
		w.bits(16, 5)
		return
	}
	a, s := d, uint(0)
	if a < 0 {
		a = -a
	}
	for a>>s != 0 {
		s++
	}
	w.bits(uint32(s), 5) // code of category s is s itself (5 bits)
	if s > 0 {
		v := d
		if d < 0 {
			v = d + (1 << s) - 1
		}
		w.bits(uint32(v), s)
	}
}

func sonyEncodeLJPEG(w, h, comps, bitsPP int, data []uint16) []byte {
	var e sonyLJPEGWriter
	seg := func(marker byte, body []byte) {
		e.out.Write([]byte{0xFF, marker, byte((len(body) + 2) >> 8), byte(len(body) + 2)})
		e.out.Write(body)
	}
	e.out.Write([]byte{0xFF, 0xD8})
	sof := []byte{byte(bitsPP), byte(h >> 8), byte(h), byte(w >> 8), byte(w), byte(comps)}
	for c := 0; c < comps; c++ {
		sof = append(sof, byte(c+1), 0x11, 0)
	}
	seg(0xC3, sof)
	dht := []byte{0x00}
	var counts [16]byte
	counts[4] = 17
	dht = append(dht, counts[:]...)
	for s := 0; s <= 16; s++ {
		dht = append(dht, byte(s))
	}
	seg(0xC4, dht)
	sos := []byte{byte(comps)}
	for c := 0; c < comps; c++ {
		sos = append(sos, byte(c+1), 0x00)
	}
	sos = append(sos, 1, 0, 0) // predictor 1
	seg(0xDA, sos)
	stride := w * comps
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			for c := 0; c < comps; c++ {
				i := y*stride + x*comps + c
				var p int
				switch {
				case y == 0 && x == 0:
					p = 1 << (bitsPP - 1)
				case x == 0:
					p = int(data[i-stride])
				default:
					p = int(data[i-comps])
				}
				d := int(int16(uint16(int(data[i]) - p)))
				if d == -32768 {
					d = 32768
				}
				e.diff(d)
			}
		}
	}
	for e.nbits != 0 {
		e.bits(1, 1)
	}
	e.out.Write([]byte{0xFF, 0xD9})
	return e.out.Bytes()
}

func TestSonyLJPEG(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const w, h, comps = 7, 5, 4
	want := make([]uint16, w*h*comps)
	for i := range want {
		want[i] = uint16(rng.Intn(1 << 14))
	}
	src := sonyEncodeLJPEG(w, h, comps, 14, want)
	fr, got, err := DecodeLJPEG(src)
	if err != nil {
		t.Fatal(err)
	}
	if fr.Width != w || fr.Height != h || fr.Components != comps || fr.Precision != 14 {
		t.Fatalf("frame %+v", fr)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sample %d = %d, want %d", i, got[i], want[i])
		}
	}
}

func TestSonyLJPEGTilePlacement(t *testing.T) {
	// A 4×4 tile is a 2×2 frame of 2×2 quads.
	frame := []uint16{
		1, 2, 5, 6, 3, 4, 7, 8,
		9, 10, 13, 14, 11, 12, 15, 16,
	}
	src := sonyEncodeLJPEG(2, 2, 4, 14, frame)
	im := &Image{W: 4, H: 4, Data: make([]uint16, 16)}
	if err := sonyLJPEGTile(src, im, 0, 0, 4, 4); err != nil {
		t.Fatal(err)
	}
	want := []uint16{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	for i := range want {
		if im.Data[i] != want[i] {
			t.Fatalf("Data = %v, want %v", im.Data, want)
		}
	}
}

// arwTinyTIFF builds a little-endian TIFF with IFD0 holding the given ASCII
// tags.
func arwTinyTIFF(magic uint16, tags map[uint16]string) []byte {
	le := binary.LittleEndian
	b := []byte{'I', 'I', 0, 0, 8, 0, 0, 0}
	le.PutUint16(b[2:], magic)
	n := len(tags)
	ifd := make([]byte, 2+12*n+4)
	le.PutUint16(ifd, uint16(n))
	extra := 8 + len(ifd)
	var data []byte
	i := 0
	for _, tag := range []uint16{TagMake, TagModel, 0xc612} {
		v, ok := tags[tag]
		if !ok {
			continue
		}
		e := ifd[2+12*i:]
		le.PutUint16(e, tag)
		le.PutUint16(e[2:], TASCII)
		le.PutUint32(e[4:], uint32(len(v)+1))
		le.PutUint32(e[8:], uint32(extra+len(data)))
		data = append(append(data, v...), 0, 0, 0, 0, 0)
		i++
	}
	return append(append(b, ifd...), data...)
}

func TestSniffARW(t *testing.T) {
	for _, tc := range []struct {
		tags map[uint16]string
		want bool
	}{
		{map[uint16]string{TagMake: "SONY", TagModel: "ILCE-7M3"}, true},
		{map[uint16]string{TagMake: "Canon", TagModel: "EOS R6"}, false},
		{map[uint16]string{TagMake: "SONY", TagModel: "ILCE-7M3", 0xc612: "x"}, false},
	} {
		f := arwTinyTIFF(42, tc.tags)
		head := f[:min(64, len(f))]
		if got := sniffARW(head, bytes.NewReader(f), int64(len(f))); got != tc.want {
			t.Errorf("sniffARW(%v) = %v, want %v", tc.tags, got, tc.want)
		}
	}
}
