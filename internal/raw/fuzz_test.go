package raw

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"testing"
)

// Fuzz targets for every parser of untrusted raw input. A crash, hang or
// excessive allocation on any input is a bug (see docs/security.md). The
// seeds are small synthetic files built with the helpers of the other
// tests; scripts/fuzz.sh runs every target for a short time.

// seedT gives the seed builders, which only call t.Helper, a *testing.T.
var seedT = new(testing.T)

// rawSeeds returns small valid files of every supported container.
func rawSeeds() [][]byte {
	rng := rand.New(rand.NewSource(1))
	var seeds [][]byte
	pix := func(n, bps int) []uint16 { return ljpegTestImage(rng, n, bps, true) }

	// DNG: uncompressed (8, 12, 16 bit), lossless JPEG (strips, tiles,
	// split), deflate, linear RGB.
	for _, s := range []dngSpec{
		{w: 8, h: 4, spp: 1, bps: 8, comp: 1},
		{w: 8, h: 4, spp: 1, bps: 12, comp: 1, rowsPerStrip: 2},
		{w: 8, h: 4, spp: 1, bps: 16, comp: 1, active: []uint32{0, 2, 4, 8}},
		{w: 8, h: 4, spp: 1, bps: 14, comp: 7},
		{w: 16, h: 16, spp: 1, bps: 12, comp: 7, tile: 8},
		{w: 16, h: 8, spp: 1, bps: 14, comp: 7, split: true},
		{w: 8, h: 4, spp: 1, bps: 16, comp: 8, tile: 4},
		{w: 4, h: 4, spp: 3, bps: 16, comp: 1},
	} {
		seeds = append(seeds, buildDNG(seedT, s, pix(s.w*s.h*s.spp, s.bps)))
	}

	// CR2 (lossless JPEG slices + Canon maker note).
	cd := make([]uint16, 1316)
	cd[0] = 11
	copy(cd[63:], []uint16{2048, 1024, 1024, 1536})
	copy(cd[504:], []uint16{128, 128, 128, 128, 12000, 13000})
	seeds = append(seeds, buildCR2(seedT, pix(16*4, 14), 16, 4, []int{6, 6, 4}, cd, 1))

	// CR3: container with a JPEG, a small and a main CRX track; the main
	// track's sample is a CRX header over random entropy-coded data.
	seeds = append(seeds, cr3Seed(rng))

	// ARW: uncompressed, ARW2 and lossless JPEG tiles.
	seeds = append(seeds, arwSeed(1, rng), arwSeed(sonyCompressionARW2, rng), arwSeed(7, rng))

	// RW2: RawFormat 4, 5, 7 and 8.
	for _, f := range []int{4, 5, 7} {
		seeds = append(seeds, rw2Seed(f, rng))
	}
	seeds = append(seeds, panaC8Seeds()...)
	return seeds
}

// crxSeedSample is a CRX sample for a 64×64 4-plane image: a valid
// header block over random entropy-coded data.
func crxSeedSample(rng *rand.Rand, n int) []byte {
	data := make([]byte, 0x70+n)
	rng.Read(data[0x70:])
	hdr := data[:0x70]
	be := binary.BigEndian
	be.PutUint16(hdr[0:], 0xFF01)
	be.PutUint16(hdr[2:], 8)
	be.PutUint32(hdr[4:], uint32(n))
	p := hdr[12:]
	for plane := 0; plane < 4; plane++ {
		be.PutUint16(p[0:], 0xFF02)
		be.PutUint16(p[2:], 8)
		be.PutUint32(p[4:], uint32(n/4))
		p[8] = byte(plane<<4 | 8)
		p = p[12:]
		be.PutUint16(p[0:], 0xFF03)
		be.PutUint16(p[2:], 8)
		be.PutUint32(p[4:], uint32(n/4))
		be.PutUint32(p[8:], 0x8000000)
		p = p[12:]
	}
	return data
}

func cr3Seed(rng *rand.Rand) []byte {
	jpeg := append([]byte{0xff, 0xd8}, make([]byte, 30)...)
	sample := crxSeedSample(rng, 256)
	ftyp := box("ftyp", []byte("crx "), u32(1), []byte("crx isom"))
	build := func(mdatOff uint64) []byte {
		canon := uuidBox(cr3CanonUUID, box("CMT1", tiffIFD0("Canon", "Canon EOS Test", 6)))
		moov := box("moov", canon,
			trak(crawEntry(64, 48, box("JPEG", u32(0))), mdatOff, uint64(len(jpeg))),
			trak(crawEntry(64, 64, box("CMP1", cmp1Payload(64, 64, 64, 64, 14, 4, 0, 0))), mdatOff+uint64(len(jpeg)), uint64(len(sample))),
		)
		return bytes.Join([][]byte{ftyp, moov, box("mdat", jpeg, sample)}, nil)
	}
	file := build(0)
	return build(uint64(len(file) - len(jpeg) - len(sample)))
}

