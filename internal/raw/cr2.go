package raw

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
)

// Canon CR2, written from Laurent Clévy's CR2 documentation
// (http://lclevy.free.fr/cr2/) and the ExifTool Canon tag tables.
//
// A CR2 file is a little-endian TIFF with "CR" 2 0 after the header. IFD0
// holds the full-size JPEG preview, IFD1 a thumbnail, IFD2 a small RGB
// image and IFD3 the raw data: one lossless JPEG stream whose samples, read
// in order, fill vertical slices of the sensor image (tag 0xC640 gives the
// slice count, the slice width and the width of the last slice). The Canon
// maker note supplies the sensor crop (SensorInfo), the white balance and
// the white level (ColorData). Black is measured on the masked columns to
// the left of the sensor area, as LibRaw does.
//
// sRAW/mRAW (YCbCr, subsampled lossless JPEG) is not implemented.

// CR2 and Canon maker-note tags.
const (
	cr2TagSlices      = 0xC640
	cr2TagSRawType    = 0xC6C5 // 1 for a normal raw, other values for sRAW/mRAW
	canonTagSensor    = 0x00E0
	canonTagColorData = 0x4001
)

func init() {
	Register(Format{Name: "CR2", Sniff: sniffCR2, Decode: decodeCR2, Priority: 90})
}

func sniffCR2(head []byte, _ io.ReaderAt, _ int64) bool {
	return len(head) >= 12 && string(head[:4]) == "II*\x00" && string(head[8:11]) == "CR\x02"
}

func decodeCR2(r io.ReaderAt, size int64, opt Options) (*Image, error) {
	t, err := ParseTIFF(r, size, 0)
	if err != nil {
		return nil, err
	}
	chain, err := t.Chain()
	if err != nil {
		return nil, err
	}
	if len(chain) < 4 {
		return nil, fmt.Errorf("CR2: %d IFDs, want 4", len(chain))
	}
	ifd0, rawIFD := chain[0], chain[3]
	if v, ok := rawIFD.Uint(cr2TagSRawType); ok && v != 1 {
		return nil, fmt.Errorf("%w: Canon sRAW/mRAW", ErrUnsupported)
	}
	offs, cnts := rawIFD.Uints(TagStripOffsets), rawIFD.Uints(TagStripByteCounts)
	if len(offs) < 1 || len(cnts) < 1 || int64(offs[0])+int64(cnts[0]) > size {
		return nil, errors.New("CR2: missing raw strip")
	}
	data := make([]byte, cnts[0])
	if _, err := r.ReadAt(data, int64(offs[0])); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	j, err := ParseLJPEG(data)
	if err != nil {
		return nil, fmt.Errorf("CR2: %w", err)
	}
	if opt.MetaOnly {
		data = nil
	}
	// Slice layout: n slices of width w, then one of width last.
	jw := j.Width * j.Components
	slices := []int{jw}
	if s := rawIFD.Uints(cr2TagSlices); len(s) == 3 && s[0] < 256 && s[1] > 0 && s[2] > 0 && s[1] <= MaxSide && s[2] <= MaxSide {
		slices = slices[:0]
		for i := uint32(0); i < s[0]; i++ {
			slices = append(slices, int(s[1]))
		}
		slices = append(slices, int(s[2]))
	}
	w := 0
	for _, s := range slices {
		w += s
	}
	total := jw * j.Height
	if w == 0 || total%w != 0 {
		return nil, fmt.Errorf("CR2: slices %v do not tile %d samples", slices, total)
	}
	im := &Image{W: w, H: total / w, Channels: 1, Crop: image.Rect(0, 0, w, total/w)}
	// CR2 sensors are RGGB from (0, 0) of the raw data (ExifTool's
	// CR2CFAPattern, tag 0xC5E0, reads 1 = RGGB on the bodies seen).
	_ = im.SetBayer("RGGB")
	im.Meta.Format = "CR2"
	im.Meta.Compression = "lossless JPEG"
	im.Meta.BitsPerSample = j.Precision
	ReadMeta(ifd0, &im.Meta)
	if o, ok := ifd0.Uint(TagOrientation); ok && o >= 1 && o <= 8 {
		im.Orientation = int(o)
	}
	if po, pl := ifd0.Uints(TagStripOffsets), ifd0.Uints(TagStripByteCounts); len(po) == 1 && len(pl) == 1 {
		im.PreviewOffset, im.PreviewLength = int64(po[0]), int64(pl[0])
	}
	im.White = float32(int(1)<<j.Precision - 1)
	cr2MakerNote(t, ifd0, im)

	if !opt.MetaOnly {
		if err := checkAlloc(im.W, im.H, 1, int64(len(data))); err != nil {
			return nil, err
		}
		im.Data = make([]uint16, im.W*im.H)
		if err := cr2Decode(j, im, slices); err != nil {
			return nil, err
		}
		cr2MaskedBlack(im)
	}
	return im, nil
}

// cr2Decode decodes the lossless JPEG stream into the slices: the stream
// fills slice 0 top to bottom, row by row, then slice 1, and so on.
func cr2Decode(j *LJPEG, im *Image, slices []int) error {
	k, x0, sy, sx := 0, 0, 0, 0 // current slice, its left column, row and column in it
	return j.DecodeRows(func(_ int, row []uint16) {
		for len(row) > 0 && k < len(slices) {
			sw := slices[k]
			n := min(sw-sx, len(row))
			copy(im.Data[sy*im.W+x0+sx:][:n], row[:n])
			row = row[n:]
			if sx += n; sx == sw {
				sx = 0
				if sy++; sy == im.H {
					sy, x0, k = 0, x0+sw, k+1
				}
			}
		}
	})
}

