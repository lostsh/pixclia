package raw

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"testing"
)

// Fuzz targets for the CRX and RawFormat 8 decoders. Besides the
// synthetic seeds, they take seeds derived at run time from the samples
// (RAWROOM_SAMPLES, RAWROOM_SAMPLES_EXTRA): a CR3 rebuilt around the small
// CRX track of each file, and RW2 files cut down to their first rows. The
// sample-derived seeds are never written to the repository.

// --- seeds derived from samples ----------------------------------------

// smallCRXTrack returns the CMP1 payload and image sample of the smallest
// CRX track of a CR3 file (the 1624×1080 preview raw of current bodies).
func smallCRXTrack(data []byte) (cmp1, sample []byte, err error) {
	f, err := parseCR3(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, err
	}
	best := -1
	for i, t := range f.tracks {
		if t.cmp1 == nil {
			continue
		}
		if best < 0 || t.hdr.fWidth*t.hdr.fHeight < f.tracks[best].hdr.fWidth*f.tracks[best].hdr.fHeight {
			best = i
		}
	}
	if best < 0 {
		return nil, nil, fmt.Errorf("no CRX track")
	}
	t := f.tracks[best]
	off, n, ok := t.sample(0)
	if !ok || off < 0 || n <= 0 || off+n > int64(len(data)) {
		return nil, nil, fmt.Errorf("bad sample")
	}
	return t.cmp1, data[off : off+n], nil
}

// cr3Around builds a minimal CR3 whose only CRX track has the given CMP1
// payload and sample.
func cr3Around(cmp1, sample []byte) []byte {
	be := binary.BigEndian
	w, h := be.Uint32(cmp1[8:]), be.Uint32(cmp1[12:])
	ftyp := box("ftyp", []byte("crx "), u32(1), []byte("crx isom"))
	build := func(mdatOff uint64) []byte {
		canon := uuidBox(cr3CanonUUID, box("CMT1", tiffIFD0("Canon", "Canon EOS Test", 1)))
		moov := box("moov", canon, trak(crawEntry(uint16(w), uint16(h), box("CMP1", cmp1)), mdatOff, uint64(len(sample))))
		return bytes.Join([][]byte{ftyp, moov, box("mdat", sample)}, nil)
	}
	file := build(0)
	return build(uint64(len(file) - len(sample)))
}

// Panasonic RawFormat 8 IFD0 tags whose layout the cut-down seeds rely
// on (observed in the files, see TestMiniRW2): 0x44 stripe data offsets
// and 0x46 stripe sizes in bits (uint16 count, then uint32 values), 0x48
// stripe heights (uint16 count, then uint16 values).
const (
	tagPanaC8StripeOffsets = 0x44
	tagPanaC8StripeBits    = 0x46
	tagPanaC8StripeHeights = 0x48
	tagPanaCropBottom      = 0x31
)

