package raw

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"io"
)

// Canon CR3 container.
//
// A CR3 file is an ISO base media file (ISO/IEC 14496-12) with major brand
// "crx ". The layout, as documented by Laurent Clévy
// (https://github.com/lclevy/canon_cr3), is:
//
//	ftyp
//	moov
//	  uuid 85c0b687-820f-11e0-8111-f4ce462b6a48   Canon metadata
//	    CNCV  compressor version string
//	    CCTP  track directory: CCDT records (image type, track index)
//	    CMT1  TIFF: IFD0              CMT2  TIFF: Exif IFD
//	    CMT3  TIFF: Canon maker note  CMT4  TIFF: GPS IFD
//	    THMB  160x120 JPEG thumbnail
//	  trak 1  full-size JPEG          (stsd entry CRAW containing JPEG)
//	  trak 2  small CRX raw            (CRAW containing CMP1, CDI1)
//	  trak 3  full-size CRX raw        (CRAW containing CMP1, CDI1)
//	  trak 4  Canon timed metadata     (stsd entry CTMD)
//	  trak 5  dual-pixel second frame  (optional)
//	uuid eaf42b5e-...  PRVW 1620x1080 JPEG preview
//	mdat    the samples of every track
//
// Each track's stsz/co64 boxes locate its sample in mdat. The CMP1 box is
// the CRX image header (see crx.go). Colour data (white balance, black and
// white levels) is not in CMT3 on current bodies but in a maker note inside
// the CTMD sample of trak 4, so that is parsed too.
//
// Everything in this file is written from the public format descriptions
// (Clévy's notes, ExifTool's tag tables, ISO/IEC 14496-12). Only the CRX
// codec in crx.go is derived from LibRaw.

var (
	cr3CanonUUID   = [16]byte{0x85, 0xc0, 0xb6, 0x87, 0x82, 0x0f, 0x11, 0xe0, 0x81, 0x11, 0xf4, 0xce, 0x46, 0x2b, 0x6a, 0x48}
	cr3PreviewUUID = [16]byte{0xea, 0xf4, 0x2b, 0x5e, 0x1c, 0x98, 0x4b, 0x88, 0xb9, 0xfb, 0xb7, 0xdc, 0x40, 0x6e, 0x4d, 0x16}
)

func init() {
	Register(Format{
		Name:   "CR3",
		Sniff:  sniffCR3,
		Decode: decodeCR3,
	})
}

func sniffCR3(head []byte, _ io.ReaderAt, _ int64) bool {
	return len(head) >= 12 && string(head[4:8]) == "ftyp" && string(head[8:12]) == "crx "
}

// cr3Track is one trak of the movie box.
type cr3Track struct {
	index   int    // 1-based, in file order
	entry   string // stsd sample entry type: "CRAW" or "CTMD"
	jpeg    bool   // CRAW holding a JPEG image
	cmp1    []byte // CMP1 payload for CRX tracks
	hdr     crxHeader
	samples sampleTable
}

func (t *cr3Track) sample(i int) (off, size int64, ok bool) {
	if i >= len(t.samples.Offsets) || i >= len(t.samples.Sizes) {
		return 0, 0, false
	}
	return t.samples.Offsets[i], t.samples.Sizes[i], true
}

type cr3File struct {
	r         io.ReaderAt
	size      int64
	cmt       [4]*TIFF // CMT1..CMT4
	tracks    []cr3Track
	mainTrack int // index in tracks of the full-size raw, -1 if unknown
	ccdtMain  int // trak index of the CCDT record of type 0, 0 if none
	thumbOff  int64
	thumbLen  int64
	prvwOff   int64
	prvwLen   int64
}

