package raw

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"sync"
	"sync/atomic"

	"github.com/lostsh/pixclia/internal/raster"
)

// DNG decoding, written from the Adobe DNG Specification 1.7 and TIFF 6.0.
//
// The raw IFD (NewSubfileType 0, a CFA or LinearRaw photometric) is found
// among IFD0, its chain and their SubIFDs. Its strips or tiles are read with
// one ReadAt where possible and decoded in parallel. The stored values are
// returned as they are, except that the LinearizationTable is applied and
// the bad-pixel and GainMap opcodes of OpcodeList1/2 are run, as the
// specification requires before black subtraction (List1) or with it
// (List2). Black and white levels are reported, never subtracted.

// DNG tags (DNG specification chapter 4) and two TIFF tags.
const (
	dngTagPredictor        = 317
	dngTagSampleFormat     = 339
	dngTagVersion          = 50706
	dngTagCFAPlaneColor    = 50710
	dngTagLinearization    = 50712
	dngTagBlackRepeatDim   = 50713
	dngTagBlackLevel       = 50714
	dngTagBlackDeltaH      = 50715
	dngTagBlackDeltaV      = 50716
	dngTagWhiteLevel       = 50717
	dngTagCropOrigin       = 50719
	dngTagCropSize         = 50720
	dngTagColorMatrix1     = 50721
	dngTagColorMatrix2     = 50722
	dngTagCameraCal1       = 50723
	dngTagCameraCal2       = 50724
	dngTagAnalogBalance    = 50727
	dngTagAsShotNeutral    = 50728
	dngTagAsShotWhiteXY    = 50729
	dngTagBaselineExposure = 50730
	dngTagIlluminant1      = 50778
	dngTagIlluminant2      = 50779
	dngTagActiveArea       = 50829
	dngTagCameraCalSig     = 50931
	dngTagProfileCalSig    = 50932
	dngTagOpcodeList1      = 51008
	dngTagOpcodeList2      = 51009
	dngTagOpcodeList3      = 51022
	dngTagForwardMatrix1   = 50964
	dngTagForwardMatrix2   = 50965
	dngTagForwardMatrix3   = 52532
	dngTagHueSatMapDims    = 50937
	dngTagLookTableDims    = 50981
	dngTagIlluminant3      = 52529
	dngTagCameraCal3       = 52530
	dngTagColorMatrix3     = 52531
)

// Photometric interpretations of DNG raw data.
const (
	dngPhotoCFA    = 32803
	dngPhotoLinear = 34892
)

func init() {
	Register(Format{Name: "DNG", Sniff: sniffDNG, Decode: decodeDNG, Priority: 100})
}

// sniffDNG accepts TIFF files whose IFD0 has a DNGVersion tag.
func sniffDNG(head []byte, r io.ReaderAt, size int64) bool {
	order, magic, ok := IsTIFFHeader(head)
	if !ok || magic != 42 {
		return false
	}
	t := &TIFF{R: r, Size: size, Order: order, First: int64(order.Uint32(head[4:]))}
	d, err := t.IFD(t.First)
	return err == nil && d.Has(dngTagVersion)
}

// dngFile gathers what decodeDNG needs while it works.
type dngFile struct {
	t      *TIFF
	ifd0   *IFD
	raw    *IFD
	all    []*IFD // every IFD found, for preview search
	active image.Rectangle
	spp    int
	bps    int
}

func decodeDNG(r io.ReaderAt, size int64, opt Options) (*Image, error) {
	t, err := ParseTIFF(r, size, 0)
	if err != nil {
		return nil, err
	}
	chain, err := t.Chain()
	if err != nil {
		return nil, err
	}
	f := &dngFile{t: t, ifd0: chain[0]}
	f.collect(chain)
	if f.raw == nil {
		return nil, fmt.Errorf("%w: DNG without a raw image IFD", ErrUnsupported)
	}
	im, err := f.header()
	if err != nil {
		return nil, err
	}
	f.colour(im)
	f.preview(im)
	im.ActiveArea = f.active
	if b, ok := f.raw.Bytes(dngTagOpcodeList3); ok && len(b) > 4 {
		im.Opcodes3 = append([]byte(nil), b...)
	}
	if opt.MetaOnly {
		return im, nil
	}
	if err := f.decodeData(im); err != nil {
		return nil, err
	}
	if b, ok := f.raw.Bytes(dngTagOpcodeList1); ok {
		applyDNGOpcodes(im, b, image.Rect(0, 0, im.W, im.H), false)
	}
	if lin := f.raw.Uints(dngTagLinearization); len(lin) > 0 {
		dngLinearize(im.Data, lin)
	}
	if b, ok := f.raw.Bytes(dngTagOpcodeList2); ok {
		applyDNGOpcodes(im, b, f.active, true)
	}
	return im, nil
}

// collect walks IFD0's chain and the SubIFDs (two levels deep) and picks
// the raw IFD: the first full-resolution (NewSubfileType 0) CFA or
// LinearRaw image.
func (f *dngFile) collect(chain []*IFD) {
	var walk func(ds []*IFD, depth int)
	walk = func(ds []*IFD, depth int) {
		for _, d := range ds {
			f.all = append(f.all, d)
			if f.raw == nil {
				st, _ := d.Uint(TagNewSubfileType)
				ph, _ := d.Uint(TagPhotometric)
				if st == 0 && (ph == dngPhotoCFA || ph == dngPhotoLinear) {
					f.raw = d
				}
			}
			if depth < 2 {
				walk(d.Sub(TagSubIFDs), depth+1)
			}
		}
	}
	walk(chain, 0)
}