// miniRW2 cuts a RawFormat 8 file down to its first rows: IFD0 and the
// small tag values are kept, the embedded JPEGs dropped, and each stripe
// keeps only a little more data than its first rows need.
func miniRW2(data []byte, rows int) ([]byte, error) {
	tf, err := ParseTIFF(bytes.NewReader(data), int64(len(data)), 0)
	if err != nil {
		return nil, err
	}
	ifd, err := tf.IFD(tf.First)
	if err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	dataOff, ok := ifd.Uint(tagPanaRawDataOff)
	if !ok {
		return nil, fmt.Errorf("no raw data offset")
	}
	h, _ := ifd.Uint(tagPanaSensorHeight)
	// The kept prefix ends at the first large value (the JPEGs).
	prefix := int64(dataOff)
	for _, e := range ifd.Entries {
		size := int64(e.Count)
		if int(e.Type) < len(typeSize) {
			size *= int64(typeSize[e.Type])
		}
		if size > 64<<10 && e.Offset < prefix {
			prefix = e.Offset
		}
	}
	if prefix > 1<<20 || h == 0 || rows <= 0 || rows >= int(h) {
		return nil, fmt.Errorf("unexpected layout")
	}
	out := append([]byte(nil), data[:prefix]...)
	off := map[uint16]int64{}
	for tag, e := range ifd.Entries {
		if e.Offset+4 <= prefix {
			off[tag] = e.Offset
		}
	}
	// Drop the large values: count 0.
	ifdOff := int(ifd.Offset)
	for i := 0; i < int(le.Uint16(out[ifdOff:])); i++ {
		ent := ifdOff + 2 + 12*i
		cnt := int64(le.Uint32(out[ent+4:]))
		typ := le.Uint16(out[ent+2:])
		if int(typ) < len(typeSize) && cnt*int64(typeSize[typ]) > 64<<10 {
			le.PutUint32(out[ent+4:], 0)
		}
	}
	so, sb, sh := off[tagPanaC8StripeOffsets], off[tagPanaC8StripeBits], off[tagPanaC8StripeHeights]
	if so == 0 || sb == 0 || sh == 0 || off[tagPanaRawDataOff] == 0 || off[tagPanaSensorHeight] == 0 {
		return nil, fmt.Errorf("no stripe tags")
	}
	n := int(le.Uint16(out[so:]))
	if n < 1 || n > 12 {
		return nil, fmt.Errorf("%d stripes", n)
	}
	var chunks [][]byte
	for i := 0; i < n; i++ {
		o := int64(le.Uint32(out[so+2+4*int64(i):]))
		bits := int64(le.Uint32(out[sb+2+4*int64(i):]))
		sth := int64(le.Uint16(out[sh+2+2*int64(i):]))
		if sth == 0 || o <= 0 || o+bits/8 > int64(len(data)) {
			return nil, fmt.Errorf("stripe %d outside the file", i)
		}
		keep := bits/8*int64(rows)/sth*2 + 4096
		keep = min(keep, bits/8)
		chunks = append(chunks, data[o:o+keep])
	}
	pos := int64(len(out))
	le.PutUint32(out[off[tagPanaRawDataOff]:], uint32(pos))
	for i, c := range chunks {
		le.PutUint32(out[so+2+4*int64(i):], uint32(pos))
		le.PutUint32(out[sb+2+4*int64(i):], uint32(len(c)*8))
		le.PutUint16(out[sh+2+2*int64(i):], uint16(rows))
		out = append(out, c...)
		pos += int64(len(c))
	}
	le.PutUint16(out[off[tagPanaSensorHeight]:], uint16(rows))
	for _, tag := range []uint16{tagPanaBottomBorder, tagPanaCropBottom} {
		if o, ok := off[tag]; ok && int(le.Uint16(out[o:])) > rows {
			le.PutUint16(out[o:], uint16(rows))
		}
	}
	return out, nil
}

// sampleSeeds returns the sample-derived seeds (nil without samples).
// kind is "cr3" (minimal CR3 files), "crx" (CMP1 payload + sample, the
// FuzzCRX input format) or "rw2" (cut-down RawFormat 8 files).
func sampleSeeds(kind string) [][]byte {
	list, _ := listSamples(true)
	var seeds [][]byte
	for _, s := range list {
		data, err := os.ReadFile(s.path)
		if err != nil {
			continue
		}
		switch {
		case s.kind == "CR3" && kind != "rw2":
			cmp1, sample, err := smallCRXTrack(data)
			if err != nil {
				continue
			}
			if kind == "cr3" {
				seeds = append(seeds, cr3Around(cmp1, sample))
			} else {
				seeds = append(seeds, append(append([]byte(nil), cmp1[:cmp1Size]...), sample...))
			}
		case s.kind == "RW2" && kind == "rw2":
			for _, rows := range []int{2, 16} {
				if m, err := miniRW2(data, rows); err == nil {
					seeds = append(seeds, m)
				}
			}
		}
	}
	return seeds
}

