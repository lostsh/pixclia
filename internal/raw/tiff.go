package raw

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// TIFF field types (TIFF 6.0 section 2, plus IFD from TIFF Technical Note 1).
const (
	TByte      = 1
	TASCII     = 2
	TShort     = 3
	TLong      = 4
	TRational  = 5
	TSByte     = 6
	TUndefined = 7
	TSShort    = 8
	TSLong     = 9
	TSRational = 10
	TFloat     = 11
	TDouble    = 12
	TIFD       = 13
)

var typeSize = [...]int{0, 1, 1, 2, 4, 8, 1, 1, 2, 4, 8, 4, 8, 4}

// Common tags used by several raw formats.
const (
	TagNewSubfileType   = 254
	TagImageWidth       = 256
	TagImageLength      = 257
	TagBitsPerSample    = 258
	TagCompression      = 259
	TagPhotometric      = 262
	TagMake             = 271
	TagModel            = 272
	TagStripOffsets     = 273
	TagOrientation      = 274
	TagSamplesPerPixel  = 277
	TagRowsPerStrip     = 278
	TagStripByteCounts  = 279
	TagPlanarConfig     = 284
	TagTileWidth        = 322
	TagTileLength       = 323
	TagTileOffsets      = 324
	TagTileByteCounts   = 325
	TagSubIFDs          = 330
	TagJPEGIFOffset     = 513
	TagJPEGIFByteCount  = 514
	TagCFARepeatDim     = 33421
	TagCFAPattern       = 33422
	TagExposureTime     = 33434
	TagFNumber          = 33437
	TagExifIFD          = 34665
	TagISO              = 34855
	TagDateTimeOriginal = 36867
	TagFocalLength      = 37386
	TagMakerNote        = 37500
	TagLensModel        = 42036
)

// Entry is one IFD entry. Values are read lazily from the file.
type Entry struct {
	Tag, Type uint16
	Count     uint32
	// Offset is the absolute file offset of the value bytes (for values of
	// 4 bytes or less, the offset of the value field inside the entry).
	Offset int64
}

// IFD is a parsed image file directory.
type IFD struct {
	T       *TIFF
	Offset  int64
	Entries map[uint16]Entry
	Order   []uint16 // tags in file order
	Next    int64    // offset of the next IFD, 0 if none
}

// TIFF is a TIFF-structured file (or an embedded TIFF, such as a maker note
// or the CMT1 box of a CR3). Base is added to every offset read from the
// structure.
type TIFF struct {
	R     io.ReaderAt
	Size  int64
	Order binary.ByteOrder
	Base  int64
	First int64 // offset of IFD0 (relative to Base)
}

// ErrNotTIFF is returned by ParseTIFF for data without a TIFF header.
var ErrNotTIFF = errors.New("not a TIFF structure")

// IsTIFFHeader reports whether b starts with a TIFF byte-order mark. The
// magic number is not checked because several raw formats change it
// (0x2A TIFF, 0x55 RW2, 0x4F52 ORF, ...); it is returned instead.
func IsTIFFHeader(b []byte) (order binary.ByteOrder, magic uint16, ok bool) {
	if len(b) < 8 {
		return nil, 0, false
	}
	switch {
	case b[0] == 'I' && b[1] == 'I':
		order = binary.LittleEndian
	case b[0] == 'M' && b[1] == 'M':
		order = binary.BigEndian
	default:
		return nil, 0, false
	}
	return order, order.Uint16(b[2:]), true
}

// ParseTIFF reads a TIFF header at base. Any magic number is accepted.
func ParseTIFF(r io.ReaderAt, size, base int64) (*TIFF, error) {
	var h [8]byte
	if _, err := r.ReadAt(h[:], base); err != nil {
		return nil, ErrNotTIFF
	}
	order, _, ok := IsTIFFHeader(h[:])
	if !ok {
		return nil, ErrNotTIFF
	}
	return &TIFF{R: r, Size: size, Order: order, Base: base, First: int64(order.Uint32(h[4:]))}, nil
}

// IFD parses the IFD at off (relative to Base).
func (t *TIFF) IFD(off int64) (*IFD, error) {
	abs := t.Base + off
	var nb [2]byte
	if _, err := t.R.ReadAt(nb[:], abs); err != nil {
		return nil, fmt.Errorf("IFD at %d: %w", off, err)
	}
	n := int(t.Order.Uint16(nb[:]))
	if n == 0 || n > 4096 {
		return nil, fmt.Errorf("IFD at %d: bad entry count %d", off, n)
	}
	buf := make([]byte, n*12+4)
	if _, err := t.R.ReadAt(buf, abs+2); err != nil && !(errors.Is(err, io.EOF) && len(buf) >= n*12) {
		return nil, fmt.Errorf("IFD at %d: %w", off, err)
	}
	d := &IFD{T: t, Offset: off, Entries: make(map[uint16]Entry, n)}
	for i := 0; i < n; i++ {
		e := buf[i*12:]
		ent := Entry{Tag: t.Order.Uint16(e), Type: t.Order.Uint16(e[2:]), Count: t.Order.Uint32(e[4:])}
		sz := ent.size()
		if sz <= 4 {
			ent.Offset = abs + 2 + int64(i*12) + 8
		} else {
			ent.Offset = t.Base + int64(t.Order.Uint32(e[8:]))
		}
		if _, dup := d.Entries[ent.Tag]; !dup {
			d.Order = append(d.Order, ent.Tag)
		}
		d.Entries[ent.Tag] = ent
	}
	d.Next = int64(t.Order.Uint32(buf[n*12:]))
	return d, nil
}