// header fills the geometry, CFA, levels and descriptive metadata.
func (f *dngFile) header() (*Image, error) {
	d := f.raw
	w, _ := d.Uint(TagImageWidth)
	h, _ := d.Uint(TagImageLength)
	if w == 0 || h == 0 || w > 1<<16 || h > 1<<16 {
		return nil, fmt.Errorf("DNG: bad raw size %dx%d", w, h)
	}
	spp := 1
	if v, ok := d.Uint(TagSamplesPerPixel); ok {
		spp = int(v)
	}
	f.spp = spp
	f.bps = 8
	if v, ok := d.Uint(TagBitsPerSample); ok {
		f.bps = int(v)
	}
	ph, _ := d.Uint(TagPhotometric)
	im := &Image{W: int(w), H: int(h), Channels: 1}
	switch {
	case ph == dngPhotoCFA && spp == 1:
	case ph == dngPhotoLinear && spp == 3:
		im.Channels = 3
	default:
		return nil, fmt.Errorf("%w: DNG photometric %d with %d samples per pixel", ErrUnsupported, ph, spp)
	}

	f.active = image.Rect(0, 0, im.W, im.H)
	if a := d.Floats(dngTagActiveArea); len(a) == 4 {
		r := image.Rect(int(a[1]), int(a[0]), int(a[3]), int(a[2])).Intersect(f.active)
		if !r.Empty() {
			f.active = r
		}
	}
	im.Crop = f.active
	if o, s := d.Floats(dngTagCropOrigin), d.Floats(dngTagCropSize); len(o) == 2 && len(s) == 2 {
		x0 := f.active.Min.X + int(math.Round(o[0]))
		y0 := f.active.Min.Y + int(math.Round(o[1]))
		r := image.Rect(x0, y0, x0+int(math.Round(s[0])), y0+int(math.Round(s[1]))).Intersect(f.active)
		if !r.Empty() {
			im.Crop = r
		}
	}

	if im.Channels == 1 {
		if err := f.cfa(im); err != nil {
			return nil, err
		}
	}
	f.levels(im)

	if o, ok := f.ifd0.Uint(TagOrientation); ok && o >= 1 && o <= 8 {
		im.Orientation = int(o)
	}
	ReadMeta(f.ifd0, &im.Meta)
	im.Meta.Format = "DNG"
	im.Meta.BitsPerSample = f.bps
	comp, _ := d.Uint(TagCompression)
	im.Meta.Compression = dngCompressionName(comp)
	return im, nil
}

func dngCompressionName(c uint32) string {
	switch c {
	case 1:
		return "uncompressed"
	case 7:
		return "lossless JPEG"
	case 8, 32946:
		return "deflate"
	case 34892:
		return "lossy JPEG"
	case 52546:
		return "JPEG XL"
	}
	return fmt.Sprintf("compression %d", c)
}

// cfa reads CFARepeatPatternDim, CFAPattern and CFAPlaneColor. The pattern
// is anchored at the ActiveArea origin; it is re-anchored at Data's (0, 0).
func (f *dngFile) cfa(im *Image) error {
	d := f.raw
	dim := d.Uints(TagCFARepeatDim)
	pat, ok := d.Bytes(TagCFAPattern)
	if len(dim) != 2 || !ok {
		return fmt.Errorf("DNG: CFA image without CFAPattern")
	}
	ph, pw := int(dim[0]), int(dim[1])
	if ph < 1 || pw < 1 || ph > 6 || pw > 6 || len(pat) < ph*pw {
		return fmt.Errorf("%w: CFA pattern %dx%d", ErrUnsupported, pw, ph)
	}
	plane := []byte{R, G, B}
	if pc, ok := d.Bytes(dngTagCFAPlaneColor); ok && len(pc) >= 3 {
		plane = pc
	}
	im.CFAW, im.CFAH = pw, ph
	for y := 0; y < ph; y++ {
		for x := 0; x < pw; x++ {
			sy := dngMod(y-f.active.Min.Y, ph)
			sx := dngMod(x-f.active.Min.X, pw)
			v := int(pat[sy*pw+sx])
			if v >= len(plane) || plane[v] > B {
				return fmt.Errorf("%w: non-RGB CFA", ErrUnsupported)
			}
			im.CFA[y][x] = plane[v]
		}
	}
	return nil
}

func dngMod(a, m int) int {
	a %= m
	if a < 0 {
		a += m
	}
	return a
}

// levels reads BlackLevel (with its repeat pattern and the per-column and
// per-row deltas, averaged onto each CFA position) and WhiteLevel.
func (f *dngFile) levels(im *Image) {
	d := f.raw
	rh, rw := 1, 1
	if v := d.Uints(dngTagBlackRepeatDim); len(v) == 2 && v[0] > 0 && v[1] > 0 && v[0]*v[1] <= 64 {
		rh, rw = int(v[0]), int(v[1])
	}
	bl := d.Floats(dngTagBlackLevel)
	spp := f.spp
	if len(bl) < rh*rw*spp {
		bl, rh, rw = make([]float64, spp), 1, 1
		if v := d.Floats(dngTagBlackLevel); len(v) > 0 {
			for i := range bl {
				bl[i] = v[0]
			}
		}
	}
	dh := d.Floats(dngTagBlackDeltaH) // per active-area column
	dv := d.Floats(dngTagBlackDeltaV) // per active-area row
	cw, ch := 1, 1
	if im.Channels == 1 {
		cw, ch = im.CFAW, im.CFAH
	}
	// Average of the deltas over the columns (rows) of each CFA phase.
	avg := func(delta []float64, origin, period int) []float64 {
		out := make([]float64, period)
		n := make([]int, period)
		for i, v := range delta {
			p := (origin + i) % period
			out[p] += v
			n[p]++
		}
		for p := range out {
			if n[p] > 0 {
				out[p] /= float64(n[p])
			}
		}
		return out
	}
	ah := avg(dh, f.active.Min.X, cw)
	av := avg(dv, f.active.Min.Y, ch)
	// Walk a block that is a multiple of both the CFA and the black repeat
	// pattern, averaging the black of every photosite onto its CFA cell.
	bw, bh := dngLCM(cw, rw), dngLCM(ch, rh)
	var sum [36][3]float64
	var cnt [36]int
	for y := 0; y < bh; y++ {
		for x := 0; x < bw; x++ {
			cell := (y%ch)*cw + x%cw
			by := dngMod(y-f.active.Min.Y, rh)
			bx := dngMod(x-f.active.Min.X, rw)
			for s := 0; s < spp; s++ {
				sum[cell][s] += bl[(by*rw+bx)*spp+s]
			}
			cnt[cell]++
		}
	}
	if im.Channels == 1 {
		for cell := 0; cell < cw*ch; cell++ {
			im.Black[cell] = float32(sum[cell][0]/float64(cnt[cell]) + ah[cell%cw] + av[cell/cw])
		}
	} else {
		for s := 0; s < spp; s++ {
			im.Black[s] = float32(sum[0][s]/float64(cnt[0]) + ah[0] + av[0])
		}
	}

	im.White = float32(uint32(1)<<f.bps - 1)
	if f.bps >= 32 {
		im.White = 65535
	}
	if lin := d.Uints(dngTagLinearization); len(lin) > 0 {
		m := uint32(0)
		for _, v := range lin {
			m = max(m, v)
		}
		im.White = max(im.White, float32(min(m, 65535)))
	}
	if wl := d.Floats(dngTagWhiteLevel); len(wl) > 0 {
		m := wl[0]
		for _, v := range wl[1:] {
			m = min(m, v)
		}
		im.White = float32(m)
	}
}

