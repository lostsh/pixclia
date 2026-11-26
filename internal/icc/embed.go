package icc

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
)

// FromJPEG returns the ICC profile embedded in a JPEG file, or nil. A
// profile larger than one marker segment is split over several APP2
// segments, each starting with "ICC_PROFILE\0", a 1-based sequence number
// and the chunk count (ICC.1 Annex B.4); the chunks are joined by sequence
// number. Incomplete sets return nil.
func FromJPEG(data []byte) []byte {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil
	}
	var chunks [][]byte
	total := 0
	for pos := 2; pos+4 <= len(data); {
		if data[pos] != 0xFF {
			break
		}
		marker := data[pos+1]
		if marker == 0xFF {
			pos++
			continue
		}
		if marker == 0xDA || marker == 0xD9 {
			break
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) { // no length
			pos += 2
			continue
		}
		size := int(binary.BigEndian.Uint16(data[pos+2:]))
		end := pos + 2 + size
		if size < 2 || end > len(data) {
			break
		}
		seg := data[pos+4 : end]
		if marker == 0xE2 && len(seg) > 14 && string(seg[:12]) == "ICC_PROFILE\x00" {
			seq, n := int(seg[12]), int(seg[13])
			if n > 0 && seq >= 1 && seq <= n {
				if chunks == nil {
					chunks = make([][]byte, n)
				}
				if len(chunks) == n && chunks[seq-1] == nil {
					chunks[seq-1] = seg[14:]
					total += len(seg) - 14
				}
			}
		}
		pos = end
	}
	if chunks == nil {
		return nil
	}
	out := make([]byte, 0, total)
	for _, c := range chunks {
		if c == nil {
			return nil
		}
		out = append(out, c...)
	}
	return out
}

// FromPNG returns the profile in a PNG iCCP chunk (keyword, NUL, method
// 0, zlib stream), or nil. Only chunks before the image data are read,
// where the PNG specification requires iCCP to be.
func FromPNG(data []byte) []byte {
	if !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return nil
	}
	for pos := 8; pos+8 <= len(data); {
		n := int(binary.BigEndian.Uint32(data[pos:]))
		typ := string(data[pos+4 : pos+8])
		if n < 0 || pos+12+n > len(data) || typ == "IDAT" {
			return nil
		}
		if typ == "iCCP" {
			c := data[pos+8 : pos+8+n]
			k := bytes.IndexByte(c, 0)
			if k < 0 || k+2 > len(c) || c[k+1] != 0 {
				return nil
			}
			zr, err := zlib.NewReader(bytes.NewReader(c[k+2:]))
			if err != nil {
				return nil
			}
			b, err := io.ReadAll(io.LimitReader(zr, 64<<20))
			if err != nil {
				return nil
			}
			return b
		}
		pos += 12 + n
	}
	return nil
}

// Embedded returns the profile of a JPEG or PNG file's bytes: nil, nil
// when there is none, an error when there is one pixclia cannot use.
func Embedded(data []byte) (*Profile, error) {
	b := FromJPEG(data)
	if b == nil {
		b = FromPNG(data)
	}
	if b == nil {
		return nil, nil
	}
	return Parse(b)
}
