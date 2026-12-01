package jpegx

import (
	"errors"
	"image"
	"image/color"
	"io"
	"math/bits"
	"sync"

	"github.com/lostsh/rawroom/internal/raster"
)

// Subsampling selects the chroma resolution of an encoded file.
type Subsampling int

const (
	// SubsampleAuto uses 4:4:4 at quality >= 90 and 4:2:0 below, the
	// rule libvips and ImageMagick apply: at high quality chroma detail is
	// worth its bytes, at lower quality it is not.
	SubsampleAuto Subsampling = iota
	Subsample420
	Subsample422
	Subsample444
)

// EncodeOptions control encoding. The zero value is quality 75, automatic
// subsampling, standard Huffman tables and parallel encoding.
type EncodeOptions struct {
	Quality     int // 1..100 with the IJG / image/jpeg table scaling; 0 means 75
	Subsampling Subsampling
	// OptimizeHuffman builds per-image Huffman tables from symbol
	// statistics (T.81 K.2), typically 5-10% smaller files for one extra
	// (parallel, cheap) pass over the quantised coefficients.
	OptimizeHuffman bool
	// RestartRows is the number of MCU rows per restart interval. Each
	// interval is encoded by its own goroutine, so restart markers are
	// what make encoding scale with cores (they also let rawroom's
	// decoder decode in parallel). 0 means 1 row; < 0 disables restart
	// markers and encodes on one goroutine.
	RestartRows int
	// EXIF is written as an APP1 Exif segment (TIFF payload without the
	// "Exif\0\0" header). See ResetOrientation.
	EXIF []byte
	// ICC is written as APP2 ICC_PROFILE chunks.
	ICC []byte
	// Workers caps the goroutines used; 0 means raster.Workers.
	Workers int
}

// RowSource fills dst with rows [y0,y1) of the image as interleaved 8-bit
// RGB (3 bytes per pixel, rows of width*3 bytes; 1 byte per pixel for
// gray). It is called concurrently for disjoint row ranges, which lets a
// renderer quantise and encode in one parallel pass without materialising
// an intermediate 8-bit image.
type RowSource func(y0, y1 int, dst []byte)

// Encode writes m as a baseline JPEG. *image.Gray is written as a
// one-component file; *image.RGBA, *image.NRGBA (alpha ignored),
// *image.RGBA64 (rounded to 8 bits), *image.YCbCr and any other image as
// YCbCr.
func Encode(w io.Writer, m image.Image, o *EncodeOptions) error {
	b := m.Bounds()
	width, height := b.Dx(), b.Dy()
	if g, ok := m.(*image.Gray); ok {
		return encode(w, width, height, 1, func(y0, y1 int, dst []byte) {
			for y := y0; y < y1; y++ {
				i := g.PixOffset(b.Min.X, b.Min.Y+y)
				copy(dst[(y-y0)*width:], g.Pix[i:i+width])
			}
		}, o)
	}
	return EncodeRows(w, width, height, imageSource(m), o)
}

// EncodeRows encodes a width x height RGB image supplied by src.
func EncodeRows(w io.Writer, width, height int, src RowSource, o *EncodeOptions) error {
	return encode(w, width, height, 3, src, o)
}

