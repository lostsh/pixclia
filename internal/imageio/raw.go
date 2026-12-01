package imageio

import (
	"os"

	"github.com/lostsh/rawroom/internal/develop"
	"github.com/lostsh/rawroom/internal/raster"
	"github.com/lostsh/rawroom/internal/raw"
)

// Raw camera files (DNG, CR2, CR3, ARW, RW2, ...) are decoded by package
// raw and developed by package develop.
//
// This file must register before tiff.go (Go runs a package's init
// functions in file name order): most raw formats are TIFF containers and
// would otherwise be taken for plain TIFFs.
func init() {
	RegisterDecoder(Decoder{Name: "raw", Sniff: sniffRaw, Load: loadRaw})
}

// sniffRaw asks the raw format registry. head is not enough (raw formats
// share TIFF and ISOBMFF headers with other files), so it opens the file;
// raw.Detect only reads a few small blocks.
func sniffRaw(head []byte, path string) bool {
	if len(head) < 8 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false
	}
	return raw.Detect(f, st.Size()) != ""
}

// loadRaw decodes and develops a raw file. LoadOptions.MaxDim lets develop
// take its half-size path (2-5× faster), which is what previews and image
// analysis use; opt.Raw.MaxDim, when set, wins.
func loadRaw(path string, opt LoadOptions) (*raster.Image, error) {
	im, err := raw.DecodeFile(path, raw.Options{})
	if err != nil {
		return nil, err
	}
	dopt := opt.Raw
	if dopt.MaxDim == 0 {
		dopt.MaxDim = opt.MaxDim
	}
	return develop.Develop(im, dopt)
}
