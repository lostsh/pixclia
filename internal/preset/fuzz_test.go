package preset

import (
	"os"
	"path/filepath"
	"testing"
)

// Fuzz targets for the preset importers (see docs/security.md), seeded
// with the test presets. A successful parse is also converted, which
// exercises curve and number handling on hostile values.

func addFiles(f *testing.F, pattern string) {
	files, _ := filepath.Glob(filepath.Join("testdata", pattern))
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil {
			f.Add(b)
		}
	}
}

func FuzzXMP(f *testing.F) {
	addFiles(f, "*.xmp")
	f.Fuzz(func(t *testing.T, data []byte) {
		if s, err := ParseXMP(data); err == nil {
			Convert(s).JSON()
		}
	})
}

func FuzzLRTemplate(f *testing.F) {
	f.Add([]byte(`s = { title = "x", settings = { Exposure2012 = 0.5, ToneCurvePV2012 = { 0, 0, 255, 255 }, }, }`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if s, err := ParseLRTemplate(data); err == nil {
			Convert(s).JSON()
		}
	})
}

func FuzzPP3(f *testing.F) {
	addFiles(f, "*.pp3")
	dir := f.TempDir() // the film simulation CLUT is looked up here
	f.Fuzz(func(t *testing.T, data []byte) {
		if r, err := ConvertPP3(data, dir); err == nil {
			r.JSON()
		}
	})
}

func FuzzCOStyle(f *testing.F) {
	addFiles(f, "*.costyle")
	f.Fuzz(func(t *testing.T, data []byte) {
		if r, err := ConvertCOStyle(data); err == nil {
			r.JSON()
		}
	})
}

func FuzzDTStyle(f *testing.F) {
	addFiles(f, "*.dtstyle")
	f.Fuzz(func(t *testing.T, data []byte) {
		if r, err := ConvertDTStyle(data); err == nil {
			r.JSON()
		}
	})
}