func imageSource(m image.Image) RowSource {
	b := m.Bounds()
	width := b.Dx()
	switch m := m.(type) {
	case *image.RGBA:
		return func(y0, y1 int, dst []byte) {
			for y := y0; y < y1; y++ {
				s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):][:4*width]
				d := dst[(y-y0)*3*width:][:3*width]
				for x := 0; x < width; x++ {
					p := s[4*x : 4*x+3 : 4*x+3]
					q := d[3*x : 3*x+3 : 3*x+3]
					q[0], q[1], q[2] = p[0], p[1], p[2]
				}
			}
		}
	case *image.NRGBA:
		return func(y0, y1 int, dst []byte) {
			for y := y0; y < y1; y++ {
				s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):][:4*width]
				d := dst[(y-y0)*3*width:][:3*width]
				for x := 0; x < width; x++ {
					d[3*x], d[3*x+1], d[3*x+2] = s[4*x], s[4*x+1], s[4*x+2]
				}
			}
		}
	case *image.RGBA64:
		to8 := func(hi, lo uint8) uint8 {
			v := uint32(hi)<<8 | uint32(lo)
			return uint8((v*255 + 32767) / 65535)
		}
		return func(y0, y1 int, dst []byte) {
			for y := y0; y < y1; y++ {
				s := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):][:8*width]
				d := dst[(y-y0)*3*width:][:3*width]
				for x := 0; x < width; x++ {
					d[3*x] = to8(s[8*x], s[8*x+1])
					d[3*x+1] = to8(s[8*x+2], s[8*x+3])
					d[3*x+2] = to8(s[8*x+4], s[8*x+5])
				}
			}
		}
	case *image.YCbCr:
		return func(y0, y1 int, dst []byte) {
			for y := y0; y < y1; y++ {
				d := dst[(y-y0)*3*width:][:3*width]
				for x := 0; x < width; x++ {
					yi := m.YOffset(b.Min.X+x, b.Min.Y+y)
					ci := m.COffset(b.Min.X+x, b.Min.Y+y)
					d[3*x], d[3*x+1], d[3*x+2] = color.YCbCrToRGB(m.Y[yi], m.Cb[ci], m.Cr[ci])
				}
			}
		}
	}
	return func(y0, y1 int, dst []byte) {
		for y := y0; y < y1; y++ {
			d := dst[(y-y0)*3*width:][:3*width]
			for x := 0; x < width; x++ {
				r, g, bl, _ := m.At(b.Min.X+x, b.Min.Y+y).RGBA()
				d[3*x], d[3*x+1], d[3*x+2] = uint8(r>>8), uint8(g>>8), uint8(bl>>8)
			}
		}
	}
}

// unscaledQuant are the T.81 Annex K.1 example tables in zig-zag order.
var unscaledQuant = [2][64]uint8{
	{
		16, 11, 12, 14, 12, 10, 16, 14,
		13, 14, 18, 17, 16, 19, 24, 40,
		26, 24, 22, 22, 24, 49, 35, 37,
		29, 40, 58, 51, 61, 60, 57, 51,
		56, 55, 64, 72, 92, 78, 64, 68,
		87, 69, 55, 56, 80, 109, 81, 87,
		95, 98, 103, 104, 103, 62, 77, 113,
		121, 112, 100, 120, 92, 101, 103, 99,
	},
	{
		17, 18, 18, 24, 21, 24, 47, 26,
		26, 47, 99, 66, 56, 66, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
	},
}

// quantTable is a scaled table plus reciprocals that reproduce the
// rounded division of image/jpeg exactly with one multiply: for
// n < 2^21 and d <= 2040, floor(n * ceil(2^32/d) / 2^32) == floor(n/d).
type quantTable struct {
	q     [64]uint8 // zig-zag order, as written in DQT
	half  [64]uint32
	recip [64]uint64
}

func newQuant(base *[64]uint8, quality int) *quantTable {
	scale := 200 - quality*2
	if quality < 50 {
		scale = 5000 / quality
	}
	t := &quantTable{}
	for i, b := range base {
		x := (int(b)*scale + 50) / 100
		x = min(max(x, 1), 255)
		t.q[i] = uint8(x)
		d := uint64(8 * x) // the FDCT output is 8x the T.81 coefficient
		t.half[i] = uint32(d / 2)
		t.recip[i] = (1<<32 + d - 1) / d
	}
	return t
}

// encoder holds the per-file state shared by the band workers.
type encoder struct {
	width, height int
	nc            int // 1 or 3
	hs, vs        int // luma sampling factors
	mcusX, mcusY  int
	quant         [2]*quantTable
	src           RowSource
	opt           EncodeOptions
	rr            int // MCU rows per band
	bands         int
	huff          [4]*huffEnc // DC luma, AC luma, DC chroma, AC chroma
}

// band is one restart interval's worth of quantised blocks.
type band struct {
	coef [][64]int16 // zig-zag order, MCU order
	mask []uint64    // non-zero AC coefficients (bit k = zig-zag index k)
	freq [4][256]int64
	out  []byte
	done chan struct{}
}

var errTooLarge = errors.New("jpegx: image too large to encode")

