package icc

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzParse feeds ICC profiles to Parse and uses what it returns (see
// docs/security.md). Seeds are the test profiles and the built-in ones.
func FuzzParse(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.icc")
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil && len(b) <= 8<<10 {
			f.Add(b)
		}
	}
	f.Add(SRGBProfile())
	f.Add(DisplayP3Profile())
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := Parse(data)
		if err != nil {
			return
		}
		p.IsSRGB()
		tr := p.ToLinearSRGB()
		for c := 0; c < 3; c++ {
			tr.Table(c, 255)
		}
	})
}

// FuzzEmbedded extracts profiles from JPEG APP2 and PNG iCCP chunks.
func FuzzEmbedded(f *testing.F) {
	prof := SRGBProfile()
	app2 := append([]byte("ICC_PROFILE\x00\x01\x01"), prof...)
	jpeg := append([]byte{0xFF, 0xD8, 0xFF, 0xE2, byte((len(app2) + 2) >> 8), byte(len(app2) + 2)}, app2...)
	f.Add(append(jpeg, 0xFF, 0xD9))
	f.Fuzz(func(t *testing.T, data []byte) {
		FromJPEG(data)
		FromPNG(data)
		Embedded(data)
	})
}
