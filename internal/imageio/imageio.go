// Package imageio decodes JPEG (or PNG) files into linear-light float
// images (with EXIF orientation applied) and encodes 8-bit results back to
// JPEG, or to PNG when the output name ends in .png (lossless, used for
// exact comparisons).
package imageio

import (
	"bufio"
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lostsh/rawroom/internal/colour"
	"github.com/lostsh/rawroom/internal/develop"
	"github.com/lostsh/rawroom/internal/exif"
	"github.com/lostsh/rawroom/internal/raster"
)

// Decoder is a registered input format. Formats other than JPEG and PNG
// (raw files, TIFF, ...) register themselves from init functions in their
// own files.
type Decoder struct {
	Name string
	// Sniff reports whether the file is in this format. head holds the
	// first bytes of the file (up to 64).
	Sniff func(head []byte, path string) bool
	// Load decodes the file to linear-light sRGB-primaries float RGB with
	// the orientation applied.
	Load func(path string, opt LoadOptions) (*raster.Image, error)
}

// LoadOptions are hints for decoders. The zero value loads at full size
// with default raw development.
type LoadOptions struct {
	// MaxDim, when > 0, allows a decoder to return a smaller image whose
	// long edge is at least MaxDim (JPEG DCT scaling, raw half-size
	// demosaic, embedded previews). Callers still resize to the exact size.
	MaxDim int
	// Raw controls raw development for raw inputs.
	Raw develop.Options
}

var decoders []Decoder

// RegisterDecoder adds an input format. Registered decoders are tried
// before the built-in JPEG and PNG ones.
func RegisterDecoder(d Decoder) { decoders = append(decoders, d) }

// Load reads an image file, applies its orientation and returns linear
// light RGB. JPEG and PNG are built in; other formats are registered with
// RegisterDecoder. 16-bit PNGs keep their full precision.
func Load(path string) (*raster.Image, error) {
	return LoadWith(path, LoadOptions{})
}

// maxPixelsPerByte bounds the image size relative to the file size for
// the formats decoded here: no compression they use (deflate, LZW, 1-bit
// PNG rows) expands a byte to more pixels. Checked before allocating
// (docs/security.md).
const maxPixelsPerByte = 8192

// MaxPixels is the largest image (in pixels) any decoder will allocate.
const MaxPixels = 1 << 30

// checkConfig rejects a stdlib-decodable image whose header announces
// more pixels than the limits or the file allow.
func checkConfig(data []byte, decode func(io.Reader) (image.Config, error)) error {
	c, err := decode(bytes.NewReader(data))
	if err != nil {
		return err
	}
	n := int64(c.Width) * int64(c.Height)
	if n > MaxPixels || n > int64(len(data))*maxPixelsPerByte {
		return fmt.Errorf("image size %dx%d too large for a %d-byte file", c.Width, c.Height, len(data))
	}
	return nil
}

// LoadWith is Load with decoder hints.
func LoadWith(path string, opt LoadOptions) (img *raster.Image, err error) {
	// Defence in depth: a decoder bug on a crafted file must not take the
	// process down (decoders are fuzzed; see docs/security.md). Panics in
	// decoder goroutines cannot be caught here.
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, fmt.Errorf("%s: internal decoder error: %v", path, r)
		}
	}()
	if len(decoders) > 0 {
		head := make([]byte, 64)
		if f, err := os.Open(path); err == nil {
			n, _ := f.Read(head)
			f.Close()
			head = head[:n]
		}
		for _, d := range decoders {
			if d.Sniff(head, path) {
				img, err := d.Load(path, opt)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", path, err)
				}
				return img, nil
			}
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var src image.Image
	if bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		if err = checkConfig(data, png.DecodeConfig); err == nil {
			src, err = png.Decode(bytes.NewReader(data))
		}
	} else if err = checkConfig(data, jpeg.DecodeConfig); err == nil {
		src, err = jpeg.Decode(bytes.NewReader(data))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return ToLinear(src, exif.Orientation(data)), nil
}

