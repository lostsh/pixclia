package lut

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fuzz targets for the LUT parsers (see docs/security.md). Each is seeded
// with the test files of its format; after a successful parse the LUT is
// applied, so a table whose declared and actual sizes disagree shows up.

func fuzzFormat(f *testing.F, parse func([]byte) (*LUT, error), exts ...string) {
	files, _ := filepath.Glob("testdata/*")
	for _, p := range files {
		for _, e := range exts {
			if strings.EqualFold(filepath.Ext(p), e) {
				if b, err := os.ReadFile(p); err == nil && len(b) <= 8<<10 {
					f.Add(b)
				}
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		l, err := parse(data)
		if err != nil {
			return
		}
		for _, in := range []Interp{Tetrahedral, Trilinear} {
			for _, v := range [][3]float32{{0, 0, 0}, {0.5, 0.25, 1}, {1, 1, 1}, {-1, 2, 0.5}, {1e30, -1e30, 0}} {
				l.Apply(v[0], v[1], v[2], in)
			}
		}
	})
}

func FuzzCube(f *testing.F) {
	f.Add([]byte(cubeText(2, func(r, g, b float64) (float64, float64, float64) { return r, g, b })))
	fuzzFormat(f, ParseCube, ".cube")
}
func Fuzz3DL(f *testing.F)    { fuzzFormat(f, Parse3DL, ".3dl") }
func FuzzSPI1D(f *testing.F)  { fuzzFormat(f, ParseSPI1D, ".spi1d") }
func FuzzSPI3D(f *testing.F)  { fuzzFormat(f, ParseSPI3D, ".spi3d") }
func FuzzSPIMTX(f *testing.F) { fuzzFormat(f, ParseSPIMTX, ".spimtx") }
func FuzzCSP(f *testing.F)    { fuzzFormat(f, ParseCSP, ".csp") }
func FuzzCLF(f *testing.F)    { fuzzFormat(f, ParseCLF, ".clf", ".ctf") }
func FuzzCDL(f *testing.F) {
	fuzzFormat(f, func(d []byte) (*LUT, error) { return ParseCDL(d, "") }, ".cc", ".ccc", ".cdl")
}
func FuzzLook(f *testing.F) { fuzzFormat(f, ParseLook, ".look") }

// FuzzHald decodes a PNG and reads it as a HaldCLUT.
func FuzzHald(f *testing.F) {
	var buf bytes.Buffer
	WriteHaldPNG(&buf, 2)
	f.Add(buf.Bytes())
	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width*cfg.Height > 1<<20 {
			return
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return
		}
		if l, err := FromHaldImage(img); err == nil {
			l.Apply(0.5, 0.5, 0.5, Tetrahedral)
		}
	})
}