func encode(w io.Writer, width, height, nc int, src RowSource, o *EncodeOptions) error {
	if width <= 0 || height <= 0 {
		return errors.New("jpegx: empty image")
	}
	if width >= 1<<16 || height >= 1<<16 {
		return errTooLarge
	}
	e := &encoder{width: width, height: height, nc: nc, src: src}
	if o != nil {
		e.opt = *o
	}
	q := e.opt.Quality
	if q <= 0 {
		q = 75
	}
	q = min(q, 100)
	e.quant[0] = newQuant(&unscaledQuant[0], q)
	e.quant[1] = newQuant(&unscaledQuant[1], q)
	e.hs, e.vs = 2, 2
	sub := e.opt.Subsampling
	if sub == SubsampleAuto {
		sub = Subsample420
		if q >= 90 {
			sub = Subsample444
		}
	}
	switch sub {
	case Subsample422:
		e.hs, e.vs = 2, 1
	case Subsample444:
		e.hs, e.vs = 1, 1
	}
	if nc == 1 {
		e.hs, e.vs = 1, 1
	}
	e.mcusX = (width + 8*e.hs - 1) / (8 * e.hs)
	e.mcusY = (height + 8*e.vs - 1) / (8 * e.vs)
	workers := e.opt.Workers
	if workers <= 0 {
		workers = raster.Workers
	}
	e.rr = e.opt.RestartRows
	if e.rr == 0 {
		e.rr = 1
	}
	if e.rr < 0 || e.rr*e.mcusX > 65535 {
		e.rr = e.mcusY // a single interval: no restart markers
	}
	e.bands = (e.mcusY + e.rr - 1) / e.rr
	if !e.opt.OptimizeHuffman {
		e.huff = stdHuffEnc
	}

	bands := make([]*band, e.bands)
	for i := range bands {
		bands[i] = &band{done: make(chan struct{})}
	}
	var mu sync.Mutex
	nextBand := 0
	take := func() int {
		mu.Lock()
		defer mu.Unlock()
		i := nextBand
		nextBand++
		return i
	}
	// Pass 1 (always): colour conversion, FDCT and quantisation per band;
	// without table optimisation the band is entropy coded right away.
	var wg sync.WaitGroup
	for k := 0; k < min(workers, e.bands); k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := e.newBandScratch()
			for {
				i := take()
				if i >= e.bands {
					return
				}
				b := bands[i]
				e.transformBand(i, b, s)
				if e.huff[0] != nil {
					e.entropyBand(b)
					close(b.done)
				}
			}
		}()
	}
	if e.opt.OptimizeHuffman {
		wg.Wait()
		var freq [4][256]int64
		for _, b := range bands {
			for t := range freq {
				for s, f := range b.freq[t] {
					freq[t][s] += f
				}
			}
		}
		for t := range e.huff {
			e.huff[t] = optimalHuff(&freq[t])
		}
		nextBand = 0
		for k := 0; k < min(workers, e.bands); k++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					i := take()
					if i >= e.bands {
						return
					}
					e.entropyBand(bands[i])
					close(bands[i].done)
				}
			}()
		}
	}

	hdr := e.header()
	_, err := w.Write(hdr)
	for i, b := range bands {
		<-b.done
		if err == nil && i > 0 {
			_, err = w.Write([]byte{0xff, 0xd0 + byte((i-1)&7)})
		}
		if err == nil {
			_, err = w.Write(b.out)
		}
		b.out, b.coef = nil, nil
	}
	wg.Wait()
	if err == nil {
		_, err = w.Write([]byte{0xff, 0xd9})
	}
	return err
}

// bandScratch holds a worker's pixel buffers.
type bandScratch struct {
	rgb       []byte
	y, cb, cr []uint8 // full-resolution planes, padded to whole MCUs
}

func (e *encoder) newBandScratch() *bandScratch {
	padW := e.mcusX * 8 * e.hs
	rows := e.rr * 8 * e.vs
	s := &bandScratch{rgb: make([]byte, rows*e.width*e.nc), y: make([]uint8, rows*padW)}
	if e.nc == 3 {
		s.cb = make([]uint8, rows*padW)
		s.cr = make([]uint8, rows*padW)
	}
	return s
}

