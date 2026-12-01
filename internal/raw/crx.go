package raw

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Canon CRX, the codec of the raw image data in CR3 files.
//
// This decoder was written from a format description of the codec and the
// public CR3 notes (https://github.com/lclevy/canon_cr3), not from another
// implementation's code. The sample tests check that its output is
// bit-identical to the raw_image of LibRaw 0.22, used as a black box.
//
// The CMP1 box of a raw track gives the image size, the tile size, the bit
// depth, the number of planes (4 for a Bayer sensor: one per position of
// the 2×2 CFA cell, each a quarter of the image) and the number of wavelet
// levels: 0 for lossless "RAW", 1 to 3 for lossy "C-RAW".
//
// Every plane is cut into the same grid of tiles, and each (tile, plane)
// pair is coded on its own, so the pairs are decoded in parallel. The
// track's sample starts with a header area listing, for each tile, its
// byte size, then for each plane its size and flags, then for each subband
// its size and quantiser. The data area follows in the same order.
//
// A subband is a raster of integers coded row by row with an adaptive
// Golomb–Rice code (escaping to a fixed-width value after a long prefix)
// mixed with run lengths for flat areas. Rows of a predicted band (the
// lossless image, or the low band of a wavelet) are coded as residuals of a
// median edge predictor on the left, upper and upper-left samples, as in
// JPEG-LS; the Rice parameter follows the local activity. High bands are
// coded directly, with a Rice parameter that also looks at the row above.
// Lossless tiles have a single band, the tile itself. An optional
// "rounded" lossless mode codes residuals in steps of 1, 2 or 4.
//
// C-RAW tiles are a 1- to 3-level LeGall 5/3 integer wavelet decomposition.
// Each subband row is dequantised either with a scalar step per subband,
// which may change from row to row, or (CMP1 version 2) with a QP map coded
// per tile, giving a step for every 8×2 block. The inverse transform runs
// as a pipeline that pulls rows on demand through each level, so only five
// rows per level are held in memory. Toward a neighbouring tile the bands
// carry a few coefficients from beyond the edge, which the lifting steps
// use instead of mirroring. Where a tile has a tile below, the reference
// decoder's pipeline repeats a few stale rows at the bottom; the pipeline
// here is modelled step by step so that this is reproduced too.
//
// The decoded samples are offset to unsigned, clamped and written into
// the mosaic at their plane's CFA position. A rare variant (encType 3, raw
// burst) codes a luma/colour-difference transform of the four planes,
// undone once all planes are decoded.
//
// Undefined cases that real files never contain (zero sizes, reading past
// the end of a bitstream, out-of-range tables) are rejected with errCRX.

var errCRX = errors.New("CRX")

func crxErr(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errCRX}, args...)...)
}

// crxHeader is the parsed CMP1 box of a CR3 track.
type crxHeader struct {
	fWidth, fHeight int // full image size in pixels (the Bayer mosaic)
	nBits           int // bits per sample
	nPlanes         int // 4 for Bayer raw (R, G1, G2, B)
	cfaLayout       int // 0..3: RGGB, GRBG, GBRG, BGGR
	encType         int // encoding type; 3 = the variant with medianBits
	imageLevels     int // 0 = lossless, >0 = C-RAW (wavelet levels)
	medianBits      int // effective bits when encType == 3

	version               int // 0x100 or 0x200
	tileWidth, tileHeight int // full-resolution tile size
	mdatHdrSize           int // bytes of the header area at the start of the sample
}

