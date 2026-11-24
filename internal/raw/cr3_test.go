package raw

import (
	"bytes"
	"encoding/binary"
	"image"
	"testing"
)

func box(typ string, payload ...[]byte) []byte {
	body := bytes.Join(payload, nil)
	b := make([]byte, 8, 8+len(body))
	binary.BigEndian.PutUint32(b, uint32(8+len(body)))
	copy(b[4:], typ)
	return append(b, body...)
}

func uuidBox(id [16]byte, payload ...[]byte) []byte {
	return box("uuid", append([][]byte{id[:]}, payload...)...)
}

func u32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func u64(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

func TestReadBoxes(t *testing.T) {
	large := make([]byte, 16)
	binary.BigEndian.PutUint32(large, 1)
	copy(large[4:], "free")
	binary.BigEndian.PutUint64(large[8:], 20)
	large = append(large, 1, 2, 3, 4)
	id := [16]byte{1, 2, 3}
	data := bytes.Join([][]byte{box("ftyp", []byte("crx \x00\x00\x00\x01")), large, uuidBox(id, []byte("xy"))}, nil)
	bs, err := readBoxes(bytes.NewReader(data), 0, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 3 || bs[0].Type != "ftyp" || bs[1].Type != "free" || bs[2].Type != "uuid" {
		t.Fatalf("boxes %+v", bs)
	}
	if bs[1].Size != 4 || bs[1].Off != bs[1].Start+16 {
		t.Errorf("largesize box %+v", bs[1])
	}
	if bs[2].UUID != id || bs[2].Size != 2 {
		t.Errorf("uuid box %+v", bs[2])
	}
	// A child overflowing its parent is an error.
	bad := box("moov", box("trak"))
	binary.BigEndian.PutUint32(bad[8:], 100)
	if _, err := readBoxes(bytes.NewReader(bad), 8, int64(len(bad))); err == nil {
		t.Error("overflowing box accepted")
	}
}

// tiffIFD0 builds a little-endian TIFF with one IFD of SHORT/ASCII tags.
func tiffIFD0(make_, model string, orientation uint16) []byte {
	le := binary.LittleEndian
	b := []byte{'I', 'I', 42, 0, 8, 0, 0, 0}
	n := 3
	strOff := 8 + 2 + n*12 + 4
	b = le.AppendUint16(b, uint16(n))
	entry := func(tag, typ uint16, count uint32, val uint32) {
		b = le.AppendUint16(b, tag)
		b = le.AppendUint16(b, typ)
		b = le.AppendUint32(b, count)
		b = le.AppendUint32(b, val)
	}
	entry(TagMake, TASCII, uint32(len(make_)+1), uint32(strOff))
	entry(TagModel, TASCII, uint32(len(model)+1), uint32(strOff+len(make_)+1))
	entry(TagOrientation, TShort, 1, uint32(orientation))
	b = le.AppendUint32(b, 0)
	b = append(b, make_...)
	b = append(b, 0)
	b = append(b, model...)
	return append(b, 0)
}

func crawEntry(w, h uint16, kids ...[]byte) []byte {
	p := make([]byte, 82)
	binary.BigEndian.PutUint16(p[6:], 1)
	binary.BigEndian.PutUint16(p[24:], w)
	binary.BigEndian.PutUint16(p[26:], h)
	return box("CRAW", append([][]byte{p}, kids...)...)
}

func trak(entry []byte, off, size uint64) []byte {
	stsd := box("stsd", u32(0), u32(1), entry)
	stsz := box("stsz", u32(0), u32(0), u32(1), u32(uint32(size)))
	co64 := box("co64", u32(0), u32(1), u64(off))
	return box("trak", box("mdia", box("minf", box("stbl", stsd, stsz, co64))))
}

// TestCR3Container builds a small synthetic CR3 (JPEG track, small raw,
// main raw) and checks track selection and metadata in MetaOnly mode.
func TestCR3Container(t *testing.T) {
	jpeg := append([]byte{0xff, 0xd8}, make([]byte, 30)...)
	ftyp := box("ftyp", []byte("crx "), u32(1), []byte("crx isom"))
	build := func(mdatOff uint64) []byte {
		canon := uuidBox(cr3CanonUUID, box("CMT1", tiffIFD0("Canon", "Canon EOS Test", 6)))
		moov := box("moov", canon,
			trak(crawEntry(64, 48, box("JPEG", u32(0))), mdatOff, uint64(len(jpeg))),
			trak(crawEntry(32, 24, box("CMP1", cmp1Payload(32, 24, 32, 24, 14, 4, 1, 0))), mdatOff, 16),
			trak(crawEntry(128, 96, box("CMP1", cmp1Payload(128, 96, 64, 96, 14, 4, 0, 3))), mdatOff, 16),
		)
		return bytes.Join([][]byte{ftyp, moov, box("mdat", jpeg)}, nil)
	}
	file := build(0)
	file = build(uint64(len(file) - len(jpeg)))

	if !sniffCR3(file[:64], nil, 0) {
		t.Fatal("sniff failed")
	}
	img, err := decodeCR3(bytes.NewReader(file), int64(len(file)), Options{MetaOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if img.W != 128 || img.H != 96 || img.Meta.Compression != "CRX C-RAW" || img.Meta.BitsPerSample != 14 {
		t.Errorf("main track not selected: %dx%d %+v", img.W, img.H, img.Meta)
	}
	if img.Meta.Make != "Canon" || img.Meta.Model != "Canon EOS Test" || img.Orientation != 6 {
		t.Errorf("meta %+v orientation %d", img.Meta, img.Orientation)
	}
	if img.Crop != image.Rect(0, 0, 128, 96) || img.White != 16383 {
		t.Errorf("crop %v white %v", img.Crop, img.White)
	}
	if img.PreviewLength != int64(len(jpeg)) || file[img.PreviewOffset] != 0xff {
		t.Errorf("preview %d+%d", img.PreviewOffset, img.PreviewLength)
	}
	if img.CFA[0][0] != R || img.CFA[1][1] != B {
		t.Errorf("CFA %v", img.CFA)
	}
}

func TestParseColorData(t *testing.T) {
	words := make([]uint16, 1000)
	words[0] = 33
	copy(words[85:], []uint16{1849, 1024, 1024, 1678})
	copy(words[343:], []uint16{510, 511, 512, 513})
	words[810], words[811] = 12735, 14008
	b := make([]byte, 2*len(words))
	for i, w := range words {
		binary.LittleEndian.PutUint16(b[2*i:], w)
	}
	c := parseColorData(b, binary.LittleEndian)
	if !c.ok || c.asShot != [4]int{1849, 1024, 1024, 1678} || c.black != [4]int{510, 511, 512, 513} ||
		c.white != 12735 || c.specular != 14008 {
		t.Errorf("%+v", c)
	}
	words[0] = 99
	binary.LittleEndian.PutUint16(b, 99)
	if parseColorData(b, binary.LittleEndian).ok {
		t.Error("unknown version accepted")
	}
}
