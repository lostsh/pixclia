package main

import (
	"image"
	"io"

	"github.com/lostsh/rawroom/internal/icc"
	"github.com/lostsh/rawroom/internal/jpegx"
	"github.com/lostsh/rawroom/internal/recipe"
)

// The output stage uses internal/jpegx (parallel encoding, optimised
// Huffman tables, 4:4:4/4:2:2/4:2:0) and tags every JPEG with a compact
// sRGB ICC profile, so colour-managed viewers never have to guess.
func init() {
	recipe.SupportedSubsampling["444"] = true
	recipe.SupportedSubsampling["422"] = true
	encodeJPEG = func(w io.Writer, img image.Image, o recipe.Output, profile []byte) error {
		return jpegx.Encode(w, img, jpegOptions(o, profile))
	}
	encodeJPEGRows = func(w io.Writer, width, height int, rows func(y0, y1 int, dst []byte), o recipe.Output) error {
		return jpegx.EncodeRows(w, width, height, rows, jpegOptions(o, nil))
	}
}

func jpegOptions(o recipe.Output, profile []byte) *jpegx.EncodeOptions {
	if profile == nil {
		profile = icc.SRGBProfile()
	}
	return &jpegx.EncodeOptions{
		Quality:         o.Quality,
		Subsampling:     jpegSubsampling(o.Subsampling),
		OptimizeHuffman: true,
		ICC:             profile,
	}
}

func jpegSubsampling(s string) jpegx.Subsampling {
	switch s {
	case "444":
		return jpegx.Subsample444
	case "422":
		return jpegx.Subsample422
	case "420":
		return jpegx.Subsample420
	}
	return jpegx.SubsampleAuto
}
