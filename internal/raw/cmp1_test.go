package raw

import (
	"encoding/binary"
	"strings"
	"testing"
)

// CMP1 box payload layout (after the 8-byte box header), from Laurent
// Clévy's CR3 notes (https://github.com/lclevy/canon_cr3, "CMP1"), box
// offsets minus 8:
//
//	0  int16   -1 (0xFF00 for version 1, 0xFF10 seen with version 2)
//	2  uint16  0x30: size of the image header that follows
//	4  uint16  version: 0x100, 0x200 on newer bodies
//	6  2 bytes 0
//	8  uint32  image width          12 uint32 image height
//	16 uint32  tile width           20 uint32 tile height
//	24 uint8   bits per sample
//	25 uint8   planes (high nibble), CFA layout (low nibble)
//	26 uint8   encoding type (high nibble), wavelet levels (low nibble)
//	27 uint8   bit 7: several tile columns, bit 6: several tile rows
//	           (C-RAW only)
//	28 uint32  size of the header at the start of the mdat sample
//	32 uint8   bit 7: extended header present; 3 bytes 0
//	36 16 bytes  per plane "01 01 00 00"
//
// The real files have 52-byte payloads (box size 0x3c).
const cmp1Size = 0x34

// cmp1Payload builds a version 1 CMP1 payload. The mdat header size is the
// one the files use: per tile a 12-byte tile header, then per plane a
// 12-byte plane header and a 12-byte header per subband (1 subband for
// lossless, 1+3*levels for C-RAW), rounded up to 8 bytes (this matches
// 0x70, 0xd8, 0x220 and 0x438 seen in real files).
func cmp1Payload(w, h, tw, th, bitsPerSample, planes, cfa, levels int) []byte {
	return cmp1PayloadEnc(w, h, tw, th, bitsPerSample, planes, cfa, 0, levels)
}

func cmp1PayloadEnc(w, h, tw, th, bitsPerSample, planes, cfa, enc, levels int) []byte {
	be := binary.BigEndian
	p := make([]byte, cmp1Size)
	be.PutUint16(p[0:], 0xFF00)
	be.PutUint16(p[2:], 0x30)
	be.PutUint16(p[4:], 0x100)
	be.PutUint32(p[8:], uint32(w))
	be.PutUint32(p[12:], uint32(h))
	be.PutUint32(p[16:], uint32(tw))
	be.PutUint32(p[20:], uint32(th))
	p[24] = byte(bitsPerSample)
	p[25] = byte(planes<<4 | cfa&15)
	p[26] = byte(enc<<4 | levels&15)
	tilesX, tilesY := 1, 1
	if tw > 0 && th > 0 {
		tilesX, tilesY = (w+tw-1)/tw, (h+th-1)/th
	}
	// The tile flags are only set in wavelet (C-RAW) headers.
	if levels > 0 && tilesX > 1 {
		p[27] |= 0x80
	}
	if levels > 0 && tilesY > 1 {
		p[27] |= 0x40
	}
	sub := 1
	if levels > 0 {
		sub = 1 + 3*levels
	}
	hdr := tilesX * tilesY * (12 + planes*(12+12*sub))
	be.PutUint32(p[28:], uint32((hdr+7)&^7))
	for i := 0; i < 4; i++ {
		copy(p[36+4*i:], []byte{1, 1, 0, 0})
	}
	return p
}

