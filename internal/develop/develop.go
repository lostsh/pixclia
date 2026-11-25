// Package develop turns decoded raw sensor data (package raw) into a
// linear-light RGB image with sRGB primaries, ready for the edit pipeline
// in package render.
//
// Steps: black/white levels, white balance, highlight reconstruction,
// demosaicing, camera-to-sRGB colour conversion, baseline exposure and a
// base tone curve, orientation. The algorithms are described in README.md
// in this directory.
//
// The work is fused into as few passes over memory as possible: one pass
// applies levels and white balance and writes a float32 mosaic; a second,
// tiled pass demosaics each tile into cache-resident buffers and runs
// highlight reconstruction, the colour matrix, exposure, gamut compression
// and the tone curve on its way to the output. The half-size path is a
// single pass from the raw data to the output.
package develop

import (
	"errors"
	"fmt"
	"image"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/lostsh/pixclia/internal/raster"
	"github.com/lostsh/pixclia/internal/raw"
)

// Options controls raw development. The zero value gives the default
// rendering (camera white balance, best demosaic, neutral base curve).
type Options struct {
	// Demosaic: "" (default, best quality: "rcd"), "half" (2×2
	// superpixel, half size, fastest), "bilinear", "mhc" (Malvar-He-Cutler
	// gradient-corrected linear) or "rcd" (ratio corrected demosaicing).
	// Sensors other than Bayer (X-Trans) always use a simple
	// same-colour-neighbour interpolation.
	Demosaic string
	// WB: "" or "camera" (as shot), "auto", "daylight", or a colour
	// temperature in kelvin such as "5200" (with Tint).
	WB   string
	Tint float64 // green-magenta shift used with a kelvin WB, -100..100 (+ makes the image more magenta)
	// Highlights: "" (default: "reconstruct"), "clip" (clip every channel
	// at the lowest saturation level: neutral but flat highlights) or
	// "none" (leave clipped channels as they are; may turn magenta).
	Highlights string
	// Base: "" (default tone curve that looks like a camera JPEG),
	// "linear" (no curve: scene-linear output, values may exceed 1).
	Base string
	// MaxDim, when > 0, lets Develop return a smaller image whose long edge
	// is at least MaxDim (for previews). It may pick "half" demosaic.
	MaxDim int
}

// ErrNotImplemented was returned by the stub before the developer existed.
// It is kept for callers that test for it.
var ErrNotImplemented = errors.New("raw development not implemented")

// defaultBoost is the exposure (in stops) added to BaselineExposure when
// the default base curve is used. Cameras place mid grey about 3 stops
// below raw saturation to keep highlight headroom; their JPEG engines
// brighten it back. The value was set by matching the mean brightness of
// the embedded camera JPEGs of the sample raw files.
const defaultBoost = 1.2

const (
	hlReconstruct = iota
	hlClip
	hlNone
)

// pipeline holds everything precomputed for one development.
type pipeline struct {
	im *raw.Image

	cx, cy, cw, ch int // crop rectangle in Data
	pw, ph         int // CFA period (1×1 for linear data)
	bayer          bool
	// Per CFA position relative to the crop origin, (y%ph)*pw + x%pw:
	col   [36]uint8   // colour
	black [36]float32 // black level
	scale [36]float32 // WB multiplier / (white - black)
	clipP [36]float32 // clip level after scaling

	mul   [3]float64 // white balance multipliers, min = 1
	clip  [3]float32 // per-channel clip level after white balance
	hl    int
	m     [9]float32 // white-balanced camera RGB -> linear sRGB, exposure included
	curve *baseCurve
	hlg   *hlGrid // highlight chroma grid (nil: nothing to reconstruct)
	st    *stage  // DNG OpcodeList3 staging (nil: none)

	// output geometry
	k              int // extra box-downsampling factor (half path)
	ow, oh         int // output size before orientation
	base, sx, sy   int // oriented output index = base + x*sx + y*sy
	outW, outH     int
	out            *raster.Image
	demosaic       string
	half, linearIn bool
}

// Develop converts im to linear sRGB-primaries RGB (orientation applied).
func Develop(im *raw.Image, opt Options) (*raster.Image, error) {
	p, err := newPipeline(im, opt)
	if err != nil {
		return nil, err
	}
	if p.hl == hlReconstruct {
		p.hlg = p.buildHighlightGrid()
	}
	switch {
	case p.linearIn:
		p.runLinear()
	case p.half:
		p.runHalf()
	default:
		p.runFull()
	}
	if p.st != nil {
		p.runStage()
	}
	return p.out, nil
}