func dngLCM(a, b int) int {
	x, y := a, b
	for y != 0 {
		x, y = y, x%y
	}
	return a / x * b
}

// colour fills WB, ColorMatrix, the calibrations and BaselineExposure
// from IFD0.
func (f *dngFile) colour(im *Image) {
	d := f.ifd0
	im.BaselineExposure, _ = d.Float(dngTagBaselineExposure)
	im.ColorMatrix = f.colorMatrixD65()
	im.Calibrations = f.calibrations()
	im.ProfileTables = d.Has(dngTagHueSatMapDims) || d.Has(dngTagLookTableDims)
	if ab := d.Floats(dngTagAnalogBalance); len(ab) == 3 && ab[0] > 0 && ab[1] > 0 && ab[2] > 0 {
		im.AnalogBalance = [3]float64{ab[0], ab[1], ab[2]}
	}
	if xy := d.Floats(dngTagAsShotWhiteXY); len(xy) == 2 && xy[0] > 0 && xy[1] > 0 && xy[0]+xy[1] < 1 {
		im.AsShotWhiteXY = [2]float64{xy[0], xy[1]}
	}
	if n := d.Floats(dngTagAsShotNeutral); len(n) == 3 && n[0] > 0 && n[1] > 0 && n[2] > 0 {
		for c := range 3 {
			im.WB[c] = float32(n[1] / n[c])
		}
	} else if xy := d.Floats(dngTagAsShotWhiteXY); len(xy) == 2 && xy[1] > 0 && im.ColorMatrix != ([3][3]float64{}) {
		// The neutral is the camera response to the white point's XYZ.
		xyz := [3]float64{xy[0] / xy[1], 1, (1 - xy[0] - xy[1]) / xy[1]}
		var n [3]float64
		for r := range 3 {
			for c := range 3 {
				n[r] += im.ColorMatrix[r][c] * xyz[c]
			}
		}
		if n[0] > 0 && n[1] > 0 && n[2] > 0 {
			for c := range 3 {
				im.WB[c] = float32(n[1] / n[c])
			}
		}
	}
}

// dngIlluminantK gives the correlated colour temperature of the EXIF
// LightSource values used as DNG calibration illuminants (0 if unknown).
func dngIlluminantK(v uint32) float64 {
	switch v {
	case 1, 4, 9: // daylight, flash, fine weather
		return 5500
	case 2, 14: // fluorescent, cool white fluorescent
		return 4150
	case 3, 17: // tungsten, standard light A
		return 2856
	case 10: // cloudy
		return 6500
	case 11: // shade
		return 7500
	case 12: // daylight fluorescent
		return 6430
	case 13: // day white fluorescent
		return 5000
	case 15: // white fluorescent
		return 3525
	case 18: // standard light B
		return 4874
	case 19: // standard light C
		return 6774
	case 20:
		return 5503
	case 21:
		return 6504
	case 22:
		return 7504
	case 23:
		return 5003
	case 24: // ISO studio tungsten
		return 3200
	}
	return 0
}

// useCameraCalibration reports whether the CameraCalibration matrices
// apply: not when both signatures are present and differ (DNG
// specification, CameraCalibrationSignature).
func (f *dngFile) useCameraCalibration() bool {
	cs, ps := f.ifd0.String(dngTagCameraCalSig), f.ifd0.String(dngTagProfileCalSig)
	return cs == "" || ps == "" || cs == ps
}

// calibrations returns the colour calibrations of the camera profile in
// tag order (ColorMatrix1, 2, 3 with their illuminant, CameraCalibration
// and ForwardMatrix).
func (f *dngFile) calibrations() []Calibration {
	d := f.ifd0
	useCC := f.useCameraCalibration()
	var cals []Calibration
	for _, tags := range [][4]uint16{
		{dngTagIlluminant1, dngTagColorMatrix1, dngTagCameraCal1, dngTagForwardMatrix1},
		{dngTagIlluminant2, dngTagColorMatrix2, dngTagCameraCal2, dngTagForwardMatrix2},
		{dngTagIlluminant3, dngTagColorMatrix3, dngTagCameraCal3, dngTagForwardMatrix3},
	} {
		cm := d.Floats(tags[1])
		if len(cm) != 9 {
			continue
		}
		il, _ := d.Uint(tags[0])
		c := Calibration{Illuminant: int(il), Temperature: dngIlluminantK(il), ColorMatrix: dngMat(cm)}
		if cc := d.Floats(tags[2]); useCC && len(cc) == 9 {
			c.CameraCalibration = dngMat(cc)
		}
		if fm := d.Floats(tags[3]); len(fm) == 9 {
			c.ForwardMatrix = dngMat(fm)
		}
		cals = append(cals, c)
	}
	return cals
}

