package jpegx

import (
	"encoding/binary"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/lostsh/rawroom/internal/exif"
	"github.com/lostsh/rawroom/internal/raster"
)

// FormatError reports malformed JPEG data.
type FormatError string

func (e FormatError) Error() string { return "jpegx: invalid JPEG: " + string(e) }

// UnsupportedError reports a valid but unsupported JPEG feature
// (arithmetic coding, lossless or 12-bit JPEG).
type UnsupportedError string

func (e UnsupportedError) Error() string { return "jpegx: unsupported JPEG: " + string(e) }

// maxPixelsPerByte bounds the frame size relative to the file size: an
// entropy-coded block takes at least one bit (64 pixels per bit, 512 per
// byte); twice that leaves room for truncated files.
const maxPixelsPerByte = 1024

// Options control decoding. The zero value decodes at full size with
// libjpeg-style smooth chroma upsampling and the EXIF orientation applied.
type Options struct {
	// MaxDim, when > 0, lets the decoder scale down in the DCT domain
	// (1/2, 1/4 or 1/8) as long as the long edge stays >= MaxDim. Reduced
	// decoding skips most of the inverse transform work, which is what
	// makes previews and thumbnails cheap.
	MaxDim int
	// ScaleDenom forces a scale of 1/ScaleDenom (1, 2, 4 or 8). It takes
	// precedence over MaxDim when > 0.
	ScaleDenom int
	// NearestChroma replicates subsampled chroma samples (what image/jpeg
	// does) instead of the triangle ("fancy") filter used by libjpeg,
	// ImageMagick and libvips. Mainly for bit-exact comparisons.
	NearestChroma bool
	// KeepOrientation returns the stored pixel layout and ignores the
	// EXIF orientation tag.
	KeepOrientation bool
	// Workers caps the goroutines used; 0 means raster.Workers.
	Workers int
}

// Info describes a JPEG file. Width and Height are the stored size, before
// orientation and scaling.
type Info struct {
	Width, Height   int
	Components      int
	ColorSpace      string // "Gray", "YCbCr", "RGB", "CMYK" or "YCCK"
	Subsampling     string // "4:4:4", "4:2:2", "4:2:0", "4:4:0", "4:1:1" or "other"
	Progressive     bool
	RestartInterval int
	// Orientation is the EXIF orientation (1..8, 1 when absent).
	Orientation int
	// EXIF is the APP1 Exif payload (a TIFF structure, without the
	// "Exif\0\0" header), or nil.
	EXIF []byte
	// ICC is the embedded ICC profile reassembled from its APP2 chunks,
	// or nil. Colour management is up to the caller.
	ICC []byte
}

// component is one colour component of the frame.
type component struct {
	id     uint8
	h, v   int   // sampling factors
	tq     uint8 // quantisation table selector
	bw, bh int   // blocks per line / per column, MCU padded
	// Decoded samples at the output scale: bh*bs rows of stride bytes.
	plane  []byte
	stride int
	cw, ch int // real sample size at the output scale (edge for upsampling)
	coefs  []int16
	q      *[64]int32 // quantisation table captured at the first scan
}

// scanComp is a component taking part in a scan.
type scanComp struct {
	ci     int
	dc, ac *huffTable
}

type decoder struct {
	data    []byte
	opt     Options
	workers int
	info    Info

	width, height int
	nComp         int
	comp          [4]component
	hmax, vmax    int
	mcusX, mcusY  int
	sof           bool
	progressive   bool
	ri            int
	quant         [4][64]int32 // natural order
	qdef          [4]bool
	huff          [2][4]*huffTable
	jfif          bool
	adobe         bool
	adobeXform    uint8
	icc           map[int][]byte

	bs         int // output block size: 8, 4, 2 or 1
	outW, outH int
	coefMode   bool // coefficients are kept and transformed after the last scan
	direct     bool // a single interleaved sequential scan was decoded directly
	colourDone bool // the colour conversion already ran inside the pipeline
	nearest    bool
	ubuf       []byte
	rst        []int
	sink       sink
}

