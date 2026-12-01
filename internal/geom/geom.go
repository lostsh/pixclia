// Package geom implements the geometric operations of the edit pipeline:
// crop (pixels, fractions or an aspect ratio), lossless rotation by
// multiples of 90°, flips, straightening by an arbitrary angle (bicubic,
// with an automatic crop that removes the empty corners) and resizing
// (separable Lanczos-3, bilinear, or area average). Everything works on
// linear-light float32 raster.Image values and is parallel over rows.
//
// Operations run in a fixed order, which is also the order a photographer
// thinks in: rotate/flip (fix the frame), straighten (level the horizon),
// crop (compose on the levelled frame), resize (fit the delivery size).
// Spec.Apply runs them all.
//
// Resizing happens in linear light, so averaging pixels is physically
// right: a downscaled fine black-and-white pattern stays mid-grey instead
// of getting darker, as it would if sRGB-encoded values were averaged.
package geom

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/lostsh/rawroom/internal/raster"
)

// Spec is the geometry part of a recipe. The zero value changes nothing.
type Spec struct {
	// Rotate is a clockwise rotation in degrees: 0, 90, 180 or 270
	// (-90 is accepted as 270).
	Rotate int `json:"rotate,omitempty"`
	// Flip mirrors the image after the rotation: "h" (left-right), "v"
	// (top-bottom) or "hv" (both).
	Flip string `json:"flip,omitempty"`
	// Angle straightens by this many degrees (positive turns the content
	// clockwise), -45..45, with bicubic sampling. The result is cropped to
	// the largest rectangle of the original aspect ratio that has no empty
	// corners.
	Angle float64 `json:"angle,omitempty"`
	// Crop selects part of the (rotated, straightened) image.
	Crop *Crop `json:"crop,omitempty"`
	// Resize scales the cropped image.
	Resize *Resize `json:"resize,omitempty"`
}

// IsZero reports whether the spec changes nothing.
func (s *Spec) IsZero() bool {
	return s == nil || (s.Rotate == 0 && s.Flip == "" && s.Angle == 0 && s.Crop == nil && s.Resize == nil)
}