// cr2MakerNote reads the sensor crop, white balance and white level from
// the Canon maker note.
func cr2MakerNote(t *TIFF, ifd0 *IFD, im *Image) {
	var mn *IFD
	for _, ex := range ifd0.Sub(TagExifIFD) {
		if e, ok := ex.Entries[TagMakerNote]; ok {
			// The Canon maker note is a bare IFD whose offsets are relative
			// to the start of the TIFF structure.
			if d, err := t.IFD(e.Offset - t.Base); err == nil {
				mn = d
			}
		}
	}
	if mn == nil {
		return
	}
	// SensorInfo (ExifTool Canon::SensorInfo): 1 width, 2 height, 5..8 the
	// left, top, right and bottom borders of the image area (inclusive).
	if s := mn.Uints(canonTagSensor); len(s) > 8 {
		r := image.Rect(int(s[5]), int(s[6]), int(s[7])+1, int(s[8])+1).Intersect(image.Rect(0, 0, im.W, im.H))
		if !r.Empty() {
			im.Crop = r
		}
	}
	if b, ok := mn.Bytes(canonTagColorData); ok {
		cd := make([]int16, len(b)/2)
		for i := range cd {
			cd[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
		}
		canonColorData(cd, im)
	}
}

// canonColorData extracts WB_RGGBLevelsAsShot and SpecularWhiteLevel from
// the ColorData array (int16 units). The layout depends on the ColorData
// version, identified by the array length for the oldest bodies and by
// ColorDataVersion (element 0) for the others. Offsets come from ExifTool's
// Canon ColorData1..10 tables:
//
//	length 582 (20D, 350D)                 WB at 25
//	length 653 (1D/1Ds Mark II)            WB at 34
//	length 5120 (PowerShot, EOS M)         WB at 71
//	version 16-19 (90D, M50, R, RP, ...)   WB at 71, white at 797
//	version 32-33 (R5, R6, 1D X III)       WB at 85, white at 811
//	version 34, 48+ (R3, R7, ...)          WB at 105
//	otherwise (5D ... 5D Mark IV, 7D II)   WB at 63; white at 697/720/724
//	                                       (v2-9), 484 (v10, 600D/1200D),
//	                                       509/733 (v10-11), 561/783 (v12-15)
//
// Where several white-level offsets exist for one version (they depend on
// the model), the candidate is accepted only if the four per-channel black
// levels before it and the normal white level are consistent with it.
func canonColorData(cd []int16, im *Image) {
	if len(cd) < 1 {
		return
	}
	ver := int(cd[0])
	wb := 63
	var white []int
	switch {
	case len(cd) == 582:
		wb = 25
	case len(cd) == 653:
		wb = 34
	case len(cd) == 5120:
		wb = 71
	case ver >= 16 && ver <= 19:
		wb, white = 71, []int{797}
	case ver == 32 || ver == 33:
		wb, white = 85, []int{811}
	case ver == 34 || ver >= 48:
		wb = 105
	case ver >= 2 && ver <= 9:
		white = []int{697, 720, 724}
	case ver == 10 && (len(cd) == 1273 || len(cd) == 1275):
		white = []int{484}
	case ver == 10 || ver == 11:
		white = []int{509, 733}
	case ver >= 12 && ver <= 15:
		white = []int{561, 783}
	}
	if wb+3 < len(cd) {
		rr, g1, g2, bb := float32(cd[wb]), float32(cd[wb+1]), float32(cd[wb+2]), float32(cd[wb+3])
		if rr > 0 && g1 > 0 && g2 > 0 && bb > 0 {
			g := (g1 + g2) / 2
			im.WB = [3]float32{rr / g, 1, bb / g}
		}
	}
	for _, i := range white {
		if i >= len(cd) || i < 5 {
			continue
		}
		spec, norm := int(cd[i]), int(cd[i-1])
		lo, hi := int(cd[i-5]), int(cd[i-5])
		for _, v := range cd[i-5 : i-1] {
			lo, hi = min(lo, int(v)), max(hi, int(v))
		}
		if lo >= 64 && hi-lo < 64 && hi+1024 < norm && norm <= spec && spec < 1<<16 {
			im.White = float32(spec)
			// Canon's per-channel black, in R G G B order; refined from
			// the masked pixels when the data is decoded.
			k := 0
			for y := 0; y < 2; y++ {
				for x := 0; x < 2; x++ {
					c := im.CFA[y][x]
					switch {
					case c == R:
						im.Black[y*2+x] = float32(cd[i-5])
					case c == B:
						im.Black[y*2+x] = float32(cd[i-2])
					default:
						im.Black[y*2+x] = float32(cd[i-4+k])
						k++
					}
				}
			}
			break
		}
	}
}

// cr2MaskedBlack measures the black level of each CFA position as the
// mean of the optically masked columns left of the image area, over the
// image rows. Nothing is changed when there is no masked area.
//
// SensorInfo's left border is not where the masked area ends: a band of
// exposed but cropped columns (12 on the 5D Mark IV and 7D Mark II) lies
// between the two. Only the left half of the border is used, which stays
// well inside the masked columns.
func cr2MaskedBlack(im *Image) {
	const skip = 2 // the outermost columns are sometimes unreliable
	x0, x1 := skip, im.Crop.Min.X/2
	if x1-x0 < 2 {
		return
	}
	var sum [4]float64
	var n [4]int
	for y := im.Crop.Min.Y; y < im.Crop.Max.Y; y++ {
		row := im.Data[y*im.W:]
		for x := x0; x < x1; x++ {
			c := (y&1)*2 + x&1
			sum[c] += float64(row[x])
			n[c]++
		}
	}
	for c := range 4 {
		im.Black[c] = float32(sum[c] / float64(n[c]))
	}
}
