package imageio

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/icc"
	"github.com/lostsh/pixclia/internal/raster"
)

// TIFF support follows the TIFF 6.0 specification (Adobe, 1992) and its
// Technical Note 2 for Deflate. The decoder reads what editors and
// scanners write for photographs: 8- or 16-bit unsigned (or 32-bit
// float) grey, grey+alpha, RGB and RGBA, uncompressed, LZW, Deflate or
// PackBits, in strips or tiles, contiguous or planar, with horizontal
// differencing (predictor 2), in either byte order, with an embedded ICC
// profile honoured (a 16-bit ProPhoto TIFF exported from Lightroom is
// converted to linear sRGB correctly). Raw files are TIFF too, so the
// decoder only claims .tif/.tiff files whose first image is plain RGB or
// grey: CFA and LinearRaw data and anything with a DNGVersion tag are
// left to the raw decoders.
func init() {
	RegisterDecoder(Decoder{Name: "tiff", Sniff: sniffTIFF, Load: loadTIFF})
	RegisterEncoder(Encoder{Exts: []string{".tif", ".tiff"}, Encode: func(w io.Writer, img image.Image, _ int) error {
		return EncodeTIFF(w, img, TIFFOptions{})
	}})
}

// TIFF tags used here.
const (
	tagNewSubfileType  = 254
	tagImageWidth      = 256
	tagImageLength     = 257
	tagBitsPerSample   = 258
	tagCompression     = 259
	tagPhotometric     = 262
	tagFillOrder       = 266
	tagStripOffsets    = 273
	tagOrientation     = 274
	tagSamplesPerPixel = 277
	tagRowsPerStrip    = 278
	tagStripByteCounts = 279
	tagXResolution     = 282
	tagYResolution     = 283
	tagPlanarConfig    = 284
	tagResolutionUnit  = 296
	tagSoftware        = 305
	tagPredictor       = 317
	tagTileWidth       = 322
	tagTileLength      = 323
	tagTileOffsets     = 324
	tagTileByteCounts  = 325
	tagExtraSamples    = 338
	tagSampleFormat    = 339
	tagCFAPattern      = 33422
	tagICCProfile      = 34675
	tagDNGVersion      = 50706
)

// Compression and photometric values.
const (
	tiffNone       = 1
	tiffLZW        = 5
	tiffDeflate    = 8
	tiffDeflateOld = 32946
	tiffPackBits   = 32773

	photoWhiteIsZero = 0
	photoBlackIsZero = 1
	photoRGB         = 2
	photoCFA         = 32803
	photoLinearRaw   = 34892
)

type tiffEntry struct {
	typ   uint16
	count uint32
	data  []byte // the value bytes, wherever they were stored
}

type tiffIFD struct {
	bo   binary.ByteOrder
	tags map[uint16]tiffEntry
}

var tiffTypeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 6: 1, 7: 1, 8: 2, 9: 4, 10: 8, 11: 4, 12: 8, 13: 4}