func parseCR3(r io.ReaderAt, size int64) (*cr3File, error) {
	f := &cr3File{r: r, size: size, mainTrack: -1}
	top, err := readBoxes(r, 0, size)
	if err != nil && len(top) == 0 {
		return nil, err
	}
	if len(top) == 0 || top[0].Type != "ftyp" {
		return nil, fmt.Errorf("%w: no ftyp box", ErrUnsupported)
	}
	moov, ok := findBox(top, "moov")
	if !ok {
		return nil, fmt.Errorf("CR3: no moov box")
	}
	for _, b := range top {
		if b.Type == "uuid" && b.UUID == cr3PreviewUUID {
			f.parsePreviewUUID(b)
		}
	}
	kids, err := readBoxes(r, moov.Off, moov.End())
	if err != nil && len(kids) == 0 {
		return nil, err
	}
	for _, b := range kids {
		switch {
		case b.Type == "uuid" && b.UUID == cr3CanonUUID:
			f.parseCanonUUID(b)
		case b.Type == "trak":
			t := cr3Track{index: len(f.tracks) + 1}
			if f.parseTrack(b, &t) == nil {
				f.tracks = append(f.tracks, t)
			}
		}
	}

	// The main image is the track the CCTP directory marks as type 0
	// (full-size CRX); failing that, the first largest CRX track. Taking
	// the first matters for dual-pixel files whose trak 5 has the same
	// size as the main image.
	best := -1
	for i, t := range f.tracks {
		if t.cmp1 == nil {
			continue
		}
		if f.ccdtMain != 0 && t.index == f.ccdtMain {
			best = i
			break
		}
		if best < 0 || t.hdr.fWidth*t.hdr.fHeight > f.tracks[best].hdr.fWidth*f.tracks[best].hdr.fHeight {
			best = i
		}
	}
	f.mainTrack = best
	return f, nil
}

func (f *cr3File) parseCanonUUID(u bmffBox) {
	kids, _ := readBoxes(f.r, u.Off, u.End())
	for _, b := range kids {
		switch b.Type {
		case "CMT1", "CMT2", "CMT3", "CMT4":
			if t, err := ParseTIFF(f.r, f.size, b.Off); err == nil {
				f.cmt[b.Type[3]-'1'] = t
			}
		case "CCTP":
			// 12 bytes (two longs and a record count), then CCDT boxes:
			// 8-byte image type, 4-byte dual-pixel flag, 4-byte trak index.
			if b.Size < 12 {
				continue
			}
			recs, _ := readBoxes(f.r, b.Off+12, b.End())
			for _, c := range recs {
				p, err := readPayload(f.r, c, 64)
				if c.Type != "CCDT" || err != nil || len(p) < 16 {
					continue
				}
				if binary.BigEndian.Uint64(p) == 0 && f.ccdtMain == 0 {
					f.ccdtMain = int(binary.BigEndian.Uint32(p[12:]))
				}
			}
		case "THMB":
			// version(1) flags(3) width(2) height(2) jpeg size(4) ... jpeg at 16
			var h [12]byte
			if b.Size >= 16 {
				if _, err := f.r.ReadAt(h[:], b.Off); err == nil {
					n := int64(binary.BigEndian.Uint32(h[8:]))
					if n > 0 && 16+n <= b.Size {
						f.thumbOff, f.thumbLen = b.Off+16, n
					}
				}
			}
		}
	}
}

func (f *cr3File) parsePreviewUUID(u bmffBox) {
	// The payload starts with 8 bytes before the PRVW box.
	if u.Size < 8 {
		return
	}
	kids, _ := readBoxes(f.r, u.Off+8, u.End())
	prvw, ok := findBox(kids, "PRVW")
	if !ok || prvw.Size < 16 {
		return
	}
	// unknown(4) 1(2) width(2) height(2) 1(2) jpeg size(4), jpeg at 16
	var h [16]byte
	if _, err := f.r.ReadAt(h[:], prvw.Off); err != nil {
		return
	}
	n := int64(binary.BigEndian.Uint32(h[12:]))
	if n > 0 && 16+n <= prvw.Size {
		f.prvwOff, f.prvwLen = prvw.Off+16, n
	}
}

func (f *cr3File) parseTrack(trak bmffBox, t *cr3Track) error {
	stbl, ok := boxPath(f.r, trak, "mdia", "minf", "stbl")
	if !ok {
		return fmt.Errorf("CR3: track %d without stbl", t.index)
	}
	stsd, ok := boxPath(f.r, stbl, "stsd")
	if !ok || stsd.Size < 8 {
		return fmt.Errorf("CR3: track %d without stsd", t.index)
	}
	entries, _ := readBoxes(f.r, stsd.Off+8, stsd.End())
	if len(entries) == 0 {
		return fmt.Errorf("CR3: track %d: empty stsd", t.index)
	}
	e := entries[0]
	t.entry = e.Type
	if e.Type == "CRAW" && e.Size > 82 {
		// CRAW is a VisualSampleEntry (78 bytes after the box header) plus
		// 4 Canon bytes; child boxes (JPEG, or CMP1 and CDI1) follow.
		kids, _ := readBoxes(f.r, e.Off+82, e.End())
		for _, k := range kids {
			switch k.Type {
			case "JPEG":
				t.jpeg = true
			case "CMP1":
				p, err := readPayload(f.r, k, 4096)
				if err != nil {
					continue
				}
				if hdr, err := parseCrxHeader(p); err == nil {
					t.cmp1, t.hdr = p, hdr
				}
			}
		}
	}
	st, err := parseSampleTable(f.r, stbl)
	if err != nil {
		return err
	}
	t.samples = st
	return nil
}