// parseCrxHeader parses the payload of a CMP1 box (without the box header).
//
//	0  2  0xFFFF            16 4  tile width
//	2  2  header size       20 4  tile height
//	4  2  version           24 1  bits per sample
//	8  4  width             25 1  planes << 4 | CFA layout
//	12 4  height            26 1  encType << 4 | wavelet levels
//	28 4  header area size  32 1  bit 7: extended header
//	56 1  bit 6: median bits present (extended, 4 planes)
//	84 1  median bits
func parseCrxHeader(p []byte) (crxHeader, error) {
	var h crxHeader
	if len(p) < 40 {
		return h, crxErr("CMP1 box too short (%d bytes)", len(p))
	}
	be := binary.BigEndian
	h.version = int(be.Uint16(p[4:]))
	h.fWidth = int(int32(be.Uint32(p[8:])))
	h.fHeight = int(int32(be.Uint32(p[12:])))
	h.tileWidth = int(int32(be.Uint32(p[16:])))
	h.tileHeight = int(int32(be.Uint32(p[20:])))
	h.nBits = int(p[24])
	h.nPlanes = int(p[25] >> 4)
	h.cfaLayout = int(p[25] & 15)
	h.encType = int(p[26] >> 4)
	h.imageLevels = int(p[26] & 15)
	h.mdatHdrSize = int(int32(be.Uint32(p[28:])))
	h.medianBits = h.nBits
	if p[32]&0x80 != 0 && h.nPlanes == 4 && len(p) > 56 && p[56]&0x40 != 0 && len(p) > 84 {
		h.medianBits = int(p[84])
	}

	switch {
	case h.version != 0x100 && h.version != 0x200:
		return h, crxErr("unknown CMP1 version %#x", h.version)
	case h.mdatHdrSize <= 0:
		return h, crxErr("bad header area size %d", h.mdatHdrSize)
	case h.encType == 1 && h.nBits > 15,
		h.encType != 1 && (h.encType != 0 && h.encType != 3 || h.nBits > 14):
		return h, crxErr("unsupported encoding %d with %d bits", h.encType, h.nBits)
	case h.nBits == 0:
		return h, crxErr("zero bit depth")
	}
	if h.nPlanes == 1 {
		if h.cfaLayout != 0 || h.encType != 0 || h.nBits != 8 {
			return h, crxErr("bad single-plane image")
		}
	} else if h.nPlanes != 4 || h.fWidth&1 != 0 || h.fHeight&1 != 0 || h.tileWidth&1 != 0 ||
		h.tileHeight&1 != 0 || h.cfaLayout > 3 || h.nBits == 8 {
		return h, crxErr("bad plane layout (%d planes, CFA %d)", h.nPlanes, h.cfaLayout)
	}
	switch {
	case h.fWidth <= 0 || h.fHeight <= 0 || h.tileWidth <= 0 || h.tileHeight <= 0:
		return h, crxErr("bad size %dx%d, tile %dx%d", h.fWidth, h.fHeight, h.tileWidth, h.tileHeight)
	case h.tileWidth > h.fWidth || h.tileHeight > h.fHeight:
		return h, crxErr("tile %dx%d larger than image %dx%d", h.tileWidth, h.tileHeight, h.fWidth, h.fHeight)
	case h.imageLevels > 3:
		return h, crxErr("%d wavelet levels", h.imageLevels)
	case h.encType == 3 && (h.medianBits == 0 || h.medianBits > 16):
		return h, crxErr("%d median bits", h.medianBits)
	}
	// Plane and grid limits (the decoder checks the minimum tile size).
	pw, ph, tw, th := h.fWidth, h.fHeight, h.tileWidth, h.tileHeight
	if h.nPlanes == 4 {
		pw, ph, tw, th = pw/2, ph/2, tw/2, th/2
	}
	if h.fWidth > MaxSide || h.fHeight > MaxSide || pw > crxMaxPlaneSide || ph > crxMaxPlaneSide ||
		tw <= 0 || th <= 0 || (pw+tw-1)/tw > crxMaxTiles || (ph+th-1)/th > crxMaxTiles {
		return h, crxErr("image %dx%d with %dx%d tiles too large", h.fWidth, h.fHeight, h.tileWidth, h.tileHeight)
	}
	return h, nil
}

// Header area markers and limits.
const (
	crxTileMark     = 0xFF01
	crxTileMarkQP   = 0xFF11
	crxPlaneMark    = 0xFF02
	crxPlaneMarkNew = 0xFF12
	crxBandMark     = 0xFF03
	crxBandMarkNew  = 0xFF13
	crxMinTile      = 22    // smallest plane tile side
	crxMaxPlaneSide = 32767 // largest plane side
	crxMaxTiles     = 255   // largest number of tile columns or rows
	crxBurstLimit   = 2048 << 20
)

// crxBandGeo is the size of a subband of a tile and, for the QP map, the
// extension coefficients on each side and the column shift to the map.
type crxBandGeo struct {
	w, h                               int
	colStart, colEnd, rowStart, rowEnd int
	qShift                             int
}

