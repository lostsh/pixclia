package raw

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"io"
)

// Panasonic RW2 (and Leica RWL): a TIFF-like file with magic 0x55 whose
// IFD0 mixes standard TIFF tags with Panasonic's own tags 0x01-0x48. The
// raw data is not described by strips; RawFormat (tag 0x2D) selects the
// packing. Tag meanings come from ExifTool's PanasonicRaw documentation
// (exiftool.org/TagNames/PanasonicRaw.html); numeric conventions were
// checked against LibRaw 0.22 by black-box comparison.
//
// RawFormat 1-4: 12-bit "panasonic" block compression (panasonic_v4.go).
// RawFormat 5:   plain bit packing in 16-byte words (panasonic_v4.go).
// RawFormat 7:   plain bit packing, row aligned (panasonic_v4.go).
// RawFormat 8:   Huffman-coded stripes (panasonic_c8.go, CDDL, from LibRaw).
// RawFormat 6 (DC-S1/S1R "pixel shift off") is not implemented.

// PanasonicRaw IFD0 tags.
const (
	tagPanaSensorWidth  = 0x02
	tagPanaSensorHeight = 0x03
	tagPanaTopBorder    = 0x04
	tagPanaLeftBorder   = 0x05
	tagPanaBottomBorder = 0x06
	tagPanaRightBorder  = 0x07
	tagPanaCFAPattern   = 0x09
	tagPanaBitsPerSmp   = 0x0a
	tagPanaCompression  = 0x0b
	tagPanaLinearityR   = 0x0e // 0x0f G, 0x10 B
	tagPanaWBRed        = 0x11 // WB_RedLevel (old bodies)
	tagPanaWBBlue       = 0x12 // WB_BlueLevel (old bodies)
	tagPanaISO          = 0x17
	tagPanaBlackRed     = 0x1c // 0x1d G, 0x1e B
	tagPanaWBRedLevel   = 0x24 // 0x25 G, 0x26 B
	tagPanaRawFormat    = 0x2d
	tagPanaJpgFromRaw   = 0x2e
	tagPanaISO2         = 0x37 // ISO when 0x17 is 65535
	tagPanaRawDataOff   = 0x118
)

func init() {
	Register(Format{Name: "RW2", Sniff: sniffRW2, Decode: decodeRW2, Priority: 5})
}

// sniffRW2 accepts "IIU\0": a little-endian TIFF header with magic 0x55.
func sniffRW2(head []byte, r io.ReaderAt, size int64) bool {
	_, magic, ok := IsTIFFHeader(head)
	return ok && magic == 0x55
}

// rw2Info is what the decoders need from IFD0.
type rw2Info struct {
	w, h    int
	bps     int
	format  int
	dataOff int64
	cfaPat  int
	r       io.ReaderAt
	size    int64
	ifd0    *IFD
	c8      *panaC8Tags
}