// Canon ColorData (maker note tag 0x4001) layouts, as word (int16)
// indices, from ExifTool's Canon ColorData9..12 tables. Versions:
// 16-19 M50, R, RP, 250D, 90D, 850D, M6 II, M200 (ColorData9);
// 32-33 1D X III, R5, R6 (ColorData10); 34, 48 R3, R7, R10, R50, R6 II
// (ColorData11); 64-67 R1, R5 II, R50 V, R6 III, R8 II (ColorData12).
var cr3ColorDataLayouts = []struct {
	versions                       []int16
	asShot, black, white, specular int
}{
	{[]int16{16, 17, 18, 19}, 71, 329, 796, 797},
	{[]int16{32, 33}, 85, 343, 810, 811},
	{[]int16{34, 48}, 105, 363, 640, 641},
	{[]int16{64, 65, 66, 67}, 105, 383, 660, 661},
}

type canonColor struct {
	asShot   [4]int // R G1 G2 B multipliers (G = 1024)
	black    [4]int // per channel black, same order
	white    int    // NormalWhiteLevel
	specular int    // SpecularWhiteLevel: the real clipping level
	ok       bool
}

func parseColorData(b []byte, order binary.ByteOrder) canonColor {
	var c canonColor
	if len(b) < 2 {
		return c
	}
	word := func(i int) int { return int(int16(order.Uint16(b[2*i:]))) }
	ver := int16(word(0))
	for _, l := range cr3ColorDataLayouts {
		for _, v := range l.versions {
			if v != ver || len(b) < 2*(l.specular+1) {
				continue
			}
			for i := 0; i < 4; i++ {
				c.asShot[i] = word(l.asShot + i)
				c.black[i] = int(uint16(word(l.black + i)))
			}
			c.white = int(uint16(word(l.white)))
			c.specular = int(uint16(word(l.specular)))
			c.ok = true
			return c
		}
	}
	return c
}

const tagCanonSensorInfo = 0x00e0
const tagCanonColorData = 0x4001

// colorDataFrom looks for tag 0x4001 in a Canon maker note TIFF.
func colorDataFrom(t *TIFF) canonColor {
	if t == nil {
		return canonColor{}
	}
	ifd, err := t.IFD(t.First)
	if err != nil {
		return canonColor{}
	}
	b, ok := ifd.Bytes(tagCanonColorData)
	if !ok {
		return canonColor{}
	}
	return parseColorData(b, t.Order)
}

// ctmdColorData scans the Canon timed metadata sample for the maker notes
// carried in its records of type 7, 8 and 9 (records are little endian:
// size(4) type(2) ... payload at 12; those payloads are lists of
// size(4) tag(4) TIFF-data entries) and returns the first ColorData found.
func (f *cr3File) ctmdColorData() canonColor {
	for i := range f.tracks {
		t := &f.tracks[i]
		if t.entry != "CTMD" {
			continue
		}
		off, n, ok := t.sample(0)
		if !ok || n <= 0 || n > 16<<20 || off+n > f.size {
			continue
		}
		buf := make([]byte, n)
		if _, err := f.r.ReadAt(buf, off); err != nil {
			continue
		}
		le := binary.LittleEndian
		for p := 0; p+12 <= len(buf); {
			rs := int(le.Uint32(buf[p:]))
			typ := le.Uint16(buf[p+4:])
			if rs < 12 || p+rs > len(buf) {
				break
			}
			if typ == 7 || typ == 8 || typ == 9 {
				rec := buf[p+12 : p+rs]
				for q := 0; q+8 <= len(rec); {
					es := int(le.Uint32(rec[q:]))
					tag := le.Uint32(rec[q+4:])
					if es < 8 || q+es > len(rec) {
						break
					}
					if tag == TagMakerNote {
						data := rec[q+8 : q+es]
						if tf, err := ParseTIFF(bytes.NewReader(data), int64(len(data)), 0); err == nil {
							if c := colorDataFrom(tf); c.ok {
								return c
							}
						}
					}
					q += es
				}
			}
			p += rs
		}
	}
	return canonColor{}
}