// colorMatrixD65 returns the XYZ→camera matrix for D65 following the DNG
// specification (chapter 6, "Mapping Camera Color Space to CIE XYZ
// Space"): the ColorMatrix for D65 or, failing that, the two calibrated
// matrices interpolated in inverse colour temperature (clamped to the
// nearer one when D65 is outside their range), then multiplied by
// AnalogBalance and the matching CameraCalibration.
func (f *dngFile) colorMatrixD65() [3][3]float64 {
	d := f.ifd0
	type cal struct {
		k      float64
		cm, cc []float64
	}
	var cals []cal
	useCC := f.useCameraCalibration()
	for _, tags := range [][3]uint16{
		{dngTagIlluminant1, dngTagColorMatrix1, dngTagCameraCal1},
		{dngTagIlluminant2, dngTagColorMatrix2, dngTagCameraCal2},
		{dngTagIlluminant3, dngTagColorMatrix3, dngTagCameraCal3},
	} {
		cm := d.Floats(tags[1])
		if len(cm) != 9 {
			continue
		}
		il, _ := d.Uint(tags[0])
		c := cal{k: dngIlluminantK(il), cm: cm}
		if useCC {
			if cc := d.Floats(tags[2]); len(cc) == 9 {
				c.cc = cc
			}
		}
		cals = append(cals, c)
	}
	if len(cals) == 0 {
		return [3][3]float64{}
	}
	const target = 6504.0
	// Pick the two calibrations bracketing D65 (or the nearest one).
	lo, hi := -1, -1
	for i, c := range cals {
		if c.k == 0 {
			continue
		}
		if c.k <= target && (lo < 0 || c.k > cals[lo].k) {
			lo = i
		}
		if c.k >= target && (hi < 0 || c.k < cals[hi].k) {
			hi = i
		}
	}
	mat := func(c cal) [3][3]float64 {
		m := dngMat(c.cm)
		if c.cc != nil {
			m = dngMul(dngMat(c.cc), m)
		}
		return m
	}
	var m [3][3]float64
	switch {
	case lo >= 0 && hi >= 0 && lo != hi:
		w := (1/target - 1/cals[hi].k) / (1/cals[lo].k - 1/cals[hi].k)
		a, b := mat(cals[lo]), mat(cals[hi])
		for r := range 3 {
			for c := range 3 {
				m[r][c] = w*a[r][c] + (1-w)*b[r][c]
			}
		}
	case lo >= 0:
		m = mat(cals[lo])
	case hi >= 0:
		m = mat(cals[hi])
	default:
		m = mat(cals[len(cals)-1])
	}
	if ab := d.Floats(dngTagAnalogBalance); len(ab) == 3 {
		for r := range 3 {
			for c := range 3 {
				m[r][c] *= ab[r]
			}
		}
	}
	return m
}

func dngMat(v []float64) (m [3][3]float64) {
	for i := range 9 {
		m[i/3][i%3] = v[i]
	}
	return m
}

func dngMul(a, b [3][3]float64) (m [3][3]float64) {
	for r := range 3 {
		for c := range 3 {
			for k := range 3 {
				m[r][c] += a[r][k] * b[k][c]
			}
		}
	}
	return m
}

// preview records the largest JPEG among the reduced-resolution IFDs.
func (f *dngFile) preview(im *Image) {
	var best, bestArea int64
	for _, d := range f.all {
		if d == f.raw {
			continue
		}
		comp, _ := d.Uint(TagCompression)
		var off, n int64
		if o, ok := d.Uint(TagJPEGIFOffset); ok {
			l, _ := d.Uint(TagJPEGIFByteCount)
			off, n = int64(o), int64(l)
		} else if comp == 6 || comp == 7 {
			offs, cnts := d.Uints(TagStripOffsets), d.Uints(TagStripByteCounts)
			if len(offs) != 1 || len(cnts) != 1 {
				continue
			}
			off, n = int64(offs[0]), int64(cnts[0])
		} else {
			continue
		}
		var sig [3]byte
		if n < 4 || off+n > f.t.Size {
			continue
		}
		if _, err := f.t.R.ReadAt(sig[:], off); err != nil || sig != [3]byte{0xFF, 0xD8, 0xFF} {
			continue
		}
		w, _ := d.Uint(TagImageWidth)
		h, _ := d.Uint(TagImageLength)
		area := int64(w) * int64(h)
		if area > bestArea || area == bestArea && n > best {
			bestArea, best = area, n
			im.PreviewOffset, im.PreviewLength = off, n
		}
	}
}

// dngUnit is one strip or tile: the rectangle of Data it covers (Dx, Dy,
// Dw×Dh before clipping to the image) and its bytes in the file.
type dngUnit struct {
	x, y, w, h int
	off, n     int64
}

// units lists the strips or tiles of the raw IFD.
func (f *dngFile) units(im *Image) ([]dngUnit, error) {
	d := f.raw
	var us []dngUnit
	if tw, ok := d.Uint(TagTileWidth); ok {
		th, _ := d.Uint(TagTileLength)
		offs, cnts := d.Uints(TagTileOffsets), d.Uints(TagTileByteCounts)
		if tw == 0 || th == 0 {
			return nil, errors.New("DNG: bad tile size")
		}
		across := (im.W + int(tw) - 1) / int(tw)
		down := (im.H + int(th) - 1) / int(th)
		if len(offs) < across*down || len(cnts) < across*down {
			return nil, errors.New("DNG: missing tiles")
		}
		for i := 0; i < across*down; i++ {
			us = append(us, dngUnit{x: i % across * int(tw), y: i / across * int(th), w: int(tw), h: int(th), off: int64(offs[i]), n: int64(cnts[i])})
		}
		return us, nil
	}
	rps := im.H
	if v, ok := d.Uint(TagRowsPerStrip); ok && v > 0 && int(v) < im.H {
		rps = int(v)
	}
	offs, cnts := d.Uints(TagStripOffsets), d.Uints(TagStripByteCounts)
	n := (im.H + rps - 1) / rps
	if len(offs) < n || len(cnts) < n {
		return nil, errors.New("DNG: missing strips")
	}
	for i := 0; i < n; i++ {
		us = append(us, dngUnit{x: 0, y: i * rps, w: im.W, h: min(rps, im.H-i*rps), off: int64(offs[i]), n: int64(cnts[i])})
	}
	return us, nil
}