// Validate checks every field without touching an image.
func (s *Spec) Validate() error {
	if s == nil {
		return nil
	}
	switch ((s.Rotate % 360) + 360) % 360 {
	case 0, 90, 180, 270:
	default:
		return fmt.Errorf("rotate %d: want 0, 90, 180 or 270", s.Rotate)
	}
	switch s.Flip {
	case "", "h", "v", "hv", "vh":
	default:
		return fmt.Errorf("flip %q: want h, v or hv", s.Flip)
	}
	if math.IsNaN(s.Angle) || s.Angle < -45 || s.Angle > 45 {
		return fmt.Errorf("angle %g: want -45..45 degrees", s.Angle)
	}
	if s.Crop != nil {
		if err := s.Crop.Validate(); err != nil {
			return err
		}
	}
	if s.Resize != nil {
		if err := s.Resize.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Apply runs rotate, flip, straighten, crop and resize, in that order.
// img may be returned unchanged or reused; callers must not keep using it.
func (s *Spec) Apply(img *raster.Image) (*raster.Image, error) {
	if s.IsZero() {
		return img, nil
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	img = Rotate(img, s.Rotate)
	if s.Flip != "" {
		img = Flip(img, strings.Contains(s.Flip, "h"), strings.Contains(s.Flip, "v"))
	}
	if s.Angle != 0 {
		img = Straighten(img, s.Angle)
	}
	if s.Crop != nil {
		r, err := s.Crop.Resolve(img.W, img.H)
		if err != nil {
			return nil, err
		}
		img = CropRect(img, r)
	}
	if s.Resize != nil {
		w, h, cover, err := s.Resize.Size(img.W, img.H)
		if err != nil {
			return nil, err
		}
		if cover {
			// Scale to cover, then crop the centre to exactly w×h.
			sw, sh := coverSize(img.W, img.H, w, h)
			img = ResizeWith(img, sw, sh, s.Resize.Filter)
			img = CropRect(img, Rect{X: (sw - w) / 2, Y: (sh - h) / 2, W: w, H: h})
		} else {
			img = ResizeWith(img, w, h, s.Resize.Filter)
		}
	}
	return img, nil
}

// LoadHint returns the smallest long edge, in source pixels, that the
// spec needs to produce its output at full quality, or 0 when the whole
// image is needed (no downscale, or a pixel crop whose scale is unknown
// before decoding). srcW and srcH are the stored size of the file (0 if
// unknown); orientation is ignored, so the hint is conservative. Decoders
// use it to decode smaller (JPEG DCT scaling, raw half-size demosaic).
func (s *Spec) LoadHint(srcW, srcH int) int {
	if s == nil || s.Resize == nil {
		return 0
	}
	r := s.Resize
	frac := 1.0 // share of the long edge kept by crop and straighten
	if s.Crop != nil {
		if s.Crop.Px != nil {
			return 0
		}
		if s.Crop.Rect != nil {
			c := s.Crop.Rect
			frac = min(c[2]-c[0], c[3]-c[1])
		}
		if s.Crop.Aspect != "" {
			frac *= 0.5 // worst case: a square from 2:1
		}
	}
	if s.Angle != 0 {
		a := math.Abs(s.Angle) * math.Pi / 180
		frac /= math.Cos(a) + math.Sin(a)*2 // aspect up to 2:1
	}
	need := 0.0
	switch {
	case r.Long > 0:
		need = float64(r.Long)
	case r.Width > 0 || r.Height > 0:
		need = float64(max(r.Width, r.Height))
		if srcW > 0 && srcH > 0 {
			need *= float64(max(srcW, srcH)) / float64(min(srcW, srcH))
		} else {
			return 0
		}
		if r.Fit == "cover" {
			need *= 2
		}
	case r.Scale > 0 && r.Scale < 1 && srcW > 0:
		need = r.Scale * float64(max(srcW, srcH))
	default:
		return 0
	}
	if frac <= 0 {
		return 0
	}
	return int(math.Ceil(need / frac))
}

// Rect is a pixel rectangle.
type Rect struct{ X, Y, W, H int }

// Crop describes a crop. Exactly one of Rect or Px may be set; Aspect may
// be combined with either (the largest centred rectangle of that ratio
// inside the selection), or used alone (inside the whole image).
type Crop struct {
	// Rect is [left, top, right, bottom] as fractions of the width and
	// height (0..1).
	Rect *[4]float64 `json:"rect,omitempty"`
	// Px is [x, y, width, height] in pixels of the rotated image.
	Px *[4]int `json:"px,omitempty"`
	// Aspect is "W:H" such as "3:2", "16:9", "1:1", or "4:5"; also a
	// decimal ratio like "1.5".
	Aspect string `json:"aspect,omitempty"`
}

// Validate checks the crop.
func (c *Crop) Validate() error {
	if c.Rect != nil && c.Px != nil {
		return fmt.Errorf("crop: rect and px cannot be used together")
	}
	if c.Rect == nil && c.Px == nil && c.Aspect == "" {
		return fmt.Errorf("crop: needs rect, px or aspect")
	}
	if r := c.Rect; r != nil {
		for _, v := range r {
			if math.IsNaN(v) || v < 0 || v > 1 {
				return fmt.Errorf("crop.rect %v: values must be fractions 0..1 [left, top, right, bottom]", *r)
			}
		}
		if r[2] <= r[0] || r[3] <= r[1] {
			return fmt.Errorf("crop.rect %v: right must exceed left and bottom must exceed top", *r)
		}
	}
	if p := c.Px; p != nil && (p[0] < 0 || p[1] < 0 || p[2] < 1 || p[3] < 1) {
		return fmt.Errorf("crop.px %v: want [x, y, width, height] with positive size", *p)
	}
	if c.Aspect != "" {
		if _, err := ParseAspect(c.Aspect); err != nil {
			return err
		}
	}
	return nil
}

// Resolve resolves the crop to pixels for a w×h image.
func (c *Crop) Resolve(w, h int) (Rect, error) {
	if err := c.Validate(); err != nil {
		return Rect{}, err
	}
	r := Rect{0, 0, w, h}
	switch {
	case c.Rect != nil:
		f := c.Rect
		x0, y0 := int(math.Round(f[0]*float64(w))), int(math.Round(f[1]*float64(h)))
		x1, y1 := int(math.Round(f[2]*float64(w))), int(math.Round(f[3]*float64(h)))
		r = Rect{x0, y0, max(x1-x0, 1), max(y1-y0, 1)}
	case c.Px != nil:
		p := c.Px
		if p[0]+p[2] > w || p[1]+p[3] > h {
			return Rect{}, fmt.Errorf("crop.px %v outside the %dx%d image", *p, w, h)
		}
		r = Rect{p[0], p[1], p[2], p[3]}
	}
	if c.Aspect != "" {
		a, _ := ParseAspect(c.Aspect)
		nw, nh := r.W, int(math.Round(float64(r.W)/a))
		if nh > r.H {
			nw, nh = int(math.Round(float64(r.H)*a)), r.H
		}
		nw, nh = max(nw, 1), max(nh, 1)
		r = Rect{r.X + (r.W-nw)/2, r.Y + (r.H-nh)/2, nw, nh}
	}
	r.W = min(r.W, w-r.X)
	r.H = min(r.H, h-r.Y)
	return r, nil
}

// ParseAspect parses "3:2", "16x9" or "1.5" into width/height.
func ParseAspect(s string) (float64, error) {
	t := strings.TrimSpace(s)
	a, b, ok := strings.Cut(strings.ReplaceAll(t, "x", ":"), ":")
	var v float64
	if ok {
		x, err1 := strconv.ParseFloat(a, 64)
		y, err2 := strconv.ParseFloat(b, 64)
		if err1 != nil || err2 != nil || x <= 0 || y <= 0 {
			return 0, fmt.Errorf("aspect %q: want W:H such as 3:2", s)
		}
		v = x / y
	} else {
		x, err := strconv.ParseFloat(t, 64)
		if err != nil || x <= 0 {
			return 0, fmt.Errorf("aspect %q: want W:H such as 3:2", s)
		}
		v = x
	}
	if v < 0.01 || v > 100 {
		return 0, fmt.Errorf("aspect %q: ratio out of range", s)
	}
	return v, nil
}

// CropRect copies the pixels of r (clamped to the image).
func CropRect(img *raster.Image, r Rect) *raster.Image {
	r.X, r.Y = min(max(r.X, 0), img.W-1), min(max(r.Y, 0), img.H-1)
	r.W, r.H = min(max(r.W, 1), img.W-r.X), min(max(r.H, 1), img.H-r.Y)
	if r.X == 0 && r.Y == 0 && r.W == img.W && r.H == img.H {
		return img
	}
	out := raster.NewImage(r.W, r.H)
	raster.ParallelRows(r.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			src := img.Pix[3*((r.Y+y)*img.W+r.X):]
			copy(out.Pix[3*y*r.W:3*(y+1)*r.W], src[:3*r.W])
		}
	})
	return out
}

// Rotate turns the image clockwise by deg (a multiple of 90). Other
// values return img unchanged; validate first.
func Rotate(img *raster.Image, deg int) *raster.Image {
	deg = ((deg % 360) + 360) % 360
	if deg == 0 || deg%90 != 0 {
		return img
	}
	w, h := img.W, img.H
	ow, oh := w, h
	if deg != 180 {
		ow, oh = h, w
	}
	out := raster.NewImage(ow, oh)
	// Walk the output in rows (sequential writes) and gather the source.
	raster.ParallelRows(oh, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			d := out.Pix[3*y*ow : 3*(y+1)*ow]
			for x := 0; x < ow; x++ {
				var sx, sy int
				switch deg {
				case 90: // output (x, y) shows source (y, h-1-x)
					sx, sy = y, h-1-x
				case 180:
					sx, sy = w-1-x, h-1-y
				case 270:
					sx, sy = w-1-y, x
				}
				s := 3 * (sy*w + sx)
				d[3*x], d[3*x+1], d[3*x+2] = img.Pix[s], img.Pix[s+1], img.Pix[s+2]
			}
		}
	})
	return out
}

// Flip mirrors the image horizontally and/or vertically, in place.
func Flip(img *raster.Image, horizontal, vertical bool) *raster.Image {
	w, h := img.W, img.H
	if horizontal {
		raster.ParallelRows(h, func(y0, y1 int) {
			for y := y0; y < y1; y++ {
				row := img.Pix[3*y*w : 3*(y+1)*w]
				for a, b := 0, w-1; a < b; a, b = a+1, b-1 {
					row[3*a], row[3*b] = row[3*b], row[3*a]
					row[3*a+1], row[3*b+1] = row[3*b+1], row[3*a+1]
					row[3*a+2], row[3*b+2] = row[3*b+2], row[3*a+2]
				}
			}
		})
	}
	if vertical {
		raster.ParallelRows(h/2, func(y0, y1 int) {
			tmp := make([]float32, 3*w)
			for y := y0; y < y1; y++ {
				a := img.Pix[3*y*w : 3*(y+1)*w]
				b := img.Pix[3*(h-1-y)*w : 3*(h-y)*w]
				copy(tmp, a)
				copy(a, b)
				copy(b, tmp)
			}
		})
	}
	return img
}