// realCMP1 are CMP1 payloads copied from the CC0 samples of
// scripts/fetch-samples.sh (they are 52-byte format headers, no image
// content): small and full-size tracks, RAW and C-RAW, version 1 and 2.
var realCMP1 = []struct {
	name                   string
	hex                    string
	w, h, bits, cfa, level int
}{
	{"90D small RAW", "ff00003001000000000006580000043800000658000004380e410000000000700000000001010000010100000101000001010000", 1624, 1080, 14, 1, 0},
	{"90D RAW", "ff0000300100000000001bd80000127c00000dec0000127c0e400000000000d80000000001010000010100000101000001010000", 7128, 4732, 14, 0, 0},
	{"90D small C-RAW", "ff00003001000000000006580000043800000658000004380e410300000002200000000001010000010100000101000001010000", 1624, 1080, 14, 1, 3},
	{"90D C-RAW", "ff0000300100000000001bd80000127c00000dec0000127c0e400380000004380000000001010000010100000101000001010000", 7128, 4732, 14, 0, 3},
	{"R6 C-RAW v2", "ff10003002000000000015c000000e7c000015c000000e7c0e400300000003680000000001010000010100000101000001010000", 5568, 3708, 14, 0, 3},
	{"R6 RAW", "ff00003001000000000015c000000e7c000015c000000e7c0e400000000000700000000001010000010100000101000001010000", 5568, 3708, 14, 0, 0},
	{"R6 II RAW", "ff000030010000000000182c000010180000182c000010180e400000000000700000000001010000010100000101000001010000", 6188, 4120, 14, 0, 0},
}

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b := make([]byte, len(s)/2)
	for i := range b {
		var v byte
		for _, c := range s[2*i : 2*i+2] {
			v <<= 4
			switch {
			case c >= '0' && c <= '9':
				v |= byte(c - '0')
			case c >= 'a' && c <= 'f':
				v |= byte(c - 'a' + 10)
			default:
				t.Fatalf("bad hex %q", s)
			}
		}
		b[i] = v
	}
	return b
}

// TestCMP1PayloadMatchesFiles checks the test builder against headers of
// real files, so the synthetic tests exercise the layout cameras write.
func TestCMP1PayloadMatchesFiles(t *testing.T) {
	for _, c := range realCMP1 {
		if strings.Contains(c.name, "v2") {
			continue
		}
		real := unhex(t, c.hex)
		be := binary.BigEndian
		tw, th := int(be.Uint32(real[16:])), int(be.Uint32(real[20:]))
		got := cmp1Payload(c.w, c.h, tw, th, c.bits, 4, c.cfa, c.level)
		if string(got) != string(real) {
			t.Errorf("%s:\n got %x\nwant %x", c.name, got, real)
		}
	}
}

// TestParseCrxHeaderReal parses the real headers and checks every field.
func TestParseCrxHeaderReal(t *testing.T) {
	for _, c := range realCMP1 {
		hdr, err := parseCrxHeader(unhex(t, c.hex))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if hdr.fWidth != c.w || hdr.fHeight != c.h || hdr.nBits != c.bits || hdr.nPlanes != 4 ||
			hdr.cfaLayout != c.cfa || hdr.imageLevels != c.level || hdr.encType != 0 {
			t.Errorf("%s: %+v", c.name, hdr)
		}
	}
}

