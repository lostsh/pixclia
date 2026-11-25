package lut

import (
	"bufio"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// LoadHald reads a HaldCLUT PNG. A level-L HaldCLUT is a square image of
// L³×L³ pixels holding an N×N×N table with N = L². Pixels are read in
// raster order (left to right, top to bottom); pixel i holds the output
// for the lattice point r + N*g + N*N*b = i, so red changes fastest, the
// same order as a cube file. Levels 2..16 are accepted (N = 4..256), in
// 8- or 16-bit PNG, grey, RGB or palette. ImageMagick, G'MIC, RawTherapee
// and ffmpeg all use this layout.
func LoadHald(path string) (*LUT, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := png.Decode(bufio.NewReader(f))
	if err != nil {
		if strings.EqualFold(filepath.Ext(path), ".tif") || strings.EqualFold(filepath.Ext(path), ".tiff") {
			return nil, fmt.Errorf("%s: HaldCLUTs must be PNG (convert the TIFF first, e.g. convert in.tif out.png)", path)
		}
		return nil, fmt.Errorf("%s: not a PNG HaldCLUT: %w", path, err)
	}
	l, err := FromHaldImage(img)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	l.Source = path
	l.Title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return l, nil
}

// HaldLevel returns the level L for a square image of side w (w = L³), or
// an error.
func HaldLevel(w, h int) (int, error) {
	if w != h {
		return 0, fmt.Errorf("HaldCLUT must be square, got %dx%d", w, h)
	}
	for l := 2; l <= 16; l++ {
		if l*l*l == w {
			return l, nil
		}
	}
	return 0, fmt.Errorf("HaldCLUT side %d is not a cube L³ with level L in 2..16 (8, 27, 64, ..., 512, ..., 1728, ..., 4096)", w)
}

// FromHaldImage builds a 3D LUT from a decoded HaldCLUT image.
func FromHaldImage(img image.Image) (*LUT, error) {
	b := img.Bounds()
	level, err := HaldLevel(b.Dx(), b.Dy())
	if err != nil {
		return nil, err
	}
	n := level * level
	t := &Table3D{N: n, Max: [3]float32{1, 1, 1}, Data: make([]float32, 3*n*n*n)}
	w := b.Dx()
	const s16 = 1.0 / 65535
	const s8 = 1.0 / 255
	for y := 0; y < b.Dy(); y++ {
		row := t.Data[3*y*w : 3*(y+1)*w]
		switch m := img.(type) {
		case *image.NRGBA:
			p := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			for x := 0; x < w; x++ {
				row[3*x], row[3*x+1], row[3*x+2] = float32(p[4*x])*s8, float32(p[4*x+1])*s8, float32(p[4*x+2])*s8
			}
		case *image.RGBA:
			p := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			for x := 0; x < w; x++ {
				row[3*x], row[3*x+1], row[3*x+2] = float32(p[4*x])*s8, float32(p[4*x+1])*s8, float32(p[4*x+2])*s8
			}
		case *image.RGBA64: // 16-bit opaque PNGs decode to this
			p := m.Pix[m.PixOffset(b.Min.X, b.Min.Y+y):]
			for x := 0; x < w; x++ {
				if p[8*x+6] != 0xff || p[8*x+7] != 0xff { // translucent: un-premultiply
					c := color.NRGBA64Model.Convert(m.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA64)
					row[3*x], row[3*x+1], row[3*x+2] = float32(c.R)*s16, float32(c.G)*s16, float32(c.B)*s16
					continue
				}
				for c := 0; c < 3; c++ {
					row[3*x+c] = float32(uint16(p[8*x+2*c])<<8|uint16(p[8*x+2*c+1])) * s16
				}
			}
		default:
			for x := 0; x < w; x++ {
				c := color.NRGBA64Model.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA64)
				row[3*x], row[3*x+1], row[3*x+2] = float32(c.R)*s16, float32(c.G)*s16, float32(c.B)*s16
			}
		}
	}
	return &LUT{T3: t}, nil
}

// IdentityHald returns an identity HaldCLUT image of the given level as
// 16-bit RGB (exact lattice values for any level).
func IdentityHald(level int) *image.NRGBA64 {
	n := level * level
	w := level * level * level
	img := image.NewNRGBA64(image.Rect(0, 0, w, w))
	for i := 0; i < w*w; i++ {
		r, g, b := i%n, (i/n)%n, i/(n*n)
		v := func(k int) uint16 { return uint16((k*65535*2 + (n - 1)) / (2 * (n - 1))) }
		img.SetNRGBA64(i%w, i/w, color.NRGBA64{v(r), v(g), v(b), 0xffff})
	}
	return img
}

// WriteHaldPNG writes an identity HaldCLUT of the given level.
func WriteHaldPNG(w io.Writer, level int) error {
	return png.Encode(w, IdentityHald(level))
}
