package raw

import (
	"bytes"
	"errors"
	"image"
	"math/rand"
	"testing"
)

// buildCR2 writes a minimal CR2: IFD0 (JPEG preview, orientation, EXIF
// with a Canon maker note), IFD1, IFD2 and IFD3 holding pix (w×h) as a
// two-component lossless JPEG stream cut into slices.
func buildCR2(t *testing.T, pix []uint16, w, h int, slices []int, colorData []uint16, srawType uint16) []byte {
	t.Helper()
	b := newTIFFBuilder("II*\x00\x10\x00\x00\x00CR\x02\x00")
	// Reorder the samples into stream order: slice by slice, row by row.
	var stream []uint16
	x0 := 0
	for _, sw := range slices {
		for y := 0; y < h; y++ {
			stream = append(stream, pix[y*w+x0:y*w+x0+sw]...)
		}
		x0 += sw
	}
	const nc, fw = 2, 4
	ljpeg := (&ljpegEncoder{prec: 14, pred: 1, lens: [][17]int{ljpegSkewLens, ljpegFlatLens}}).encode(stream, fw, len(stream)/(fw*nc), nc)
	rawOff := b.blob(ljpeg)
	preview := b.blob([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0, 0})
	sensor := make([]uint16, 17)
	sensor[1], sensor[2] = uint16(w), uint16(h)
	sensor[5], sensor[6], sensor[7], sensor[8] = 8, 2, uint16(w-1), uint16(h-1)
	mn := b.ifd([]tiffEntry{
		eShorts(canonTagSensor, sensor...),
		eShorts(canonTagColorData, colorData...),
	}, 0)
	exif := b.ifd([]tiffEntry{{tag: TagMakerNote, typ: TUndefined, count: 100, at: mn}}, 0)
	ifd3 := b.ifd([]tiffEntry{
		eShorts(TagCompression, 6),
		eLongs(TagStripOffsets, rawOff),
		eLongs(TagStripByteCounts, uint32(len(ljpeg))),
		eShorts(cr2TagSlices, uint16(len(slices)-1), uint16(slices[0]), uint16(slices[len(slices)-1])),
		eShorts(cr2TagSRawType, srawType),
	}, 0)
	ifd2 := b.ifd([]tiffEntry{eLongs(TagImageWidth, 1)}, ifd3)
	ifd1 := b.ifd([]tiffEntry{eLongs(TagImageWidth, 1)}, ifd2)
	ifd0 := b.ifd([]tiffEntry{
		eBytes(TagMake, TASCII, []byte("Canon\x00")),
		eShorts(TagOrientation, 8),
		eLongs(TagStripOffsets, preview),
		eLongs(TagStripByteCounts, 6),
		eLongs(TagExifIFD, exif),
	}, ifd1)
	return b.finish(ifd0)
}

func TestCR2Synthetic(t *testing.T) {
	rng := rand.New(rand.NewSource(6))
	w, h := 16, 10
	slices := []int{6, 6, 4}
	pix := ljpegTestImage(rng, w*h, 14, true)
	// Masked columns 0..7 at black 100/101/102/103 per CFA position.
	for y := 0; y < h; y++ {
		for x := 0; x < 8; x++ {
			pix[y*w+x] = uint16(100 + (y&1)*2 + x&1)
		}
	}
	// ColorData version 11 (7D Mark II layout): WB at 63, per-channel
	// black at 504..507, normal and specular white at 508, 509.
	cd := make([]uint16, 1316)
	cd[0] = 11
	copy(cd[63:], []uint16{2048, 1024, 1024, 1536})
	copy(cd[504:], []uint16{128, 128, 128, 128, 12000, 13000})
	data := buildCR2(t, pix, w, h, slices, cd, 1)
	if Detect(bytes.NewReader(data), int64(len(data))) != "CR2" {
		t.Fatal("not detected as CR2")
	}
	im := decodeBytes(t, data)
	checkPix(t, "CR2", im.Data, pix)
	if im.W != w || im.H != h || im.Crop != image.Rect(8, 2, 16, 10) {
		t.Errorf("size %dx%d crop %v", im.W, im.H, im.Crop)
	}
	if im.WB != [3]float32{2, 1, 1.5} || im.White != 13000 || im.Orientation != 8 || im.PreviewLength != 6 {
		t.Errorf("WB %v white %v orientation %d preview %d", im.WB, im.White, im.Orientation, im.PreviewLength)
	}
	// Black from columns 2..3 (left half of the 8-column border).
	if im.Black[0] != 100 || im.Black[1] != 101 || im.Black[2] != 102 || im.Black[3] != 103 {
		t.Errorf("black %v", im.Black[:4])
	}

	if _, err := Decode(bytes.NewReader(buildCR2(t, pix, w, h, slices, cd, 4)), int64(len(data)), Options{}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("sRAW: %v", err)
	}
}

func TestSamplesCR2(t *testing.T) {
	checkSamples(t, []sampleCase{
		{File: "Canon_EOS_5D_Mark_IV__B13A0729.CR2", W: 6880, H: 4544, C: 1, Crop: image.Rect(148, 54, 6868, 4534),
			Black: [4]float32{512.129, 511.80502, 512.0104, 511.83084}, White: 14008, WB: [3]float32{2013.0 / 1024, 1, 1524.0 / 1024}, Orientation: 1,
			Hash: 0xf62ee9b96976b2cf, PreviewLength: 2096284},
		{File: "Canon_EOS_7D_Mark_II__capture000106.cr2", W: 5568, H: 3708, C: 1, Crop: image.Rect(84, 50, 5556, 3698),
			Black: [4]float32{2047.184, 2046.9319, 2047.0856, 2047.3687}, White: 12277, WB: [3]float32{2158.0 / 1024, 1, 1606.0 / 1024}, Orientation: 1,
			Hash: 0x45446618a1694540, PreviewLength: 806216},
	})
}
