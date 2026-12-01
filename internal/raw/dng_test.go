package raw

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash/fnv"
	"image"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// tiffBuilder writes small little-endian TIFF files for tests. Blobs (strip
// data, maker notes) are appended first; IFDs are written after the data
// they point to, so every offset is known when an IFD is written.
type tiffBuilder struct{ buf []byte }

type tiffEntry struct {
	tag, typ uint16
	count    uint32
	val      []byte // value bytes, or nil when at is used
	at       uint32 // explicit value offset (pointer to data already written)
}

var le = binary.LittleEndian

func newTIFFBuilder(magic string) *tiffBuilder {
	return &tiffBuilder{buf: append([]byte(magic), make([]byte, 16-len(magic))...)}
}

func (b *tiffBuilder) blob(p []byte) uint32 {
	if len(b.buf)%2 == 1 {
		b.buf = append(b.buf, 0)
	}
	off := uint32(len(b.buf))
	b.buf = append(b.buf, p...)
	return off
}

// ifd writes an IFD and returns its offset.
func (b *tiffBuilder) ifd(es []tiffEntry, next uint32) uint32 {
	sort.Slice(es, func(i, j int) bool { return es[i].tag < es[j].tag })
	var vals []byte
	start := uint32(len(b.buf) + len(b.buf)%2)
	valBase := start + 2 + 12*uint32(len(es)) + 4
	d := le.AppendUint16(nil, uint16(len(es)))
	for _, e := range es {
		d = le.AppendUint16(d, e.tag)
		d = le.AppendUint16(d, e.typ)
		d = le.AppendUint32(d, e.count)
		switch {
		case e.val == nil:
			d = le.AppendUint32(d, e.at)
		case len(e.val) <= 4:
			d = append(d, append(e.val, make([]byte, 4-len(e.val))...)...)
		default:
			d = le.AppendUint32(d, valBase+uint32(len(vals)))
			vals = append(vals, e.val...)
			if len(vals)%2 == 1 {
				vals = append(vals, 0)
			}
		}
	}
	d = le.AppendUint32(d, next)
	if off := b.blob(append(d, vals...)); off != start {
		panic("misaligned IFD")
	}
	return start
}

func (b *tiffBuilder) finish(ifd0 uint32) []byte {
	le.PutUint32(b.buf[4:], ifd0)
	return b.buf
}

func eShorts(tag uint16, v ...uint16) tiffEntry {
	var p []byte
	for _, x := range v {
		p = le.AppendUint16(p, x)
	}
	return tiffEntry{tag: tag, typ: TShort, count: uint32(len(v)), val: p}
}

func eLongs(tag uint16, v ...uint32) tiffEntry {
	var p []byte
	for _, x := range v {
		p = le.AppendUint32(p, x)
	}
	return tiffEntry{tag: tag, typ: TLong, count: uint32(len(v)), val: p}
}

func eSRats(tag uint16, v ...float64) tiffEntry {
	var p []byte
	for _, x := range v {
		p = le.AppendUint32(p, uint32(int32(math.Round(x*10000))))
		p = le.AppendUint32(p, 10000)
	}
	return tiffEntry{tag: tag, typ: TSRational, count: uint32(len(v)), val: p}
}

func eBytes(tag, typ uint16, p []byte) tiffEntry {
	return tiffEntry{tag: tag, typ: typ, count: uint32(len(p)), val: p}
}

// packMSB packs samples of n bits most significant bit first, rows padded
// to bytes.
func packMSB(pix []uint16, w, n int) []byte {
	var out []byte
	for y := 0; y < len(pix)/w; y++ {
		var acc uint64
		var have int
		for _, v := range pix[y*w : (y+1)*w] {
			acc = acc<<n | uint64(v)
			have += n
			for have >= 8 {
				out = append(out, byte(acc>>(have-8)))
				have -= 8
			}
		}
		if have > 0 {
			out = append(out, byte(acc<<(8-have)))
		}
	}
	return out
}

// dngSpec describes a synthetic DNG.
type dngSpec struct {
	w, h, spp, bps int
	comp           int // 1, 7 or 8
	tile           int // tile size, 0 for strips
	rowsPerStrip   int
	active         []uint32 // top, left, bottom, right
	extra          []tiffEntry
	split          bool // LJPEG tiles coded as 2 components of half width
}

