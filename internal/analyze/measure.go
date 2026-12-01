// Package analyze measures pictures so an agent can decide edits without
// looking at them, and solves per-photo corrections toward look targets
// (rawroom auto).
//
// Every measurement is made on 8-bit sRGB-encoded pixels — the values a
// viewer sees — so that a target such as "median luma 0.45" means the
// same thing on an original and on a rendered result. The look targets in
// auto.go were tuned against exactly these definitions.
package analyze

import (
	"image"
	"math"
	"sort"

	"github.com/lostsh/rawroom/internal/colour"
	"github.com/lostsh/rawroom/internal/raster"
)

// Frame holds whole-picture statistics used as solver targets.
type Frame struct {
	P01  float64 `json:"p01"`  // 1st percentile of encoded luma (black point)
	P50  float64 `json:"p50"`  // median encoded luma (overall key)
	P99  float64 `json:"p99"`  // 99th percentile (white point)
	Clip float64 `json:"clip"` // share of pixels with a channel >= 250/255
	// A and B are the CIE Lab a*, b* of the least saturated quarter of the
	// midtones (encoded luma 0.15..0.9): the colour of what should be
	// neutral. b* > 0 is warm (yellow), a* > 0 is magenta.
	A float64 `json:"a"`
	B float64 `json:"b"`
	// Spread is p95 - p05, a simple global contrast measure.
	Spread float64 `json:"spread"`
}

// Skin holds statistics of the skin pixels inside a face box.
type Skin struct {
	L    float64 `json:"L"`    // mean encoded luma
	Hue  float64 `json:"hue"`  // circular mean HSV hue, degrees
	Sat  float64 `json:"sat"`  // mean HSV saturation
	Clip float64 `json:"clip"` // share of clipped skin pixels
	N    int     `json:"n"`    // pixels used
}

// ToRGBA quantises a linear-light image to 8-bit sRGB (round to nearest),
// the same way the renderer's output is quantised.
func ToRGBA(img *raster.Image) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, img.W, img.H))
	raster.ParallelRows(img.H, func(y0, y1 int) {
		for i := y0 * img.W; i < y1*img.W; i++ {
			o := 4 * i
			for c := 0; c < 3; c++ {
				v := colour.ToGamma(img.Pix[3*i+c])
				out.Pix[o+c] = uint8(min(max(v, 0), 1)*255 + 0.5)
			}
			out.Pix[o+3] = 255
		}
	})
	return out
}

func luma8(r, g, b uint8) float64 {
	return (0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b)) / 255
}

func hsv8(r, g, b uint8) (h, s float64) {
	h32, s32, _ := colour.RGBToHSV(float32(r)/255, float32(g)/255, float32(b)/255)
	return float64(h32), float64(s32)
}

// lab8 converts an 8-bit sRGB pixel to Lab.
func lab8(r, g, b uint8) (l, a, bb float64) {
	d := &colour.Decode8
	return colour.LinearToLab(float64(d[r]), float64(d[g]), float64(d[b]))
}

// MeasureFrame computes Frame on an 8-bit image.
func MeasureFrame(img *image.RGBA) Frame {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	n := w * h
	var hist [1024]int
	clip := 0
	for i := 0; i < n; i++ {
		p := img.Pix[4*i : 4*i+3]
		r, g, b := p[0], p[1], p[2]
		l := luma8(r, g, b)
		hist[min(int(l*1023+0.5), 1023)]++
		if max(r, g, b) >= 250 {
			clip++
		}
	}
	pct := func(p float64) float64 {
		k := int(float64(n) * p)
		acc := 0
		for i, c := range hist {
			acc += c
			if acc > k {
				return float64(i) / 1023
			}
		}
		return 1
	}
	f := Frame{P01: pct(0.01), P50: pct(0.5), P99: pct(0.99), Clip: float64(clip) / float64(max(n, 1))}
	f.Spread = pct(0.95) - pct(0.05)
	f.A, f.B = MeasureNeutral(img, NeutralIndex(img))
	return f
}