// sink receives converted 8-bit RGB rows.
type sink interface {
	setup(w, h int, gray bool)
	// put stores rows [y0,y1) of interleaved RGB; it may be called
	// concurrently for disjoint ranges.
	put(y0, y1 int, rgb []byte)
}

// DecodeInfo parses the headers up to the first scan.
func DecodeInfo(data []byte) (*Info, error) {
	d := &decoder{data: data}
	if err := d.run(true); err != nil {
		return nil, err
	}
	return &d.info, nil
}

func (d *decoder) run(configOnly bool) error {
	data := d.data
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return FormatError("missing SOI marker")
	}
	d.info.Orientation = exif.Orientation(data)
	pos := 2
	for {
		// Find the next marker, skipping fill bytes and (for robustness)
		// stray bytes.
		for pos < len(data) && data[pos] != 0xff {
			pos++
		}
		for pos < len(data) && data[pos] == 0xff {
			pos++
		}
		if pos >= len(data) {
			break // missing EOI: accept what was decoded
		}
		marker := data[pos]
		pos++
		if marker == 0xd9 { // EOI
			break
		}
		if marker == 0x00 || marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			continue
		}
		if pos+2 > len(data) {
			return FormatError("short segment")
		}
		n := int(binary.BigEndian.Uint16(data[pos:]))
		if n < 2 || pos+n > len(data) {
			return FormatError("bad segment length")
		}
		seg := data[pos+2 : pos+n]
		pos += n
		var err error
		switch {
		case marker == 0xc0 || marker == 0xc1 || marker == 0xc2:
			d.progressive = marker == 0xc2
			err = d.processSOF(seg)
		case marker == 0xc3 || (marker >= 0xc5 && marker <= 0xcf && marker != 0xc8 && marker != 0xcc):
			return UnsupportedError("lossless, hierarchical or arithmetic-coded JPEG")
		case marker == 0xc4:
			err = d.processDHT(seg)
		case marker == 0xdb:
			err = d.processDQT(seg)
		case marker == 0xdd:
			if len(seg) < 2 {
				return FormatError("bad DRI")
			}
			d.ri = int(binary.BigEndian.Uint16(seg))
			if !d.sof || d.info.RestartInterval == 0 {
				d.info.RestartInterval = d.ri
			}
		case marker == 0xda:
			if configOnly {
				d.finishInfo()
				return nil
			}
			pos, err = d.processSOS(seg, pos)
		case marker == 0xe0:
			if len(seg) >= 5 && string(seg[:5]) == "JFIF\x00" {
				d.jfif = true
			}
		case marker == 0xe1:
			if len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" && d.info.EXIF == nil {
				d.info.EXIF = seg[6:]
			}
		case marker == 0xe2:
			if len(seg) >= 14 && string(seg[:12]) == "ICC_PROFILE\x00" {
				if d.icc == nil {
					d.icc = map[int][]byte{}
				}
				d.icc[int(seg[12])] = seg[14:]
			}
		case marker == 0xee:
			if len(seg) >= 12 && string(seg[:5]) == "Adobe" {
				d.adobe = true
				d.adobeXform = seg[11]
			}
		}
		if err != nil {
			return err
		}
	}
	if !d.sof {
		return FormatError("missing SOF marker")
	}
	d.finishInfo()
	if configOnly {
		return nil
	}
	if !d.direct && !d.coefMode {
		return FormatError("missing SOS marker")
	}
	return d.finish()
}

func (d *decoder) finishInfo() {
	if len(d.icc) > 0 {
		keys := make([]int, 0, len(d.icc))
		for k := range d.icc {
			keys = append(keys, k)
		}
		sort.Ints(keys)
		var p []byte
		for _, k := range keys {
			p = append(p, d.icc[k]...)
		}
		d.info.ICC = p
	}
	d.info.ColorSpace = d.colorSpace()
}

func (d *decoder) colorSpace() string {
	switch d.nComp {
	case 1:
		return "Gray"
	case 3:
		if d.isRGB() {
			return "RGB"
		}
		return "YCbCr"
	case 4:
		if d.adobe && d.adobeXform == 2 {
			return "YCCK"
		}
		return "CMYK"
	}
	return ""
}