// readTIFFIFD reads the header and the first IFD. Only the IFD and the
// values it points to are read, so sniffing a large file stays cheap.
func readTIFFIFD(r io.ReaderAt) (*tiffIFD, error) {
	var h [8]byte
	if _, err := r.ReadAt(h[:], 0); err != nil {
		return nil, err
	}
	// The file size, when known, bounds every tag value (no allocation
	// from a count the file cannot hold).
	size := int64(-1)
	switch f := r.(type) {
	case interface{ Size() int64 }:
		size = f.Size()
	case interface{ Stat() (os.FileInfo, error) }:
		if st, err := f.Stat(); err == nil {
			size = st.Size()
		}
	}
	d := &tiffIFD{tags: map[uint16]tiffEntry{}}
	switch {
	case h[0] == 'I' && h[1] == 'I':
		d.bo = binary.LittleEndian
	case h[0] == 'M' && h[1] == 'M':
		d.bo = binary.BigEndian
	default:
		return nil, errors.New("not a TIFF file")
	}
	if v := d.bo.Uint16(h[2:]); v != 42 {
		if v == 43 {
			return nil, errors.New("BigTIFF is not supported")
		}
		return nil, errors.New("not a TIFF file")
	}
	off := int64(d.bo.Uint32(h[4:]))
	var nb [2]byte
	if _, err := r.ReadAt(nb[:], off); err != nil {
		return nil, fmt.Errorf("IFD offset: %w", err)
	}
	n := int(d.bo.Uint16(nb[:]))
	ents := make([]byte, 12*n)
	if _, err := r.ReadAt(ents, off+2); err != nil {
		return nil, fmt.Errorf("IFD: %w", err)
	}
	for i := 0; i < n; i++ {
		e := ents[12*i:]
		tag, typ, count := d.bo.Uint16(e), d.bo.Uint16(e[2:]), d.bo.Uint32(e[4:])
		sz, ok := tiffTypeSize[typ]
		if !ok {
			continue
		}
		total := int64(sz) * int64(count)
		if total > 1<<30 || (size >= 0 && total > size) {
			return nil, fmt.Errorf("tag %d: %d values", tag, count)
		}
		var data []byte
		if total <= 4 {
			data = append([]byte(nil), e[8:8+total]...)
		} else {
			data = make([]byte, total)
			if _, err := r.ReadAt(data, int64(d.bo.Uint32(e[8:]))); err != nil {
				return nil, fmt.Errorf("tag %d value: %w", tag, err)
			}
		}
		d.tags[tag] = tiffEntry{typ, count, data}
	}
	return d, nil
}

// ints returns the values of an integer tag (BYTE, SHORT or LONG).
func (d *tiffIFD) ints(tag uint16) []uint64 {
	e, ok := d.tags[tag]
	if !ok {
		return nil
	}
	out := make([]uint64, e.count)
	for i := range out {
		switch e.typ {
		case 1, 6, 7:
			out[i] = uint64(e.data[i])
		case 3, 8:
			out[i] = uint64(d.bo.Uint16(e.data[2*i:]))
		case 4, 9, 13:
			out[i] = uint64(d.bo.Uint32(e.data[4*i:]))
		default:
			return nil
		}
	}
	return out
}

// int returns the first value of an integer tag, or def.
func (d *tiffIFD) int(tag uint16, def uint64) uint64 {
	if v := d.ints(tag); len(v) > 0 {
		return v[0]
	}
	return def
}