func decodeRW2(r io.ReaderAt, size int64, opt Options) (*Image, error) {
	t, err := ParseTIFF(r, size, 0)
	if err != nil {
		return nil, err
	}
	ifd0, err := t.IFD(t.First)
	if err != nil {
		return nil, err
	}
	u := func(tag uint16, def int) int {
		if v, ok := ifd0.Uint(tag); ok {
			return int(v)
		}
		return def
	}
	in := rw2Info{
		w:      u(tagPanaSensorWidth, 0),
		h:      u(tagPanaSensorHeight, 0),
		bps:    u(tagPanaBitsPerSmp, 12),
		format: u(tagPanaRawFormat, 0),
		cfaPat: u(tagPanaCFAPattern, 1),
		r:      r,
		size:   size,
		ifd0:   ifd0,
	}
	if in.w <= 0 || in.h <= 0 || in.w > 1<<16 || in.h > 1<<16 {
		return nil, fmt.Errorf("bad sensor size %d×%d", in.w, in.h)
	}
	if v, ok := ifd0.Uint(TagStripOffsets); ok && v != 0xffffffff && v != 0 {
		in.dataOff = int64(v)
	} else if v, ok := ifd0.Uint(tagPanaRawDataOff); ok {
		in.dataOff = int64(v)
	}

	im := &Image{W: in.w, H: in.h, Channels: 1}
	im.Meta.Format = "RW2"
	im.Meta.BitsPerSample = in.bps
	if o, ok := ifd0.Uint(TagOrientation); ok {
		im.Orientation = int(o)
	}
	rw2CFA(in.cfaPat, im)
	rw2Levels(ifd0, in.format, im)
	rw2Crop(ifd0, im)
	if e, ok := ifd0.Entries[tagPanaJpgFromRaw]; ok && e.Offset+int64(e.Count) <= size {
		im.PreviewOffset, im.PreviewLength = e.Offset, int64(e.Count)
	}
	rw2Meta(ifd0, im)

	var decode func() error
	switch {
	case in.format <= 4:
		if in.bps != 12 {
			return nil, fmt.Errorf("RawFormat %d with %d bits: %w", in.format, in.bps, ErrUnsupported)
		}
		im.Meta.Compression = "Panasonic 12-bit block compression (RawFormat 4)"
		decode = func() error { return panaV4(&in, im.Data) }
	case in.format == 5:
		im.Meta.Compression = fmt.Sprintf("Panasonic packed %d-bit (RawFormat 5)", in.bps)
		decode = func() error { return panaV5(&in, im.Data) }
	case in.format == 7:
		im.Meta.Compression = fmt.Sprintf("Panasonic packed %d-bit (RawFormat 7)", in.bps)
		decode = func() error { return panaV7(&in, im.Data) }
	case in.format == 8:
		tags, err := panaC8ReadTags(ifd0)
		if err != nil {
			return nil, err
		}
		in.c8 = tags
		im.Meta.Compression = "Panasonic Huffman stripes (RawFormat 8)"
		decode = func() error { return panaC8Decode(&in, im.Data) }
	default:
		return nil, fmt.Errorf("Panasonic RawFormat %d: %w", in.format, ErrUnsupported)
	}
	if opt.MetaOnly {
		return im, nil
	}
	if err := checkAlloc(in.w, in.h, 1, size); err != nil {
		return nil, err
	}
	im.Data = make([]uint16, in.w*in.h)
	if err := decode(); err != nil {
		return nil, err
	}
	return im, nil
}

// rw2CFA decodes tag 0x09: 1 RGGB, 2 GRBG, 3 GBRG, 4 BGGR.
func rw2CFA(p int, im *Image) {
	switch p {
	case 2:
		im.SetBayer("GRBG")
	case 3:
		im.SetBayer("GBRG")
	case 4:
		im.SetBayer("BGGR")
	default:
		im.SetBayer("RGGB")
	}
}

// rw2Levels reads black, white and white balance.
//
// Black: tags 0x1C-0x1E per colour. For RawFormat 4 the stored values are
// 15 below the real black (the same offset LibRaw applies; confirmed on
// the GX80 and GH5 samples, whose masked areas sit at tag+15).
//
// White: the LinearityLimit tags. Like LibRaw, the nominal full-scale
// values 4095 and 16383 are lowered by 16 and 64, because the sensors
// clip, with noise, slightly below full scale.
func rw2Levels(d *IFD, format int, im *Image) {
	var black [3]float32
	for c := 0; c < 3; c++ {
		if v, ok := d.Float(tagPanaBlackRed + uint16(c)); ok {
			black[c] = float32(v)
			if format == 4 {
				black[c] += 15
			}
		}
	}
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			im.Black[y*2+x] = black[im.CFA[y][x]]
		}
	}

	white := float32(0)
	for c := uint16(0); c < 3; c++ {
		v, ok := d.Float(tagPanaLinearityR + c)
		if !ok {
			continue
		}
		switch v {
		case 4095:
			v -= 16
		case 16383:
			v -= 64
		}
		if white == 0 || float32(v) < white {
			white = float32(v)
		}
	}
	if white == 0 {
		bps, _ := d.Uint(tagPanaBitsPerSmp)
		if bps == 0 || bps > 16 {
			bps = 12
		}
		white = float32(int(1)<<bps - 1)
	}
	im.White = white

	if g, ok := d.Float(tagPanaWBRedLevel + 1); ok && g > 0 {
		r, _ := d.Float(tagPanaWBRedLevel)
		b, _ := d.Float(tagPanaWBRedLevel + 2)
		im.WB = [3]float32{float32(r / g), 1, float32(b / g)}
	} else if r, ok := d.Float(tagPanaWBRed); ok {
		// Old bodies: red and blue levels relative to a green of 256.
		b, _ := d.Float(tagPanaWBBlue)
		im.WB = [3]float32{float32(r / 256), 1, float32(b / 256)}
	}
}

