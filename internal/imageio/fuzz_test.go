package imageio

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/lostsh/rawroom/internal/jpegx"
	"github.com/lostsh/rawroom/internal/raw"
)

// The decoders refuse images larger than their file can hold (see
// docs/security.md), but that still allows thousands of pixels per input
// byte. The fuzz targets skip inputs over fuzzMaxPixels so each run stays
// fast and the time goes into parsing; the limits have their own tests.
const fuzzMaxPixels = 1 << 14

// small reports whether data, if it is an image, announces at most
// fuzzMaxPixels pixels.
func small(data []byte) bool {
	r := bytes.NewReader(data)
	if d, err := readTIFFIFD(r); err == nil {
		if l, err := tiffLayoutOf(d); err == nil && l.w*l.h > fuzzMaxPixels {
			return false
		}
	}
	if c, err := png.DecodeConfig(r); err == nil && c.Width*c.Height > fuzzMaxPixels {
		return false
	}
	if i, err := jpegx.DecodeInfo(data); err == nil && i.Width*i.Height > fuzzMaxPixels {
		return false
	}
	if im, err := raw.Decode(r, int64(len(data)), raw.Options{MetaOnly: true}); err == nil && im.W*im.H > fuzzMaxPixels {
		return false
	}
	return true
}

// FuzzDecodeTIFF runs the TIFF reader on arbitrary bytes, seeded with the
// test TIFFs.
func FuzzDecodeTIFF(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.tif")
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil {
			f.Add(b)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if !small(data) {
			return
		}
		if img, err := DecodeTIFF(data); err == nil && len(img.Pix) != 3*img.W*img.H {
			t.Fatalf("%d values for %d×%d", len(img.Pix), img.W, img.H)
		}
	})
}

// FuzzLoad goes through LoadWith, which picks the decoder by content:
// raw, TIFF, JPEG (jpegx), 16-bit/ICC PNG or the image/png fallback.
func FuzzLoad(f *testing.F) {
	for _, p := range []string{"testdata/lzw8.ref.png", "testdata/packbits8.tif", "../jpegx/testdata/7x9_420.jpg"} {
		if b, err := os.ReadFile(p); err == nil {
			f.Add(b, uint8(0))
		}
	}
	dir := f.TempDir()
	exts := []string{".tif", ".png", ".jpg", ".dng"}
	f.Fuzz(func(t *testing.T, data []byte, ext uint8) {
		if !small(data) {
			return
		}
		p := filepath.Join(dir, "in"+exts[int(ext)%len(exts)])
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Skip(err)
		}
		LoadWith(p, LoadOptions{MaxDim: 64})
	})
}