// Chain parses IFD0 and every IFD linked from it with the next pointer.
func (t *TIFF) Chain() ([]*IFD, error) {
	var out []*IFD
	seen := map[int64]bool{}
	for off := t.First; off != 0 && !seen[off] && len(out) < 64; {
		seen[off] = true
		d, err := t.IFD(off)
		if err != nil {
			if len(out) > 0 {
				break
			}
			return nil, err
		}
		out = append(out, d)
		off = d.Next
	}
	return out, nil
}

func (e Entry) size() int64 {
	if int(e.Type) >= len(typeSize) || typeSize[e.Type] == 0 {
		return 0
	}
	return int64(typeSize[e.Type]) * int64(e.Count)
}

// Has reports whether the tag is present.
func (d *IFD) Has(tag uint16) bool { _, ok := d.Entries[tag]; return ok }

// Bytes returns the raw value bytes of a tag.
func (d *IFD) Bytes(tag uint16) ([]byte, bool) {
	e, ok := d.Entries[tag]
	if !ok {
		return nil, false
	}
	sz := e.size()
	if sz == 0 || sz > 64<<20 || e.Offset+sz > d.T.Size {
		return nil, false
	}
	b := make([]byte, sz)
	if _, err := d.T.R.ReadAt(b, e.Offset); err != nil {
		return nil, false
	}
	return b, true
}

// Floats returns all values of a numeric tag as float64.
func (d *IFD) Floats(tag uint16) []float64 {
	e, ok := d.Entries[tag]
	if !ok {
		return nil
	}
	b, ok := d.Bytes(tag)
	if !ok {
		return nil
	}
	o := d.T.Order
	out := make([]float64, e.Count)
	for i := range out {
		switch e.Type {
		case TByte, TUndefined:
			out[i] = float64(b[i])
		case TSByte:
			out[i] = float64(int8(b[i]))
		case TShort:
			out[i] = float64(o.Uint16(b[2*i:]))
		case TSShort:
			out[i] = float64(int16(o.Uint16(b[2*i:])))
		case TLong, TIFD:
			out[i] = float64(o.Uint32(b[4*i:]))
		case TSLong:
			out[i] = float64(int32(o.Uint32(b[4*i:])))
		case TRational:
			num, den := o.Uint32(b[8*i:]), o.Uint32(b[8*i+4:])
			if den != 0 {
				out[i] = float64(num) / float64(den)
			}
		case TSRational:
			num, den := int32(o.Uint32(b[8*i:])), int32(o.Uint32(b[8*i+4:]))
			if den != 0 {
				out[i] = float64(num) / float64(den)
			}
		case TFloat:
			out[i] = float64(math.Float32frombits(o.Uint32(b[4*i:])))
		case TDouble:
			out[i] = math.Float64frombits(o.Uint64(b[8*i:]))
		default:
			return nil
		}
	}
	return out
}

// Float returns the first value of a numeric tag.
func (d *IFD) Float(tag uint16) (float64, bool) {
	v := d.Floats(tag)
	if len(v) == 0 {
		return 0, false
	}
	return v[0], true
}

// Uint returns the first value of an integer tag (0, false if absent).
func (d *IFD) Uint(tag uint16) (uint32, bool) {
	v, ok := d.Float(tag)
	if !ok || v < 0 {
		return 0, false
	}
	return uint32(v), true
}

// Uints returns all values of an integer tag.
func (d *IFD) Uints(tag uint16) []uint32 {
	f := d.Floats(tag)
	if f == nil {
		return nil
	}
	out := make([]uint32, len(f))
	for i, v := range f {
		out[i] = uint32(v)
	}
	return out
}

// String returns an ASCII tag without trailing NULs and spaces.
func (d *IFD) String(tag uint16) string {
	b, ok := d.Bytes(tag)
	if !ok {
		return ""
	}
	for len(b) > 0 && (b[len(b)-1] == 0 || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	for i, c := range b {
		if c == 0 {
			b = b[:i]
			break
		}
	}
	return string(b)
}

// maxSubIFDs caps the IFDs followed from one SubIFDs/ExifIFD tag.
const maxSubIFDs = 16

// Sub parses the IFDs whose offsets are stored in tag (SubIFDs, ExifIFD).
func (d *IFD) Sub(tag uint16) []*IFD {
	var out []*IFD
	offs := d.Uints(tag)
	if len(offs) > maxSubIFDs { // real files have a handful
		offs = offs[:maxSubIFDs]
	}
	for _, off := range offs {
		if s, err := d.T.IFD(int64(off)); err == nil {
			out = append(out, s)
		}
	}
	return out
}

// ReadMeta fills the common EXIF fields of m from an IFD0 and its EXIF IFD.
// Fields that are already set are kept.
func ReadMeta(ifd0 *IFD, m *Meta) {
	set := func(s *string, v string) {
		if *s == "" {
			*s = v
		}
	}
	setf := func(f *float64, v float64, ok bool) {
		if *f == 0 && ok {
			*f = v
		}
	}
	set(&m.Make, ifd0.String(TagMake))
	set(&m.Model, ifd0.String(TagModel))
	for _, d := range append([]*IFD{ifd0}, ifd0.Sub(TagExifIFD)...) {
		v, ok := d.Float(TagISO)
		setf(&m.ISO, v, ok)
		v, ok = d.Float(TagExposureTime)
		setf(&m.ExposureTime, v, ok)
		v, ok = d.Float(TagFNumber)
		setf(&m.FNumber, v, ok)
		v, ok = d.Float(TagFocalLength)
		setf(&m.FocalLength, v, ok)
		set(&m.DateTime, d.String(TagDateTimeOriginal))
		set(&m.Lens, d.String(TagLensModel))
	}
}
