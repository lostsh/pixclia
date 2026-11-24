package raw

import (
	"fmt"
	"image"
	"io"
	"runtime"
	"strings"
	"sync"
)

// Sony ARW: a TIFF file whose IFD0 holds the preview and whose SubIFD holds
// the CFA data. Tag numbers and meanings come from the TIFF 6.0 and DNG
// specifications and from ExifTool's Sony tag documentation
// (exiftool.org/TagNames/Sony.html); everything else was established by
// black-box comparison with LibRaw 0.22.
//
// Three encodings are handled:
//
//   - Compression 1: uncompressed, one little-endian 16-bit word per
//     photosite (12- or 14-bit data).
//   - Compression 32767 with one byte per photosite: "ARW2" lossy
//     compression, see sony_arw2.go.
//   - Compression 7: lossless JPEG tiles (ILCE-1, ILCE-7M4 and later), see
//     sony_ljpeg.go (tile placement) and ljpeg.go.
//
// Older ARW 1.0 files (DSLR-A100) and the encrypted SR2 metadata are not
// handled: every body since about 2012 repeats black level, white balance
// and white level in clear in the raw IFD.

// Sony tags in the raw IFD (ExifTool: Sony SR2SubIFD / raw IFD).
const (
	tagSonyRawFileType    = 0x7000
	tagSonyToneCurve      = 0x7010
	tagSonyBlackLevel     = 0x7300 // RGGB, older bodies
	tagSonyWBGRBG         = 0x7303 // WB_GRBGLevels
	tagSonyBlackLevel2    = 0x7310 // RGGB
	tagSonyWBRGGB         = 0x7313 // WB_RGGBLevels
	tagSonyCropTopLeft    = 0x74c7 // x, y
	tagSonyCropSize       = 0x74c8 // w, h
	tagSonyWhiteLevel     = 0x787f // linearity limits (R, G, B)
	arwTagDNGVersion      = 0xc612
	arwTagWhiteLevel      = 0xc61d
	arwTagDefaultCropOrig = 0xc61f
	arwTagDefaultCropSize = 0xc620
	arwPhotometricCFA     = 32803
	sonyCompressionARW2   = 32767
)

func init() {
	Register(Format{Name: "ARW", Sniff: sniffARW, Decode: decodeARW, Priority: 5})
}

// sniffARW accepts TIFF files (magic 42) whose Make is SONY and that are
// not DNGs (Sony cameras do not write DNG, but converted files keep Make).
func sniffARW(head []byte, r io.ReaderAt, size int64) bool {
	_, magic, ok := IsTIFFHeader(head)
	if !ok || magic != 42 {
		return false
	}
	t, err := ParseTIFF(r, size, 0)
	if err != nil {
		return false
	}
	ifd0, err := t.IFD(t.First)
	if err != nil || ifd0.Has(arwTagDNGVersion) {
		return false
	}
	return strings.HasPrefix(strings.ToUpper(ifd0.String(TagMake)), "SONY")
}

// arwRawIFD finds the IFD holding the CFA data: the largest IFD with a CFA
// photometric interpretation (or Sony's raw-file-type tag) among the IFD0
// chain and their SubIFDs.
func arwRawIFD(chain []*IFD) *IFD {
	var best *IFD
	bestArea := uint64(0)
	consider := func(d *IFD) {
		ph, _ := d.Uint(TagPhotometric)
		if ph != arwPhotometricCFA && !d.Has(tagSonyRawFileType) {
			return
		}
		w, _ := d.Uint(TagImageWidth)
		h, _ := d.Uint(TagImageLength)
		if a := uint64(w) * uint64(h); a > bestArea {
			best, bestArea = d, a
		}
	}
	for _, d := range chain {
		consider(d)
		for _, s := range d.Sub(TagSubIFDs) {
			consider(s)
		}
	}
	return best
}