// transformBand converts band i to quantised zig-zag blocks.
func (e *encoder) transformBand(i int, b *band, s *bandScratch) {
	mcuH := 8 * e.vs
	my0 := i * e.rr
	my1 := min(my0+e.rr, e.mcusY)
	y0 := my0 * mcuH
	rows := (my1 - my0) * mcuH
	real := min(y0+rows, e.height) - y0
	e.src(y0, y0+real, s.rgb[:real*e.width*e.nc])

	padW := e.mcusX * 8 * e.hs
	w := e.width
	// Colour convert into the padded planes, replicating the last column
	// and row into the padding (as image/jpeg does).
	for y := 0; y < rows; y++ {
		sy := min(y, real-1)
		yr := s.y[y*padW : (y+1)*padW]
		if e.nc == 1 {
			copy(yr, s.rgb[sy*w:(sy+1)*w])
			for x := w; x < padW; x++ {
				yr[x] = yr[w-1]
			}
			continue
		}
		cbr := s.cb[y*padW : (y+1)*padW]
		crr := s.cr[y*padW : (y+1)*padW]
		if y > sy {
			copy(yr, s.y[sy*padW:(sy+1)*padW])
			copy(cbr, s.cb[sy*padW:(sy+1)*padW])
			copy(crr, s.cr[sy*padW:(sy+1)*padW])
			continue
		}
		src := s.rgb[sy*w*3 : (sy+1)*w*3]
		for x := 0; x < w; x++ {
			p := src[3*x : 3*x+3 : 3*x+3]
			r1, g1, b1 := int32(p[0]), int32(p[1]), int32(p[2])
			yr[x] = uint8((19595*r1 + 38470*g1 + 7471*b1 + 1<<15) >> 16)
			cbr[x] = clampRGB(-11056*r1 - 21712*g1 + 32768*b1 + 257<<15)
			crr[x] = clampRGB(32768*r1 - 27440*g1 - 5328*b1 + 257<<15)
		}
		for x := w; x < padW; x++ {
			yr[x], cbr[x], crr[x] = yr[w-1], cbr[w-1], crr[w-1]
		}
	}

	nb := e.hs * e.vs
	if e.nc == 3 {
		nb += 2
	}
	n := (my1 - my0) * e.mcusX * nb
	b.coef = make([][64]int16, n)
	b.mask = make([]uint64, n)
	var blk block
	k := 0
	for my := 0; my < my1-my0; my++ {
		for mx := 0; mx < e.mcusX; mx++ {
			for by := 0; by < e.vs; by++ {
				for bx := 0; bx < e.hs; bx++ {
					px, py := (mx*e.hs+bx)*8, my*mcuH+by*8
					for j := 0; j < 8; j++ {
						r := s.y[(py+j)*padW+px:][:8]
						for i := range 8 {
							blk[j*8+i] = int32(r[i])
						}
					}
					b.mask[k] = e.quantise(&blk, e.quant[0], &b.coef[k])
					k++
				}
			}
			if e.nc == 1 {
				continue
			}
			for _, pl := range [2][]uint8{s.cb, s.cr} {
				px, py := mx*8*e.hs, my*mcuH
				subsample(&blk, pl[py*padW+px:], padW, e.hs, e.vs)
				b.mask[k] = e.quantise(&blk, e.quant[1], &b.coef[k])
				k++
			}
		}
	}
	if e.opt.OptimizeHuffman {
		e.countBand(b)
	}
}

// subsample loads an 8x8 chroma block averaging hs x vs pixels, with the
// rounding of image/jpeg's 4:2:0 path.
func subsample(blk *block, p []uint8, stride, hs, vs int) {
	switch {
	case hs == 2 && vs == 2:
		for j := 0; j < 8; j++ {
			r0 := p[2*j*stride:][:16]
			r1 := p[(2*j+1)*stride:][:16]
			for i := 0; i < 8; i++ {
				blk[j*8+i] = (int32(r0[2*i]) + int32(r0[2*i+1]) + int32(r1[2*i]) + int32(r1[2*i+1]) + 2) >> 2
			}
		}
	case hs == 2:
		for j := 0; j < 8; j++ {
			r0 := p[j*stride:][:16]
			for i := 0; i < 8; i++ {
				blk[j*8+i] = (int32(r0[2*i]) + int32(r0[2*i+1]) + 1) >> 1
			}
		}
	default:
		for j := 0; j < 8; j++ {
			r0 := p[j*stride:][:8]
			for i := 0; i < 8; i++ {
				blk[j*8+i] = int32(r0[i])
			}
		}
	}
}