func sniffTIFF(head []byte, path string) bool {
	if len(head) < 8 || !(bytes.HasPrefix(head, []byte("II*\x00")) || bytes.HasPrefix(head, []byte("MM\x00*"))) {
		return false
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".tif" && ext != ".tiff" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	d, err := readTIFFIFD(f)
	if err != nil {
		return false
	}
	return plainTIFF(d)
}

// plainTIFF reports whether the first IFD is an ordinary image rather than
// raw sensor data.
func plainTIFF(d *tiffIFD) bool {
	if _, ok := d.tags[tagDNGVersion]; ok {
		return false
	}
	if _, ok := d.tags[tagCFAPattern]; ok {
		return false
	}
	switch d.int(tagPhotometric, 99) {
	case photoWhiteIsZero, photoBlackIsZero, photoRGB:
		return true
	}
	return false
}

// tiffLayout describes the pixel data of the first IFD.
type tiffLayout struct {
	w, h, spp, bps, nc int // nc: colour channels used (1 or 3)
	float              bool
	planar             bool
	compression        int
	predictor          int
	whiteIsZero        bool
	bw, bh             int // block (strip or tile) size
	across, down       int // blocks per plane
	offsets, counts    []uint64
	bo                 binary.ByteOrder
}

func tiffLayoutOf(d *tiffIFD) (*tiffLayout, error) {
	if !plainTIFF(d) {
		return nil, errors.New("TIFF is not a plain RGB or grey image (raw, palette, CMYK or YCbCr data are not supported)")
	}
	l := &tiffLayout{
		w:           int(d.int(tagImageWidth, 0)),
		h:           int(d.int(tagImageLength, 0)),
		spp:         int(d.int(tagSamplesPerPixel, 1)),
		compression: int(d.int(tagCompression, tiffNone)),
		predictor:   int(d.int(tagPredictor, 1)),
		planar:      d.int(tagPlanarConfig, 1) == 2,
		whiteIsZero: d.int(tagPhotometric, 0) == photoWhiteIsZero,
		bo:          d.bo,
	}
	if l.w <= 0 || l.h <= 0 || l.w > 1<<17 || l.h > 1<<17 || l.w*l.h > 1<<30 {
		return nil, fmt.Errorf("bad TIFF size %dx%d", l.w, l.h)
	}
	bps := d.ints(tagBitsPerSample)
	if len(bps) == 0 {
		bps = []uint64{1}
	}
	for _, b := range bps {
		if b != bps[0] {
			return nil, fmt.Errorf("mixed bits per sample %v", bps)
		}
	}
	l.bps = int(bps[0])
	sf := d.int(tagSampleFormat, 1)
	switch {
	case (l.bps == 8 || l.bps == 16) && sf == 1:
	case l.bps == 32 && sf == 3:
		l.float = true
	default:
		return nil, fmt.Errorf("unsupported TIFF sample format: %d bits, SampleFormat %d (want 8/16-bit integer or 32-bit float)", l.bps, sf)
	}
	if d.int(tagFillOrder, 1) != 1 {
		return nil, errors.New("TIFF FillOrder 2 is not supported")
	}
	l.nc = 1
	if d.int(tagPhotometric, 0) == photoRGB {
		l.nc = 3
	}
	if l.spp < l.nc || l.spp > 8 {
		return nil, fmt.Errorf("%d samples per pixel for %d colour channels", l.spp, l.nc)
	}
	switch l.compression {
	case tiffNone, tiffLZW, tiffDeflate, tiffDeflateOld, tiffPackBits:
	default:
		return nil, fmt.Errorf("unsupported TIFF compression %d (supported: none, LZW, Deflate, PackBits)", l.compression)
	}
	if l.predictor != 1 && (l.predictor != 2 || l.float) {
		return nil, fmt.Errorf("unsupported TIFF predictor %d", l.predictor)
	}
	planes := 1
	if l.planar {
		planes = l.spp
	}
	if _, tiled := d.tags[tagTileWidth]; tiled {
		l.bw, l.bh = int(d.int(tagTileWidth, 0)), int(d.int(tagTileLength, 0))
		l.offsets, l.counts = d.ints(tagTileOffsets), d.ints(tagTileByteCounts)
	} else {
		l.bw, l.bh = l.w, int(min(d.int(tagRowsPerStrip, uint64(l.h)), uint64(l.h)))
		l.offsets, l.counts = d.ints(tagStripOffsets), d.ints(tagStripByteCounts)
	}
	if l.bw <= 0 || l.bh <= 0 || l.bw > 1<<17 || l.bh > 1<<17 ||
		int64(l.bw)*int64(l.bh) > max(int64(l.w)*int64(l.h), 1<<20) {
		return nil, errors.New("bad TIFF strip or tile size")
	}
	l.across, l.down = (l.w+l.bw-1)/l.bw, (l.h+l.bh-1)/l.bh
	if n := l.across * l.down * planes; len(l.offsets) < n || len(l.counts) < n {
		return nil, fmt.Errorf("TIFF has %d data blocks, want %d", min(len(l.offsets), len(l.counts)), n)
	}
	return l, nil
}

func loadTIFF(path string, _ LoadOptions) (*raster.Image, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return DecodeTIFF(data)
}

// DecodeTIFF decodes the first image of a TIFF file to linear sRGB with
// its orientation applied. Without an ICC profile, integer samples are
// taken as sRGB-encoded and float samples as linear light (the convention
// of 32-bit editors). Extra samples (alpha) are dropped.
func DecodeTIFF(data []byte) (*raster.Image, error) {
	d, err := readTIFFIFD(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	l, err := tiffLayoutOf(d)
	if err != nil {
		return nil, err
	}
	// LZW, the densest compression read here, expands a byte at most
	// about 2700 times; refuse sizes the file cannot hold before
	// allocating (docs/security.md).
	if int64(l.w)*int64(l.h) > int64(len(data))*maxPixelsPerByte {
		return nil, fmt.Errorf("TIFF size %dx%d too large for a %d-byte file", l.w, l.h, len(data))
	}
	var tr *icc.Transform
	if e, ok := d.tags[tagICCProfile]; ok {
		// An unusable profile (CMYK, LUT-based) falls back to sRGB.
		if p, err := icc.Parse(e.data); err == nil && !p.IsSRGB() {
			tr = p.ToLinearSRGB()
		}
	}
	// Per-channel code → linear tables for integer data.
	var tabs [3][]float32
	if !l.float {
		maxv := 1<<l.bps - 1
		for c := 0; c < l.nc; c++ {
			switch {
			case tr != nil:
				tabs[c] = tr.Table(c, maxv)
			case l.bps == 8:
				tabs[c] = colour.Decode8[:]
			default:
				tabs[c] = decode16()
			}
			if l.whiteIsZero {
				inv := make([]float32, maxv+1)
				for i := range inv {
					inv[i] = tabs[c][maxv-i]
				}
				tabs[c] = inv
			}
		}
	}
	img := raster.NewImage(l.w, l.h)
	planes := 1
	if l.planar {
		planes = l.spp
	}
	nblocks := l.across * l.down * planes
	var (
		mu    sync.Mutex
		first error
		next  int
		wg    sync.WaitGroup
	)
	for range min(runtime.GOMAXPROCS(0), nblocks) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var buf []byte
			for {
				mu.Lock()
				k := next
				next++
				stop := first != nil
				mu.Unlock()
				if k >= nblocks || stop {
					return
				}
				var err error
				buf, err = l.block(data, k, buf, img, &tabs, tr)
				if err != nil {
					mu.Lock()
					if first == nil {
						first = fmt.Errorf("TIFF block %d: %w", k, err)
					}
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}
	if tr != nil {
		tr.ApplyMatrix(img)
	}
	if l.nc == 1 {
		raster.ParallelRows(img.H, func(y0, y1 int) {
			p := img.Pix[3*y0*img.W : 3*y1*img.W]
			for i := 0; i < len(p); i += 3 {
				p[i+1], p[i+2] = p[i], p[i]
			}
		})
	}
	return orient(img, int(d.int(tagOrientation, 1))), nil
}

// block decodes data block k (strip or tile, of plane k / blocks per
// plane) into img. buf is a reusable scratch buffer.
func (l *tiffLayout) block(data []byte, k int, buf []byte, img *raster.Image, tabs *[3][]float32, tr *icc.Transform) ([]byte, error) {
	per := l.across * l.down
	plane, idx := k/per, k%per
	bx, by := (idx%l.across)*l.bw, (idx/l.across)*l.bh
	spb := l.spp // samples per pixel in this block
	if l.planar {
		spb = 1
		if plane >= l.nc { // alpha / extra plane: nothing to do
			return buf, nil
		}
	}
	bytesPS := l.bps / 8
	rowBytes := l.bw * spb * bytesPS
	rows := l.bh
	if l.bw == l.w { // strips: the last one may be short
		rows = min(l.bh, l.h-by)
	}
	need := rowBytes * rows
	if cap(buf) < need {
		buf = make([]byte, need)
	}
	buf = buf[:need]
	off, cnt := l.offsets[k], l.counts[k]
	if off > uint64(len(data)) {
		return buf, errors.New("data offset past end of file")
	}
	src := data[off:min(off+cnt, uint64(len(data)))]
	switch l.compression {
	case tiffNone:
		n := copy(buf, src)
		clear(buf[n:])
	case tiffLZW:
		n, err := lzwDecodeTIFF(src, buf)
		if err != nil {
			return buf, err
		}
		clear(buf[n:])
	case tiffDeflate, tiffDeflateOld:
		zr, err := zlib.NewReader(bytes.NewReader(src))
		if err != nil {
			return buf, err
		}
		n, err := io.ReadFull(zr, buf)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return buf, err
		}
		clear(buf[n:])
	case tiffPackBits:
		n := packBitsDecode(src, buf)
		clear(buf[n:])
	}
	be := l.bo // byte order of 16/32-bit samples
	if l.predictor == 2 {
		for y := 0; y < rows; y++ {
			r := buf[y*rowBytes : (y+1)*rowBytes]
			if bytesPS == 1 {
				for i := spb; i < len(r); i++ {
					r[i] += r[i-spb]
				}
			} else {
				for i := spb * 2; i+1 < len(r); i += 2 {
					be.PutUint16(r[i:], be.Uint16(r[i:])+be.Uint16(r[i-2*spb:]))
				}
			}
		}
	}
	// Store the samples.
	w := min(l.bw, l.w-bx)
	h := min(rows, l.h-by)
	chans := l.nc
	ch0 := 0
	if l.planar {
		chans, ch0 = 1, plane
	}
	for y := 0; y < h; y++ {
		r := buf[y*rowBytes:]
		o := img.Pix[3*((by+y)*l.w+bx):]
		for c := 0; c < chans; c++ {
			oc := ch0 + c
			switch {
			case l.float:
				for x := 0; x < w; x++ {
					v := math.Float32frombits(be.Uint32(r[4*(x*spb+c):]))
					if tr != nil {
						v = float32(tr.TRC[oc].Eval(float64(v)))
					}
					o[3*x+oc] = v
				}
			case bytesPS == 1:
				t := tabs[oc]
				for x := 0; x < w; x++ {
					o[3*x+oc] = t[r[x*spb+c]]
				}
			default:
				t := tabs[oc]
				for x := 0; x < w; x++ {
					o[3*x+oc] = t[be.Uint16(r[2*(x*spb+c):])]
				}
			}
		}
	}
	return buf, nil
}

// orient returns img with EXIF/TIFF orientation o applied.
func orient(img *raster.Image, o int) *raster.Image {
	if o <= 1 || o > 8 {
		return img
	}
	ow, oh, dst := orientMap(img.W, img.H, o)
	out := raster.NewImage(ow, oh)
	raster.ParallelRows(img.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			for x := 0; x < img.W; x++ {
				s, d := 3*(y*img.W+x), 3*dst(x, y)
				out.Pix[d], out.Pix[d+1], out.Pix[d+2] = img.Pix[s], img.Pix[s+1], img.Pix[s+2]
			}
		}
	})
	return out
}

