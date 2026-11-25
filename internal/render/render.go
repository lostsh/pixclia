// Package render implements the edit pipeline. Pixels are processed as
// float32 RGB: white balance, exposure and regional tone work in linear
// light; tone curves and colour adjustments work in sRGB gamma space,
// which is closer to perception.
package render

import (
	"image"
	"math"

	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/lut"
	"github.com/lostsh/pixclia/internal/raster"
)

// pipeline holds every parameter converted into the form the per-pixel
// code needs, so the hot loops never touch the parameter map.
type pipeline struct {
	w, h int

	nrColor, nrLuma float32

	wbR, wbG, wbB float32
	exposure      func(float32) float32
	exposureEV    float32

	highlights, shadows, clarity, texture, dehaze float32

	tone   lut1D // whites, blacks, contrast (gamma space); nil = identity
	sat    float32
	vib    float32
	hsl    *hslAdjust
	bw     bool
	grade  *grading
	curves *curveSet

	lut       *lut.LUT // .cube or HaldCLUT, applied after curves
	lutInterp lut.Interp
	lutAmount float32

	sharpAmount, sharpRadius, sharpMasking float32

	vig   *vignette
	grain *grain
}

func newPipeline(p *Params, w, h int) (*pipeline, error) {
	f := func(name string) float32 { return float32(p.Get(name)) }
	pc := func(name string) float32 { return f(name) / 100 } // percent -> -1..1
	pl := &pipeline{
		w: w, h: h,
		nrColor: pc("nrColor"), nrLuma: pc("nrLuma"),
		exposure:   exposureCurve(f("exposure")),
		exposureEV: f("exposure"),
		highlights: pc("highlights"), shadows: pc("shadows"),
		clarity: pc("clarity"), texture: pc("texture"), dehaze: pc("dehaze"),
		sat: pc("saturation"), vib: pc("vibrance"),
		bw:          f("bw") >= 0.5,
		grade:       newGrading(p),
		sharpAmount: pc("sharpAmount"), sharpRadius: f("sharpRadius"), sharpMasking: pc("sharpMasking"),
	}
	pl.wbR, pl.wbG, pl.wbB = whiteBalance(pc("temp"), pc("tint"))

	wh, bl, ct := float64(pc("whites")), float64(pc("blacks")), float64(pc("contrast"))
	if wh != 0 || bl != 0 || ct != 0 {
		wbFn, ctFn := whitesBlacks(wh, bl), contrastCurve(ct)
		pl.tone = makeLUT(func(x float64) float64 { return ctFn(wbFn(x)) })
	}

	var hsl hslAdjust
	used := false
	for i, b := range HSLBands {
		hsl.hue[i] = pc("hsl_" + b.Name + "_hue")
		hsl.sat[i] = pc("hsl_" + b.Name + "_sat")
		hsl.lum[i] = pc("hsl_" + b.Name + "_lum")
		used = used || hsl.hue[i] != 0 || hsl.sat[i] != 0 || hsl.lum[i] != 0
	}
	if used {
		pl.hsl = &hsl
	}

	var err error
	if pl.curves, err = newCurveSet(p.Curves); err != nil {
		return nil, err
	}
	if p.LUT != nil && pc("lutAmount") > 0 {
		pl.lut, pl.lutInterp, pl.lutAmount = p.LUT, p.LutInterp, pc("lutAmount")
	}
	if a := pc("vigAmount"); a != 0 {
		pl.vig = newVignette(w, h, a, pc("vigMidpoint"), pc("vigFeather"), pc("vigRoundness"))
	}
	if a := pc("grainAmount"); a != 0 {
		pl.grain = newGrain(w, h, a, pc("grainSize"), pc("grainRoughness"))
	}
	return pl, nil
}

// Render applies the edits to img (linear light; it may be modified in
// place) and returns the 8-bit sRGB result.
func Render(img *raster.Image, p *Params) (*image.RGBA, error) {
	f, err := Prepare(img, p)
	if err != nil {
		return nil, err
	}
	out := image.NewRGBA(image.Rect(0, 0, f.W, f.H))
	raster.ParallelRows(f.H, func(y0, y1 int) {
		buf := make([]float32, 3*f.W)
		for y := y0; y < y1; y++ {
			f.row(y, buf)
			d := out.Pix[y*out.Stride : y*out.Stride+4*f.W]
			for x := 0; x < f.W; x++ {
				o := d[4*x : 4*x+4 : 4*x+4]
				o[0], o[1], o[2], o[3] = quantise(buf[3*x]), quantise(buf[3*x+1]), quantise(buf[3*x+2]), 255
			}
		}
	})
	return out, nil
}