// buildDNG writes pix (w*h*spp) as a DNG whose raw image is in a SubIFD
// of IFD0, IFD0 holding a fake JPEG preview.
func buildDNG(t *testing.T, s dngSpec, pix []uint16) []byte {
	t.Helper()
	b := newTIFFBuilder("II*\x00")
	preview := b.blob([]byte{0xFF, 0xD8, 0xFF, 0xDB, 1, 2, 3, 4})
	type unit struct{ x, y, w, h int }
	var units []unit
	uw, uh := s.w, max(s.rowsPerStrip, 1)
	if s.rowsPerStrip == 0 {
		uh = s.h
	}
	if s.tile > 0 {
		uw, uh = s.tile, s.tile
	}
	for y := 0; y < s.h; y += uh {
		for x := 0; x < s.w; x += uw {
			units = append(units, unit{x, y, uw, uh})
		}
	}
	var offs, cnts []uint32
	for _, u := range units {
		h := uh
		if s.tile == 0 {
			h = min(uh, s.h-u.y)
		}
		// Gather the unit's samples, padding tiles past the edge.
		up := make([]uint16, 0, u.w*h*s.spp)
		for y := u.y; y < u.y+h; y++ {
			for x := u.x; x < u.x+u.w; x++ {
				for c := 0; c < s.spp; c++ {
					var v uint16
					if x < s.w && y < s.h {
						v = pix[(y*s.w+x)*s.spp+c]
					}
					up = append(up, v)
				}
			}
		}
		var data []byte
		switch s.comp {
		case 1:
			switch s.bps {
			case 8:
				for _, v := range up {
					data = append(data, byte(v))
				}
			case 16:
				for _, v := range up {
					data = le.AppendUint16(data, v)
				}
			default:
				data = packMSB(up, u.w*s.spp, s.bps)
			}
		case 7:
			jw, nc := u.w, s.spp
			if s.split {
				jw, nc = u.w/2, 2*s.spp
			}
			lens := make([][17]int, nc)
			for c := range lens {
				lens[c] = ljpegFlatLens
			}
			data = (&ljpegEncoder{prec: s.bps, pred: 1, lens: lens}).encode(up, jw, h, nc)
		case 8:
			// Horizontal differencing (predictor 2), then zlib.
			raw := make([]byte, 0, 2*len(up))
			rw := u.w * s.spp
			for i, v := range up {
				if i%rw >= s.spp {
					v -= up[i-s.spp]
				}
				raw = le.AppendUint16(raw, v)
			}
			var z bytes.Buffer
			zw := zlib.NewWriter(&z)
			zw.Write(raw)
			zw.Close()
			data = z.Bytes()
		}
		offs = append(offs, b.blob(data))
		cnts = append(cnts, uint32(len(data)))
	}
	photo := uint16(dngPhotoCFA)
	if s.spp == 3 {
		photo = dngPhotoLinear
	}
	bps := make([]uint16, s.spp)
	for i := range bps {
		bps[i] = uint16(s.bps)
	}
	raw := []tiffEntry{
		eLongs(TagNewSubfileType, 0),
		eLongs(TagImageWidth, uint32(s.w)),
		eLongs(TagImageLength, uint32(s.h)),
		eShorts(TagBitsPerSample, bps...),
		eShorts(TagCompression, uint16(s.comp)),
		eShorts(TagPhotometric, photo),
		eShorts(TagSamplesPerPixel, uint16(s.spp)),
	}
	if s.comp == 8 {
		raw = append(raw, eShorts(dngTagPredictor, 2))
	}
	if s.tile > 0 {
		raw = append(raw, eLongs(TagTileWidth, uint32(s.tile)), eLongs(TagTileLength, uint32(s.tile)),
			eLongs(TagTileOffsets, offs...), eLongs(TagTileByteCounts, cnts...))
	} else {
		raw = append(raw, eLongs(TagRowsPerStrip, uint32(uh)), eLongs(TagStripOffsets, offs...), eLongs(TagStripByteCounts, cnts...))
	}
	if s.spp == 1 {
		raw = append(raw, eShorts(TagCFARepeatDim, 2, 2), eBytes(TagCFAPattern, TByte, []byte{0, 1, 1, 2}))
	}
	if s.active != nil {
		raw = append(raw, eLongs(dngTagActiveArea, s.active...))
	}
	var ifd0Extra []tiffEntry
	for _, e := range s.extra {
		if e.tag >= dngTagColorMatrix1 && e.tag <= dngTagBaselineExposure || e.tag == dngTagIlluminant1 || e.tag == dngTagIlluminant2 || e.tag == TagOrientation {
			ifd0Extra = append(ifd0Extra, e)
		} else {
			raw = append(raw, e)
		}
	}
	sub := b.ifd(raw, 0)
	ifd0 := append([]tiffEntry{
		eLongs(TagNewSubfileType, 1),
		eLongs(TagImageWidth, 16), eLongs(TagImageLength, 8),
		eShorts(TagCompression, 7), eShorts(TagPhotometric, 6),
		eLongs(TagStripOffsets, preview), eLongs(TagStripByteCounts, 8),
		eBytes(dngTagVersion, TByte, []byte{1, 4, 0, 0}),
		eBytes(TagMake, TASCII, []byte("Test\x00")),
		eLongs(TagSubIFDs, sub),
	}, ifd0Extra...)
	return b.finish(b.ifd(ifd0, 0))
}