func newPipeline(im *raw.Image, opt Options) (*pipeline, error) {
	if im == nil || im.W <= 0 || im.H <= 0 {
		return nil, errors.New("develop: empty raw image")
	}
	if im.Channels != 1 && im.Channels != 3 {
		return nil, fmt.Errorf("develop: unsupported channel count %d", im.Channels)
	}
	if len(im.Data) < im.W*im.H*im.Channels {
		return nil, errors.New("develop: raw data shorter than its size")
	}
	p := &pipeline{im: im}
	crop := im.Crop.Intersect(image.Rect(0, 0, im.W, im.H))
	if crop.Empty() {
		crop = image.Rect(0, 0, im.W, im.H)
	}
	// DNG OpcodeList3 (lens corrections) works on the demosaiced active
	// area: develop all of it into a staging buffer, crop afterwards.
	var outCrop image.Rectangle
	if ops := parseOpcodes3(im.Opcodes3); len(ops) > 0 {
		act := im.ActiveArea.Intersect(image.Rect(0, 0, im.W, im.H))
		if act.Empty() {
			act = crop
		}
		p.st = &stage{ops: ops, act: act}
		outCrop = crop.Intersect(act)
		crop = act
	}
	p.cx, p.cy, p.cw, p.ch = crop.Min.X, crop.Min.Y, crop.Dx(), crop.Dy()

	if im.Channels == 3 {
		p.linearIn = true
		p.pw, p.ph = 1, 1
	} else {
		if im.CFAW < 1 || im.CFAW > 6 || im.CFAH < 1 || im.CFAH > 6 {
			return nil, fmt.Errorf("develop: bad CFA pattern size %d×%d", im.CFAW, im.CFAH)
		}
		p.pw, p.ph = im.CFAW, im.CFAH
		var seen [3]bool
		for y := range p.ph {
			for x := range p.pw {
				c := im.CFA[(y+p.cy)%p.ph][(x+p.cx)%p.pw]
				if c > 2 {
					return nil, fmt.Errorf("develop: bad CFA colour %d", c)
				}
				seen[c] = true
				p.col[y*p.pw+x] = c
				p.black[y*p.pw+x] = im.Black[((y+p.cy)%p.ph)*p.pw+(x+p.cx)%p.pw]
			}
		}
		if !seen[0] || !seen[1] || !seen[2] {
			return nil, errors.New("develop: CFA pattern lacks a colour")
		}
		p.bayer = p.pw == 2 && p.ph == 2 && p.col[0] != 1 && p.col[3] != 1 &&
			p.col[1] == 1 && p.col[2] == 1 ||
			p.pw == 2 && p.ph == 2 && p.col[0] == 1 && p.col[3] == 1 &&
				p.col[1] != 1 && p.col[2] != 1 && p.col[1] != p.col[2]
		if p.pw == 2 && p.ph == 2 && !p.bayer {
			return nil, errors.New("develop: unsupported 2×2 CFA pattern")
		}
	}
	if p.linearIn {
		for c := range 3 {
			p.col[c] = uint8(c)
			p.black[c] = im.Black[c]
		}
	}

	// Camera colour.
	xyzToCam := mat3(im.ColorMatrix)
	if xyzToCam.isZero() {
		if m, ok := lookupMatrix(im.Meta.Make, im.Meta.Model); ok {
			xyzToCam = m
		} else {
			xyzToCam = genericMatrix()
		}
	}
	rgbCam, ok := camToSRGB(xyzToCam)
	if !ok {
		xyzToCam = genericMatrix()
		rgbCam, _ = camToSRGB(xyzToCam)
	}

	// White balance.
	switch h := strings.ToLower(opt.Highlights); h {
	case "", "reconstruct":
		p.hl = hlReconstruct
	case "clip":
		p.hl = hlClip
	case "none":
		p.hl = hlNone
	default:
		return nil, fmt.Errorf("develop: unknown highlight mode %q", opt.Highlights)
	}
	// With a DNG profile the XYZ→camera matrix depends on the white.
	prof := newDNGProfile(im)
	camAt := func(x, y float64) mat3 { return xyzToCam }
	if prof != nil {
		camAt = prof.xyzToCam
	}
	mul, err := p.whiteBalance(opt, camAt)
	if err != nil {
		return nil, err
	}
	if prof != nil {
		if m, ok := prof.rgbFromCam(mul); ok {
			rgbCam = m
		}
	}
	mn := min(mul[0], mul[1], mul[2])
	for c := range 3 {
		p.mul[c] = mul[c] / mn
		p.clip[c] = float32(p.mul[c])
		if p.hl == hlClip {
			p.clip[c] = 1
		}
	}
	white := float64(im.White)
	n := p.pw * p.ph
	if p.linearIn {
		n = 3
	}
	for i := range n {
		rangeV := white - float64(p.black[i])
		if !(rangeV > 0) {
			return nil, fmt.Errorf("develop: white level %g not above black %g", white, p.black[i])
		}
		c := p.col[i]
		p.scale[i] = float32(p.mul[c] / rangeV)
		p.clipP[i] = p.clip[c]
	}

	// Exposure and the base curve.
	linearOut := strings.EqualFold(opt.Base, "linear")
	if opt.Base != "" && !linearOut {
		return nil, fmt.Errorf("develop: unknown base curve %q", opt.Base)
	}
	ev := im.BaselineExposure
	if !(ev > -10 && ev < 10) { // absent, NaN or a sentinel: ignore
		ev = 0
	}
	if !linearOut {
		ev += defaultBoost
	}
	gain := math.Exp2(ev)
	for i := range 3 {
		for j := range 3 {
			p.m[i*3+j] = float32(rgbCam[i][j] * gain)
		}
	}
	sceneWhite := gain * float64(max(p.clip[0], p.clip[1], p.clip[2]))
	p.curve = newBaseCurve(sceneWhite, linearOut)

	// Demosaic and output size.
	p.demosaic = strings.ToLower(opt.Demosaic)
	switch p.demosaic {
	case "", "rcd", "mhc", "bilinear", "half":
	default:
		return nil, fmt.Errorf("develop: unknown demosaic %q", opt.Demosaic)
	}
	long := max(p.cw, p.ch)
	p.k = 1
	switch {
	case p.linearIn:
		if opt.MaxDim > 0 && opt.MaxDim < long {
			p.k = max(1, long/opt.MaxDim)
		} else if p.demosaic == "half" {
			p.k = 2
		}
		p.ow, p.oh = p.cw/p.k, p.ch/p.k
	default:
		bs := p.blockSize()
		halfLong := long / bs
		if p.demosaic == "half" || (opt.MaxDim > 0 && opt.MaxDim <= halfLong) {
			p.half = true
			if opt.MaxDim > 0 {
				p.k = max(1, halfLong/opt.MaxDim)
			}
			p.ow, p.oh = p.cw/(bs*p.k), p.ch/(bs*p.k)
		} else {
			p.ow, p.oh = p.cw, p.ch
		}
	}
	if p.ow < 1 || p.oh < 1 {
		return nil, errors.New("develop: image too small")
	}
	fw, fh := p.ow, p.oh
	if p.st != nil {
		if fw, fh = p.initStage(outCrop); fw < 1 || fh < 1 {
			return nil, errors.New("develop: image too small")
		}
	}
	p.outW, p.outH, p.base, p.sx, p.sy = orientAffine(fw, fh, im.Orientation)
	p.out = raster.NewImage(p.outW, p.outH)
	return p, nil
}