func decodeARW(r io.ReaderAt, size int64, opt Options) (*Image, error) {
	t, err := ParseTIFF(r, size, 0)
	if err != nil {
		return nil, err
	}
	chain, err := t.Chain()
	if err != nil {
		return nil, err
	}
	ifd0 := chain[0]
	rd := arwRawIFD(chain)
	if rd == nil {
		return nil, fmt.Errorf("no raw image IFD: %w", ErrUnsupported)
	}
	w32, _ := rd.Uint(TagImageWidth)
	h32, _ := rd.Uint(TagImageLength)
	w, h := int(w32), int(h32)
	if w <= 0 || h <= 0 || w > 1<<16 || h > 1<<16 {
		return nil, fmt.Errorf("bad raw size %d×%d", w, h)
	}
	comp, _ := rd.Uint(TagCompression)
	bps, _ := rd.Uint(TagBitsPerSample)

	im := &Image{W: w, H: h, Channels: 1}
	im.Meta.Format = "ARW"
	im.Meta.BitsPerSample = int(bps)
	ReadMeta(ifd0, &im.Meta)
	if o, ok := ifd0.Uint(TagOrientation); ok {
		im.Orientation = int(o)
	}
	arwCFA(rd, im)
	arwLevels(rd, im)
	arwCrop(rd, im)
	im.PreviewOffset, im.PreviewLength = arwLargestJPEG(chain, rd)

	// Pick the decoder.
	var decode func() error
	switch comp {
	case 1:
		im.Meta.Compression = "uncompressed"
		decode = func() error { return arwUncompressed(rd, im) }
	case sonyCompressionARW2:
		off, cnt := arwStrip(rd)
		if cnt < int64(w)*int64(h) {
			return nil, fmt.Errorf("ARW 1.0 compression: %w", ErrUnsupported)
		}
		im.Meta.Compression = "Sony ARW2 lossy (8 bit/px, tone curve)"
		im.Meta.BitsPerSample = 14
		decode = func() error { return sonyARW2(rd, im, off) }
	case 7:
		im.Meta.Compression = "lossless JPEG tiles"
		decode = func() error { return sonyLosslessTiles(rd, im) }
	default:
		return nil, fmt.Errorf("compression %d: %w", comp, ErrUnsupported)
	}
	if opt.MetaOnly {
		return im, nil
	}
	if err := checkAlloc(w, h, 1, size); err != nil {
		return nil, err
	}
	im.Data = make([]uint16, w*h)
	if err := decode(); err != nil {
		return nil, err
	}
	return im, nil
}

// arwStrip returns the offset and total length of the (single) strip.
func arwStrip(d *IFD) (int64, int64) {
	offs := d.Uints(TagStripOffsets)
	cnts := d.Uints(TagStripByteCounts)
	if len(offs) == 0 || len(cnts) == 0 {
		return 0, 0
	}
	var total int64
	for _, c := range cnts {
		total += int64(c)
	}
	return d.T.Base + int64(offs[0]), total
}

// arwCFA reads CFARepeatPatternDim / CFAPattern (TIFF-EP tags, 0 = R,
// 1 = G, 2 = B). Sony always writes RGGB, which is the fallback.
func arwCFA(d *IFD, im *Image) {
	im.SetBayer("RGGB")
	dim := d.Uints(TagCFARepeatDim)
	pat, ok := d.Bytes(TagCFAPattern)
	if len(dim) != 2 || !ok || dim[0] != 2 || dim[1] != 2 || len(pat) < 4 {
		return
	}
	for i := 0; i < 4; i++ {
		if pat[i] > 2 {
			return
		}
	}
	for i := 0; i < 4; i++ {
		im.CFA[i/2][i%2] = pat[i]
	}
}

// arwSetRGGB maps four values given in R, G, G, B order (Sony's order for
// black levels and WB) onto the CFA positions: the first G is the one
// sharing a row with R, the second the one sharing a row with B.
func arwSetRGGB(im *Image, v [4]float32) {
	for y := 0; y < 2; y++ {
		rowHasR := im.CFA[y][0] == R || im.CFA[y][1] == R
		for x := 0; x < 2; x++ {
			var b float32
			switch im.CFA[y][x] {
			case R:
				b = v[0]
			case B:
				b = v[3]
			default:
				if rowHasR {
					b = v[1]
				} else {
					b = v[2]
				}
			}
			im.Black[y*2+x] = b
		}
	}
}

// arwLevels fills black, white and as-shot white balance from the raw IFD.
func arwLevels(d *IFD, im *Image) {
	black := [4]float32{512, 512, 512, 512}
	for _, tag := range []uint16{tagSonyBlackLevel2, tagSonyBlackLevel} {
		if v := d.Floats(tag); len(v) == 4 {
			for i := range black {
				black[i] = float32(v[i])
			}
			break
		}
	}
	arwSetRGGB(im, black)

	switch {
	case d.Has(arwTagWhiteLevel):
		v, _ := d.Float(arwTagWhiteLevel)
		im.White = float32(v)
	case d.Has(tagSonyWhiteLevel):
		v, _ := d.Float(tagSonyWhiteLevel)
		im.White = float32(v)
	default:
		// Sony scales 12-bit data to the 14-bit range.
		im.White = 16383
	}

	if v := d.Floats(tagSonyWBRGGB); len(v) == 4 && v[1] > 0 {
		im.WB = [3]float32{float32(v[0] / v[1]), 1, float32(v[3] / v[1])}
	} else if v := d.Floats(tagSonyWBGRBG); len(v) == 4 && v[0] > 0 {
		im.WB = [3]float32{float32(v[1] / v[0]), 1, float32(v[2] / v[0])}
	}
}

