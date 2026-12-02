package raw

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// panaMSBWord packs fields most significant bit first into a 128-bit
// little-endian word, as RawFormat 4 groups are read.
type panaMSBWord struct {
	hi, lo uint64
	n      uint
}

func (w *panaMSBWord) put(v uint64, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		pos := 127 - w.n // bit position from the least significant end
		bit := v >> uint(i) & 1
		if pos >= 64 {
			w.hi |= bit << (pos - 64)
		} else {
			w.lo |= bit << pos
		}
		w.n++
	}
}

func (w *panaMSBWord) bytes() []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint64(b, w.lo)
	binary.LittleEndian.PutUint64(b[8:], w.hi)
	return b
}

func TestPanaGroup14(t *testing.T) {
	var w panaMSBWord
	w.put(0x12, 8) // i0: literal 0x12, low nibble 3 -> 0x123
	w.put(0x3, 4)
	w.put(0x45, 8) // i1: literal -> 0x456
	w.put(0x6, 4)
	w.put(3, 2)    // i2: sh = 4
	w.put(0x10, 8) // 0x123-0x800 < 0: keep low 4 bits (3), + 0x100 -> 0x103
	w.put(0, 8)    // i3: zero code repeats 0x456
	w.put(0x50, 8) // i4: sh 4: low bits of 0x103 (3) + 0x500 -> 0x503
	w.put(0, 2)    // i5: sh = 0
	w.put(0x90, 8) // 0x456 - 0x80 + 0x90 -> 0x466
	for i := 6; i < 14; i++ {
		if i%3 == 2 {
			w.put(1, 2) // sh = 1
		}
		w.put(0, 8)
	}
	if w.n != 128 {
		t.Fatalf("test group has %d bits", w.n)
	}
	out := make([]uint16, 14)
	panaGroup14(w.bytes(), out)
	want := []uint16{0x123, 0x456, 0x103, 0x456, 0x503, 0x466, 0x503, 0x466, 0x503, 0x466, 0x503, 0x466, 0x503, 0x466}
	for i := range want {
		if out[i] != want[i] {
			t.Fatalf("group = %x, want %x", out, want)
		}
	}
}

func TestPanaGroup14LateLiteral(t *testing.T) {
	// A colour whose codes are all zero stays 0 until photosite 12/13,
	// which always read the 4-bit tail.
	var w panaMSBWord
	for i := 0; i < 14; i++ {
		if i%3 == 2 {
			w.put(0, 2)
		}
		w.put(0, 8)
		if i > 11 {
			w.put(uint64(i), 4)
		}
	}
	out := make([]uint16, 14)
	panaGroup14(w.bytes(), out)
	for i := 0; i < 12; i++ {
		if out[i] != 0 {
			t.Fatalf("photosite %d = %d, want 0", i, out[i])
		}
	}
	if out[12] != 12 || out[13] != 13 {
		t.Fatalf("tail = %d %d, want 12 13", out[12], out[13])
	}
}

func TestPanaUnpackLSB(t *testing.T) {
	for _, bits := range []uint{12, 14} {
		n := 128 / int(bits)
		vals := make([]uint16, n)
		var lo, hi uint64
		pos := uint(0)
		for i := range vals {
			vals[i] = uint16((uint64(i)*2654435761 + 7) & (1<<bits - 1))
			for b := uint(0); b < bits; b++ {
				bit := uint64(vals[i]) >> b & 1
				if pos < 64 {
					lo |= bit << pos
				} else {
					hi |= bit << (pos - 64)
				}
				pos++
			}
		}
		word := make([]byte, 16)
		binary.LittleEndian.PutUint64(word, lo)
		binary.LittleEndian.PutUint64(word[8:], hi)
		out := make([]uint16, n)
		panaUnpackLSB(word, bits, out, n)
		for i := range vals {
			if out[i] != vals[i] {
				t.Fatalf("%d-bit: got %v, want %v", bits, out, vals)
			}
		}
	}
}

func TestPanaReadBlocksRotation(t *testing.T) {
	file := make([]byte, 2*panaBlock-100) // second block truncated
	for i := range file {
		file[i] = byte(i * 7)
	}
	var seen int
	err := panaReadBlocks(bytes.NewReader(file), 0, 0, 2, func(k int, blk []byte) {
		seen++
		base := k * panaBlock
		at := func(i int) byte {
			if base+i < len(file) {
				return file[base+i]
			}
			return 0
		}
		if blk[0] != at(panaBlock-panaSplit) || blk[panaSplit] != at(0) || blk[panaBlock-1] != at(panaBlock-panaSplit-1) {
			t.Errorf("block %d not rotated by 0x2008", k)
		}
	})
	if err != nil || seen != 2 {
		t.Fatalf("err %v, %d blocks", err, seen)
	}
}

func TestRW2ExifInJPEG(t *testing.T) {
	j := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 4, 1, 2, 0xFF, 0xE1, 0, 10, 'E', 'x', 'i', 'f', 0, 0, 'I', 'I'}
	if got := rw2ExifInJPEG(j); got != 18 {
		t.Fatalf("Exif TIFF at %d, want 18", got)
	}
	if rw2ExifInJPEG([]byte{0xFF, 0xD8, 0xFF, 0xDA, 0, 2}) != 0 {
		t.Fatal("found Exif in a JPEG without APP1")
	}
}

func TestSniffRW2(t *testing.T) {
	rw2 := arwTinyTIFF(0x55, map[uint16]string{TagMake: "Panasonic"})
	if !sniffRW2(rw2[:16], bytes.NewReader(rw2), int64(len(rw2))) {
		t.Error("RW2 header not recognised")
	}
	tif := arwTinyTIFF(42, map[uint16]string{TagMake: "Panasonic"})
	if sniffRW2(tif[:16], bytes.NewReader(tif), int64(len(tif))) {
		t.Error("plain TIFF taken for RW2")
	}
}

func TestRW2Levels(t *testing.T) {
	im := &Image{}
	rw2CFA(4, im) // BGGR
	f := arwTinyTIFF(0x55, map[uint16]string{TagMake: "Panasonic"})
	tf, _ := ParseTIFF(bytes.NewReader(f), int64(len(f)), 0)
	d, _ := tf.IFD(tf.First)
	// Add numeric entries by hand: the entries' values are inline.
	add := func(tag uint16, v uint16) {
		buf := make([]byte, 2)
		binary.LittleEndian.PutUint16(buf, v)
		f = append(f, buf...)
		d.Entries[tag] = Entry{Tag: tag, Type: TShort, Count: 1, Offset: int64(len(f) - 2)}
	}
	add(tagPanaBlackRed, 128)
	add(tagPanaBlackRed+1, 129)
	add(tagPanaBlackRed+2, 130)
	add(tagPanaLinearityR, 4095)
	add(tagPanaWBRedLevel, 512)
	add(tagPanaWBRedLevel+1, 256)
	add(tagPanaWBRedLevel+2, 384)
	d.T.R, d.T.Size = bytes.NewReader(f), int64(len(f))
	rw2Levels(d, 4, im)
	// BGGR: B at (0,0), R at (1,1); +15 for RawFormat 4.
	if im.Black[0] != 145 || im.Black[1] != 144 || im.Black[3] != 143 {
		t.Errorf("black %v", im.Black[:4])
	}
	if im.White != 4079 {
		t.Errorf("white %v", im.White)
	}
	if im.WB != [3]float32{2, 1, 1.5} {
		t.Errorf("WB %v", im.WB)
	}
}