// lzwDecodeTIFF decodes TIFF LZW (TIFF 6.0 section 13): codes are MSB
// first, 9 to 12 bits wide, 256 is Clear and 257 is EndOfInformation, and
// the code width grows one code early (when the next free entry is
// 511, 1023 or 2047), as every TIFF writer since 5.0 does. compress/lzw
// cannot read this variant. It returns the number of bytes written to
// dst; output beyond len(dst) is dropped.
func lzwDecodeTIFF(src, dst []byte) (int, error) {
	var (
		prefix [4096]uint16
		suffix [4096]byte
		first  [4096]byte
		length [4096]int
	)
	for i := 0; i < 256; i++ {
		suffix[i], first[i], length[i] = byte(i), byte(i), 1
	}
	if len(src) >= 2 && src[0] == 0 && src[1]&1 != 0 {
		return 0, errors.New("old-style (LSB-first) LZW is not supported")
	}
	var bits uint64
	nbits, pos, out := 0, 0, 0
	width, next, prev := 9, 258, -1
	for out < len(dst) {
		for nbits < width {
			if pos >= len(src) {
				return out, nil // missing EOI: keep what was decoded
			}
			bits = bits<<8 | uint64(src[pos])
			pos++
			nbits += 8
		}
		nbits -= width
		code := int(bits>>uint(nbits)) & (1<<width - 1)
		switch {
		case code == 257:
			return out, nil
		case code == 256:
			width, next, prev = 9, 258, -1
			continue
		case prev < 0:
			if code > 255 {
				return out, fmt.Errorf("LZW code %d after Clear", code)
			}
			dst[out] = byte(code)
			out++
			prev = code
			continue
		}
		var fb byte
		switch {
		case code < next:
			fb = first[code]
		case code == next:
			fb = first[prev]
		default:
			return out, fmt.Errorf("bad LZW code %d (next %d)", code, next)
		}
		if next < 4096 {
			prefix[next], suffix[next], first[next], length[next] = uint16(prev), fb, first[prev], length[prev]+1
			next++
			if next == 1<<width-1 && width < 12 {
				width++
			}
		}
		n := length[code]
		if out+n > len(dst) {
			n = len(dst) - out
			c := code
			for i := length[code] - 1; i >= n; i-- {
				c = int(prefix[c])
			}
			for i := n - 1; i >= 0; i-- {
				dst[out+i] = suffix[c]
				c = int(prefix[c])
			}
			return len(dst), nil
		}
		c := code
		for i := n - 1; i >= 0; i-- {
			dst[out+i] = suffix[c]
			c = int(prefix[c])
		}
		out += n
		prev = code
	}
	return out, nil
}

