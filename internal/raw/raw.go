// Package raw decodes camera raw files (DNG, CR2, CR3, ARW, RW2) into
// unprocessed sensor data plus the metadata needed to develop it. It does
// no demosaicing or colour work: see package develop for that.
//
// Each container format lives in its own file (dng.go, cr2.go, ...) and
// registers itself with Register from an init function, so formats can be
// added without touching this file.
package raw

import (
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"sort"
	"sync"
)

// Colour indices used in CFA patterns.
const (
	R = 0
	G = 1
	B = 2
)

// Image is decoded sensor data and its metadata.
//
// For a mosaic sensor (Bayer or X-Trans), Channels is 1 and Data holds one
// value per photosite; the colour at (x, y) of Data is
// CFA[(y+CFAOffsetY)%CFAH][(x+CFAOffsetX)%CFAW] — in practice the offsets
// are zero and the pattern is anchored at Data's (0, 0).
//
// For linear (already demosaiced) data, such as DNG LinearRaw or Canon
// sRAW, Channels is 3 and Data is interleaved RGB in camera space.
type Image struct {
	W, H     int      // size of Data in pixels
	Channels int      // 1 (CFA) or 3 (linear RGB)
	Data     []uint16 // row-major, W*H*Channels values

	// CFA pattern (Channels == 1). CFAW×CFAH is 2×2 for Bayer, 6×6 for
	// X-Trans. Values are R, G or B.
	CFA        [6][6]uint8
	CFAW, CFAH int

	// Crop is the area of Data that holds image pixels (excludes masked
	// borders). It is always within (0,0)-(W,H).
	Crop image.Rectangle

	// Black is the black level for each position of the CFA pattern
	// (Black[cy*CFAW+cx], cx,cy taken modulo the pattern), or per channel
	// for linear data. Values are in Data units.
	Black [36]float32
	// White is the saturation level in Data units (already accounting for
	// bit depth, e.g. 16383 for a 14-bit sensor).
	White float32

	// WB is the as-shot white balance as channel multipliers (R, G, B),
	// normalised so that G == 1. Zero if unknown.
	WB [3]float32

	// ColorMatrix maps XYZ (D65 white) to camera RGB, as the DNG
	// ColorMatrix tag for the D65 illuminant (normalised so that the
	// camera's raw white under D65 is near (1,1,1) after WB). A zero
	// matrix means unknown; develop then falls back to the built-in
	// table for Make/Model, or to an identity-ish matrix.
	ColorMatrix [3][3]float64

	// Calibrations is the DNG camera profile (DNG specification chapter
	// 6, "Mapping Camera Color Space to CIE XYZ Space"): one entry per
	// calibration illuminant, in tag order. Empty for other formats. When
	// set, develop interpolates the matrices for the scene's white instead
	// of using ColorMatrix (which a DNG decoder still fills with the
	// matrix interpolated for D65).
	Calibrations []Calibration
	// AnalogBalance is the DNG AnalogBalance (zero if absent: identity).
	AnalogBalance [3]float64
	// AsShotWhiteXY is the DNG AsShotWhiteXY chromaticity when the file
	// gives the white that way instead of AsShotNeutral (zero otherwise).
	AsShotWhiteXY [2]float64
	// ProfileTables reports a DNG ProfileHueSatMap or ProfileLookTable:
	// colour corrections that complete the profile's ForwardMatrix (not
	// applied by develop).
	ProfileTables bool

	// ActiveArea is the DNG ActiveArea within Data: the image that the
	// coordinates of OpcodeList3 refer to. Empty for other formats.
	ActiveArea image.Rectangle
	// Opcodes3 is the DNG OpcodeList3 as stored in the file (big endian,
	// DNG specification chapter 7). Its opcodes (lens distortion and
	// vignetting corrections, ...) apply to the demosaiced image, before
	// colour conversion, so they are left to package develop. Nil if
	// absent.
	Opcodes3 []byte

	// BaselineExposure is the DNG BaselineExposure in stops (0 if absent):
	// how much to brighten the raw data for a normal rendering.
	BaselineExposure float64

	// Orientation is the EXIF orientation (1..8, 0 = unknown).
	Orientation int

	Meta Meta

	// Preview locates the largest embedded JPEG preview, if any, so a
	// caller can extract it without decoding the raw data.
	PreviewOffset, PreviewLength int64
}

// Calibration is one illuminant of a DNG camera profile. Matrices are
// row-major; a zero matrix means the tag is absent.
type Calibration struct {
	// Illuminant is the EXIF LightSource code of CalibrationIlluminantN
	// (17 = standard light A, 21 = D65, 23 = D50, ...) and Temperature its
	// correlated colour temperature in kelvin (0 if unknown).
	Illuminant  int
	Temperature float64
	// ColorMatrix maps XYZ to reference camera space (ColorMatrixN).
	ColorMatrix [3][3]float64
	// CameraCalibration maps reference camera space to this camera
	// (CameraCalibrationN); zero when absent or when its signature does
	// not match the profile's.
	CameraCalibration [3][3]float64
	// ForwardMatrix maps white-balanced reference camera space to XYZ D50
	// (ForwardMatrixN); zero when absent.
	ForwardMatrix [3][3]float64
}

// Meta is descriptive metadata. Everything is optional.
type Meta struct {
	Make, Model, Lens string
	ISO               float64
	ExposureTime      float64 // seconds
	FNumber           float64
	FocalLength       float64 // mm
	DateTime          string  // EXIF "2006:01:02 15:04:05"
	Format            string  // "DNG", "CR2", "CR3", "ARW", "RW2"
	Compression       string  // decoder-specific description, e.g. "lossless JPEG"
	BitsPerSample     int
}