// isRGB follows image/jpeg: JFIF files are always YCbCr; otherwise an
// Adobe transform of 0 or component ids 'R','G','B' mean RGB.
func (d *decoder) isRGB() bool {
	if d.jfif {
		return false
	}
	if d.adobe && d.adobeXform == 0 {
		return true
	}
	return d.comp[0].id == 'R' && d.comp[1].id == 'G' && d.comp[2].id == 'B'
}

// processSOF parses a frame header (B.2.2).
func (d *decoder) processSOF(seg []byte) error {
	if d.sof {
		return FormatError("multiple SOF markers")
	}
	if len(seg) < 6 {
		return FormatError("short SOF")
	}
	if seg[0] != 8 {
		return UnsupportedError("precision other than 8 bits")
	}
	d.height = int(binary.BigEndian.Uint16(seg[1:]))
	d.width = int(binary.BigEndian.Uint16(seg[3:]))
	d.nComp = int(seg[5])
	if d.width == 0 || d.height == 0 {
		return UnsupportedError("zero image size (DNL)")
	}
	// Every 8×8 block of the first scan costs at least one bit, so a
	// frame much larger than the file is corrupt (or a decompression
	// bomb); refuse it before allocating (docs/security.md).
	if int64(d.width)*int64(d.height) > int64(len(d.data))*maxPixelsPerByte {
		return FormatError("image size too large for the file")
	}
	if d.nComp != 1 && d.nComp != 3 && d.nComp != 4 {
		return UnsupportedError("number of components")
	}
	if len(seg) < 6+3*d.nComp {
		return FormatError("short SOF")
	}
	d.hmax, d.vmax = 1, 1
	for i := 0; i < d.nComp; i++ {
		c := &d.comp[i]
		c.id = seg[6+3*i]
		for j := 0; j < i; j++ {
			if d.comp[j].id == c.id {
				return FormatError("repeated component identifier")
			}
		}
		hv := seg[7+3*i]
		c.h, c.v = int(hv>>4), int(hv&15)
		c.tq = seg[8+3*i]
		if c.tq > 3 {
			return FormatError("bad Tq value")
		}
		if c.h < 1 || c.h > 4 || c.v < 1 || c.v > 4 {
			return FormatError("bad sampling factors")
		}
		if d.nComp == 1 {
			// A single-component scan is never interleaved, so its MCU
			// is one block whatever the declared factors (A.2.2).
			c.h, c.v = 1, 1
		}
		d.hmax, d.vmax = max(d.hmax, c.h), max(d.vmax, c.v)
	}
	for i := 0; i < d.nComp; i++ {
		if d.hmax%d.comp[i].h != 0 || d.vmax%d.comp[i].v != 0 {
			return UnsupportedError("non-integer subsampling ratio")
		}
	}
	d.sof = true
	d.info.Width, d.info.Height = d.width, d.height
	d.info.Components = d.nComp
	d.info.Progressive = d.progressive
	d.info.Subsampling = d.subsampling()
	return nil
}

func (d *decoder) subsampling() string {
	if d.nComp == 1 {
		return "4:4:4"
	}
	c0, c1, c2 := d.comp[0], d.comp[1], d.comp[2]
	if c1.h != c2.h || c1.v != c2.v || c0.h != d.hmax || c0.v != d.vmax {
		return "other"
	}
	switch (c0.h/c1.h)<<4 | c0.v/c1.v {
	case 0x11:
		return "4:4:4"
	case 0x21:
		return "4:2:2"
	case 0x22:
		return "4:2:0"
	case 0x12:
		return "4:4:0"
	case 0x41:
		return "4:1:1"
	}
	return "other"
}