// decodeData reads and decompresses every strip or tile into im.Data.
func (f *dngFile) decodeData(im *Image) error {
	d := f.raw
	comp, _ := d.Uint(TagCompression)
	if sf, ok := d.Uint(dngTagSampleFormat); ok && sf != 1 {
		return fmt.Errorf("%w: DNG sample format %d (floating point)", ErrUnsupported, sf)
	}
	pred := uint32(1)
	if v, ok := d.Uint(dngTagPredictor); ok {
		pred = v
	}
	if pc, ok := d.Uint(TagPlanarConfig); ok && pc != 1 && f.spp > 1 {
		return fmt.Errorf("%w: DNG planar configuration %d", ErrUnsupported, pc)
	}
	var dec func(u dngUnit, b []byte) error
	switch comp {
	case 1:
		if f.bps < 1 || f.bps > 16 {
			return fmt.Errorf("%w: DNG %d-bit samples", ErrUnsupported, f.bps)
		}
		dec = func(u dngUnit, b []byte) error { return f.unpacked(im, u, b) }
	case 7:
		dec = func(u dngUnit, b []byte) error { return f.ljpeg(im, u, b) }
	case 8, 32946:
		if f.bps != 8 && f.bps != 16 {
			return fmt.Errorf("%w: deflate DNG with %d-bit samples", ErrUnsupported, f.bps)
		}
		dec = func(u dngUnit, b []byte) error { return f.deflate(im, u, b, pred) }
	case 52546:
		return fmt.Errorf("%w: JPEG XL compressed DNG (DNG 1.7) is not supported", ErrUnsupported)
	case 34892:
		return fmt.Errorf("%w: lossy JPEG DNG is not supported", ErrUnsupported)
	default:
		return fmt.Errorf("%w: DNG compression %d", ErrUnsupported, comp)
	}
	us, err := f.units(im)
	if err != nil {
		return err
	}
	if comp == 1 {
		us = f.splitUnpacked(us)
	}
	if err := checkAlloc(im.W, im.H, im.Channels, f.t.Size); err != nil {
		return err
	}
	im.Data = make([]uint16, im.W*im.H*im.Channels)
	blobs, err := readUnits(f.t.R, f.t.Size, us)
	if err != nil {
		return err
	}
	return dngParallel(len(us), func(i int) error { return dec(us[i], blobs[i]) })
}

// splitUnpacked cuts uncompressed strips or tiles into bands of rows so a
// single-strip file (common for uncompressed DNG) still unpacks on every
// core. Rows of uncompressed data start on byte boundaries, so a band is
// just a byte range of its unit.
func (f *dngFile) splitUnpacked(us []dngUnit) []dngUnit {
	const band = 64
	var out []dngUnit
	for _, u := range us {
		rowBytes := int64((u.w*f.spp*f.bps + 7) / 8)
		for y := 0; y < u.h; y += band {
			h := min(band, u.h-y)
			off := u.off + int64(y)*rowBytes
			n := min(int64(h)*rowBytes, u.off+u.n-off)
			if n <= 0 {
				break
			}
			out = append(out, dngUnit{x: u.x, y: u.y + y, w: u.w, h: h, off: off, n: n})
		}
	}
	return out
}

// readUnits reads the bytes of every unit. When the units are stored close
// together (the usual case) they are fetched with a single ReadAt.
func readUnits(r io.ReaderAt, size int64, us []dngUnit) ([][]byte, error) {
	lo, hi, total := int64(math.MaxInt64), int64(0), int64(0)
	for _, u := range us {
		if u.off < 0 || u.n < 0 || u.off+u.n > size {
			return nil, errors.New("DNG: strip or tile outside the file")
		}
		lo, hi, total = min(lo, u.off), max(hi, u.off+u.n), total+u.n
	}
	out := make([][]byte, len(us))
	if hi-lo <= total+total/4+(1<<20) {
		buf := make([]byte, hi-lo)
		if _, err := r.ReadAt(buf, lo); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		for i, u := range us {
			out[i] = buf[u.off-lo : u.off-lo+u.n : u.off-lo+u.n]
		}
		return out, nil
	}
	for i, u := range us {
		out[i] = make([]byte, u.n)
		if _, err := r.ReadAt(out[i], u.off); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
	}
	return out, nil
}

// dngParallel runs fn(0..n-1) on raster.Workers goroutines and returns the
// first error.
func dngParallel(n int, fn func(i int) error) error {
	workers := min(raster.Workers, n)
	if workers <= 1 {
		for i := 0; i < n; i++ {
			if err := fn(i); err != nil {
				return err
			}
		}
		return nil
	}
	var next atomic.Int64
	var once sync.Once
	var first error
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				if err := fn(i); err != nil {
					once.Do(func() { first = err })
					return
				}
			}
		}()
	}
	wg.Wait()
	return first
}

// putRow stores one decoded row of a unit, clipped to the image.
func (f *dngFile) putRow(im *Image, u dngUnit, y int, row []uint16) {
	yy := u.y + y
	if yy >= im.H || u.x >= im.W {
		return
	}
	n := min(u.w, im.W-u.x) * im.Channels
	copy(im.Data[(yy*im.W+u.x)*im.Channels:][:n], row[:min(n, len(row))])
}