// Options controls decoding.
type Options struct {
	// MetaOnly skips decoding the pixel data (Data stays nil). Decoders
	// still fill W, H, Crop, CFA, levels, WB and ColorMatrix.
	MetaOnly bool
}

// ErrUnsupported reports a file that no registered decoder recognises, or
// a variant of a known format that is not implemented.
var ErrUnsupported = errors.New("unsupported raw format")

// ErrTooLarge reports an image beyond the decoder's resource limits, or
// one larger than its file could plausibly hold.
var ErrTooLarge = errors.New("raw image too large")

// Resource limits applied before any pixel buffer is allocated (see
// docs/security.md). Real sensors are far below them.
const (
	MaxSide   = 65535   // pixels per side
	MaxPixels = 1 << 30 // pixels per image
	// maxSamplesPerByte bounds the number of decoded samples per byte of
	// input. The densest coding pixclia reads is deflate (at most about
	// 1032:1 in bytes); lossless JPEG needs at least one bit per sample.
	maxSamplesPerByte = 1024
)

// checkAlloc returns an error unless a w×h image of channels samples per
// pixel is within the limits and could come from size bytes of input.
func checkAlloc(w, h, channels int, size int64) error {
	if w <= 0 || h <= 0 || w > MaxSide || h > MaxSide || int64(w)*int64(h) > MaxPixels {
		return fmt.Errorf("%w: %d×%d", ErrTooLarge, w, h)
	}
	if n := int64(w) * int64(h) * int64(channels); channels < 1 || channels > 4 || n > size*maxSamplesPerByte {
		return fmt.Errorf("%w: %d×%d×%d samples from %d bytes", ErrTooLarge, w, h, channels, size)
	}
	return nil
}

// Format describes one registered container format.
type Format struct {
	Name string
	// Sniff reports whether the file looks like this format. head holds at
	// least the first 64 bytes of the file (fewer only if the file is
	// shorter). Sniff must be cheap; it may read more through r.
	Sniff func(head []byte, r io.ReaderAt, size int64) bool
	// Decode decodes the file.
	Decode func(r io.ReaderAt, size int64, opt Options) (*Image, error)
	// Priority orders formats whose Sniff functions overlap (higher is
	// tried first). For example DNG and ARW are both TIFF files.
	Priority int
}

var (
	mu      sync.RWMutex
	formats []Format
)

// Register adds a format. It is meant to be called from init functions.
func Register(f Format) {
	mu.Lock()
	defer mu.Unlock()
	formats = append(formats, f)
	sort.SliceStable(formats, func(i, j int) bool { return formats[i].Priority > formats[j].Priority })
}

// Formats lists the registered format names.
func Formats() []string {
	mu.RLock()
	defer mu.RUnlock()
	names := make([]string, len(formats))
	for i, f := range formats {
		names[i] = f.Name
	}
	return names
}

// Detect returns the name of the format of the file, or "" if it is not a
// recognised raw file.
func Detect(r io.ReaderAt, size int64) string {
	if f := detect(r, size); f != nil {
		return f.Name
	}
	return ""
}

func detect(r io.ReaderAt, size int64) *Format {
	head := make([]byte, 64)
	n, _ := r.ReadAt(head, 0)
	head = head[:n]
	mu.RLock()
	defer mu.RUnlock()
	for i := range formats {
		if formats[i].Sniff(head, r, size) {
			return &formats[i]
		}
	}
	return nil
}

// Decode detects the format and decodes the file.
func Decode(r io.ReaderAt, size int64, opt Options) (img *Image, err error) {
	// Defence in depth: decoders are fuzzed (docs/security.md), but a
	// remaining bug on a crafted file must give an error, not a crash.
	// Panics in decoder worker goroutines are not caught here.
	defer func() {
		if p := recover(); p != nil {
			img, err = nil, fmt.Errorf("raw: internal decoder error: %v", p)
		}
	}()
	f := detect(r, size)
	if f == nil {
		return nil, ErrUnsupported
	}
	img, err = f.Decode(r, size, opt)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Name, err)
	}
	if img.Meta.Format == "" {
		img.Meta.Format = f.Name
	}
	return img, nil
}

// DecodeFile opens and decodes a raw file.
func DecodeFile(path string, opt Options) (*Image, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	img, err := Decode(fh, st.Size(), opt)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return img, nil
}

// SetBayer sets a 2×2 CFA pattern from a string such as "RGGB".
func (im *Image) SetBayer(pattern string) error {
	if len(pattern) != 4 {
		return fmt.Errorf("bad Bayer pattern %q", pattern)
	}
	im.CFAW, im.CFAH = 2, 2
	for i, c := range pattern {
		var v uint8
		switch c {
		case 'R':
			v = R
		case 'G':
			v = G
		case 'B':
			v = B
		default:
			return fmt.Errorf("bad Bayer pattern %q", pattern)
		}
		im.CFA[i/2][i%2] = v
	}
	return nil
}

// ColorAt returns the CFA colour of Data's pixel (x, y).
func (im *Image) ColorAt(x, y int) uint8 {
	return im.CFA[y%im.CFAH][x%im.CFAW]
}

// BlackAt returns the black level for Data's pixel (x, y) (CFA data).
func (im *Image) BlackAt(x, y int) float32 {
	return im.Black[(y%im.CFAH)*im.CFAW+x%im.CFAW]
}