// TestParseCrxHeaderRanges checks that parseCrxHeader accepts the
// variants the format allows and rejects headers no decoder can use.
func TestParseCrxHeaderRanges(t *testing.T) {
	ok := []struct {
		name                                  string
		w, h, tw, th, bits, planes, cfa, lvls int
	}{
		{"lossless one tile", 64, 64, 64, 64, 14, 4, 0, 0},
		{"lossless two tiles", 128, 64, 64, 64, 14, 4, 0, 0},
		{"C-RAW 3 levels two tiles", 128, 96, 64, 96, 14, 4, 0, 3},
		{"C-RAW tiles both ways", 128, 128, 64, 64, 14, 4, 0, 3},
		{"12 bit", 64, 64, 64, 64, 12, 4, 0, 0},
		{"odd size", 66, 34, 66, 34, 14, 4, 0, 0},
		{"partial last tile", 100, 64, 64, 64, 14, 4, 0, 0},
		{"cfa 1", 64, 64, 64, 64, 14, 4, 1, 0},
		{"cfa 2", 64, 64, 64, 64, 14, 4, 2, 0},
		{"cfa 3", 64, 64, 64, 64, 14, 4, 3, 0},
	}
	for _, c := range ok {
		p := cmp1Payload(c.w, c.h, c.tw, c.th, c.bits, c.planes, c.cfa, c.lvls)
		hdr, err := parseCrxHeader(p)
		if err != nil {
			t.Errorf("%s: rejected: %v", c.name, err)
			continue
		}
		if hdr.fWidth != c.w || hdr.fHeight != c.h || hdr.nBits != c.bits || hdr.nPlanes != c.planes ||
			hdr.cfaLayout != c.cfa || hdr.imageLevels != c.lvls {
			t.Errorf("%s: parsed %+v", c.name, hdr)
		}
	}

	bad := []struct {
		name                                  string
		w, h, tw, th, bits, planes, cfa, lvls int
	}{
		{"zero width", 0, 64, 64, 64, 14, 4, 0, 0},
		{"zero height", 64, 0, 64, 64, 14, 4, 0, 0},
		{"zero tile width", 64, 64, 0, 64, 14, 4, 0, 0},
		{"zero tile height", 64, 64, 64, 0, 14, 4, 0, 0},
		{"zero planes", 64, 64, 64, 64, 14, 0, 0, 0},
		{"3 planes", 64, 64, 64, 64, 14, 3, 0, 0},
		{"17 bits", 64, 64, 64, 64, 17, 4, 0, 0},
		{"255 bits", 64, 64, 64, 64, 255, 4, 0, 0},
		{"cfa 4", 64, 64, 64, 64, 14, 4, 4, 0},
		{"huge width", 1 << 30, 64, 64, 64, 14, 4, 0, 0},
		{"huge height", 64, 1 << 30, 64, 64, 14, 4, 0, 0},
		{"width 65536", 65536, 64, 64, 64, 14, 4, 0, 0},
		{"too many tiles", 65535, 65535, 1, 1, 14, 4, 0, 0},
		{"negative size", -64, 64, 64, 64, 14, 4, 0, 0},
	}
	for _, c := range bad {
		p := cmp1Payload(c.w, c.h, c.tw, c.th, c.bits, c.planes, c.cfa, c.lvls)
		if hdr, err := parseCrxHeader(p); err == nil {
			t.Errorf("%s: accepted: %+v", c.name, hdr)
		}
	}

	// Short and empty payloads.
	full := cmp1Payload(64, 64, 64, 64, 14, 4, 0, 0)
	for _, n := range []int{0, 1, 8, 16, 24, 27, 28} {
		if hdr, err := parseCrxHeader(full[:n]); err == nil {
			t.Errorf("%d-byte payload accepted: %+v", n, hdr)
		}
	}
	// A wrong header-size or version field.
	for _, mut := range []struct {
		name string
		off  int
		v    uint16
	}{{"version 0", 4, 0}, {"version 0x300", 4, 0x300}, {"version 0xFFFF", 4, 0xFFFF}} {
		p := append([]byte(nil), full...)
		binary.BigEndian.PutUint16(p[mut.off:], mut.v)
		if hdr, err := parseCrxHeader(p); err == nil {
			t.Errorf("%s accepted: %+v", mut.name, hdr)
		}
	}
}

// TestParseCrxHeaderNoPanic runs parseCrxHeader on every single-byte
// value at every offset of a valid payload, and on all truncations.
func TestParseCrxHeaderNoPanic(t *testing.T) {
	for _, base := range [][]byte{
		cmp1Payload(64, 64, 64, 64, 14, 4, 0, 0),
		cmp1Payload(128, 96, 64, 96, 14, 4, 0, 3),
		unhex(t, realCMP1[4].hex),
	} {
		for i := range base {
			p := append([]byte(nil), base...)
			for v := 0; v < 256; v++ {
				p[i] = byte(v)
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("panic with byte %d = %#x: %v", i, v, r)
						}
					}()
					hdr, err := parseCrxHeader(p)
					if err == nil && (hdr.fWidth <= 0 || hdr.fHeight <= 0 || hdr.fWidth > MaxSide || hdr.fHeight > MaxSide) {
						t.Fatalf("byte %d = %#x: accepted size %d×%d", i, v, hdr.fWidth, hdr.fHeight)
					}
				}()
			}
		}
		for n := 0; n <= len(base); n++ {
			parseCrxHeader(base[:n])
		}
	}
}