// crxBandInfo is one subband of a (tile, plane) from the header area.
type crxBandInfo struct {
	size, dataSize uint32 // bytes in the data area, of which coded
	data           []byte // the bitstream, nil when empty
	perLineQ       bool   // a quantiser update precedes each row
	q              int32  // initial quantiser (old header form)
	qMult          uint32 // QP map scaling (new header form)
	qBase          int32
}

type crxPlaneInfo struct {
	size       uint32
	predictive bool // the low band is coded with the median predictor
	round      uint // rounding code: residual step 1<<(round-1), 0 = none
	skip       bool // not decoded (lossless plane stopped by an empty band)
	bands      []crxBandInfo
}

type crxTile struct {
	left, top  int // position in the plane
	w, h       int
	l, r, t, b bool // has a neighbour on that side
	size       uint32
	hasQP      bool  // the tile header announces a QP map
	qpSize     int64 // 64-bit: a u32 field, also on 32-bit platforms
	extraSize  int
	qp         *crxQPTables // decoded QP map (version 0x200 only), &qpTables
	qpTables   crxQPTables
	geo        []crxBandGeo // per subband, shared by all planes
	levelW     [3]int       // size reconstructed by each wavelet level
	levelH     [3]int
	planes     []crxPlaneInfo
}

// crxImage is a parsed and validated sample.
type crxImage struct {
	hdr            crxHeader
	planeW, planeH int
	tileW, tileH   int
	cols, rows     int
	tiles          []crxTile
}

// crxDecode decodes the image sample data (one mdat sample, the whole
// frame) into out, a W*H Bayer mosaic in raster order, with the same
// values LibRaw puts in raw_image. It must never panic on corrupt data.
func crxDecode(hdr crxHeader, data []byte, out []uint16) error {
	img, err := crxParse(hdr, data)
	if err != nil {
		return err
	}
	if int64(len(out)) != int64(hdr.fWidth)*int64(hdr.fHeight) {
		return crxErr("output buffer of %d samples for a %dx%d image", len(out), hdr.fWidth, hdr.fHeight)
	}
	return img.decode(out)
}

// crxParse checks the header and parses the header area of a sample, then
// locates every bitstream and decodes the QP maps.
func crxParse(hdr crxHeader, data []byte) (*crxImage, error) {
	// The header normally comes from parseCrxHeader; check again what the
	// decoder relies on, in case it does not.
	if hdr.fWidth <= 0 || hdr.fHeight <= 0 || hdr.tileWidth <= 0 || hdr.tileHeight <= 0 ||
		hdr.tileWidth > hdr.fWidth || hdr.tileHeight > hdr.fHeight ||
		hdr.version != 0x100 && hdr.version != 0x200 || hdr.mdatHdrSize <= 0 ||
		hdr.imageLevels < 0 || hdr.imageLevels > 3 || hdr.nBits <= 0 || hdr.nBits > 15 ||
		hdr.encType != 0 && hdr.encType != 1 && hdr.encType != 3 ||
		hdr.encType == 3 && (hdr.medianBits <= 0 || hdr.medianBits > 16) ||
		hdr.nPlanes == 1 && (hdr.encType != 0 || hdr.cfaLayout != 0) ||
		hdr.nPlanes == 4 && (hdr.cfaLayout < 0 || hdr.cfaLayout > 3 ||
			(hdr.fWidth|hdr.fHeight|hdr.tileWidth|hdr.tileHeight)&1 != 0) ||
		hdr.nPlanes != 1 && hdr.nPlanes != 4 {
		return nil, crxErr("invalid header")
	}
	img := &crxImage{hdr: hdr}
	img.planeW, img.planeH = hdr.fWidth, hdr.fHeight
	img.tileW, img.tileH = hdr.tileWidth, hdr.tileHeight
	if hdr.nPlanes == 4 {
		img.planeW, img.planeH = hdr.fWidth/2, hdr.fHeight/2
		img.tileW, img.tileH = hdr.tileWidth/2, hdr.tileHeight/2
	}
	if img.tileW < crxMinTile || img.tileH < crxMinTile {
		return nil, crxErr("tile %dx%d too small", img.tileW, img.tileH)
	}
	if img.planeW > crxMaxPlaneSide || img.planeH > crxMaxPlaneSide {
		return nil, crxErr("plane %dx%d too large", img.planeW, img.planeH)
	}
	img.cols = (img.planeW + img.tileW - 1) / img.tileW
	img.rows = (img.planeH + img.tileH - 1) / img.tileH
	if img.cols > crxMaxTiles || img.rows > crxMaxTiles {
		return nil, crxErr("%dx%d tiles", img.cols, img.rows)
	}
	lastW := img.planeW - img.tileW*(img.cols-1)
	lastH := img.planeH - img.tileH*(img.rows-1)
	if lastW < crxMinTile || lastH < crxMinTile {
		return nil, crxErr("last tile %dx%d too small", lastW, lastH)
	}
	if hdr.encType == 3 && int64(img.planeW)*int64(img.planeH)*8 > crxBurstLimit {
		return nil, crxErr("burst image too large")
	}
	if int64(hdr.mdatHdrSize) > int64(len(data)) {
		return nil, crxErr("header area of %d bytes in a %d-byte sample", hdr.mdatHdrSize, len(data))
	}

	img.tiles = make([]crxTile, img.cols*img.rows)
	nSub := 3*hdr.imageLevels + 1
	geo := make([]crxBandGeo, len(img.tiles)*nSub)
	for ty := 0; ty < img.rows; ty++ {
		for tx := 0; tx < img.cols; tx++ {
			t := &img.tiles[ty*img.cols+tx]
			t.left, t.top = tx*img.tileW, ty*img.tileH
			t.w, t.h = img.tileW, img.tileH
			if tx == img.cols-1 {
				t.w = lastW
			}
			if ty == img.rows-1 {
				t.h = lastH
			}
			t.l, t.r = tx > 0, tx < img.cols-1
			t.t, t.b = ty > 0, ty < img.rows-1
			t.geo = geo[:nSub:nSub]
			geo = geo[nSub:]
			if err := t.geometry(hdr.imageLevels); err != nil {
				return nil, err
			}
		}
	}
	if err := img.parseHeaderArea(data[:hdr.mdatHdrSize]); err != nil {
		return nil, err
	}
	if err := img.locate(data); err != nil {
		return nil, err
	}
	return img, nil
}

