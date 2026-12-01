package jpegx

import (
	"image"
	"sync"
	"sync/atomic"

	"github.com/lostsh/rawroom/internal/colour"
	"github.com/lostsh/rawroom/internal/raster"
)

// scratch holds per-goroutine buffers for the colour conversion.
type scratch struct {
	up  [4][]byte // upsampled component rows
	rgb []byte    // converted band
}

func (d *decoder) newScratch() *scratch {
	s := &scratch{}
	for i := 0; i < d.nComp; i++ {
		s.up[i] = make([]byte, 2*d.comp[i].cw+d.outW+16)
	}
	return s
}

// colourRows converts output rows [y0,y1) and hands them to the sink.
func (d *decoder) colourRows(y0, y1 int, s *scratch) {
	if y0 >= y1 {
		return
	}
	w3 := d.outW * 3
	need := (y1 - y0) * w3
	if cap(s.rgb) < need {
		s.rgb = make([]byte, need)
	}
	rgb := s.rgb[:need]
	mode := d.colourMode()
	for y := y0; y < y1; y++ {
		dst := rgb[(y-y0)*w3 : (y-y0+1)*w3]
		switch mode {
		case modeGray:
			grayRow(dst, d.compRow(0, y, s))
		case modeRGB:
			rgbRow(dst, d.compRow(0, y, s), d.compRow(1, y, s), d.compRow(2, y, s))
		case modeYCbCr:
			yccRow(dst, d.compRow(0, y, s), d.compRow(1, y, s), d.compRow(2, y, s))
		default:
			cmykRow(dst, d.compRow(0, y, s), d.compRow(1, y, s), d.compRow(2, y, s), d.compRow(3, y, s), mode == modeYCCK)
		}
	}
	d.sink.put(y0, y1, rgb)
}

const (
	modeGray = iota
	modeRGB
	modeYCbCr
	modeCMYK
	modeYCCK
)

func (d *decoder) colourMode() int {
	switch d.nComp {
	case 1:
		return modeGray
	case 3:
		if d.isRGB() {
			return modeRGB
		}
		return modeYCbCr
	}
	if d.adobe && d.adobeXform == 2 {
		return modeYCCK
	}
	return modeCMYK
}

// compRow returns component ci upsampled to output row y (len >= outW).
// Subsampled chroma uses the triangle filter of libjpeg's "fancy"
// upsampling for 2x1, 2x2 and 1x2 ratios (each output sample weighs the
// nearest input 3/4 and the next one 1/4 in each direction), else sample
// replication.
func (d *decoder) compRow(ci, y int, s *scratch) []byte {
	c := &d.comp[ci]
	fh, fv := d.hmax/c.h, d.vmax/c.v
	outW := d.outW
	if fh == 1 && fv == 1 {
		return c.plane[y*c.stride : y*c.stride+outW]
	}
	up := s.up[ci]
	cy := y / fv
	src := c.plane[cy*c.stride : cy*c.stride+c.cw]
	fancy := !d.nearest && fh <= 2 && fv <= 2
	if !fancy {
		if fh == 1 {
			return src[:outW]
		}
		for x := range up[:outW] {
			up[x] = src[x/fh]
		}
		return up[:outW]
	}
	if fv == 1 {
		h2v1Fancy(up, src)
		return up[:outW]
	}
	ny := cy + 1
	if y&1 == 0 {
		ny = cy - 1
	}
	ny = min(max(ny, 0), c.ch-1)
	nb := c.plane[ny*c.stride : ny*c.stride+c.cw]
	if fh == 2 {
		h2v2Fancy(up, src, nb)
	} else {
		bias := int32(1)
		if y&1 != 0 {
			bias = 2
		}
		out := up[:len(src)]
		nb = nb[:len(src)]
		for x := range out {
			out[x] = uint8((3*int32(src[x]) + int32(nb[x]) + bias) >> 2)
		}
	}
	return up[:outW]
}