func (d *decoder) processDQT(seg []byte) error {
	for len(seg) > 0 {
		pq, tq := seg[0]>>4, seg[0]&15
		if tq > 3 || pq > 1 {
			return FormatError("bad DQT")
		}
		seg = seg[1:]
		n := 64 << pq
		if len(seg) < n {
			return FormatError("short DQT")
		}
		for i := 0; i < 64; i++ {
			v := int32(seg[i])
			if pq == 1 {
				v = int32(binary.BigEndian.Uint16(seg[2*i:]))
			}
			d.quant[tq][unzig[i]] = v
		}
		d.qdef[tq] = true
		seg = seg[n:]
	}
	return nil
}

func (d *decoder) processDHT(seg []byte) error {
	for len(seg) > 0 {
		if len(seg) < 17 {
			return FormatError("short DHT")
		}
		tc, th := seg[0]>>4, seg[0]&15
		if tc > 1 || th > 3 {
			return FormatError("bad DHT")
		}
		var counts [16]uint8
		copy(counts[:], seg[1:17])
		n := 0
		for _, c := range counts {
			n += int(c)
		}
		if len(seg) < 17+n {
			return FormatError("short DHT")
		}
		t := new(huffTable)
		if err := t.build(&counts, seg[17:17+n]); err != nil {
			return err
		}
		d.huff[tc][th] = t
		seg = seg[17+n:]
	}
	return nil
}

// chooseScale picks the output block size from the options.
func (d *decoder) chooseScale() {
	d.bs = 8
	den := d.opt.ScaleDenom
	if den <= 0 && d.opt.MaxDim > 0 {
		long := max(d.width, d.height)
		den = 1
		for _, s := range []int{8, 4, 2} {
			if (long+s-1)/s >= d.opt.MaxDim {
				den = s
				break
			}
		}
	}
	switch den {
	case 2:
		d.bs = 4
	case 4:
		d.bs = 2
	case 8:
		d.bs = 1
	}
}

// setupFrame sizes the component planes once the first scan starts.
func (d *decoder) setupFrame() {
	d.chooseScale()
	d.mcusX = (d.width + 8*d.hmax - 1) / (8 * d.hmax)
	d.mcusY = (d.height + 8*d.vmax - 1) / (8 * d.vmax)
	bs := d.bs
	d.outW = (d.width*bs + 7) / 8
	d.outH = (d.height*bs + 7) / 8
	for i := 0; i < d.nComp; i++ {
		c := &d.comp[i]
		c.bw, c.bh = d.mcusX*c.h, d.mcusY*c.v
		c.stride = c.bw * bs
		c.plane = make([]byte, c.stride*c.bh*bs)
		c.cw = (d.width*c.h*bs + 8*d.hmax - 1) / (8 * d.hmax)
		c.ch = (d.height*c.v*bs + 8*d.vmax - 1) / (8 * d.vmax)
	}
	d.nearest = d.opt.NearestChroma
	if d.sink != nil {
		d.sink.setup(d.outW, d.outH, d.nComp == 1)
	}
}