// Render16 is Render with 16-bit output (for PNG), so LUT results can be
// checked without 8-bit rounding.
func Render16(img *raster.Image, p *Params) (*image.RGBA64, error) {
	f, err := Prepare(img, p)
	if err != nil {
		return nil, err
	}
	out := image.NewRGBA64(image.Rect(0, 0, f.W, f.H))
	q := func(v float32) (uint8, uint8) {
		u := uint16(clamp01(v)*65535 + 0.5)
		return uint8(u >> 8), uint8(u)
	}
	raster.ParallelRows(f.H, func(y0, y1 int) {
		buf := make([]float32, 3*f.W)
		for y := y0; y < y1; y++ {
			f.row(y, buf)
			for x := 0; x < f.W; x++ {
				i := out.PixOffset(x, y)
				out.Pix[i], out.Pix[i+1] = q(buf[3*x])
				out.Pix[i+2], out.Pix[i+3] = q(buf[3*x+1])
				out.Pix[i+4], out.Pix[i+5] = q(buf[3*x+2])
				out.Pix[i+6], out.Pix[i+7] = 0xff, 0xff
			}
		}
	})
	return out, nil
}

// Frame is an image with every edit that needs the whole image (noise
// reduction, regional maps, sharpening) already applied. The remaining
// per-pixel work runs when rows are requested, so an encoder can pull
// final rows straight from the float image: no full-size 8-bit copy and no
// extra pass over memory. Rows may be requested concurrently, but each
// at most once (they may be computed in place).
type Frame struct {
	W, H int
	img  *raster.Image
	pl   *pipeline

	region  *regionMap
	texBase *raster.Plane
	air     float32
	expose  bool // white balance and exposure still to apply
	tone    bool // toneAndColour still to apply
}

// Prepare runs the stages of the pipeline that need the whole image and
// returns the rest as a Frame. img may be modified and must not be used
// afterwards.
//
// Stage order is unchanged from the original multi-pass pipeline, so the
// output is bit-identical; only where each per-pixel stage runs changes:
// a stage that is followed by no whole-image stage is deferred to Frame.row.
func Prepare(img *raster.Image, p *Params) (*Frame, error) {
	pl, err := newPipeline(p, img.W, img.H)
	if err != nil {
		return nil, err
	}
	f := &Frame{W: img.W, H: img.H, img: img, pl: pl, air: 1, tone: true,
		expose: pl.wbR != 1 || pl.wbG != 1 || pl.wbB != 1 || pl.exposureEV != 0}
	if pl.nrColor > 0 || pl.nrLuma > 0 {
		denoise(img, pl.nrColor, pl.nrLuma)
	}
	if pl.highlights != 0 || pl.shadows != 0 || pl.clarity != 0 || pl.dehaze != 0 || pl.texture != 0 {
		// The regional maps are measured after exposure.
		f.applyRows(true, false)
		f.expose = false
		if pl.highlights != 0 || pl.shadows != 0 || pl.clarity != 0 || pl.dehaze != 0 {
			f.region = buildRegionMap(img)
			if pl.dehaze != 0 {
				f.air = fastExp2(f.region.percentileLogL(0.99))
			}
		}
		if pl.texture != 0 {
			f.texBase = gaussianBlur(logLumaPlane(img), max(1.5, float32(max(img.W, img.H))/700))
		}
	}
	if pl.sharpAmount > 0 {
		f.applyRows(f.expose, true)
		f.expose, f.tone = false, false
		f.region, f.texBase = nil, nil
		sharpen(img, pl.sharpAmount, pl.sharpRadius, pl.sharpMasking)
	}
	return f, nil
}

// applyRows runs the exposure and/or tone stages over the whole image in
// place.
func (f *Frame) applyRows(expose, tone bool) {
	if !expose && !tone {
		return
	}
	img := f.img
	raster.ParallelRows(img.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			row := img.Pix[3*y*img.W : 3*(y+1)*img.W]
			if expose {
				f.pl.exposeRow(row, row)
			}
			if tone {
				f.pl.toneRow(row, row, y, f.region, f.texBase, f.air)
			}
		}
	})
}

