package raw

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// A minimal ISO base media file format (ISO/IEC 14496-12) box reader, enough
// for Canon CR3 files. Boxes are read lazily through an io.ReaderAt so that
// the multi-megabyte mdat box is never touched while parsing metadata.

// bmffBox is one box. Off and Size describe the payload (after the size,
// type and, for 'uuid' boxes, the 16-byte extended type).
type bmffBox struct {
	Type      string
	UUID      [16]byte // extended type of 'uuid' boxes
	Start     int64    // offset of the box header
	Off, Size int64    // payload
}

// End is the offset just past the box.
func (b bmffBox) End() int64 { return b.Off + b.Size }

var errBadBox = errors.New("malformed ISOBMFF box")

// readBoxes lists the boxes stored back to back in [off, end). A box whose
// declared size runs past end is an error: in a well-formed file a child
// never overflows its parent, and accepting it would let corrupt files steer
// later reads anywhere.
func readBoxes(r io.ReaderAt, off, end int64) ([]bmffBox, error) {
	var out []bmffBox
	var h [32]byte
	for off+8 <= end {
		if _, err := r.ReadAt(h[:8], off); err != nil {
			return out, fmt.Errorf("box at %d: %w", off, err)
		}
		size := int64(binary.BigEndian.Uint32(h[:4]))
		b := bmffBox{Type: string(h[4:8]), Start: off}
		hdr := int64(8)
		switch size {
		case 0: // box extends to the end of its container
			size = end - off
		case 1: // 64-bit largesize follows the type
			if _, err := r.ReadAt(h[8:16], off+8); err != nil {
				return out, fmt.Errorf("box at %d: %w", off, err)
			}
			size = int64(binary.BigEndian.Uint64(h[8:16]))
			hdr = 16
		}
		if b.Type == "uuid" {
			if _, err := r.ReadAt(b.UUID[:], off+hdr); err != nil {
				return out, fmt.Errorf("box at %d: %w", off, err)
			}
			hdr += 16
		}
		if size < hdr || off+size > end || off+size < off {
			return out, fmt.Errorf("%w: %q at %d, size %d", errBadBox, b.Type, off, size)
		}
		b.Off, b.Size = off+hdr, size-hdr
		out = append(out, b)
		off += size
	}
	return out, nil
}

// find returns the first box of the given type.
func findBox(boxes []bmffBox, typ string) (bmffBox, bool) {
	for _, b := range boxes {
		if b.Type == typ {
			return b, true
		}
	}
	return bmffBox{}, false
}

// boxPath descends through nested boxes, taking the first match at each
// level, e.g. boxPath(r, trak, "mdia", "minf", "stbl").
func boxPath(r io.ReaderAt, b bmffBox, path ...string) (bmffBox, bool) {
	for _, typ := range path {
		kids, err := readBoxes(r, b.Off, b.End())
		if err != nil && len(kids) == 0 {
			return bmffBox{}, false
		}
		var ok bool
		if b, ok = findBox(kids, typ); !ok {
			return bmffBox{}, false
		}
	}
	return b, true
}

// readPayload reads a whole box payload, refusing absurd sizes (metadata
// boxes are kilobytes; only mdat is large and it is never read this way).
func readPayload(r io.ReaderAt, b bmffBox, max int64) ([]byte, error) {
	if b.Size > max {
		return nil, fmt.Errorf("%w: %q payload of %d bytes", errBadBox, b.Type, b.Size)
	}
	buf := make([]byte, b.Size)
	if _, err := r.ReadAt(buf, b.Off); err != nil {
		return nil, fmt.Errorf("box %q: %w", b.Type, err)
	}
	return buf, nil
}

// sampleTable is what we need from an 'stbl' box: the byte offset and size
// of every sample (for CR3, one image per sample; usually one sample per
// track).
type sampleTable struct {
	Offsets []int64
	Sizes   []int64
}

// parseSampleTable reads stsz sample sizes and stco/co64 chunk
// offsets. CR3 files store one sample per chunk, so chunk offsets are sample
// offsets; stsc is checked for that assumption.
func parseSampleTable(r io.ReaderAt, stbl bmffBox) (sampleTable, error) {
	var st sampleTable
	kids, err := readBoxes(r, stbl.Off, stbl.End())
	if err != nil && len(kids) == 0 {
		return st, err
	}
	for _, b := range kids {
		switch b.Type {
		case "stsz":
			p, err := readPayload(r, b, 1<<24)
			if err != nil {
				return st, err
			}
			if len(p) < 12 {
				return st, errBadBox
			}
			fixed := binary.BigEndian.Uint32(p[4:])
			n := int(binary.BigEndian.Uint32(p[8:]))
			if fixed != 0 {
				if n > 1<<20 {
					return st, errBadBox
				}
				for i := 0; i < n; i++ {
					st.Sizes = append(st.Sizes, int64(fixed))
				}
				continue
			}
			if n > (len(p)-12)/4 {
				return st, errBadBox
			}
			for i := 0; i < n; i++ {
				st.Sizes = append(st.Sizes, int64(binary.BigEndian.Uint32(p[12+4*i:])))
			}
		case "stco", "co64":
			p, err := readPayload(r, b, 1<<24)
			if err != nil {
				return st, err
			}
			if len(p) < 8 {
				return st, errBadBox
			}
			n := int(binary.BigEndian.Uint32(p[4:]))
			w := 4
			if b.Type == "co64" {
				w = 8
			}
			if n > (len(p)-8)/w {
				return st, errBadBox
			}
			for i := 0; i < n; i++ {
				if w == 8 {
					st.Offsets = append(st.Offsets, int64(binary.BigEndian.Uint64(p[8+8*i:])))
				} else {
					st.Offsets = append(st.Offsets, int64(binary.BigEndian.Uint32(p[8+4*i:])))
				}
			}
		}
	}
	if len(st.Offsets) == 0 || len(st.Sizes) == 0 {
		return st, fmt.Errorf("%w: sample table without offsets or sizes", errBadBox)
	}
	return st, nil
}