func decodeBytes(t *testing.T, data []byte) *Image {
	t.Helper()
	im, err := Decode(bytes.NewReader(data), int64(len(data)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	return im
}

func checkPix(t *testing.T, name string, got, want []uint16) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d samples, want %d", name, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: sample %d = %d, want %d", name, i, got[i], want[i])
		}
	}
}

func TestDNGLayouts(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	cases := []dngSpec{
		{w: 30, h: 20, spp: 1, bps: 8, comp: 1},
		{w: 30, h: 20, spp: 1, bps: 10, comp: 1, rowsPerStrip: 7},
		{w: 31, h: 20, spp: 1, bps: 12, comp: 1},
		{w: 30, h: 200, spp: 1, bps: 14, comp: 1},
		{w: 30, h: 20, spp: 1, bps: 16, comp: 1, tile: 16},
		{w: 33, h: 21, spp: 1, bps: 14, comp: 7, tile: 16},
		{w: 32, h: 20, spp: 1, bps: 12, comp: 7, tile: 16, split: true},
		{w: 30, h: 20, spp: 1, bps: 14, comp: 7, rowsPerStrip: 8},
		{w: 30, h: 20, spp: 3, bps: 12, comp: 7, tile: 16},
		{w: 30, h: 20, spp: 3, bps: 16, comp: 1},
		{w: 30, h: 20, spp: 1, bps: 16, comp: 8, tile: 16},
		{w: 30, h: 20, spp: 3, bps: 16, comp: 8, rowsPerStrip: 5},
	}
	for _, s := range cases {
		pix := ljpegTestImage(rng, s.w*s.h*s.spp, s.bps, true)
		im := decodeBytes(t, buildDNG(t, s, pix))
		name := dngCompressionName(uint32(s.comp))
		if im.W != s.w || im.H != s.h || im.Channels != s.spp {
			t.Fatalf("%s %+v: got %dx%dx%d", name, s, im.W, im.H, im.Channels)
		}
		checkPix(t, name, im.Data, pix)
		if im.PreviewLength != 8 || im.Meta.Make != "Test" || im.Meta.Format != "DNG" {
			t.Errorf("%+v: preview %d meta %+v", s, im.PreviewLength, im.Meta)
		}
		if want := float32(int(1)<<s.bps - 1); im.White != want {
			t.Errorf("%+v: white %v, want %v", s, im.White, want)
		}
	}
}

func TestDNGMetadata(t *testing.T) {
	w, h := 20, 12
	pix := make([]uint16, w*h)
	lin := make([]uint16, 256)
	for i := range lin {
		lin[i] = uint16(i * 4)
	}
	for i := range pix {
		pix[i] = uint16(i % 256)
	}
	s := dngSpec{w: w, h: h, spp: 1, bps: 8, comp: 1,
		active: []uint32{1, 3, 11, 19}, // odd origin: the CFA shifts
		extra: []tiffEntry{
			eShorts(dngTagLinearization, lin...),
			eShorts(dngTagBlackRepeatDim, 2, 2),
			eShorts(dngTagBlackLevel, 10, 20, 30, 40),
			eShorts(dngTagWhiteLevel, 1000),
			eLongs(dngTagCropOrigin, 2, 1),
			eLongs(dngTagCropSize, 10, 8),
			eShorts(dngTagIlluminant1, 17),
			eShorts(dngTagIlluminant2, 21),
			eSRats(dngTagColorMatrix1, 1, 0, 0, 0, 1, 0, 0, 0, 1),
			eSRats(dngTagColorMatrix2, 0.5, 0.1, 0, 0, 1, 0, 0, 0.2, 0.8),
			eSRats(dngTagAnalogBalance, 1, 1, 2),
			eSRats(dngTagAsShotNeutral, 0.5, 1, 0.25),
			eSRats(dngTagBaselineExposure, 0.5),
			eShorts(TagOrientation, 6),
		}}
	im := decodeBytes(t, buildDNG(t, s, pix))
	for i := range pix {
		if want := lin[pix[i]]; im.Data[i] != want {
			t.Fatalf("linearised sample %d = %d, want %d", i, im.Data[i], want)
		}
	}
	if want := image.Rect(5, 2, 15, 10); im.Crop != want {
		t.Errorf("crop %v, want %v", im.Crop, want)
	}
	// Pattern RGGB anchored at (3, 1): Data (0, 0) is the B position.
	if im.CFA[0][0] != B || im.CFA[0][1] != G || im.CFA[1][1] != R {
		t.Errorf("CFA %v", im.CFA[:2])
	}
	if im.BlackAt(3, 1) != 10 || im.BlackAt(4, 1) != 20 || im.BlackAt(3, 2) != 30 || im.BlackAt(4, 2) != 40 {
		t.Errorf("black %v", im.Black[:4])
	}
	if im.White != 1000 || im.Orientation != 6 || im.BaselineExposure != 0.5 {
		t.Errorf("white %v orientation %d baseline %v", im.White, im.Orientation, im.BaselineExposure)
	}
	if im.WB != [3]float32{2, 1, 4} {
		t.Errorf("WB %v", im.WB)
	}
	want := [3][3]float64{{0.5, 0.1, 0}, {0, 1, 0}, {0, 0.4, 1.6}}
	for r := range 3 {
		for c := range 3 {
			if math.Abs(im.ColorMatrix[r][c]-want[r][c]) > 1e-9 {
				t.Fatalf("matrix %v, want %v", im.ColorMatrix, want)
			}
		}
	}
}