// packBitsDecode decodes Apple PackBits (TIFF 6.0 section 9): a header
// byte n in 0..127 copies the next n+1 bytes, -127..-1 repeats the next
// byte 1-n times, -128 is a no-op.
func packBitsDecode(src, dst []byte) int {
	out := 0
	for i := 0; i < len(src) && out < len(dst); {
		n := int(int8(src[i]))
		i++
		switch {
		case n >= 0:
			k := min(n+1, len(src)-i, len(dst)-out)
			copy(dst[out:], src[i:i+k])
			out += k
			i += n + 1
		case n > -128:
			if i >= len(src) {
				return out
			}
			k := min(1-n, len(dst)-out)
			for j := 0; j < k; j++ {
				dst[out+j] = src[i]
			}
			out += k
			i++
		}
	}
	return out
}

// TIFFCompression selects the TIFF encoder's compression.
type TIFFCompression int

const (
	// TIFFDeflate is Adobe Deflate (zlib, compression 8) with horizontal
	// differencing; lossless and read by every current TIFF reader.
	TIFFDeflate TIFFCompression = iota
	// TIFFNone writes uncompressed strips, the most portable option.
	TIFFNone
)

// TIFFOptions controls EncodeTIFF. The zero value is Deflate.
type TIFFOptions struct {
	Compression TIFFCompression
}