func arwSeed(comp uint16, rng *rand.Rand) []byte {
	const w, h = 32, 4
	b := newTIFFBuilder("II*\x00")
	var data []byte
	var tiles []tiffEntry
	switch comp {
	case 1:
		for i := 0; i < w*h; i++ {
			data = le.AppendUint16(data, uint16(rng.Intn(1<<14)))
		}
	case sonyCompressionARW2:
		for row := 0; row < h; row++ {
			var deltas [14]int
			for g := 0; g < w/32; g++ {
				data = append(data, sonyPackBlock(1000, 900, 3, 5, deltas)...)
				data = append(data, sonyPackBlock(1200, 800, 7, 1, deltas)...)
			}
		}
	case 7:
		frame := make([]uint16, (w/2)*(h/2)*4)
		for i := range frame {
			frame[i] = uint16(rng.Intn(1 << 14))
		}
		data = sonyEncodeLJPEG(w/2, h/2, 4, 14, frame)
	}
	off := b.blob(data)
	raw := []tiffEntry{
		eLongs(TagImageWidth, w), eLongs(TagImageLength, h),
		eShorts(TagBitsPerSample, 14), eShorts(TagCompression, comp),
		eShorts(TagPhotometric, arwPhotometricCFA),
		eShorts(TagCFARepeatDim, 2, 2), eBytes(TagCFAPattern, TByte, []byte{0, 1, 1, 2}),
		eShorts(tagSonyBlackLevel, 512, 512, 512, 512),
		eShorts(tagSonyWBRGGB, 2048, 1024, 1024, 1536),
		eShorts(tagSonyCropTopLeft, 0, 0), eShorts(tagSonyCropSize, w, h),
	}
	if comp == 7 {
		tiles = []tiffEntry{eLongs(TagTileWidth, w), eLongs(TagTileLength, h),
			eLongs(TagTileOffsets, off), eLongs(TagTileByteCounts, uint32(len(data)))}
		raw = append(raw, tiles...)
	} else {
		raw = append(raw, eLongs(TagStripOffsets, off), eLongs(TagStripByteCounts, uint32(len(data))))
	}
	sub := b.ifd(raw, 0)
	ifd0 := b.ifd([]tiffEntry{
		eBytes(TagMake, TASCII, []byte("SONY\x00")),
		eBytes(TagModel, TASCII, []byte("ILCE-7M3\x00")),
		eShorts(TagOrientation, 1),
		eLongs(TagSubIFDs, sub),
	}, 0)
	return b.finish(ifd0)
}

func rw2Seed(format int, rng *rand.Rand) []byte {
	const w, h = 32, 4
	b := newTIFFBuilder("IIU\x00")
	data := make([]byte, panaBlock+64)
	rng.Read(data)
	off := b.blob(data)
	ifd0 := b.ifd([]tiffEntry{
		eShorts(tagPanaSensorWidth, w), eShorts(tagPanaSensorHeight, h),
		eShorts(tagPanaTopBorder, 0), eShorts(tagPanaLeftBorder, 0),
		eShorts(tagPanaBottomBorder, h), eShorts(tagPanaRightBorder, w),
		eShorts(tagPanaCFAPattern, 1), eShorts(tagPanaBitsPerSmp, 12),
		eShorts(tagPanaBlackRed, 128, 0), eShorts(tagPanaBlackRed+1, 128), eShorts(tagPanaBlackRed+2, 128),
		eShorts(tagPanaWBRedLevel, 512), eShorts(tagPanaWBRedLevel+1, 256), eShorts(tagPanaWBRedLevel+2, 384),
		eShorts(tagPanaRawFormat, uint16(format)),
		eBytes(TagMake, TASCII, []byte("Panasonic\x00")),
		eLongs(TagStripOffsets, off),
	}, 0)
	return b.finish(ifd0)
}

// FuzzDecode runs every registered container and decompressor through
// raw.Decode, with and without pixel data.
func FuzzDecode(f *testing.F) {
	for _, s := range rawSeeds() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		if im, err := Decode(r, int64(len(data)), Options{MetaOnly: true}); err == nil {
			checkImage(t, im, true)
			// Sizes the file can plausibly hold are allowed but slow;
			// keep runs fast (TestAllocLimits covers the limits).
			if im.W*im.H > 1<<18 {
				return
			}
		}
		if im, err := Decode(r, int64(len(data)), Options{}); err == nil {
			checkImage(t, im, false)
		}
	})
}

// checkImage verifies the invariants documented on Image.
func checkImage(t *testing.T, im *Image, metaOnly bool) {
	if im.W <= 0 || im.H <= 0 {
		t.Fatalf("bad size %d×%d", im.W, im.H)
	}
	if !metaOnly && len(im.Data) != im.W*im.H*im.Channels {
		t.Fatalf("Data has %d values for %d×%d×%d", len(im.Data), im.W, im.H, im.Channels)
	}
}