// unpacked decodes uncompressed data: 8 and 16-bit samples as stored
// (16-bit in the file's byte order), other depths packed most significant
// bit first with each row starting on a byte boundary (DNG spec, chapter 3,
// "BitsPerSample").
func (f *dngFile) unpacked(im *Image, u dngUnit, b []byte) error {
	spr := u.w * f.spp // samples per row
	rowBytes := (spr*f.bps + 7) / 8
	row := make([]uint16, spr)
	for y := 0; y < u.h; y++ {
		if (y+1)*rowBytes > len(b) {
			return errors.New("DNG: short strip or tile")
		}
		src := b[y*rowBytes : (y+1)*rowBytes]
		switch f.bps {
		case 8:
			for i, v := range src {
				row[i] = uint16(v)
			}
		case 16:
			if f.t.Order == binary.LittleEndian {
				for i := range row {
					row[i] = uint16(src[2*i]) | uint16(src[2*i+1])<<8
				}
			} else {
				for i := range row {
					row[i] = uint16(src[2*i])<<8 | uint16(src[2*i+1])
				}
			}
		default:
			unpackMSB(row, src, uint(f.bps))
		}
		f.putRow(im, u, y, row)
	}
	return nil
}

// unpackMSB unpacks len(dst) samples of n bits (1..16) stored most
// significant bit first.
func unpackMSB(dst []uint16, src []byte, n uint) {
	var acc uint64
	var have uint
	p := 0
	mask := uint64(1)<<n - 1
	for i := range dst {
		if have < n {
			// Load as many whole bytes as fit (at least two).
			for have <= 56 && p < len(src) {
				acc |= uint64(src[p]) << (56 - have)
				p++
				have += 8
			}
		}
		dst[i] = uint16(acc >> (64 - n) & mask)
		acc <<= n
		have -= min(have, n)
	}
}

// ljpeg decodes a lossless JPEG strip or tile. The JPEG rows hold
// Width×Components samples which fill the unit's rows in order; the DNG
// specification allows the two to differ (for instance a tile coded as
// half as many rows of twice the width), so samples are copied as a
// continuous stream.
func (f *dngFile) ljpeg(im *Image, u dngUnit, b []byte) error {
	j, err := ParseLJPEG(b)
	if err != nil {
		return err
	}
	spr := u.w * f.spp
	if j.Width*j.Components == spr {
		return j.DecodeRows(func(y int, row []uint16) {
			if y < u.h {
				f.putRow(im, u, y, row)
			}
		})
	}
	acc := make([]uint16, 0, spr)
	y := 0
	return j.DecodeRows(func(_ int, row []uint16) {
		for len(row) > 0 && y < u.h {
			k := min(spr-len(acc), len(row))
			acc = append(acc, row[:k]...)
			row = row[k:]
			if len(acc) == spr {
				f.putRow(im, u, y, acc)
				acc, y = acc[:0], y+1
			}
		}
	})
}

// deflate decodes a zlib-compressed strip or tile of 8 or 16-bit integer
// samples, undoing the horizontal-difference predictors (TIFF predictor 2,
// DNG 1.5 predictors 34892/34893 which difference every 2nd/4th pixel).
func (f *dngFile) deflate(im *Image, u dngUnit, b []byte, pred uint32) error {
	zr, err := zlib.NewReader(bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("DNG deflate: %w", err)
	}
	spr := u.w * f.spp
	bpsB := f.bps / 8
	raw := make([]byte, spr*bpsB*u.h)
	if _, err := io.ReadFull(zr, raw); err != nil {
		return fmt.Errorf("DNG deflate: %w", err)
	}
	stride := 0
	switch pred {
	case 1:
	case 2:
		stride = f.spp
	case 34892:
		stride = 2 * f.spp
	case 34893:
		stride = 4 * f.spp
	default:
		return fmt.Errorf("%w: DNG predictor %d", ErrUnsupported, pred)
	}
	row := make([]uint16, spr)
	for y := 0; y < u.h; y++ {
		src := raw[y*spr*bpsB:]
		if bpsB == 1 {
			for i := range row {
				row[i] = uint16(src[i])
			}
		} else if f.t.Order == binary.LittleEndian {
			for i := range row {
				row[i] = uint16(src[2*i]) | uint16(src[2*i+1])<<8
			}
		} else {
			for i := range row {
				row[i] = uint16(src[2*i])<<8 | uint16(src[2*i+1])
			}
		}
		if stride > 0 {
			m := uint16(1<<f.bps - 1)
			for i := stride; i < spr; i++ {
				row[i] = (row[i] + row[i-stride]) & m
			}
		}
		f.putRow(im, u, y, row)
	}
	return nil
}

// dngLinearize maps every value through the LinearizationTable (values
// past its end take the last entry).
func dngLinearize(data []uint16, lin []uint32) {
	tbl := make([]uint16, 65536)
	for i := range tbl {
		tbl[i] = uint16(min(lin[min(i, len(lin)-1)], 65535))
	}
	raster.ParallelRows(len(data)/4096+1, func(y0, y1 int) {
		for i := y0 * 4096; i < min(y1*4096, len(data)); i++ {
			data[i] = tbl[data[i]]
		}
	})
}

// DNG opcodes (DNG specification chapter 7). Opcode lists are always big
// endian: a count, then for each opcode its ID, the DNG version it needs,
// flags (bit 0: optional) and the parameter byte count.
const (
	dngOpFixBadPixelsConstant = 4
	dngOpFixBadPixelsList     = 5
	dngOpMapTable             = 7
	dngOpMapPolynomial        = 8
	dngOpGainMap              = 9
	dngOpDeltaPerRow          = 10
	dngOpDeltaPerColumn       = 11
	dngOpScalePerRow          = 12
	dngOpScalePerColumn       = 13
)