func h2v1Fancy(out, a []byte) {
	n := len(a)
	if n == 1 {
		out[0], out[1] = a[0], a[0]
		return
	}
	out = out[:2*n]
	out[0] = a[0]
	out[1] = uint8((3*int32(a[0]) + int32(a[1]) + 2) >> 2)
	for x := 1; x < n-1; x++ {
		v := 3 * int32(a[x])
		o := out[2*x : 2*x+2 : 2*x+2]
		o[0] = uint8((v + int32(a[x-1]) + 1) >> 2)
		o[1] = uint8((v + int32(a[x+1]) + 2) >> 2)
	}
	out[2*n-2] = uint8((3*int32(a[n-1]) + int32(a[n-2]) + 1) >> 2)
	out[2*n-1] = a[n-1]
}

// h2v2Fancy upsamples chroma row a, using b (the row above for an upper
// output row, below for a lower one) for the vertical 3:1 weighting.
func h2v2Fancy(out, a, b []byte) {
	n := len(a)
	b = b[:n]
	out = out[:2*n]
	this := 3*int32(a[0]) + int32(b[0])
	if n == 1 {
		out[0] = uint8((this*4 + 8) >> 4)
		out[1] = uint8((this*4 + 7) >> 4)
		return
	}
	next := 3*int32(a[1]) + int32(b[1])
	out[0] = uint8((this*4 + 8) >> 4)
	out[1] = uint8((this*3 + next + 7) >> 4)
	last := this
	this = next
	for x := 1; x < n-1; x++ {
		next = 3*int32(a[x+1]) + int32(b[x+1])
		o := out[2*x : 2*x+2 : 2*x+2]
		o[0] = uint8((this*3 + last + 8) >> 4)
		o[1] = uint8((this*3 + next + 7) >> 4)
		last, this = this, next
	}
	out[2*n-2] = uint8((this*3 + last + 8) >> 4)
	out[2*n-1] = uint8((this*4 + 7) >> 4)
}

func grayRow(dst, y []byte) {
	n := len(dst) / 3
	y = y[:n]
	for x, v := range y {
		o := dst[3*x : 3*x+3 : 3*x+3]
		o[0], o[1], o[2] = v, v, v
	}
}

func rgbRow(dst, r, g, b []byte) {
	n := len(dst) / 3
	r, g, b = r[:n], g[:n], b[:n]
	for x := range r {
		o := dst[3*x : 3*x+3 : 3*x+3]
		o[0], o[1], o[2] = r[x], g[x], b[x]
	}
}

func clampRGB(v int32) uint8 {
	if uint32(v)&0xff000000 == 0 {
		return uint8(v >> 16)
	}
	return uint8(^(v >> 31))
}

// yccRow converts JFIF YCbCr to RGB with the 16.16 fixed-point constants
// of image/color.YCbCrToRGB, so results are bit-identical to image/jpeg.
func yccRow(dst, yr, cbr, crr []byte) {
	n := len(dst) / 3
	yr, cbr, crr = yr[:n], cbr[:n], crr[:n]
	for x := range yr {
		yy := int32(yr[x]) * 0x10101
		cb := int32(cbr[x]) - 128
		cr := int32(crr[x]) - 128
		o := dst[3*x : 3*x+3 : 3*x+3]
		o[0] = clampRGB(yy + 91881*cr)
		o[1] = clampRGB(yy - 22554*cb - 46802*cr)
		o[2] = clampRGB(yy + 116130*cb)
	}
}

// cmykRow converts Adobe CMYK / YCCK (stored inverted, as Photoshop
// writes them) to RGB, matching image/jpeg followed by color.CMYKToRGB.
func cmykRow(dst, c0, c1, c2, k []byte, ycck bool) {
	n := len(dst) / 3
	c0, c1, c2, k = c0[:n], c1[:n], c2[:n], k[:n]
	for x := range c0 {
		var c, m, yl uint32
		if ycck {
			yy := int32(c0[x]) * 0x10101
			cb := int32(c1[x]) - 128
			cr := int32(c2[x]) - 128
			c = uint32(clampRGB(yy + 91881*cr))
			m = uint32(clampRGB(yy - 22554*cb - 46802*cr))
			yl = uint32(clampRGB(yy + 116130*cb))
		} else {
			c, m, yl = 255-uint32(c0[x]), 255-uint32(c1[x]), 255-uint32(c2[x])
		}
		kk := 255 - uint32(k[x])
		w := 0xffff - kk*0x101
		o := dst[3*x : 3*x+3 : 3*x+3]
		o[0] = uint8((0xffff - c*0x101) * w / 0xffff >> 8)
		o[1] = uint8((0xffff - m*0x101) * w / 0xffff >> 8)
		o[2] = uint8((0xffff - yl*0x101) * w / 0xffff >> 8)
	}
}

