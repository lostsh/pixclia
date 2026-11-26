package jpegx

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzDecode runs the JPEG decoder on arbitrary bytes (see
// docs/security.md), at full size and scaled, through both output paths.
// Seeds are the small fixtures (every subsampling, progressive, restart
// markers, CMYK, grey).
func FuzzDecode(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.jpg")
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil && len(b) <= 4<<10 {
			f.Add(b, uint8(1))
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, scale uint8) {
		if _, err := DecodeInfo(data); err != nil {
			return
		}
		o := &Options{ScaleDenom: []int{1, 2, 4, 8}[scale%4], Workers: 1 + int(scale>>2)%2}
		if m, _, err := DecodeLinear(data, o); err == nil && len(m.Pix) != 3*m.W*m.H {
			t.Fatalf("%d values for %d×%d", len(m.Pix), m.W, m.H)
		}
		Decode(data, o)
	})
}