// processSOS decodes one scan (B.2.3, F.2, G.2) and returns the position
// just after its entropy-coded data.
func (d *decoder) processSOS(seg []byte, pos int) (int, error) {
	if !d.sof {
		return pos, FormatError("SOS before SOF")
	}
	if len(seg) < 1 {
		return pos, FormatError("short SOS")
	}
	ns := int(seg[0])
	if ns < 1 || ns > d.nComp || len(seg) < 1+2*ns+3 {
		return pos, FormatError("bad SOS")
	}
	if d.comp[0].plane == nil {
		d.setupFrame()
	}
	var sc [4]scanComp
	for i := 0; i < ns; i++ {
		id := seg[1+2*i]
		ci := -1
		for j := 0; j < d.nComp; j++ {
			if d.comp[j].id == id {
				ci = j
			}
		}
		if ci < 0 {
			return pos, FormatError("unknown component selector")
		}
		for j := 0; j < i; j++ {
			if sc[j].ci == ci {
				return pos, FormatError("repeated component selector")
			}
		}
		tds := seg[2+2*i]
		sc[i] = scanComp{ci: ci, dc: d.huff[0][tds>>4&3], ac: d.huff[1][tds&3]}
		c := &d.comp[ci]
		if c.q == nil {
			q := d.quant[c.tq]
			c.q = &q
		}
	}
	ss, se := int(seg[1+2*ns]), int(seg[2+2*ns])
	ah, al := uint(seg[3+2*ns]>>4), uint(seg[3+2*ns]&15)
	if !d.progressive {
		ss, se, ah, al = 0, 63, 0, 0
	} else if ss > se || se > 63 || (ss == 0 && se != 0) || (ss != 0 && ns != 1) || al > 13 {
		return pos, FormatError("bad progressive scan parameters")
	}
	// Check that the tables the scan uses exist.
	for i := 0; i < ns; i++ {
		if (ss == 0 && ah == 0 && sc[i].dc == nil) || (se > 0 && sc[i].ac == nil) {
			return pos, FormatError("missing Huffman table")
		}
	}

	var end int
	d.ubuf, d.rst, end = unstuff(d.ubuf, d.rst, d.data, pos)
	n := len(d.ubuf)
	for i := 0; i < bitPad; i++ {
		d.ubuf = append(d.ubuf, 0)
	}
	buf := d.ubuf
	d.ubuf = d.ubuf[:n]

	if !d.progressive && ns == d.nComp && !d.coefMode && !d.direct {
		d.direct = true
		d.decodeSequential(sc[:ns], buf, n)
		return end, nil
	}
	if d.direct {
		return end, nil // extra scans after a complete sequential scan
	}
	d.coefMode = true
	d.decodeCoefScan(sc[:ns], ss, se, ah, al, buf, n)
	return end, nil
}

// mcuBlock is one block of an MCU in an interleaved scan.
type mcuBlock struct {
	comp   int
	dx, dy int // block offset inside the MCU
	dc, ac *huffTable
}

func (d *decoder) mcuLayout(sc []scanComp) []mcuBlock {
	var l []mcuBlock
	for _, s := range sc {
		c := &d.comp[s.ci]
		h, v := c.h, c.v
		if len(sc) == 1 {
			h, v = 1, 1
		}
		for y := 0; y < v; y++ {
			for x := 0; x < h; x++ {
				l = append(l, mcuBlock{s.ci, x, y, s.dc, s.ac})
			}
		}
	}
	return l
}

type idctFunc func(blk *[64]int16, q *[64]int32, k int, dst []byte, stride int)

func (d *decoder) idctFn() idctFunc {
	switch d.bs {
	case 4:
		return idct4
	case 2:
		return idct2
	case 1:
		return idct1
	}
	return idct8
}

// decodeSequential decodes a single interleaved sequential scan straight
// into the component planes. With restart markers, the intervals are
// independent and decoded concurrently. Without them, the Huffman decoding
// is inherently serial, so it runs on this goroutine one MCU row at a time
// while workers run the IDCT and the colour conversion of finished rows.
func (d *decoder) decodeSequential(sc []scanComp, buf []byte, n int) {
	layout := d.mcuLayout(sc)
	single := len(sc) == 1
	mcusX, mcusY := d.mcusX, d.mcusY
	if single {
		// One component scanned alone (grayscale): the MCU is one block
		// and only blocks inside the component's own area are coded.
		c := &d.comp[sc[0].ci]
		cwFull := (d.width*c.h + d.hmax - 1) / d.hmax
		chFull := (d.height*c.v + d.vmax - 1) / d.vmax
		mcusX, mcusY = (cwFull+7)/8, (chFull+7)/8
	}
	total := mcusX * mcusY
	nIntervals := 1
	if d.ri > 0 {
		nIntervals = (total + d.ri - 1) / d.ri
	}
	// With restart markers, always take the interval-aware path, even on
	// one worker: decodePipelined reads the stream in one go and does not
	// reset the predictors or skip the markers between intervals.
	if nIntervals > 1 {
		d.decodeRestartParallel(layout, mcusX, total, buf, n)
		return
	}
	d.decodePipelined(layout, mcusX, mcusY, buf, n)
}