// row computes the final, sRGB-encoded (unclamped) values of row y into
// dst (3·W values).
func (f *Frame) row(y int, dst []float32) {
	pl := f.pl
	src := f.img.Pix[3*y*f.W : 3*(y+1)*f.W]
	dst = dst[:len(src)]
	switch {
	case f.expose:
		pl.exposeRow(src, dst)
	default:
		copy(dst, src)
	}
	if f.tone {
		pl.toneRow(dst, dst, y, f.region, f.texBase, f.air)
	}
	pl.finishRow(dst, y)
}

// RGB8 writes rows [y0, y1) as interleaved 8-bit sRGB into dst (3·W bytes
// per row): the jpegx.RowSource contract. Safe for concurrent use on
// disjoint row ranges; each row must be requested once.
func (f *Frame) RGB8(y0, y1 int, dst []byte) {
	buf := make([]float32, 3*f.W)
	for y := y0; y < y1; y++ {
		f.row(y, buf)
		d := dst[(y-y0)*3*f.W : (y-y0+1)*3*f.W]
		for i, v := range buf {
			d[i] = quantise(v)
		}
	}
}

// exposeRow applies white balance and exposure from src to dst (which may
// be the same slice).
func (pl *pipeline) exposeRow(src, dst []float32) {
	dst = dst[:len(src)]
	for i := 0; i+2 < len(src); i += 3 {
		r, g, b := pl.expose(src[i]*pl.wbR, src[i+1]*pl.wbG, src[i+2]*pl.wbB)
		dst[i], dst[i+1], dst[i+2] = r, g, b
	}
}

// expose applies exposure as a 60/40 mix of two renderings of the same
// curve: per channel (bright colours drift toward white, like film) and
// on luminance with the colour ratios kept (saturation preserved; a
// channel that would exceed 1.0 is desaturated toward the mapped
// luminance just enough to fit). This mix matched the reference tool's
// highlight colours best. Darkening is a plain gain, so both agree.
func (pl *pipeline) expose(r, g, b float32) (float32, float32, float32) {
	pr, pg, pb := pl.exposure(r), pl.exposure(g), pl.exposure(b)
	y := colour.Luma(r, g, b)
	if y <= 0 || pl.exposureEV <= 0 {
		return pr, pg, pb
	}
	yo := pl.exposure(y)
	k := yo / y
	lr, lg, lb := r*k, g*k, b*k
	if m := max(lr, lg, lb); m > 1 && yo < 1 {
		s := (1 - yo) / (m - yo)
		lr, lg, lb = yo+(lr-yo)*s, yo+(lg-yo)*s, yo+(lb-yo)*s
	}
	const mix = 0.4
	return lerp(pr, lr, mix), lerp(pg, lg, mix), lerp(pb, lb, mix)
}

func logLumaPlane(img *raster.Image) *raster.Plane {
	p := raster.NewPlane(img.W, img.H)
	raster.ParallelRows(img.H, func(y0, y1 int) {
		for i := y0 * img.W; i < y1*img.W; i++ {
			p.Pix[i] = fastLog2(colour.Luma(img.Pix[3*i], img.Pix[3*i+1], img.Pix[3*i+2]) + 1e-4)
		}
	})
	return p
}

// localGain returns the exposure change in stops from the regional
// adjustments (highlights, shadows, clarity, texture) and the dark-channel
// estimate for dehaze.
func (pl *pipeline) localGain(region *regionMap, texBase *raster.Plane, x, y int, l float32) (ev, dark float32) {
	if region != nil {
		logR, v, d := region.sample(x, y, l) // v: perceived brightness of the region
		dark = d
		// Region weights: shadows fade out toward white, highlights grow
		// with the square root of brightness (so midtones move a little).
		if pl.shadows != 0 {
			ev += pl.shadows * 1.45 * (1 - smoothstep(0, 1, v))
		}
		if pl.highlights != 0 {
			ev += pl.highlights * 0.86 * float32(math.Sqrt(float64(v)))
		}
		if pl.clarity != 0 {
			detail := min(max(l-logR, -2), 2)
			ev += pl.clarity * 0.5 * detail * smoothstep(0, 0.25, v) * (1 - smoothstep(0.75, 1, v))
		}
	}
	if texBase != nil {
		detail := min(max(l-texBase.Pix[y*pl.w+x], -1), 1)
		ev += pl.texture * 0.6 * detail
	}
	return ev, dark
}