// NeutralIndex returns the pixel indices of the image's neutrals: the
// least saturated quarter of the midtones (every other pixel, luma
// 0.15..0.9). The colour cast is measured on them.
//
// The auto solver selects them once, on the original picture, and then
// measures the same pixels in every candidate render. Selecting them
// again on each render would let the set follow the correction (warming
// a picture makes other pixels the least saturated) and drive the white
// balance too far.
func NeutralIndex(img *image.RGBA) []int {
	n := img.Rect.Dx() * img.Rect.Dy()
	type cand struct {
		s float64
		i int
	}
	cands := make([]cand, 0, n/4)
	for i := 0; i < n; i += 2 {
		p := img.Pix[4*i : 4*i+3]
		r, g, b := p[0], p[1], p[2]
		if l := luma8(r, g, b); l > 0.15 && l < 0.9 {
			mx, mn := max(r, g, b), min(r, g, b)
			s := 0.0
			if mx > 0 {
				s = float64(mx-mn) / float64(mx)
			}
			cands = append(cands, cand{s, i})
		}
	}
	// The least saturated quarter, selected with a counting pass over
	// quantised saturation instead of a sort. Ties keep pixel order, like
	// a stable sort.
	const nb = 1024
	var cnt [nb]int
	bucket := func(s float64) int { return min(int(s*(nb-1)+0.5), nb-1) }
	for _, c := range cands {
		cnt[bucket(c.s)]++
	}
	m := max(1, len(cands)/4)
	thr, below := 0, 0
	for thr < nb-1 && below+cnt[thr] < m {
		below += cnt[thr]
		thr++
	}
	takeAtThr := m - below
	idx := make([]int, 0, m)
	for _, c := range cands {
		bk := bucket(c.s)
		if bk > thr || (bk == thr && takeAtThr <= 0) {
			continue
		}
		if bk == thr {
			takeAtThr--
		}
		idx = append(idx, c.i)
	}
	return idx
}

// MeasureNeutral returns the mean Lab a* and b* of the pixels idx.
func MeasureNeutral(img *image.RGBA, idx []int) (a, b float64) {
	if len(idx) == 0 {
		return 0, 0
	}
	var sa, sb float64
	for _, i := range idx {
		p := img.Pix[4*i:]
		_, pa, pb := lab8(p[0], p[1], p[2])
		sa += pa
		sb += pb
	}
	return sa / float64(len(idx)), sb / float64(len(idx))
}

// SkinIndex returns the pixel indices (into a w×h image) of the skin in
// box (fractions x0, y0, x1, y1): warm pixels (r >= g >= 0.8·b) without
// the darkest 35 % (eyes, brows, the shadow side of the face).
func SkinIndex(img *image.RGBA, box [4]float64) []int {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	type px struct {
		i int
		l float64
	}
	var c []px
	y0, y1 := int(box[1]*float64(h)), int(math.Ceil(box[3]*float64(h)))
	x0, x1 := int(box[0]*float64(w)), int(math.Ceil(box[2]*float64(w)))
	for y := max(y0, 0); y < min(y1, h); y++ {
		for x := max(x0, 0); x < min(x1, w); x++ {
			i := y*w + x
			p := img.Pix[4*i:]
			r, g, b := float64(p[0]), float64(p[1]), float64(p[2])
			if r >= g && g >= b*0.8 {
				c = append(c, px{i, luma8(p[0], p[1], p[2])})
			}
		}
	}
	sort.SliceStable(c, func(a, b int) bool { return c[a].l < c[b].l })
	c = c[len(c)*35/100:]
	out := make([]int, len(c))
	for k, v := range c {
		out[k] = v.i
	}
	return out
}

// MeasureSkin computes Skin over the given pixel indices.
func MeasureSkin(img *image.RGBA, idx []int) Skin {
	var l, hx, hy, s float64
	clip := 0
	for _, i := range idx {
		p := img.Pix[4*i:]
		r, g, b := p[0], p[1], p[2]
		h, sv := hsv8(r, g, b)
		l += luma8(r, g, b)
		s += sv
		hx += math.Cos(h * math.Pi / 180)
		hy += math.Sin(h * math.Pi / 180)
		if max(r, g, b) >= 250 {
			clip++
		}
	}
	n := float64(max(len(idx), 1))
	return Skin{L: l / n, Hue: math.Mod(math.Atan2(hy, hx)*180/math.Pi+360, 360), Sat: s / n,
		Clip: float64(clip) / n, N: len(idx)}
}

// HueDiff returns the signed difference h - t in degrees, wrapped to
// -180..180. Skin hue sits near the 0/360 wrap, so a plain subtraction
// would turn "slightly too red" into "340° off".
func HueDiff(h, t float64) float64 {
	return math.Mod(h-t+540, 360) - 180
}
