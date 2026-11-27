package imageio

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"sync"

	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/exif"
	"github.com/lostsh/pixclia/internal/icc"
	"github.com/lostsh/pixclia/internal/raster"
)

// PNG files that need more than the built-in 8-bit sRGB path, 16-bit
// ones and ones carrying an ICC profile (iCCP), are claimed by this
// decoder. Plain 8-bit PNGs stay on the built-in path.
func init() {
	RegisterDecoder(Decoder{Name: "png16", Sniff: sniffPNG16, Load: loadPNG16})
}

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// sniffPNG16 reads the IHDR bit depth from head and, for 8-bit files,
// walks the chunk headers up to the first IDAT looking for iCCP (only a
// few small reads: chunk data is skipped).
func sniffPNG16(head []byte, path string) bool {
	if !bytes.HasPrefix(head, pngSig) || len(head) < 25 {
		return false
	}
	if head[24] == 16 {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var h [8]byte
	for off, i := int64(8), 0; i < 4096; i++ { // bounded chunk walk
		if _, err := f.ReadAt(h[:], off); err != nil {
			return false
		}
		switch string(h[4:]) {
		case "iCCP":
			return true
		case "IDAT", "IEND":
			return false
		}
		off += 12 + int64(binary.BigEndian.Uint32(h[:]))
	}
	return false
}

func loadPNG16(path string, _ LoadOptions) (*raster.Image, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := checkConfig(data, png.DecodeConfig); err != nil {
		return nil, err
	}
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	o := exif.Orientation(data)
	if p, err := icc.Embedded(data); err == nil && p != nil && !p.IsSRGB() {
		return decodeWithProfile(src, o, p.ToLinearSRGB()), nil
	}
	// No usable profile: sRGB, as browsers assume.
	return ToLinear(src, o), nil
}

// ApplyEmbeddedProfile converts an image that was decoded assuming sRGB
// to true linear sRGB when the file's bytes (JPEG APP2 or PNG iCCP)
// carry a different ICC profile, such as Display P3 from an iPhone or
// Adobe RGB from a camera. It does nothing without a profile or with an
// sRGB one. An unusable profile (CMYK, LUT-based) returns an error and
// leaves img as decoded, so callers can warn and continue.
func ApplyEmbeddedProfile(img *raster.Image, fileData []byte) error {
	p, err := icc.Embedded(fileData)
	if err != nil {
		return fmt.Errorf("embedded colour profile ignored, sRGB assumed: %w", err)
	}
	if p != nil {
		icc.ConvertFromSRGBDecoded(img, p)
	}
	return nil
}

var dec16 struct {
	once sync.Once
	t    []float32
}

// decode16 returns the sRGB → linear table for 16-bit code values.
func decode16() []float32 {
	dec16.once.Do(func() {
		dec16.t = make([]float32, 65536)
		for i := range dec16.t {
			dec16.t[i] = float32(colour.SRGBToLinear(float64(i) / 65535))
		}
	})
	return dec16.t
}

// row16 converts row y (w pixels from x0) of a 16-bit image to linear
// light, calling put for each pixel. Translucent pixels are composited on
// black, as the 8-bit path does.
func row16(src image.Image, x0, y, w int, put func(x int, r, g, b float32)) {
	t := decode16()
	for x := 0; x < w; x++ {
		r, g, b := rgb16(src, x0+x, y)
		put(x, t[r], t[g], t[b])
	}
}

// rgb16 returns the 16-bit RGB of a pixel, premultiplied by alpha, with
// fast paths for the types image/png and image/jpeg return.
func rgb16(src image.Image, x, y int) (uint16, uint16, uint16) {
	switch m := src.(type) {
	case *image.RGBA64:
		p := m.Pix[m.PixOffset(x, y):]
		return uint16(p[0])<<8 | uint16(p[1]), uint16(p[2])<<8 | uint16(p[3]), uint16(p[4])<<8 | uint16(p[5])
	case *image.NRGBA64:
		p := m.Pix[m.PixOffset(x, y):]
		r, g, b := uint32(p[0])<<8|uint32(p[1]), uint32(p[2])<<8|uint32(p[3]), uint32(p[4])<<8|uint32(p[5])
		if a := uint32(p[6])<<8 | uint32(p[7]); a != 0xffff {
			r, g, b = r*a/0xffff, g*a/0xffff, b*a/0xffff
		}
		return uint16(r), uint16(g), uint16(b)
	case *image.Gray16:
		p := m.Pix[m.PixOffset(x, y):]
		v := uint16(p[0])<<8 | uint16(p[1])
		return v, v, v
	case *image.RGBA:
		p := m.Pix[m.PixOffset(x, y):]
		return uint16(p[0]) * 257, uint16(p[1]) * 257, uint16(p[2]) * 257
	case *image.Gray:
		v := uint16(m.Pix[m.PixOffset(x, y)]) * 257
		return v, v, v
	case *image.YCbCr:
		yi, ci := m.YOffset(x, y), m.COffset(x, y)
		r, g, b := color.YCbCrToRGB(m.Y[yi], m.Cb[ci], m.Cr[ci])
		return uint16(r) * 257, uint16(g) * 257, uint16(b) * 257
	}
	c := color.RGBA64Model.Convert(src.At(x, y)).(color.RGBA64)
	return c.R, c.G, c.B
}

// decodeWithProfile converts src to linear sRGB through an ICC
// transform. The profile curves are tabulated for every 16-bit code (8-bit
// codes c map exactly to c·257), so there is no interpolation error.
func decodeWithProfile(src image.Image, o int, t *icc.Transform) *raster.Image {
	var tabs [3][]float32
	var wg sync.WaitGroup
	for c := 0; c < 3; c++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tabs[c] = t.Table(c, 65535)
		}()
	}
	wg.Wait()
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	ow, oh, dst := orientMap(w, h, o)
	out := raster.NewImage(ow, oh)
	raster.ParallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			for x := 0; x < w; x++ {
				r, g, bl := rgb16(src, b.Min.X+x, b.Min.Y+y)
				i := 3 * dst(x, y)
				out.Pix[i], out.Pix[i+1], out.Pix[i+2] = tabs[0][r], tabs[1][g], tabs[2][bl]
			}
		}
	})
	t.ApplyMatrix(out)
	return out
}