// FuzzTIFF exercises the generic TIFF/IFD reader used by every container.
func FuzzTIFF(f *testing.F) {
	for _, s := range rawSeeds() {
		if _, _, ok := IsTIFFHeader(s); ok {
			f.Add(s)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		tf, err := ParseTIFF(bytes.NewReader(data), int64(len(data)), 0)
		if err != nil {
			return
		}
		chain, err := tf.Chain()
		if err != nil {
			return
		}
		for _, d := range chain {
			var m Meta
			ReadMeta(d, &m)
			for _, s := range append(d.Sub(TagSubIFDs), d.Sub(TagExifIFD)...) {
				for _, tag := range s.Order {
					s.Floats(tag)
					s.String(tag)
				}
			}
			for _, tag := range d.Order {
				d.Floats(tag)
				d.Uints(tag)
				d.String(tag)
			}
		}
	})
}

// FuzzLJPEG exercises the lossless JPEG decoder (DNG, CR2).
func FuzzLJPEG(f *testing.F) {
	rng := rand.New(rand.NewSource(1))
	for _, nc := range []int{1, 2, 4} {
		for pred := 1; pred <= 7; pred += 3 {
			lens := make([][17]int, nc)
			for c := range lens {
				lens[c] = ljpegSkewLens
			}
			e := &ljpegEncoder{prec: 14, pred: pred, lens: lens}
			if nc == 2 {
				e.restartRows = 2
			}
			f.Add(e.encode(ljpegTestImage(rng, 9*5*nc, 14, true), 9, 5, nc))
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		j, pix, err := DecodeLJPEG(data)
		if err != nil {
			return
		}
		if len(pix) != j.Width*j.Height*j.Components {
			t.Fatalf("%d samples for %d×%d×%d", len(pix), j.Width, j.Height, j.Components)
		}
	})
}

// FuzzSonyLJPEG exercises the ARW lossless JPEG tile decoder.
func FuzzSonyLJPEG(f *testing.F) {
	rng := rand.New(rand.NewSource(1))
	frame := make([]uint16, 4*3*4)
	for i := range frame {
		frame[i] = uint16(rng.Intn(1 << 14))
	}
	f.Add(sonyEncodeLJPEG(4, 3, 4, 14, frame))
	f.Add(sonyEncodeLJPEG(2, 2, 1, 12, frame[:4]))
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, _, err := DecodeLJPEG(data); err != nil {
			return
		}
		im := &Image{W: 8, H: 6, Data: make([]uint16, 48)}
		sonyLJPEGTile(data, im, 0, 0, 8, 6)
	})
}

// FuzzCRX exercises the Canon CRX (CR3) wavelet decoder directly: the
// input is a CMP1 header followed by a sample.
func FuzzCRX(f *testing.F) {
	rng := rand.New(rand.NewSource(1))
	f.Add(append(cmp1Payload(64, 64, 64, 64, 14, 4, 0, 0), crxSeedSample(rng, 1024)...))
	f.Add(append(cmp1Payload(64, 64, 32, 64, 14, 4, 1, 3), crxSeedSample(rng, 1024)...))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 0x34 {
			return
		}
		hdr, err := parseCrxHeader(data[:0x34])
		if err != nil || hdr.fWidth*hdr.fHeight > 1<<20 {
			return
		}
		out := make([]uint16, hdr.fWidth*hdr.fHeight)
		crxDecode(hdr, data[0x34:], out)
	})
}

// FuzzBMFF exercises the ISOBMFF box reader and the CR3 container parser.
func FuzzBMFF(f *testing.F) {
	f.Add(cr3Seed(rand.New(rand.NewSource(1))))
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		parseCR3(r, int64(len(data)))
		decodeCR3(r, int64(len(data)), Options{MetaOnly: true})
	})
}

// TestAllocLimits checks the limits applied before pixel buffers are
// allocated (docs/security.md).
func TestAllocLimits(t *testing.T) {
	for _, c := range []struct {
		w, h, ch int
		size     int64
		ok       bool
	}{
		{6000, 4000, 1, 20 << 20, true},
		{65535, 65535, 1, 8 << 30, false}, // over a gigapixel
		{65536, 2, 1, 1 << 20, false},     // side too long
		{0, 10, 1, 1 << 20, false},
		{6000, 4000, 1, 1000, false}, // 24M samples from 1000 bytes
		{100, 100, 5, 1 << 20, false},
	} {
		if err := checkAlloc(c.w, c.h, c.ch, c.size); (err == nil) != c.ok {
			t.Errorf("checkAlloc(%d, %d, %d, %d) = %v", c.w, c.h, c.ch, c.size, err)
		}
	}
}
