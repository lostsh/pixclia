package exif

import (
	"encoding/binary"
	"testing"
)

// makeJPEG builds a minimal byte stream with an Exif APP1 segment.
func makeJPEG(bo binary.ByteOrder, mark string, orient uint16) []byte {
	tiff := make([]byte, 8+2+12+4)
	copy(tiff, mark)
	bo.PutUint16(tiff[2:], 42)
	bo.PutUint32(tiff[4:], 8)
	bo.PutUint16(tiff[8:], 1)
	bo.PutUint16(tiff[10:], 0x0112)
	bo.PutUint16(tiff[12:], 3)
	bo.PutUint32(tiff[14:], 1)
	bo.PutUint16(tiff[18:], orient)
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	out := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 4, 'J', 'F'}
	out = append(out, seg...)
	out = append(out, payload...)
	return append(out, 0xFF, 0xDA, 0, 2)
}

func TestOrientation(t *testing.T) {
	for o := uint16(1); o <= 8; o++ {
		if got := Orientation(makeJPEG(binary.LittleEndian, "II", o)); got != int(o) {
			t.Errorf("II orientation %d -> %d", o, got)
		}
		if got := Orientation(makeJPEG(binary.BigEndian, "MM", o)); got != int(o) {
			t.Errorf("MM orientation %d -> %d", o, got)
		}
	}
	if got := Orientation([]byte{0xFF, 0xD8, 0xFF, 0xD9}); got != 1 {
		t.Errorf("no exif -> %d", got)
	}
	if got := Orientation(makeJPEG(binary.LittleEndian, "II", 42)); got != 1 {
		t.Errorf("invalid value -> %d", got)
	}
}