// EncodeTIFF writes img as a baseline little-endian TIFF: 16 bits per
// sample for *image.RGBA64, *image.NRGBA64 and *image.Gray16, 8 bits
// otherwise; grey images stay grey, alpha is dropped. The pixels are
// sRGB-encoded, so the sRGB ICC profile is embedded. Strips of about
// 256 KB are compressed in parallel.
func EncodeTIFF(w io.Writer, img image.Image, opt TIFFOptions) error {
	b := img.Bounds()
	width, height := b.Dx(), b.Dy()
	if width <= 0 || height <= 0 {
		return errors.New("tiff: empty image")
	}
	bps, nc := 8, 3
	switch img.(type) {
	case *image.RGBA64, *image.NRGBA64:
		bps = 16
	case *image.Gray16:
		bps, nc = 16, 1
	case *image.Gray:
		nc = 1
	}
	bytesPS := bps / 8
	rowBytes := width * nc * bytesPS
	rps := max(1, (256<<10)/rowBytes)
	nstrips := (height + rps - 1) / rps
	strips := make([][]byte, nstrips)
	deflate := opt.Compression == TIFFDeflate
	var wg sync.WaitGroup
	var next int
	var mu sync.Mutex
	var firstErr error
	for range min(runtime.GOMAXPROCS(0), nstrips) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				s := next
				next++
				mu.Unlock()
				if s >= nstrips {
					return
				}
				y0, y1 := s*rps, min((s+1)*rps, height)
				raw := make([]byte, (y1-y0)*rowBytes)
				for y := y0; y < y1; y++ {
					packRow(img, b.Min.X, b.Min.Y+y, width, nc, bps, raw[(y-y0)*rowBytes:(y-y0+1)*rowBytes])
				}
				if !deflate {
					strips[s] = raw
					continue
				}
				// Horizontal differencing, right to left so each
				// difference uses the original left neighbour.
				for y := 0; y < y1-y0; y++ {
					r := raw[y*rowBytes : (y+1)*rowBytes]
					if bytesPS == 1 {
						for i := len(r) - 1; i >= nc; i-- {
							r[i] -= r[i-nc]
						}
					} else {
						for i := len(r) - 2; i >= 2*nc; i -= 2 {
							binary.LittleEndian.PutUint16(r[i:], binary.LittleEndian.Uint16(r[i:])-binary.LittleEndian.Uint16(r[i-2*nc:]))
						}
					}
				}
				var z bytes.Buffer
				zw, _ := zlib.NewWriterLevel(&z, zlib.DefaultCompression)
				_, err := zw.Write(raw)
				if err == nil {
					err = zw.Close()
				}
				if err != nil {
					mu.Lock()
					firstErr = err
					mu.Unlock()
					return
				}
				strips[s] = z.Bytes()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}

	// Layout: header, strips, IFD, then the IFD's out-of-line values.
	le := binary.LittleEndian
	pos := uint32(8)
	offsets := make([]uint32, nstrips)
	counts := make([]uint32, nstrips)
	for i, s := range strips {
		offsets[i], counts[i] = pos, uint32(len(s))
		pos += uint32(len(s))
	}
	if uint64(pos) > math.MaxUint32-(1<<20) {
		return errors.New("tiff: image too large for a 32-bit TIFF")
	}
	pos += pos & 1 // IFD on a word boundary
	ifdOff := pos
	comp := uint32(tiffNone)
	if deflate {
		comp = tiffDeflate
	}
	photometric := uint32(photoRGB)
	if nc == 1 {
		photometric = photoBlackIsZero
	}
	type ent struct {
		tag, typ uint16
		count    uint32
		data     []byte
	}
	short := func(v ...uint32) []byte {
		out := make([]byte, 2*len(v))
		for i, x := range v {
			le.PutUint16(out[2*i:], uint16(x))
		}
		return out
	}
	long := func(v ...uint32) []byte {
		out := make([]byte, 4*len(v))
		for i, x := range v {
			le.PutUint32(out[4*i:], x)
		}
		return out
	}
	bpsv := make([]uint32, nc)
	for i := range bpsv {
		bpsv[i] = uint32(bps)
	}
	profile := icc.SRGBProfile()
	ents := []ent{
		{tagNewSubfileType, 4, 1, long(0)},
		{tagImageWidth, 4, 1, long(uint32(width))},
		{tagImageLength, 4, 1, long(uint32(height))},
		{tagBitsPerSample, 3, uint32(nc), short(bpsv...)},
		{tagCompression, 3, 1, short(comp)},
		{tagPhotometric, 3, 1, short(photometric)},
		{tagStripOffsets, 4, uint32(nstrips), long(offsets...)},
		{tagSamplesPerPixel, 3, 1, short(uint32(nc))},
		{tagRowsPerStrip, 4, 1, long(uint32(rps))},
		{tagStripByteCounts, 4, uint32(nstrips), long(counts...)},
		{tagXResolution, 5, 1, long(72, 1)},
		{tagYResolution, 5, 1, long(72, 1)},
		{tagPlanarConfig, 3, 1, short(1)},
		{tagResolutionUnit, 3, 1, short(2)},
		{tagSoftware, 2, 8, []byte("pixclia\x00")},
	}
	if deflate {
		ents = append(ents, ent{tagPredictor, 3, 1, short(2)})
	}
	ents = append(ents, ent{tagICCProfile, 7, uint32(len(profile)), profile})
	extra := ifdOff + 2 + 12*uint32(len(ents)) + 4
	ifd := make([]byte, 2, 2+12*len(ents)+4)
	le.PutUint16(ifd, uint16(len(ents)))
	var ext []byte
	for _, e := range ents {
		var rec [12]byte
		le.PutUint16(rec[0:], e.tag)
		le.PutUint16(rec[2:], e.typ)
		le.PutUint32(rec[4:], e.count)
		if len(e.data) <= 4 {
			copy(rec[8:], e.data)
		} else {
			le.PutUint32(rec[8:], extra+uint32(len(ext)))
			ext = append(ext, e.data...)
			if len(ext)%2 != 0 {
				ext = append(ext, 0)
			}
		}
		ifd = append(ifd, rec[:]...)
	}
	ifd = append(ifd, 0, 0, 0, 0) // no next IFD

	hdr := []byte{'I', 'I', 42, 0, 0, 0, 0, 0}
	le.PutUint32(hdr[4:], ifdOff)
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	written := uint32(8)
	for _, s := range strips {
		if _, err := w.Write(s); err != nil {
			return err
		}
		written += uint32(len(s))
	}
	if written != ifdOff {
		if _, err := w.Write([]byte{0}); err != nil {
			return err
		}
	}
	if _, err := w.Write(ifd); err != nil {
		return err
	}
	_, err := w.Write(ext)
	return err
}