// quantise transforms blk and stores the quantised coefficients in
// zig-zag order; it returns the mask of non-zero AC positions.
func (e *encoder) quantise(blk *block, t *quantTable, z *[64]int16) uint64 {
	fdct(blk)
	// Branch-free: coefficient signs and zero/non-zero are close to random,
	// so branches here mispredict constantly.
	var mask uint64
	for k := 0; k < 64; k++ {
		a := blk[unzig[k]&63]
		sign := a >> 31
		abs := uint32((a ^ sign) - sign)
		v := int32((uint64(abs+t.half[k]) * t.recip[k]) >> 32)
		v = (v ^ sign) - sign
		z[k] = int16(v)
		mask |= uint64(uint32(v|-v)>>31) << k
	}
	return mask &^ 1
}

// tableOf returns the DC table index (AC is +1) for block k of a band.
func (e *encoder) tableOf(k int) int {
	nY := e.hs * e.vs
	if e.nc == 1 {
		return 0
	}
	if k%(nY+2) < nY {
		return 0
	}
	return 2
}

// countBand gathers symbol statistics for optimal tables.
func (e *encoder) countBand(b *band) {
	var pred [3]int32
	nY := e.hs * e.vs
	per := nY
	if e.nc == 3 {
		per += 2
	}
	for k := range b.coef {
		z := &b.coef[k]
		ci := 0
		if j := k % per; j >= nY {
			ci = j - nY + 1
		}
		t := e.tableOf(k)
		diff := int32(z[0]) - pred[ci]
		pred[ci] = int32(z[0])
		b.freq[t][bitLen(diff)]++
		mask := b.mask[k]
		last := 0
		for mask != 0 {
			i := bits.TrailingZeros64(mask)
			run := i - last - 1
			for run >= 16 {
				b.freq[t+1][0xf0]++
				run -= 16
			}
			b.freq[t+1][run<<4|int(bitLen(int32(z[i])))]++
			last = i
			mask &= mask - 1
		}
		if last != 63 {
			b.freq[t+1][0]++
		}
	}
}

func bitLen(v int32) uint {
	if v < 0 {
		v = -v
	}
	return uint(bits.Len32(uint32(v)))
}

// entropyBand Huffman codes a band (F.1.2) into b.out, padded with 1 bits
// to a byte boundary so the next interval can follow its RST marker.
func (e *encoder) entropyBand(b *band) {
	bw := bitWriter{buf: make([]byte, 0, len(b.coef)*24+64)}
	var pred [3]int32
	nY := e.hs * e.vs
	per := nY
	if e.nc == 3 {
		per += 2
	}
	for k := range b.coef {
		z := &b.coef[k]
		ci := 0
		if j := k % per; j >= nY {
			ci = j - nY + 1
		}
		t := e.tableOf(k)
		dc, ac := e.huff[t], e.huff[t+1]
		diff := int32(z[0]) - pred[ci]
		pred[ci] = int32(z[0])
		s := bitLen(diff)
		bw.put(uint64(dc.code[s])<<s|uint64(uint32(diff+(diff>>31))&(1<<s-1)), uint(dc.size[s])+s)
		mask := b.mask[k]
		last := 0
		for mask != 0 {
			i := bits.TrailingZeros64(mask)
			run := i - last - 1
			for run >= 16 {
				bw.put(uint64(ac.code[0xf0]), uint(ac.size[0xf0]))
				run -= 16
			}
			v := int32(z[i])
			s := bitLen(v)
			sym := run<<4 | int(s)
			// Negative values are sent as v-1 in s bits (F.1.2.1).
			bw.put(uint64(ac.code[sym])<<s|uint64(uint32(v+(v>>31))&(1<<s-1)), uint(ac.size[sym])+s)
			last = i
			mask &= mask - 1
		}
		if last != 63 {
			bw.put(uint64(ac.code[0]), uint(ac.size[0]))
		}
	}
	bw.finish()
	b.out = bw.buf
	b.coef, b.mask = nil, nil
}