// applyDNGOpcodes runs the opcodes of one list that this decoder supports
// (GainMap, FixBadPixelsConstant, FixBadPixelsList, MapTable,
// MapPolynomial, DeltaPerRow/Column, ScalePerRow/Column) and skips the
// others (the warps and vignetting of OpcodeList3 belong to rendering, not
// decoding: see Image.Opcodes3).
//
// bounds is the image the opcode coordinates refer to: Data itself for
// OpcodeList1, the ActiveArea for OpcodeList2. In List2 the data is
// conceptually black-subtracted, so gains apply to (value - black).
func applyDNGOpcodes(im *Image, list []byte, bounds image.Rectangle, afterBlack bool) {
	be := binary.BigEndian
	if len(list) < 4 {
		return
	}
	n := int(be.Uint32(list))
	p := list[4:]
	for i := 0; i < n && len(p) >= 16; i++ {
		id, size := be.Uint32(p), int(be.Uint32(p[12:]))
		if size < 0 || 16+size > len(p) {
			return
		}
		par := p[16 : 16+size]
		p = p[16+size:]
		switch id {
		case dngOpGainMap:
			dngGainMap(im, par, bounds, afterBlack)
		case dngOpFixBadPixelsConstant:
			if len(par) >= 8 && im.Channels == 1 {
				dngFixConstant(im, be.Uint32(par), bounds)
			}
		case dngOpFixBadPixelsList:
			if im.Channels == 1 {
				dngFixList(im, par, bounds)
			}
		case dngOpMapTable, dngOpMapPolynomial, dngOpDeltaPerRow, dngOpDeltaPerColumn,
			dngOpScalePerRow, dngOpScalePerColumn:
			dngAreaOpcode(im, id, par, bounds, afterBlack)
		}
	}
}

// dngAreaOpcode applies one of the per-sample opcodes that work on an area
// (Top, Left, Bottom, Right relative to bounds), planes [Plane,
// Plane+Planes) and every RowPitch rows and ColPitch columns. They are
// defined on normalised values: the stored value / 65535 in OpcodeList1,
// (value − black) / (white − black) in OpcodeList2.
func dngAreaOpcode(im *Image, id uint32, b []byte, bounds image.Rectangle, afterBlack bool) {
	be := binary.BigEndian
	if len(b) < 36 {
		return
	}
	u := func(i int) int { return int(be.Uint32(b[4*i:])) }
	top, left, bottom, right := u(0), u(1), u(2), u(3)
	plane, planes, rowPitch, colPitch := u(4), u(5), max(u(6), 1), max(u(7), 1)
	bottom, right = min(bottom, bounds.Dy()), min(right, bounds.Dx())
	if top < 0 || left < 0 || bottom <= top || right <= left || plane < 0 || planes < 1 {
		return
	}
	cnt := u(8)
	var fn func(v float64, ri, ci int) float64
	switch id {
	case dngOpMapTable:
		if cnt < 1 || cnt > 65536 || len(b) < 36+2*cnt {
			return
		}
		tbl := make([]float64, cnt)
		for i := range tbl {
			tbl[i] = float64(be.Uint16(b[36+2*i:])) / 65535
		}
		fn = func(v float64, _, _ int) float64 {
			return tbl[min(max(int(v*65535+0.5), 0), cnt-1)]
		}
	case dngOpMapPolynomial:
		if cnt < 0 || cnt > 8 || len(b) < 36+8*(cnt+1) {
			return
		}
		c := make([]float64, cnt+1)
		for i := range c {
			c[i] = math.Float64frombits(be.Uint64(b[36+8*i:]))
		}
		fn = func(v float64, _, _ int) float64 {
			r := 0.0
			for i := len(c) - 1; i >= 0; i-- {
				r = r*v + c[i]
			}
			return r
		}
	default:
		if cnt < 0 || cnt > 1<<20 || len(b) < 36+4*cnt {
			return
		}
		t := make([]float64, cnt)
		for i := range t {
			t[i] = float64(math.Float32frombits(be.Uint32(b[36+4*i:])))
		}
		at := func(i int) float64 {
			if i < len(t) {
				return t[i]
			}
			return 0
		}
		switch id {
		case dngOpDeltaPerRow:
			fn = func(v float64, ri, _ int) float64 { return v + at(ri) }
		case dngOpDeltaPerColumn:
			fn = func(v float64, _, ci int) float64 { return v + at(ci) }
		case dngOpScalePerRow:
			fn = func(v float64, ri, _ int) float64 {
				if ri < len(t) {
					return v * t[ri]
				}
				return v
			}
		default:
			fn = func(v float64, _, ci int) float64 {
				if ci < len(t) {
					return v * t[ci]
				}
				return v
			}
		}
	}
	rows := (bottom - top + rowPitch - 1) / rowPitch
	raster.ParallelRows(rows, func(r0, r1 int) {
		for ri := r0; ri < r1; ri++ {
			y := bounds.Min.Y + top + ri*rowPitch
			for ci, col := 0, left; col < right; ci, col = ci+1, col+colPitch {
				x := bounds.Min.X + col
				for pl := plane; pl < plane+planes && pl < im.Channels; pl++ {
					i := (y*im.W+x)*im.Channels + pl
					black, scale := 0.0, 65535.0
					if afterBlack {
						if im.Channels == 1 {
							black = float64(im.BlackAt(x, y))
						} else {
							black = float64(im.Black[pl])
						}
						scale = float64(im.White) - black
						if !(scale > 0) {
							return
						}
					}
					v := fn((float64(im.Data[i])-black)/scale, ri, ci)
					im.Data[i] = uint16(min(max(black+v*scale+0.5, 0), 65535))
				}
			}
		}
	})
}