// packRow writes one row of img as little-endian samples.
func packRow(img image.Image, x0, y, w, nc, bps int, out []byte) {
	switch m := img.(type) {
	case *image.RGBA:
		p := m.Pix[m.PixOffset(x0, y):]
		for x := 0; x < w; x++ {
			out[3*x], out[3*x+1], out[3*x+2] = p[4*x], p[4*x+1], p[4*x+2]
		}
		return
	case *image.NRGBA:
		p := m.Pix[m.PixOffset(x0, y):]
		for x := 0; x < w; x++ {
			out[3*x], out[3*x+1], out[3*x+2] = p[4*x], p[4*x+1], p[4*x+2]
		}
		return
	case *image.Gray:
		copy(out, m.Pix[m.PixOffset(x0, y):m.PixOffset(x0, y)+w])
		return
	case *image.RGBA64, *image.NRGBA64:
		var p []byte
		if r, ok := m.(*image.RGBA64); ok {
			p = r.Pix[r.PixOffset(x0, y):]
		} else {
			n := m.(*image.NRGBA64)
			p = n.Pix[n.PixOffset(x0, y):]
		}
		for x := 0; x < w; x++ {
			for c := 0; c < 3; c++ { // big-endian in memory → little-endian in file
				out[6*x+2*c], out[6*x+2*c+1] = p[8*x+2*c+1], p[8*x+2*c]
			}
		}
		return
	case *image.Gray16:
		p := m.Pix[m.PixOffset(x0, y):]
		for x := 0; x < w; x++ {
			out[2*x], out[2*x+1] = p[2*x+1], p[2*x]
		}
		return
	}
	for x := 0; x < w; x++ {
		if bps == 16 {
			c := color.RGBA64Model.Convert(img.At(x0+x, y)).(color.RGBA64)
			binary.LittleEndian.PutUint16(out[6*x:], c.R)
			binary.LittleEndian.PutUint16(out[6*x+2:], c.G)
			binary.LittleEndian.PutUint16(out[6*x+4:], c.B)
		} else if nc == 1 {
			out[x] = color.GrayModel.Convert(img.At(x0+x, y)).(color.Gray).Y
		} else {
			c := color.RGBAModel.Convert(img.At(x0+x, y)).(color.RGBA)
			out[3*x], out[3*x+1], out[3*x+2] = c.R, c.G, c.B
		}
	}
}