// TestMiniRW2 checks the cut-down RawFormat 8 seeds: decoding the first
// rows of each stripe gives the first rows of the full image. It needs
// the samples.
func TestMiniRW2(t *testing.T) {
	for _, s := range decodeSamples(t, true) {
		if s.kind != "RW2" {
			continue
		}
		t.Run(s.name, func(t *testing.T) {
			data := mustRead(t, s.path)
			full, err := Decode(bytes.NewReader(data), int64(len(data)), Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, rows := range []int{2, 16, 64} {
				m, err := miniRW2(data, rows)
				if err != nil {
					t.Fatalf("miniRW2: %v", err)
				}
				im, err := Decode(bytes.NewReader(m), int64(len(m)), Options{})
				if err != nil {
					t.Fatalf("%d rows (%d bytes): %v", rows, len(m), err)
				}
				if im.W != full.W || im.H != rows {
					t.Fatalf("%d rows: %d×%d", rows, im.W, im.H)
				}
				for i, v := range im.Data {
					if v != full.Data[i] {
						t.Fatalf("%d rows: x=%d y=%d got %d, full decode %d", rows, i%im.W, i/im.W, v, full.Data[i])
					}
				}
			}
		})
	}
}

// --- targets ----------------------------------------------------------

// FuzzCRXSamples is FuzzCRX (CMP1 payload then sample data, decoded with
// crxDecode) seeded with the small CRX tracks of the samples, which decode
// fully, and synthetic C-RAW and lossless headers.
func FuzzCRXSamples(f *testing.F) {
	rng := rand.New(rand.NewSource(2))
	f.Add(append(cmp1Payload(64, 64, 64, 64, 14, 4, 0, 0), crxSeedSample(rng, 1024)...))
	f.Add(append(cmp1Payload(128, 96, 64, 96, 14, 4, 2, 3), crxSeedSample(rng, 2048)...))
	f.Add(append(cmp1PayloadEnc(64, 64, 64, 64, 14, 4, 0, 3, 0), crxSeedSample(rng, 1024)...))
	for _, s := range sampleSeeds("crx") {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < cmp1Size {
			return
		}
		hdr, err := parseCrxHeader(data[:cmp1Size])
		if err != nil || hdr.fWidth*hdr.fHeight > 1<<22 {
			return
		}
		out := make([]uint16, hdr.fWidth*hdr.fHeight)
		crxDecode(hdr, data[cmp1Size:], out)
	})
}

// FuzzPanaC8 drives the RawFormat 8 entry points directly on a whole RW2
// file: panaC8ReadTags on IFD0, then panaC8Decode with the rw2Info the
// container would build.
func FuzzPanaC8(f *testing.F) {
	f.Add(rw2Seed(8, rand.New(rand.NewSource(1))))
	for _, s := range sampleSeeds("rw2") {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		size := int64(len(data))
		tf, err := ParseTIFF(r, size, 0)
		if err != nil {
			return
		}
		ifd0, err := tf.IFD(tf.First)
		if err != nil {
			return
		}
		u := func(tag uint16, def int) int {
			if v, ok := ifd0.Uint(tag); ok {
				return int(v)
			}
			return def
		}
		in := rw2Info{
			w: u(tagPanaSensorWidth, 0), h: u(tagPanaSensorHeight, 0), bps: u(tagPanaBitsPerSmp, 12),
			format: 8, cfaPat: u(tagPanaCFAPattern, 1), r: r, size: size, ifd0: ifd0,
		}
		if v, ok := ifd0.Uint(TagStripOffsets); ok && v != 0xffffffff && v != 0 {
			in.dataOff = int64(v)
		} else if v, ok := ifd0.Uint(tagPanaRawDataOff); ok {
			in.dataOff = int64(v)
		}
		tags, err := panaC8ReadTags(ifd0)
		if err != nil {
			return
		}
		if in.w <= 0 || in.h <= 0 || in.w*in.h > 1<<22 {
			return
		}
		in.c8 = tags
		panaC8Decode(&in, make([]uint16, in.w*in.h))
	})
}

// FuzzDecodeTargets runs whole files through raw.Decode like FuzzDecode,
// seeded with CR3 and RawFormat 8 files, and also fails on a panic that
// raw.Decode recovered (it hides a decoder bug).
func FuzzDecodeTargets(f *testing.F) {
	rng := rand.New(rand.NewSource(1))
	f.Add(cr3Seed(rng))
	f.Add(rw2Seed(8, rng))
	f.Add(cr3Around(cmp1Payload(128, 96, 64, 96, 14, 4, 0, 3), crxSeedSample(rng, 2048)))
	for _, k := range []string{"cr3", "rw2"} {
		for _, s := range sampleSeeds(k) {
			f.Add(s)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		im, err := Decode(r, int64(len(data)), Options{MetaOnly: true})
		if recoveredPanic(err) {
			t.Fatal(err)
		}
		if err != nil {
			return
		}
		checkImage(t, im, true)
		if im.W*im.H > 1<<22 {
			return
		}
		full, err := Decode(r, int64(len(data)), Options{})
		if recoveredPanic(err) {
			t.Fatal(err)
		}
		if err == nil {
			checkImage(t, full, false)
			if full.W != im.W || full.H != im.H {
				t.Fatalf("decoded %d×%d, MetaOnly %d×%d", full.W, full.H, im.W, im.H)
			}
		}
	})
}