// blockSize is the superpixel size of the half path: 2 for Bayer, 3 for
// X-Trans (every aligned 3×3 block holds all three colours), else the
// pattern period.
func (p *pipeline) blockSize() int {
	switch {
	case p.bayer:
		return 2
	case p.pw == 6 && p.ph == 6:
		return 3
	default:
		return max(p.pw, p.ph)
	}
}

// whiteBalance returns the multipliers (G = 1) for opt.WB.
// camAt gives the XYZ→camera matrix for a white of chromaticity (x, y).
func (p *pipeline) whiteBalance(opt Options, camAt func(x, y float64) mat3) ([3]float64, error) {
	const d65x, d65y = 0.31271, 0.32902
	daylight := func() [3]float64 {
		if m, ok := whiteMultipliers(camAt(d65x, d65y), d65); ok {
			return m
		}
		return [3]float64{2, 1, 1.5} // typical daylight multipliers
	}
	camera := func() [3]float64 {
		w := p.im.WB
		if w[0] > 0 && w[1] > 0 && w[2] > 0 && !math.IsInf(float64(w[0]+w[1]+w[2]), 0) {
			return [3]float64{float64(w[0] / w[1]), 1, float64(w[2] / w[1])}
		}
		if xy := p.im.AsShotWhiteXY; xy[1] > 0 {
			if m, ok := whiteMultipliers(camAt(xy[0], xy[1]), xyToXYZ(xy[0], xy[1])); ok {
				return m
			}
		}
		return daylight()
	}
	switch s := strings.ToLower(strings.TrimSpace(opt.WB)); s {
	case "", "camera", "as shot", "asshot":
		return camera(), nil
	case "daylight", "d65":
		return daylight(), nil
	case "auto":
		if m, ok := p.autoWB(); ok {
			return m, nil
		}
		return camera(), nil
	default:
		t, err := strconv.ParseFloat(strings.TrimSuffix(s, "k"), 64)
		if err != nil || t < 1000 || t > 50000 {
			return [3]float64{}, fmt.Errorf("develop: unknown white balance %q", opt.WB)
		}
		x, y := cctToXY(t, opt.Tint)
		if m, ok := whiteMultipliers(camAt(x, y), xyToXYZ(x, y)); ok {
			return m, nil
		}
		return daylight(), nil
	}
}

// genericMatrix is the fallback XYZ→camera matrix for cameras missing from
// the table: the mean of a few modern sensors' matrices. It is far better
// than an identity matrix, since all Bayer sensors are broadly alike.
var genericMatrix = sync.OnceValue(func() mat3 {
	var sum mat3
	n := 0
	for _, c := range [][2]string{
		{"Canon", "EOS R6"}, {"Sony", "ILCE-7M3"}, {"Nikon", "Z 6"},
		{"Panasonic", "DC-S5"}, {"Fujifilm", "X-T3"},
	} {
		if m, ok := lookupMatrix(c[0], c[1]); ok {
			for i := range 3 {
				for j := range 3 {
					sum[i][j] += m[i][j]
				}
			}
			n++
		}
	}
	for i := range 3 {
		for j := range 3 {
			sum[i][j] /= float64(n)
		}
	}
	return sum
})