// orientMap returns the output size and a function giving, for a source
// pixel (x, y), its index in the oriented output.
func orientMap(w, h, o int) (ow, oh int, dst func(x, y int) int) {
	switch o {
	case 2: // mirror horizontally
		return w, h, func(x, y int) int { return y*w + (w - 1 - x) }
	case 3: // rotate 180
		return w, h, func(x, y int) int { return (h-1-y)*w + (w - 1 - x) }
	case 4: // mirror vertically
		return w, h, func(x, y int) int { return (h-1-y)*w + x }
	case 5: // transpose
		return h, w, func(x, y int) int { return x*h + y }
	case 6: // rotate 90 clockwise
		return h, w, func(x, y int) int { return x*h + (h - 1 - y) }
	case 7: // transverse
		return h, w, func(x, y int) int { return (w-1-x)*h + (h - 1 - y) }
	case 8: // rotate 90 counter-clockwise
		return h, w, func(x, y int) int { return (w-1-x)*h + y }
	default:
		return w, h, func(x, y int) int { return y*w + x }
	}
}

// ToLinear converts a decoded image to linear float RGB with orientation o.
func ToLinear(src image.Image, o int) *raster.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	ow, oh, dst := orientMap(w, h, o)
	out := raster.NewImage(ow, oh)
	lut := &colour.Decode8
	put := func(i int, r, g, bl uint8) {
		out.Pix[3*i] = lut[r]
		out.Pix[3*i+1] = lut[g]
		out.Pix[3*i+2] = lut[bl]
	}
	raster.ParallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			sy := b.Min.Y + y
			switch m := src.(type) {
			case *image.YCbCr:
				for x := 0; x < w; x++ {
					sx := b.Min.X + x
					yi, ci := m.YOffset(sx, sy), m.COffset(sx, sy)
					r, g, bl := color.YCbCrToRGB(m.Y[yi], m.Cb[ci], m.Cr[ci])
					put(dst(x, y), r, g, bl)
				}
			case *image.RGBA: // opaque 8-bit PNG
				for x := 0; x < w; x++ {
					i := m.PixOffset(b.Min.X+x, sy)
					put(dst(x, y), m.Pix[i], m.Pix[i+1], m.Pix[i+2])
				}
			case *image.Gray:
				for x := 0; x < w; x++ {
					v := m.Pix[m.PixOffset(b.Min.X+x, sy)]
					put(dst(x, y), v, v, v)
				}
			case *image.RGBA64, *image.NRGBA64, *image.Gray16: // 16-bit PNG: keep all 16 bits
				row16(src, b.Min.X, sy, w, func(x int, r, g, bl float32) {
					i := dst(x, y)
					out.Pix[3*i], out.Pix[3*i+1], out.Pix[3*i+2] = r, g, bl
				})
			default: // CMYK and anything else: generic path
				for x := 0; x < w; x++ {
					c := color.RGBAModel.Convert(src.At(b.Min.X+x, sy)).(color.RGBA)
					put(dst(x, y), c.R, c.G, c.B)
				}
			}
		}
	})
	return out
}

// Encoder is a registered output format, chosen by file extension.
type Encoder struct {
	Exts   []string // lower case, with the dot: ".tif", ".tiff"
	Encode func(w io.Writer, img image.Image, quality int) error
}

var encoders []Encoder

// RegisterEncoder adds an output format. Registered encoders take
// precedence over the built-in JPEG and PNG ones.
func RegisterEncoder(e Encoder) { encoders = append(encoders, e) }

// Save writes an 8- or 16-bit image. The format follows the extension:
// .png is PNG, registered extensions use their encoder, and anything else
// is JPEG with the given quality (1..100).
func Save(path string, img image.Image, quality int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	ext := strings.ToLower(filepath.Ext(path))
	var enc func(io.Writer, image.Image, int) error
	for _, e := range encoders {
		if slices.Contains(e.Exts, ext) {
			enc = e.Encode
			break
		}
	}
	switch {
	case enc != nil:
		err = enc(w, img, quality)
	case ext == ".png":
		pe := png.Encoder{CompressionLevel: png.BestSpeed}
		err = pe.Encode(w, img)
	default:
		err = jpeg.Encode(w, img, &jpeg.Options{Quality: quality})
	}
	if err == nil {
		err = w.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