// bitWriter packs codes MSB first and byte-stuffs 0xFF (F.1.2.3).
type bitWriter struct {
	buf []byte
	acc uint64
	n   uint
}

func (w *bitWriter) put(v uint64, n uint) {
	w.acc = w.acc<<n | v
	w.n += n
	if w.n < 32 {
		return
	}
	w.n -= 32
	x := uint32(w.acc >> w.n)
	// Fast path: no 0xFF byte among the four (zero-byte test on ^x).
	if y := ^x; (y-0x01010101)&^y&0x80808080 == 0 {
		w.buf = append(w.buf, byte(x>>24), byte(x>>16), byte(x>>8), byte(x))
		return
	}
	for sh := 24; sh >= 0; sh -= 8 {
		c := byte(x >> uint(sh))
		w.buf = append(w.buf, c)
		if c == 0xff {
			w.buf = append(w.buf, 0)
		}
	}
}

func (w *bitWriter) finish() {
	if pad := (8 - w.n%8) % 8; pad > 0 {
		w.acc = w.acc<<pad | (1<<pad - 1)
		w.n += pad
	}
	for w.n >= 8 {
		w.n -= 8
		c := byte(w.acc >> w.n)
		w.buf = append(w.buf, c)
		if c == 0xff {
			w.buf = append(w.buf, 0)
		}
	}
}

// header builds everything before the entropy-coded data.
func (e *encoder) header() []byte {
	h := []byte{0xff, 0xd8}
	seg := func(marker byte, payload ...[]byte) {
		n := 2
		for _, p := range payload {
			n += len(p)
		}
		h = append(h, 0xff, marker, byte(n>>8), byte(n))
		for _, p := range payload {
			h = append(h, p...)
		}
	}
	// JFIF APP0: version 1.01, aspect ratio 1:1, no thumbnail.
	seg(0xe0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))
	if len(e.opt.EXIF) > 0 && len(e.opt.EXIF) <= 65533-6 {
		seg(0xe1, []byte("Exif\x00\x00"), e.opt.EXIF)
	}
	if icc := e.opt.ICC; len(icc) > 0 {
		const chunk = 65533 - 14
		n := (len(icc) + chunk - 1) / chunk
		if n <= 255 {
			for i := 0; i < n; i++ {
				p := icc[i*chunk : min((i+1)*chunk, len(icc))]
				seg(0xe2, []byte("ICC_PROFILE\x00"), []byte{byte(i + 1), byte(n)}, p)
			}
		}
	}
	nt := 2
	if e.nc == 1 {
		nt = 1
	}
	var dqt []byte
	for t := 0; t < nt; t++ {
		dqt = append(dqt, byte(t))
		dqt = append(dqt, e.quant[t].q[:]...)
	}
	seg(0xdb, dqt)
	sof := []byte{8, byte(e.height >> 8), byte(e.height), byte(e.width >> 8), byte(e.width), byte(e.nc)}
	sof = append(sof, 1, byte(e.hs<<4|e.vs), 0)
	if e.nc == 3 {
		sof = append(sof, 2, 0x11, 1, 3, 0x11, 1)
	}
	seg(0xc0, sof)
	var dht []byte
	for t := 0; t < 2*nt; t++ {
		dht = append(dht, byte((t&1)<<4|t>>1))
		dht = append(dht, e.huff[t].counts[:]...)
		dht = append(dht, e.huff[t].vals...)
	}
	seg(0xc4, dht)
	if e.bands > 1 {
		ri := e.rr * e.mcusX
		seg(0xdd, []byte{byte(ri >> 8), byte(ri)})
	}
	if e.nc == 1 {
		seg(0xda, []byte{1, 1, 0x00, 0, 63, 0})
	} else {
		seg(0xda, []byte{3, 1, 0x00, 2, 0x11, 3, 0x11, 0, 63, 0})
	}
	return h
}