// rw2Crop uses the sensor borders (tags 0x04-0x07): the area of real
// image pixels. CropTop..CropRight (0x2F-0x32) hold the in-camera aspect
// ratio crop (e.g. 1:1 on the GH5 sample), which is a framing choice
// rather than a sensor property, so it is not applied.
func rw2Crop(d *IFD, im *Image) {
	im.Crop = image.Rect(0, 0, im.W, im.H)
	t, ok1 := d.Uint(tagPanaTopBorder)
	l, ok2 := d.Uint(tagPanaLeftBorder)
	b, ok3 := d.Uint(tagPanaBottomBorder)
	r, ok4 := d.Uint(tagPanaRightBorder)
	if !(ok1 && ok2 && ok3 && ok4) {
		return
	}
	c := image.Rect(int(l), int(t), int(r), int(b))
	if !c.Empty() && c.In(im.Crop) {
		im.Crop = c
	}
}

// rw2Meta fills Meta from IFD0 (Make, Model, the Panasonic ISO tag and the
// EXIF IFD when present) and then from the EXIF block of the embedded
// JpgFromRaw, where Panasonic stores the exposure settings.
func rw2Meta(d *IFD, im *Image) {
	m := &im.Meta
	ReadMeta(d, m)
	if m.ISO == 0 {
		for _, tag := range []uint16{tagPanaISO, tagPanaISO2} {
			if v, ok := d.Float(tag); ok && v > 0 && v < 65535 {
				m.ISO = v
				break
			}
		}
	}
	if im.PreviewLength == 0 || (m.ExposureTime != 0 && m.FNumber != 0 && m.FocalLength != 0 && m.Lens != "" && m.DateTime != "") {
		return
	}
	// Read the start of the JPEG and look for an APP1 Exif segment.
	n := min(im.PreviewLength, 128<<10)
	buf := make([]byte, n)
	if _, err := d.T.R.ReadAt(buf, im.PreviewOffset); err != nil && err != io.EOF {
		return
	}
	if tiffOff := rw2ExifInJPEG(buf); tiffOff > 0 {
		et, err := ParseTIFF(bytes.NewReader(buf), int64(len(buf)), int64(tiffOff))
		if err != nil {
			return
		}
		if e0, err := et.IFD(et.First); err == nil {
			ReadMeta(e0, m)
		}
	}
}

// rw2ExifInJPEG returns the offset of the TIFF header inside the first
// APP1 "Exif\0\0" segment of a JPEG, or 0.
func rw2ExifInJPEG(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 0
	}
	p := 2
	for p+4 <= len(b) && b[p] == 0xFF {
		marker := b[p+1]
		ln := int(binary.BigEndian.Uint16(b[p+2:]))
		if marker == 0xE1 && p+10 <= len(b) && string(b[p+4:p+10]) == "Exif\x00\x00" {
			return p + 10
		}
		if marker == 0xDA || ln < 2 {
			return 0
		}
		p += 2 + ln
	}
	return 0
}