// parseHeaderArea reads the tile, plane and subband headers:
//
//	tile    FF01|FF11  len(8|16)  tileSize(4)  index(2)  0|4000(2)
//	        [qpSize(4)  extraSize(2)  0(2)]                     len 16
//	plane   FF02|FF12  8  planeSize(4)  c<<4|pred<<3|round<<1  0 0 0
//	band    FF03  8   bandSize(4)  i<<28|perLine<<27|q<<19|tail
//	        FF13  16  bandSize(4)  i<<12(2)  qMult(2)  qBase(4)  tail(2)  0(2)
func (img *crxImage) parseHeaderArea(h []byte) error {
	be := binary.BigEndian
	nSub := 3*img.hdr.imageLevels + 1
	nPlanes := img.hdr.nPlanes
	planes := make([]crxPlaneInfo, len(img.tiles)*nPlanes)
	bands := make([]crxBandInfo, len(planes)*nSub)
	for ti := range img.tiles {
		t := &img.tiles[ti]
		if len(h) < 4 {
			return crxErr("tile %d: header area truncated", ti)
		}
		mark, l := be.Uint16(h), int(be.Uint16(h[2:]))
		if !(l == 8 && (mark == crxTileMark || mark == crxTileMarkQP) || l == 16 && mark == crxTileMarkQP) {
			return crxErr("tile %d: bad header %#x/%d", ti, mark, l)
		}
		if len(h) < l+4 {
			return crxErr("tile %d: header area truncated", ti)
		}
		flags := uint16(0)
		if l == 16 {
			flags = 0x4000
		}
		if be.Uint16(h[10:]) != flags {
			return crxErr("tile %d: bad header flags", ti)
		}
		if int(be.Uint16(h[8:])) != ti {
			return crxErr("tile %d: header has index %d", ti, be.Uint16(h[8:]))
		}
		t.size = be.Uint32(h[4:])
		if l == 16 {
			if be.Uint16(h[18:]) != 0 {
				return crxErr("tile %d: bad header", ti)
			}
			t.hasQP = true
			t.qpSize = int64(be.Uint32(h[12:]))
			t.extraSize = int(be.Uint16(h[16:]))
		}
		h = h[l+4:]

		t.planes = planes[ti*nPlanes : (ti+1)*nPlanes : (ti+1)*nPlanes]
		for c := range t.planes {
			p := &t.planes[c]
			if len(h) < 12 {
				return crxErr("tile %d plane %d: header area truncated", ti, c)
			}
			mark := be.Uint16(h)
			if mark != crxPlaneMark && mark != crxPlaneMarkNew || be.Uint16(h[2:]) != 8 ||
				int(h[8]>>4) != c || h[9]|h[10]|h[11] != 0 {
				return crxErr("tile %d plane %d: bad header", ti, c)
			}
			p.size = be.Uint32(h[4:])
			p.predictive = h[8]&8 != 0
			p.round = uint(h[8]>>1) & 3
			if p.round != 0 && (img.hdr.imageLevels != 0 || !p.predictive) {
				return crxErr("tile %d plane %d: rounding without prediction", ti, c)
			}
			h = h[12:]

			k := ti*nPlanes + c
			p.bands = bands[k*nSub : (k+1)*nSub : (k+1)*nSub]
			for i := range p.bands {
				b := &p.bands[i]
				if len(h) < 4 {
					return crxErr("tile %d plane %d band %d: header area truncated", ti, c, i)
				}
				mark, l := be.Uint16(h), int(be.Uint16(h[2:]))
				if len(h) < l+4 {
					return crxErr("tile %d plane %d band %d: header area truncated", ti, c, i)
				}
				if !(mark == crxBandMark && l == 8 || mark == crxBandMarkNew && l == 16) || int(h[8]>>4) != i {
					return crxErr("tile %d plane %d band %d: bad header", ti, c, i)
				}
				b.size = be.Uint32(h[4:])
				var tail uint32
				if l == 8 {
					w := be.Uint32(h[8:])
					b.perLineQ = w&(1<<27) != 0
					b.q = int32(w >> 19 & 0xff)
					tail = w & (1<<19 - 1)
				} else {
					if be.Uint16(h[8:])&0xfff != 0 || be.Uint16(h[18:]) != 0 {
						return crxErr("tile %d plane %d band %d: bad header", ti, c, i)
					}
					b.qMult = uint32(be.Uint16(h[10:]))
					b.qBase = int32(be.Uint32(h[12:]))
					tail = uint32(be.Uint16(h[16:]))
				}
				if tail > b.size {
					return crxErr("tile %d plane %d band %d: %d tail bytes in %d", ti, c, i, tail, b.size)
				}
				b.dataSize = b.size - tail
				h = h[l+4:]
			}
		}
	}
	return nil
}