// arwCrop uses Sony's crop tags (x, y then w, h), which LibRaw also
// prefers, and falls back to DNG DefaultCropOrigin/Size. The two disagree
// on some bodies (ILCE-7RM4: x 0 vs 32); neither marks masked pixels.
func arwCrop(d *IFD, im *Image) {
	im.Crop = image.Rect(0, 0, im.W, im.H)
	for _, tags := range [][2]uint16{{tagSonyCropTopLeft, tagSonyCropSize}, {arwTagDefaultCropOrig, arwTagDefaultCropSize}} {
		o, s := d.Uints(tags[0]), d.Uints(tags[1])
		if len(o) != 2 || len(s) != 2 {
			continue
		}
		c := image.Rect(int(o[0]), int(o[1]), int(o[0]+s[0]), int(o[1]+s[1]))
		if c.Empty() || !c.In(image.Rect(0, 0, im.W, im.H)) {
			continue
		}
		im.Crop = c
		return
	}
}

// arwLargestJPEG returns the largest JPEG stored in the IFD chain (or
// their SubIFDs) other than the raw IFD: JPEGInterchangeFormat pairs and
// single-strip JPEG-compressed images.
func arwLargestJPEG(chain []*IFD, rawIFD *IFD) (int64, int64) {
	var off, length int64
	try := func(d *IFD) {
		if rawIFD != nil && d.T == rawIFD.T && d.Offset == rawIFD.Offset {
			return
		}
		var o, l int64
		if a, ok := d.Uint(TagJPEGIFOffset); ok {
			b, _ := d.Uint(TagJPEGIFByteCount)
			o, l = int64(a), int64(b)
		} else if c, _ := d.Uint(TagCompression); c == 6 || c == 7 {
			so, sc := d.Uints(TagStripOffsets), d.Uints(TagStripByteCounts)
			if len(so) == 1 && len(sc) == 1 {
				o, l = int64(so[0]), int64(sc[0])
			}
		}
		o += d.T.Base
		if l > length && o > 0 && o+l <= d.T.Size {
			off, length = o, l
		}
	}
	for _, d := range chain {
		try(d)
		for _, s := range d.Sub(TagSubIFDs) {
			try(s)
		}
	}
	return off, length
}

// arwUncompressed reads one 16-bit word per photosite in the file's byte
// order. The values are stored as is (12-bit bodies already write them
// scaled to the 14-bit range, as LibRaw also leaves them).
func arwUncompressed(d *IFD, im *Image) error {
	off, cnt := arwStrip(d)
	need := int64(im.W) * int64(im.H) * 2
	if cnt < need {
		return fmt.Errorf("uncompressed strip has %d bytes, need %d: %w", cnt, need, ErrUnsupported)
	}
	order, w := d.T.Order, im.W
	return arwReadRows(d.T.R, off, 2*w, im.H, func(y0, y1 int, buf []byte) {
		out := im.Data[y0*w : y1*w]
		for i := range out {
			out[i] = order.Uint16(buf[2*i:])
		}
	})
}

// arwReadRows reads h rows of rowBytes bytes each, starting at off, and
// hands them to fn in chunks of whole rows. The workers read their own
// chunks with ReadAt, so I/O (usually page-cache copies) runs in parallel
// with decoding and no buffer the size of the strip is needed.
func arwReadRows(r io.ReaderAt, off int64, rowBytes, h int, fn func(y0, y1 int, buf []byte)) error {
	chunk := (1 << 20) / rowBytes
	if chunk < 1 {
		chunk = 1
	}
	var (
		mu       sync.Mutex
		firstErr error
	)
	arwParallel((h+chunk-1)/chunk, func(c0, c1 int) {
		buf := make([]byte, chunk*rowBytes)
		for c := c0; c < c1; c++ {
			y0 := c * chunk
			y1 := min(y0+chunk, h)
			b := buf[:(y1-y0)*rowBytes]
			if _, err := r.ReadAt(b, off+int64(y0)*int64(rowBytes)); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("reading raw rows %d-%d: %w", y0, y1, err)
				}
				mu.Unlock()
				return
			}
			fn(y0, y1, b)
		}
	})
	return firstErr
}

// arwParallel runs fn over [0, n) split into contiguous chunks, one per
// CPU. Used by both the Sony and Panasonic decoders.
func arwParallel(n int, fn func(lo, hi int)) {
	workers := runtime.GOMAXPROCS(0)
	if workers > n {
		workers = n
	}
	if workers <= 1 {
		fn(0, n)
		return
	}
	var wg sync.WaitGroup
	for k := 0; k < workers; k++ {
		lo, hi := n*k/workers, n*(k+1)/workers
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(lo, hi)
		}()
	}
	wg.Wait()
}