// decodeMCUs decodes MCUs [m0,m1) with immediate IDCT into the planes.
func (d *decoder) decodeMCUs(layout []mcuBlock, mcusX, m0, m1 int, r *bitReader, blk *[64]int16) {
	bs := d.bs
	fn := d.idctFn()
	var pred [4]int32
	for m := m0; m < m1; m++ {
		mx, my := m%mcusX, m/mcusX
		for i := range layout {
			b := &layout[i]
			c := &d.comp[b.comp]
			bx, by := mx*c.h+b.dx, my*c.v+b.dy
			if len(layout) == 1 {
				bx, by = mx, my
			}
			off := by*bs*c.stride + bx*bs
			if bs == 1 {
				c.plane[off] = idctDC(r.skipBlock(b.dc, b.ac, &pred[b.comp]) * c.q[0])
				continue
			}
			k := r.decodeBlock(blk, b.dc, b.ac, &pred[b.comp])
			fn(blk, c.q, k, c.plane[off:], c.stride)
			*blk = [64]int16{}
		}
	}
}

func (d *decoder) decodeRestartParallel(layout []mcuBlock, mcusX, total int, buf []byte, n int) {
	ri := d.ri
	nIntervals := (total + ri - 1) / ri
	starts := make([]int, nIntervals)
	for i := 1; i < nIntervals; i++ {
		if i-1 < len(d.rst) {
			starts[i] = d.rst[i-1]
		} else {
			starts[i] = n // missing interval: decodes as padding
		}
	}
	// Group small intervals so each task covers at least ~256 MCUs.
	per := max(1, 256/ri)
	tasks := (nIntervals + per - 1) / per
	// When intervals cover whole MCU rows (as rawroom's encoder writes
	// them), finished rows feed the colour pipeline straight away instead
	// of waiting for a separate pass.
	mcusY := (total + mcusX - 1) / mcusX
	var cp *colourPipe
	if ri%mcusX == 0 && d.sink != nil {
		cp = d.newColourPipe(mcusY, len(layout) == 1)
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < min(d.workers, tasks); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var blk [64]int16
			var sc *scratch
			if cp != nil {
				sc = d.newScratch()
			}
			r := bitReader{buf: buf, end: uint(n) * 8}
			for {
				t := int(next.Add(1) - 1)
				if t >= tasks {
					return
				}
				for i := t * per; i < min((t+1)*per, nIntervals); i++ {
					r.pos = uint(starts[i]) * 8
					d.decodeMCUs(layout, mcusX, i*ri, min((i+1)*ri, total), &r, &blk)
					if cp != nil {
						for my := i * ri / mcusX; my < min((i+1)*ri/mcusX, mcusY); my++ {
							cp.rowDone(my, sc)
						}
					}
				}
			}
		}()
	}
	wg.Wait()
	d.colourDone = cp != nil
}

// rowJob is one MCU row of coefficients waiting for its IDCT.
type rowJob struct {
	my   int
	coef [][64]int16
	k    []uint8
}

func (d *decoder) decodePipelined(layout []mcuBlock, mcusX, mcusY int, buf []byte, n int) {
	r := bitReader{buf: buf, end: uint(n) * 8}
	if d.workers <= 1 || mcusY < 4 {
		var blk [64]int16
		d.decodeMCUs(layout, mcusX, 0, mcusX*mcusY, &r, &blk)
		return
	}
	nb := len(layout)
	bs := d.bs
	fn := d.idctFn()
	single := nb == 1

	// Colour conversion of MCU row j needs rows j-1..j+1 transformed
	// (vertical chroma context), so it starts as soon as they are.
	cp := d.newColourPipe(mcusY, single)

	free := make(chan *rowJob, 2*d.workers+2)
	for i := 0; i < cap(free); i++ {
		free <- &rowJob{coef: make([][64]int16, mcusX*nb), k: make([]uint8, mcusX*nb)}
	}
	jobs := make(chan *rowJob, cap(free))
	var wg sync.WaitGroup
	for w := 0; w < d.workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sc := d.newScratch()
			for j := range jobs {
				my := j.my
				for mx := 0; mx < mcusX; mx++ {
					for i := range layout {
						b := &layout[i]
						c := &d.comp[b.comp]
						bx, by := mx*c.h+b.dx, my*c.v+b.dy
						if single {
							bx, by = mx, my
						}
						idx := mx*nb + i
						blk := &j.coef[idx]
						fn(blk, c.q, int(j.k[idx]), c.plane[by*bs*c.stride+bx*bs:], c.stride)
						*blk = [64]int16{}
					}
				}
				free <- j
				cp.rowDone(my, sc)
			}
		}()
	}
	var pred [4]int32
	for my := 0; my < mcusY; my++ {
		j := <-free
		j.my = my
		for mx := 0; mx < mcusX; mx++ {
			for i := range layout {
				b := &layout[i]
				idx := mx*nb + i
				if bs == 1 {
					j.coef[idx][0] = int16(r.skipBlock(b.dc, b.ac, &pred[b.comp]))
					j.k[idx] = 1
					continue
				}
				j.k[idx] = uint8(r.decodeBlock(&j.coef[idx], b.dc, b.ac, &pred[b.comp]))
			}
		}
		jobs <- j
	}
	close(jobs)
	wg.Wait()
	d.colourDone = cp.enabled
}