// opcodeList encodes opcodes (id, params) as a big-endian DNG opcode list.
func opcodeList(ops ...[]byte) []byte {
	be := binary.BigEndian
	out := be.AppendUint32(nil, uint32(len(ops)/2))
	for i := 0; i < len(ops); i += 2 {
		id := be.Uint32(ops[i])
		out = be.AppendUint32(out, id)
		out = be.AppendUint32(out, 0x01030000)
		out = be.AppendUint32(out, 1)
		out = be.AppendUint32(out, uint32(len(ops[i+1])))
		out = append(out, ops[i+1]...)
	}
	return out
}

func TestDNGOpcodes(t *testing.T) {
	be := binary.BigEndian
	w, h := 16, 8
	pix := make([]uint16, w*h)
	for i := range pix {
		pix[i] = 1100
	}
	pix[3*w+5] = 0 // dead pixel for FixBadPixelsConstant
	// GainMap over the whole image, plane 0, constant gain 2 (2×2 map).
	// Top, Left, Bottom, Right, Plane, Planes, RowPitch, ColPitch,
	// MapPointsV, MapPointsH; then spacing and origin; MapPlanes; gains.
	var gm []byte
	for _, v := range []uint32{0, 0, uint32(h), uint32(w), 0, 1, 1, 1, 2, 2} {
		gm = be.AppendUint32(gm, v)
	}
	for _, v := range []float64{1, 1, 0, 0} {
		gm = be.AppendUint64(gm, math.Float64bits(v))
	}
	gm = be.AppendUint32(gm, 1)
	for range 4 {
		gm = be.AppendUint32(gm, math.Float32bits(2))
	}
	fix := be.AppendUint32(be.AppendUint32(nil, 0), 0)
	id := func(v uint32) []byte { return be.AppendUint32(nil, v) }
	s := dngSpec{w: w, h: h, spp: 1, bps: 16, comp: 1, extra: []tiffEntry{
		eShorts(dngTagBlackLevel, 100),
		eBytes(dngTagOpcodeList1, TUndefined, opcodeList(id(dngOpFixBadPixelsConstant), fix, id(13), []byte{1, 2, 3, 4})),
		eBytes(dngTagOpcodeList2, TUndefined, opcodeList(id(dngOpGainMap), gm)),
	}}
	im := decodeBytes(t, buildDNG(t, s, pix))
	for i, v := range im.Data {
		if v != 2100 { // 100 + (1100-100)*2
			t.Fatalf("sample %d = %d, want 2100", i, v)
		}
	}
}

func TestDNGUnsupported(t *testing.T) {
	s := dngSpec{w: 8, h: 8, spp: 1, bps: 16, comp: 1}
	data := buildDNG(t, s, make([]uint16, 64))
	// Patch the raw IFD's Compression to JPEG XL.
	i := bytes.Index(data, []byte{0x03, 0x01, 0x03, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x00})
	if i < 0 {
		t.Fatal("compression entry not found")
	}
	le.PutUint16(data[i+8:], 52546)
	_, err := Decode(bytes.NewReader(data), int64(len(data)), Options{})
	if !errors.Is(err, ErrUnsupported) {
		t.Errorf("JPEG XL: %v", err)
	}
	if Detect(bytes.NewReader(data), int64(len(data))) != "DNG" {
		t.Error("not detected as DNG")
	}
}