// dngGainMap applies a GainMap opcode: a grid of gains, bilinearly
// interpolated, multiplying the samples of planes [Plane, Plane+Planes)
// inside an area, every RowPitch rows and ColPitch columns. The map grid
// is placed in coordinates relative to the image (0..1 over its height and
// width).
func dngGainMap(im *Image, b []byte, bounds image.Rectangle, afterBlack bool) {
	be := binary.BigEndian
	if len(b) < 76 {
		return
	}
	u := func(i int) int { return int(be.Uint32(b[4*i:])) }
	f64 := func(off int) float64 { return math.Float64frombits(be.Uint64(b[off:])) }
	top, left, bottom, right := u(0), u(1), u(2), u(3)
	plane, planes, rowPitch, colPitch := u(4), u(5), max(u(6), 1), max(u(7), 1)
	pv, ph := u(8), u(9)
	spV, spH, orV, orH := f64(40), f64(48), f64(56), f64(64)
	mapPlanes := int(be.Uint32(b[72:]))
	if pv < 1 || ph < 1 || mapPlanes < 1 || len(b) < 76+4*pv*ph*mapPlanes || pv*ph > 1<<24 {
		return
	}
	gains := make([]float32, pv*ph*mapPlanes)
	for i := range gains {
		gains[i] = math.Float32frombits(be.Uint32(b[76+4*i:]))
	}
	bw, bh := float64(bounds.Dx()), float64(bounds.Dy())
	// gainAt interpolates the map at a position in map-point units.
	gainAt := func(fv, fh float64, mp int) float32 {
		fv = min(max(fv, 0), float64(pv-1))
		fh = min(max(fh, 0), float64(ph-1))
		v0, h0 := int(fv), int(fh)
		v1, h1 := min(v0+1, pv-1), min(h0+1, ph-1)
		tv, th := float32(fv-float64(v0)), float32(fh-float64(h0))
		g := func(v, h int) float32 { return gains[(v*ph+h)*mapPlanes+mp] }
		a := g(v0, h0)*(1-th) + g(v0, h1)*th
		c := g(v1, h0)*(1-th) + g(v1, h1)*th
		return a*(1-tv) + c*tv
	}
	bottom, right = min(bottom, bounds.Dy()), min(right, bounds.Dx())
	rows := (bottom - top + rowPitch - 1) / rowPitch
	if rows <= 0 || right <= left {
		return
	}
	raster.ParallelRows(rows, func(r0, r1 int) {
		for ri := r0; ri < r1; ri++ {
			row := top + ri*rowPitch
			fv := (float64(row)/bh - orV) / spV
			y := bounds.Min.Y + row
			for col := left; col < right; col += colPitch {
				fh := (float64(col)/bw - orH) / spH
				x := bounds.Min.X + col
				for pl := plane; pl < plane+planes && pl < im.Channels; pl++ {
					g := gainAt(fv, fh, min(pl-plane, mapPlanes-1))
					i := (y*im.W+x)*im.Channels + pl
					var black float32
					if afterBlack {
						if im.Channels == 1 {
							black = im.BlackAt(x, y)
						} else {
							black = im.Black[pl]
						}
					}
					v := black + (float32(im.Data[i])-black)*g
					im.Data[i] = uint16(min(max(v+0.5, 0), 65535))
				}
			}
		}
	})
}

// dngFixConstant replaces every photosite equal to the constant (a dead
// pixel marker written by the camera) by the mean of its nearest good
// neighbours of the same colour.
func dngFixConstant(im *Image, c uint32, bounds image.Rectangle) {
	if c > 65535 {
		return
	}
	var bad []image.Point
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		row := im.Data[y*im.W : (y+1)*im.W]
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if uint32(row[x]) == c {
				bad = append(bad, image.Pt(x, y))
			}
		}
	}
	dngFixPoints(im, bad, func(x, y int) bool { return uint32(im.Data[y*im.W+x]) == c })
}

// dngFixList repairs the bad points and rectangles of a FixBadPixelsList
// opcode (coordinates relative to bounds).
func dngFixList(im *Image, b []byte, bounds image.Rectangle) {
	be := binary.BigEndian
	if len(b) < 12 {
		return
	}
	np, nr := int(be.Uint32(b[4:])), int(be.Uint32(b[8:]))
	if np < 0 || nr < 0 || len(b) < 12+8*np+16*nr {
		return
	}
	set := map[image.Point]bool{}
	var bad []image.Point
	add := func(x, y int) {
		pt := image.Pt(bounds.Min.X+x, bounds.Min.Y+y)
		if pt.In(bounds) && !set[pt] {
			set[pt] = true
			bad = append(bad, pt)
		}
	}
	for i := 0; i < np; i++ {
		add(int(be.Uint32(b[12+8*i+4:])), int(be.Uint32(b[12+8*i:])))
	}
	for i := 0; i < nr; i++ {
		q := b[12+8*np+16*i:]
		t, l, bo, r := int(be.Uint32(q)), int(be.Uint32(q[4:])), int(be.Uint32(q[8:])), int(be.Uint32(q[12:]))
		for y := t; y < bo && y-t < 4096; y++ {
			for x := l; x < r && x-l < 4096; x++ {
				add(x, y)
			}
		}
	}
	dngFixPoints(im, bad, func(x, y int) bool { return set[image.Pt(x, y)] })
}

// dngFixPoints interpolates each bad photosite from the same-colour
// neighbours two photosites away (and the diagonal ones for green, which
// has twice the density), ignoring neighbours that are bad themselves.
// Results are computed before any is written so the order does not matter.
func dngFixPoints(im *Image, bad []image.Point, isBad func(x, y int) bool) {
	vals := make([]uint16, len(bad))
	for i, p := range bad {
		col := im.ColorAt(p.X, p.Y)
		sum, n := 0, 0
		try := func(dx, dy int) {
			x, y := p.X+dx, p.Y+dy
			if x < 0 || y < 0 || x >= im.W || y >= im.H || im.ColorAt(x, y) != col || isBad(x, y) {
				return
			}
			sum += int(im.Data[y*im.W+x])
			n++
		}
		for _, d := range [][2]int{{-2, 0}, {2, 0}, {0, -2}, {0, 2}, {-1, -1}, {1, -1}, {-1, 1}, {1, 1}} {
			try(d[0], d[1])
		}
		if n > 0 {
			vals[i] = uint16((sum + n/2) / n)
		} else {
			vals[i] = im.Data[p.Y*im.W+p.X]
		}
	}
	for i, p := range bad {
		im.Data[p.Y*im.W+p.X] = vals[i]
	}
}