// toneRow runs the per-pixel part of the pipeline on row y, converting
// from linear light to gamma-encoded values (src and dst may be the same
// slice).
func (pl *pipeline) toneRow(src, dst []float32, y int, region *regionMap, texBase *raster.Plane, air float32) {
	local := region != nil || texBase != nil
	src = src[:3*pl.w]
	dst = dst[:3*pl.w]
	for x := 0; x < pl.w; x++ {
		r, g, b := src[3*x], src[3*x+1], src[3*x+2]

		if local {
			l := fastLog2(colour.Luma(r, g, b) + 1e-4)
			ev, dark := pl.localGain(region, texBase, x, y, l)
			if ev != 0 {
				k := fastExp2(ev)
				r, g, b = r*k, g*k, b*k
			}
			if pl.dehaze != 0 {
				r, g, b = dehaze(r, g, b, dark, air, pl.dehaze)
			}
		}

		if pl.sat != 0 || pl.vib != 0 {
			r, g, b = saturate(r, g, b, pl.sat, pl.vib)
		}
		r, g, b = colour.ToGamma(r), colour.ToGamma(g), colour.ToGamma(b)
		if pl.tone != nil {
			r, g, b = pl.tone.at(r), pl.tone.at(g), pl.tone.at(b)
		}
		if pl.hsl != nil {
			r, g, b = pl.hsl.apply(r, g, b)
		}
		if pl.bw {
			v := colour.ToGamma(colour.Luma(colour.ToLinear(r), colour.ToLinear(g), colour.ToLinear(b)))
			r, g, b = v, v, v
		}
		if pl.grade != nil {
			r, g, b = pl.grade.apply(r, g, b)
		}
		if pl.curves != nil {
			r, g, b = pl.curves[0].at(r), pl.curves[1].at(g), pl.curves[2].at(b)
		}
		if pl.lut != nil {
			r, g, b = pl.applyLUT(r, g, b)
		}
		dst[3*x], dst[3*x+1], dst[3*x+2] = r, g, b
	}
}

// applyLUT maps display-referred sRGB values through the .cube/HaldCLUT
// and blends with the input by lutAmount.
func (pl *pipeline) applyLUT(r, g, b float32) (float32, float32, float32) {
	lr, lg, lb := pl.lut.Apply(r, g, b, pl.lutInterp)
	if a := pl.lutAmount; a < 1 {
		return lerp(r, lr, a), lerp(g, lg, a), lerp(b, lb, a)
	}
	return lr, lg, lb
}

// dehaze inverts the haze model I = J·t + A·(1-t) with a transmission t
// estimated from the regional dark channel (positive amount), or adds
// haze toward the airlight A (negative amount). Linear light.
func dehaze(r, g, b, dark, air, amount float32) (float32, float32, float32) {
	if amount < 0 {
		k := -amount * 0.6
		return lerp(r, air, k), lerp(g, air, k), lerp(b, air, k)
	}
	t := max(1-amount*0.9*dark/air, 0.25)
	h := air * (1 - t)
	return max(r-h, 0) / t, max(g-h, 0) / t, max(b-h, 0) / t
}

// finishRow applies vignette and grain to row y in place.
func (pl *pipeline) finishRow(row []float32, y int) {
	if pl.vig == nil && pl.grain == nil {
		return
	}
	row = row[:3*pl.w]
	for x := 0; x < pl.w; x++ {
		r, g, b := row[3*x], row[3*x+1], row[3*x+2]
		if pl.vig != nil {
			if w := pl.vig.weight(x, y); w > 0 {
				r, g, b = pl.vig.apply(r, g, b, w)
			}
		}
		if pl.grain != nil {
			n := pl.grain.at(x, y) * pl.grain.amount
			l := clamp01(colour.Luma(r, g, b))
			n *= 4 * (l*(1-l)*0.8 + 0.05) // strongest in midtones
			r, g, b = r+n, g+n, b+n
		}
		row[3*x], row[3*x+1], row[3*x+2] = r, g, b
	}
}

func quantise(v float32) uint8 {
	return uint8(clamp01(v)*255 + 0.5)
}