// sampleCase is a real raw file checked against LibRaw 0.22.3: the decoded
// values were compared sample by sample with LibRaw's unpacked raw buffer
// (rawdata.raw_image, or color4_image for LinearRaw) and found identical;
// Hash is the FNV-1a 64 hash of Data as little-endian uint16.
type sampleCase struct {
	File          string
	W, H, C       int
	Crop          image.Rectangle
	Black         [4]float32 // CFA positions (0,0) (1,0) (0,1) (1,1), ±0.01
	White         float32
	WB            [3]float32 // ±0.001
	Orientation   int
	Hash          uint64
	PreviewLength int64
}

func checkSamples(t *testing.T, cases []sampleCase) {
	dir := os.Getenv("RAWROOM_SAMPLES")
	if dir == "" {
		t.Skip("set RAWROOM_SAMPLES to the raw samples directory")
	}
	for _, c := range cases {
		t0 := time.Now()
		im, err := DecodeFile(filepath.Join(dir, c.File), Options{})
		el := time.Since(t0)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				t.Logf("%s: missing, skipped", c.File)
				continue
			}
			t.Errorf("%s: %v", c.File, err)
			continue
		}
		h := fnv.New64a()
		buf := make([]byte, 2*len(im.Data))
		for i, v := range im.Data {
			le.PutUint16(buf[2*i:], v)
		}
		h.Write(buf)
		t.Logf("%s: %v", c.File, el)
		if im.W != c.W || im.H != c.H || im.Channels != c.C || im.Crop != c.Crop {
			t.Errorf("%s: %dx%dx%d crop %v", c.File, im.W, im.H, im.Channels, im.Crop)
		}
		if got := h.Sum64(); got != c.Hash {
			t.Errorf("%s: hash %#x, want %#x", c.File, got, c.Hash)
		}
		bl := [4]float32{im.Black[0], im.Black[1], im.Black[2], im.Black[3]}
		for i := range bl {
			if math.Abs(float64(bl[i]-c.Black[i])) > 0.01 {
				t.Errorf("%s: black %v, want %v", c.File, bl, c.Black)
				break
			}
		}
		for i := range 3 {
			if math.Abs(float64(im.WB[i]-c.WB[i])) > 0.001 {
				t.Errorf("%s: WB %v, want %v", c.File, im.WB, c.WB)
				break
			}
		}
		if im.White != c.White || im.Orientation != c.Orientation || im.PreviewLength != c.PreviewLength {
			t.Errorf("%s: white %v orientation %d preview %d", c.File, im.White, im.Orientation, im.PreviewLength)
		}
	}
}

func TestSamplesDNG(t *testing.T) {
	checkSamples(t, []sampleCase{
		{File: "Leica_Q2__L1000750.DNG", W: 8424, H: 5632, C: 1, Crop: image.Rect(12, 24, 8380, 5608),
			Black: [4]float32{512, 512, 512, 512}, White: 16383, WB: [3]float32{2.04102, 1, 1.48828}, Orientation: 1,
			Hash: 0xbb4b2bf3ffd0e412, PreviewLength: 3906560},
		{File: "Ricoh_GR_III__R0000357.DNG", W: 6112, H: 4064, C: 1, Crop: image.Rect(68, 40, 6068, 4040),
			Black: [4]float32{64, 64, 64, 64}, White: 16314, WB: [3]float32{2.64844, 1, 1.72656}, Orientation: 1,
			Hash: 0x39ce6c55a5f1de6f, PreviewLength: 2949020},
		{File: "Apple_iPhone_12_Pro__IMG_1361.DNG", W: 4032, H: 3024, C: 3, Crop: image.Rect(0, 0, 4032, 3024),
			White: 65535, WB: [3]float32{2.22729, 1, 1.84888}, Orientation: 6,
			Hash: 0xde4a25221841ddd9, PreviewLength: 5364435},
		{File: "Canon_EOS_7D_Mark_II__0P9A0410-Enhanced-NR.dng", W: 5568, H: 3708, C: 1, Crop: image.Rect(84, 50, 5556, 3698),
			Black: [4]float32{2047, 2047, 2047, 2047}, White: 15100, WB: [3]float32{1.93555, 1, 1.76562}, Orientation: 1,
			Hash: 0x468f14074957c08e, PreviewLength: 43513},
	})
}
