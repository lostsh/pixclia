package jpegx

import "encoding/binary"

// ResetOrientation returns a copy of an EXIF TIFF payload (Info.EXIF)
// with the IFD0 orientation tag (0x0112) set to 1. Decoders apply the
// orientation to the pixels, so an output written with the original tag
// would be rotated twice by viewers. Malformed input is returned copied
// but otherwise unchanged.
func ResetOrientation(tiff []byte) []byte {
	t := append([]byte(nil), tiff...)
	if len(t) < 8 {
		return t
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return t
	}
	ifd := int(bo.Uint32(t[4:]))
	if ifd < 8 || ifd+2 > len(t) {
		return t
	}
	n := int(bo.Uint16(t[ifd:]))
	for i := 0; i < n; i++ {
		e := ifd + 2 + 12*i
		if e+12 > len(t) {
			break
		}
		if bo.Uint16(t[e:]) == 0x0112 && bo.Uint16(t[e+2:]) == 3 {
			bo.PutUint16(t[e+8:], 1)
			break
		}
	}
	return t
}