// colourAll converts the whole image in parallel bands.
func (d *decoder) colourAll() {
	const band = 16
	bands := (d.outH + band - 1) / band
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < min(d.workers, bands); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := d.newScratch()
			for {
				b := int(next.Add(1) - 1)
				if b >= bands {
					return
				}
				d.colourRows(b*band, min((b+1)*band, d.outH), s)
			}
		}()
	}
	wg.Wait()
}

// colourPipe starts the colour conversion of an MCU row as soon as it and
// its neighbours have been transformed, overlapping it with the serial
// Huffman decoding.
type colourPipe struct {
	d             *decoder
	enabled       bool
	mu            sync.Mutex
	done, started []bool
	rows          int // output rows per MCU row
}

func (d *decoder) newColourPipe(mcusY int, single bool) *colourPipe {
	v := d.vmax
	if single {
		v = 1
	}
	return &colourPipe{d: d, enabled: d.sink != nil, done: make([]bool, mcusY),
		started: make([]bool, mcusY), rows: v * d.bs}
}

func (p *colourPipe) rowDone(i int, s *scratch) {
	if !p.enabled {
		return
	}
	n := len(p.done)
	var ready [3]int
	nr := 0
	p.mu.Lock()
	p.done[i] = true
	for j := max(i-1, 0); j <= min(i+1, n-1); j++ {
		if !p.started[j] && p.done[j] && (j == 0 || p.done[j-1]) && (j == n-1 || p.done[j+1]) {
			p.started[j] = true
			ready[nr] = j
			nr++
		}
	}
	p.mu.Unlock()
	for _, j := range ready[:nr] {
		p.d.colourRows(j*p.rows, min((j+1)*p.rows, p.d.outH), s)
	}
}

// orient gives the destination index of source pixel (x, y) as
// a + x*dx + y*dy for an EXIF orientation, plus the output size.
func orient(w, h, o int) (ow, oh, a, dx, dy int) {
	switch o {
	case 2:
		return w, h, w - 1, -1, w
	case 3:
		return w, h, (h-1)*w + w - 1, -1, -w
	case 4:
		return w, h, (h - 1) * w, 1, -w
	case 5:
		return h, w, 0, h, 1
	case 6:
		return h, w, h - 1, h, -1
	case 7:
		return h, w, (w-1)*h + h - 1, -h, -1
	case 8:
		return h, w, (w - 1) * h, -h, 1
	}
	return w, h, 0, 1, w
}

// linearSink writes linear-light float RGB with the orientation applied.
type linearSink struct {
	o          int
	img        *raster.Image
	w          int
	a, dx, dy  int
	transposed bool
}

func (s *linearSink) setup(w, h int, _ bool) {
	ow, oh, a, dx, dy := orient(w, h, s.o)
	s.img = &raster.Image{W: ow, H: oh, Pix: make([]float32, ow*oh*3)}
	s.w, s.a, s.dx, s.dy = w, a, dx, dy
	s.transposed = s.o >= 5
}

