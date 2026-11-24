package exif

import (
	"encoding/binary"
	"testing"
)

// FuzzOrientation checks that any byte string gives an orientation in
// 1..8 without panicking (see docs/security.md).
func FuzzOrientation(f *testing.F) {
	f.Add(makeJPEG(binary.LittleEndian, "II", 6))
	f.Add(makeJPEG(binary.BigEndian, "MM", 8))
	f.Fuzz(func(t *testing.T, data []byte) {
		if o := Orientation(data); o < 1 || o > 8 {
			t.Fatalf("orientation %d", o)
		}
	})
}