// locate finds every bitstream in the data area and decodes the QP maps.
// A lossless plane whose band is empty in some tile is not decoded from
// that tile on (the reference decoder stops there without an error).
func (img *crxImage) locate(data []byte) error {
	base := int64(img.hdr.mdatHdrSize)
	stopped := make([]bool, img.hdr.nPlanes)
	tileOff := int64(0)
	for ti := range img.tiles {
		t := &img.tiles[ti]
		if t.hasQP && img.hdr.version == 0x200 {
			start := base + tileOff
			if start+t.qpSize > int64(len(data)) {
				return crxErr("tile %d: QP map outside the sample", ti)
			}
			qp, err := decodeQPMap(data[start:start+t.qpSize], t, img.hdr.imageLevels)
			if err != nil {
				return fmt.Errorf("tile %d: %w", ti, err)
			}
			t.qp = qp
		}
		planeOff := base + tileOff + t.qpSize + int64(t.extraSize)
		for c := range t.planes {
			p := &t.planes[c]
			if img.hdr.imageLevels == 0 && (stopped[c] || p.bands[0].dataSize == 0) {
				stopped[c] = true
				p.skip = true
			}
			off := planeOff
			for i := range p.bands {
				b := &p.bands[i]
				if b.dataSize > 0 && !p.skip {
					if off < 0 || off+int64(b.dataSize) > int64(len(data)) {
						return crxErr("tile %d plane %d band %d: data outside the sample", ti, c, i)
					}
					b.data = data[off : off+int64(b.dataSize)]
				}
				off += int64(b.size)
			}
			planeOff += int64(p.size)
		}
		tileOff += int64(t.size)
	}
	return nil
}