func (s *linearSink) put(y0, y1 int, rgb []byte) {
	lut := &colour.Decode8
	w := s.w
	pix := s.img.Pix
	if s.dx == 1 {
		// Row-preserving orientations (1, 4): contiguous rows.
		for y := y0; y < y1; y++ {
			i := s.a + y*s.dy
			dst := pix[3*i : 3*(i+w)]
			src := rgb[(y-y0)*w*3 : (y-y0+1)*w*3]
			for j := range dst {
				dst[j] = lut[src[j]]
			}
		}
		return
	}
	if s.transposed {
		// Walk columns so each source column lands as a contiguous run of
		// output pixels (the band height), which keeps writes cache
		// friendly when rotating.
		for x := 0; x < w; x++ {
			for y := y0; y < y1; y++ {
				i := 3 * (s.a + x*s.dx + y*s.dy)
				o := 3 * ((y-y0)*w + x)
				p := pix[i : i+3 : i+3]
				p[0], p[1], p[2] = lut[rgb[o]], lut[rgb[o+1]], lut[rgb[o+2]]
			}
		}
		return
	}
	for y := y0; y < y1; y++ {
		for x := 0; x < w; x++ {
			i := 3 * (s.a + x*s.dx + y*s.dy)
			o := 3 * ((y-y0)*w + x)
			p := pix[i : i+3 : i+3]
			p[0], p[1], p[2] = lut[rgb[o]], lut[rgb[o+1]], lut[rgb[o+2]]
		}
	}
}

// rgbaSink writes 8-bit RGBA (or Gray for one-component images).
type rgbaSink struct {
	o         int
	gray      bool
	rgba      *image.RGBA
	g         *image.Gray
	w         int
	a, dx, dy int
}

func (s *rgbaSink) setup(w, h int, gray bool) {
	s.gray = gray
	ow, oh, a, dx, dy := orient(w, h, s.o)
	if s.gray {
		s.g = image.NewGray(image.Rect(0, 0, ow, oh))
	} else {
		s.rgba = image.NewRGBA(image.Rect(0, 0, ow, oh))
	}
	s.w, s.a, s.dx, s.dy = w, a, dx, dy
}

func (s *rgbaSink) put(y0, y1 int, rgb []byte) {
	w := s.w
	for y := y0; y < y1; y++ {
		src := rgb[(y-y0)*w*3 : (y-y0+1)*w*3]
		for x := 0; x < w; x++ {
			i := s.a + x*s.dx + y*s.dy
			if s.gray {
				s.g.Pix[i] = src[3*x]
				continue
			}
			p := s.rgba.Pix[4*i : 4*i+4 : 4*i+4]
			p[0], p[1], p[2], p[3] = src[3*x], src[3*x+1], src[3*x+2], 255
		}
	}
}

func (d *decoder) decodeWith(data []byte, o *Options, s sink, orientation func(int)) error {
	d.init(data, o)
	d.sink = s
	// The orientation must be known before the sink allocates.
	if orientation != nil {
		info, err := DecodeInfo(data)
		if err != nil {
			return err
		}
		orientation(info.Orientation)
	}
	return d.run(false)
}

// DecodeLinear decodes a baseline or progressive JPEG to linear-light
// float RGB (sRGB transfer removed via colour.Decode8), with the EXIF
// orientation applied unless o.KeepOrientation is set. Colour conversion,
// upsampling, linearisation and orientation are fused into one parallel
// pass. Info describes the file (stored size, ICC profile, EXIF).
func DecodeLinear(data []byte, o *Options) (*raster.Image, *Info, error) {
	var d decoder
	s := &linearSink{o: 1}
	err := d.decodeWith(data, o, s, func(or int) {
		if o == nil || !o.KeepOrientation {
			s.o = or
		}
	})
	if err != nil {
		return nil, nil, err
	}
	return s.img, &d.info, nil
}

// Decode decodes to an 8-bit *image.RGBA (*image.Gray for grayscale),
// with the same options as DecodeLinear.
func Decode(data []byte, o *Options) (image.Image, *Info, error) {
	var d decoder
	s := &rgbaSink{o: 1}
	err := d.decodeWith(data, o, s, func(or int) {
		if o == nil || !o.KeepOrientation {
			s.o = or
		}
	})
	if err != nil {
		return nil, nil, err
	}
	if s.gray {
		return s.g, &d.info, nil
	}
	return s.rgba, &d.info, nil
}