func decodeCR3(r io.ReaderAt, size int64, opt Options) (*Image, error) {
	f, err := parseCR3(r, size)
	if err != nil {
		return nil, err
	}
	if f.mainTrack < 0 {
		return nil, fmt.Errorf("%w: no CRX image track", ErrUnsupported)
	}
	t := &f.tracks[f.mainTrack]
	hdr := t.hdr
	if hdr.nPlanes != 4 {
		return nil, fmt.Errorf("%w: CRX image with %d planes", ErrUnsupported, hdr.nPlanes)
	}
	img := &Image{W: hdr.fWidth, H: hdr.fHeight, Channels: 1}
	img.Meta.Format = "CR3"
	img.Meta.BitsPerSample = hdr.nBits
	if hdr.imageLevels == 0 {
		img.Meta.Compression = "CRX lossless"
	} else {
		img.Meta.Compression = "CRX C-RAW"
	}
	if hdr.encType == 3 {
		img.Meta.BitsPerSample = hdr.medianBits
	}
	// The four planes are R, G1, G2, B; cfaLayout says where they sit in
	// each 2x2 block.
	planeAt := [4][4]int{{0, 1, 2, 3}, {1, 0, 3, 2}, {2, 3, 0, 1}, {3, 2, 1, 0}}[hdr.cfaLayout]
	img.SetBayer([]string{"RGGB", "GRBG", "GBRG", "BGGR"}[hdr.cfaLayout])

	f.fillMeta(img, planeAt)

	if opt.MetaOnly {
		return img, nil
	}
	off, n, ok := t.sample(0)
	if !ok || n <= 0 || off < 0 || off > size || n > size-off {
		return nil, fmt.Errorf("CR3: image sample outside the file")
	}
	if err := checkAlloc(img.W, img.H, 1, n); err != nil {
		return nil, err
	}
	data := make([]byte, n)
	if _, err := r.ReadAt(data, off); err != nil {
		return nil, fmt.Errorf("CR3: reading image data: %w", err)
	}
	img.Data = make([]uint16, img.W*img.H)
	if err := crxDecode(hdr, data, img.Data); err != nil {
		return nil, err
	}
	return img, nil
}

func (f *cr3File) fillMeta(img *Image, planeAt [4]int) {
	if t := f.cmt[0]; t != nil {
		if ifd, err := t.IFD(t.First); err == nil {
			ReadMeta(ifd, &img.Meta)
			if o, ok := ifd.Uint(TagOrientation); ok && o >= 1 && o <= 8 {
				img.Orientation = int(o)
			}
		}
	}
	if t := f.cmt[1]; t != nil {
		if ifd, err := t.IFD(t.First); err == nil {
			ReadMeta(ifd, &img.Meta)
		}
	}

	// Crop: SensorInfo (maker note 0xE0) words 5..8 are the inclusive
	// left, top, right and bottom borders of the image area.
	img.Crop = image.Rect(0, 0, img.W, img.H)
	if t := f.cmt[2]; t != nil {
		if mn, err := t.IFD(t.First); err == nil {
			if si := mn.Uints(tagCanonSensorInfo); len(si) > 8 {
				r := image.Rect(int(si[5]), int(si[6]), int(si[7])+1, int(si[8])+1)
				if r.Dx() > 0 && r.Dy() > 0 && r.In(image.Rect(0, 0, img.W, img.H)) {
					img.Crop = r
				}
			}
		}
	}

	c := colorDataFrom(f.cmt[2])
	if !c.ok {
		c = f.ctmdColorData()
	}
	img.White = float32(int(1)<<img.Meta.BitsPerSample - 1)
	if c.ok {
		for pos := 0; pos < 4; pos++ {
			img.Black[pos] = float32(c.black[planeAt[pos]])
		}
		if c.specular > 0 {
			img.White = float32(c.specular)
		}
		g := float32(c.asShot[1]+c.asShot[2]) / 2
		if g > 0 && c.asShot[0] > 0 && c.asShot[3] > 0 {
			img.WB = [3]float32{float32(c.asShot[0]) / g, 1, float32(c.asShot[3]) / g}
		}
	}

	// Preview: the full-size JPEG of trak 1, else PRVW, else THMB.
	for i := range f.tracks {
		t := &f.tracks[i]
		if !t.jpeg {
			continue
		}
		if off, n, ok := t.sample(0); ok && n > img.PreviewLength && off+n <= f.size {
			img.PreviewOffset, img.PreviewLength = off, n
		}
	}
	if img.PreviewLength == 0 {
		if f.prvwLen > 0 {
			img.PreviewOffset, img.PreviewLength = f.prvwOff, f.prvwLen
		} else if f.thumbLen > 0 {
			img.PreviewOffset, img.PreviewLength = f.thumbOff, f.thumbLen
		}
	}
}
