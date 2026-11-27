package imageio

import (
	"image"
	"io"
	"os"

	"github.com/lostsh/pixclia/internal/jpegx"
	"github.com/lostsh/pixclia/internal/raster"
)

// JPEG input and output go through internal/jpegx rather than image/jpeg:
// it decodes straight to linear float with parallel IDCT and colour
// conversion (and DCT-domain scaling when LoadOptions.MaxDim allows), and
// encodes restart intervals concurrently. Registering here makes it take
// precedence over the image/jpeg fallback in LoadWith and Save.
func init() {
	RegisterDecoder(Decoder{Name: "jpeg", Sniff: sniffJPEG, Load: loadJPEG})
	RegisterEncoder(Encoder{Exts: []string{".jpg", ".jpeg"}, Encode: encodeJPEG})
}

func sniffJPEG(head []byte, _ string) bool {
	return len(head) >= 3 && head[0] == 0xff && head[1] == 0xd8 && head[2] == 0xff
}

func loadJPEG(path string, opt LoadOptions) (*raster.Image, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	img, _, err := jpegx.DecodeLinear(data, &jpegx.Options{MaxDim: opt.MaxDim})
	if err != nil {
		return nil, err
	}
	// Display P3 (phones) or Adobe RGB (cameras) files are converted to
	// sRGB primaries. An unusable profile leaves the sRGB assumption,
	// which is what browsers do too.
	_ = ApplyEmbeddedProfile(img, data)
	return img, nil
}

// encodeJPEG uses optimised Huffman tables (a cheap parallel pass) and the
// automatic subsampling rule (4:4:4 at quality >= 90, else 4:2:0), which
// matches libvips and ImageMagick defaults.
func encodeJPEG(w io.Writer, img image.Image, quality int) error {
	return jpegx.Encode(w, img, &jpegx.EncodeOptions{Quality: quality, OptimizeHuffman: true})
}