// crxExt gives, per number of wavelet levels and tile side mod 8, the
// number of extension coefficients stored toward a neighbour: per
// decomposition step (finest first) high-pass then low-pass.
var crxExt = [3][8][6]int{
	{{1, 1, 0, 0, 0, 0}, {1, 0, 0, 0, 0, 0}, {1, 1, 0, 0, 0, 0}, {1, 0, 0, 0, 0, 0},
		{1, 1, 0, 0, 0, 0}, {1, 0, 0, 0, 0, 0}, {1, 1, 0, 0, 0, 0}, {1, 0, 0, 0, 0, 0}},
	{{1, 1, 1, 1, 0, 0}, {1, 0, 1, 0, 0, 0}, {1, 2, 2, 1, 0, 0}, {1, 1, 1, 1, 0, 0},
		{1, 1, 1, 1, 0, 0}, {1, 0, 1, 0, 0, 0}, {1, 2, 2, 1, 0, 0}, {1, 1, 1, 1, 0, 0}},
	{{1, 1, 1, 1, 1, 1}, {1, 0, 1, 0, 1, 0}, {1, 2, 2, 2, 2, 1}, {1, 1, 1, 2, 2, 1},
		{1, 1, 1, 2, 2, 1}, {1, 0, 1, 1, 1, 1}, {1, 2, 2, 1, 1, 1}, {1, 1, 1, 1, 1, 1}},
}

// geometry computes the subband sizes of a tile and the size each wavelet
// level reconstructs. Subband 0 is the coarsest low band; 3ℓ+1, 3ℓ+2 and
// 3ℓ+3 are the HL, LH and HH bands of level ℓ (0 = coarsest).
func (t *crxTile) geometry(n int) error {
	if len(t.geo) != 3*n+1 {
		t.geo = make([]crxBandGeo, 3*n+1)
	}
	if n == 0 {
		t.geo[0] = crxBandGeo{w: t.w, h: t.h}
		return nil
	}
	b2i := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	ew, eh := crxExt[n-1][t.w%8], crxExt[n-1][t.h%8]
	bw, bh := t.w, t.h
	for s := 0; s < n; s++ {
		ow, oh := bw&1, bh&1
		bw, bh = (bw+ow)/2, (bh+oh)/2
		var xh, xl, yh, yl int
		if t.r {
			xh, xl = ew[2*s], ew[2*s+1]
		}
		if t.b {
			yh, yl = eh[2*s], eh[2*s+1]
		}
		cs, rs := b2i(t.l), b2i(t.t)
		xh += cs
		yh += rs
		l := n - 1 - s
		qs := 3 - (s + 1)
		t.geo[3*l+3] = crxBandGeo{bw + xh - ow, bh + yh - oh, cs, xh - cs, rs, yh - rs, qs}
		t.geo[3*l+2] = crxBandGeo{bw + xl, bh + yh - oh, 0, xl, rs, yh - rs, qs}
		t.geo[3*l+1] = crxBandGeo{bw + xh - ow, bh + yl, cs, xh - cs, 0, yl, qs}
	}
	var xl, yl int
	if t.r {
		xl = ew[2*n-1]
	}
	if t.b {
		yl = eh[2*n-1]
	}
	t.geo[0] = crxBandGeo{bw + xl, bh + yl, 0, xl, 0, yl, 3 - n}

	t.levelW[n-1], t.levelH[n-1] = t.w, t.h
	for l := 0; l < n-1; l++ {
		t.levelW[l] = t.geo[3*(l+1)+2].w
		t.levelH[l] = t.geo[3*(l+1)+1].h
	}
	// The inverse transform reads each band row up to an index set by the
	// level width; the sizes above always allow it, but check anyway.
	for l := 0; l < n; l++ {
		w, h := t.levelW[l], t.levelH[l]
		if w < 6 || h < 6 {
			return crxErr("wavelet level %d of %dx%d", l, w, h)
		}
		llw := t.geo[0].w
		if l > 0 {
			llw = t.levelW[l-1]
		}
		lo, hi := crxSynthNeeds(w, t.l, t.r)
		if llw < lo || t.geo[3*l+2].w < lo || t.geo[3*l+1].w < hi || t.geo[3*l+3].w < hi {
			return crxErr("wavelet level %d: bands too narrow", l)
		}
	}
	return nil
}