// decodeCoefScan decodes one scan of a progressive (or multi-scan
// sequential) image into the coefficient arrays. Restart intervals, when
// present, are decoded concurrently.
func (d *decoder) decodeCoefScan(sc []scanComp, ss, se int, ah, al uint, buf []byte, n int) {
	for _, s := range sc {
		c := &d.comp[s.ci]
		if c.coefs == nil {
			c.coefs = make([]int16, c.bw*c.bh*64)
		}
	}
	p := progScan{d: d, sc: sc, ss: ss, se: se, ah: ah, al: al}
	if len(sc) == 1 {
		c := &d.comp[sc[0].ci]
		cwFull := (d.width*c.h + d.hmax - 1) / d.hmax
		chFull := (d.height*c.v + d.vmax - 1) / d.vmax
		p.mcusX, p.mcusY = (cwFull+7)/8, (chFull+7)/8
	} else {
		p.mcusX, p.mcusY = d.mcusX, d.mcusY
		p.layout = d.mcuLayout(sc)
	}
	total := p.mcusX * p.mcusY
	ri := d.ri
	if ri <= 0 || ri >= total {
		r := bitReader{buf: buf, end: uint(n) * 8}
		p.decodeRange(&r, 0, total)
		return
	}
	nIntervals := (total + ri - 1) / ri
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < min(d.workers, nIntervals); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := bitReader{buf: buf, end: uint(n) * 8}
			for {
				i := int(next.Add(1) - 1)
				if i >= nIntervals {
					return
				}
				start := 0
				if i > 0 {
					start = n
					if i-1 < len(d.rst) {
						start = d.rst[i-1]
					}
				}
				r.pos = uint(start) * 8
				p.decodeRange(&r, i*ri, min((i+1)*ri, total))
			}
		}()
	}
	wg.Wait()
}

// finish transforms stored coefficients (progressive images) and runs the
// colour conversion if the pipeline did not already do it.
func (d *decoder) finish() error {
	if d.coefMode {
		bs := d.bs
		fn := d.idctFn()
		for ci := 0; ci < d.nComp; ci++ {
			c := &d.comp[ci]
			if c.coefs == nil {
				continue // component never scanned: stays black
			}
			q := c.q
			raster.ParallelRows(c.bh, func(y0, y1 int) {
				var blk [64]int16
				for by := y0; by < y1; by++ {
					for bx := 0; bx < c.bw; bx++ {
						copy(blk[:], c.coefs[(by*c.bw+bx)*64:])
						fn(&blk, q, 64, c.plane[by*bs*c.stride+bx*bs:], c.stride)
					}
				}
			})
		}
	}
	if !d.colourDone && d.sink != nil {
		d.colourAll()
	}
	return nil
}

func (d *decoder) init(data []byte, o *Options) {
	d.data = data
	if o != nil {
		d.opt = *o
	}
	d.workers = d.opt.Workers
	if d.workers <= 0 {
		d.workers = raster.Workers
	}
}
