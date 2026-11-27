package geom

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/lostsh/pixclia/internal/raster"
)

// Resize describes the output size. Set one of Long, Short, Width,
// Height (or Width and Height together), or Scale.
type Resize struct {
	Long   int     `json:"long,omitempty"`   // long edge in pixels
	Short  int     `json:"short,omitempty"`  // short edge in pixels
	Width  int     `json:"width,omitempty"`  // with Height: a box (see Fit)
	Height int     `json:"height,omitempty"` //
	Scale  float64 `json:"scale,omitempty"`  // factor, e.g. 0.5
	// Fit applies when both Width and Height are set: "inside" (default,
	// keep the aspect ratio, fit in the box), "cover" (fill the box, crop
	// the overflow from the centre) or "exact" (stretch).
	Fit string `json:"fit,omitempty"`
	// Filter: "lanczos" (default, Lanczos-3: sharpest without visible
	// ringing), "bilinear" (fast), "box" (area average: fastest for large
	// reductions, no ringing at all) or "auto" (same as lanczos).
	Filter string `json:"filter,omitempty"`
	// Upscale allows the output to be larger than the input. Off by
	// default: an agent asking for "long 2048" on a small picture gets
	// the picture unchanged rather than an invented enlargement.
	Upscale bool `json:"upscale,omitempty"`
}

// UnmarshalJSON also accepts a bare number as the long edge, so
// `"resize": 2048` means `"resize": {"long": 2048}`, the form agents
// write most often.
func (r *Resize) UnmarshalJSON(b []byte) error {
	var n int
	if err := json.Unmarshal(b, &n); err == nil {
		*r = Resize{Long: n}
		return nil
	}
	type plain Resize
	return json.Unmarshal(b, (*plain)(r))
}

// ParseResize parses the CLI form: "2048" (long edge), "1600x1200"
// (fit inside), "1600x" (width), "x1200" (height), "50%" (scale), with an
// optional "!" suffix to allow upscaling and "^" for cover.
func ParseResize(s string) (*Resize, error) {
	r := &Resize{}
	t := strings.TrimSpace(s)
	for strings.HasSuffix(t, "!") || strings.HasSuffix(t, "^") {
		if strings.HasSuffix(t, "!") {
			r.Upscale = true
		} else {
			r.Fit = "cover"
		}
		t = t[:len(t)-1]
	}
	bad := fmt.Errorf("resize %q: want 2048, 1600x1200, 1600x, x1200 or 50%%", s)
	switch {
	case strings.HasSuffix(t, "%"):
		v, err := strconv.ParseFloat(strings.TrimSuffix(t, "%"), 64)
		if err != nil || v <= 0 {
			return nil, bad
		}
		r.Scale = v / 100
	case strings.Contains(t, "x"):
		a, b, _ := strings.Cut(t, "x")
		var err error
		if a != "" {
			if r.Width, err = strconv.Atoi(a); err != nil {
				return nil, bad
			}
		}
		if b != "" {
			if r.Height, err = strconv.Atoi(b); err != nil {
				return nil, bad
			}
		}
	default:
		v, err := strconv.Atoi(t)
		if err != nil {
			return nil, bad
		}
		r.Long = v
	}
	return r, r.Validate()
}

// Validate checks the resize spec.
func (r *Resize) Validate() error {
	n := 0
	for _, v := range []bool{r.Long != 0, r.Short != 0, r.Width != 0 || r.Height != 0, r.Scale != 0} {
		if v {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("resize: set exactly one of long, short, width/height or scale")
	}
	for _, v := range []int{r.Long, r.Short, r.Width, r.Height} {
		if v < 0 || v > 65535 {
			return fmt.Errorf("resize: size %d out of range 1..65535", v)
		}
	}
	if r.Scale < 0 || r.Scale > 16 || math.IsNaN(r.Scale) {
		return fmt.Errorf("resize: scale %g out of range (0, 16]", r.Scale)
	}
	switch r.Fit {
	case "", "inside", "cover", "exact":
	default:
		return fmt.Errorf("resize.fit %q: want inside, cover or exact", r.Fit)
	}
	if (r.Fit == "cover" || r.Fit == "exact") && (r.Width == 0 || r.Height == 0) {
		return fmt.Errorf("resize.fit %s needs both width and height", r.Fit)
	}
	if _, err := kernelFor(r.Filter); err != nil {
		return err
	}
	return nil
}

// Size returns the output size for a w×h input. cover reports that the
// result must be cropped from a larger scaled image (Fit "cover").
func (r *Resize) Size(w, h int) (ow, oh int, cover bool, err error) {
	if err := r.Validate(); err != nil {
		return 0, 0, false, err
	}
	fw, fh := float64(w), float64(h)
	s := 1.0
	switch {
	case r.Long > 0:
		s = float64(r.Long) / max(fw, fh)
	case r.Short > 0:
		s = float64(r.Short) / min(fw, fh)
	case r.Scale > 0:
		s = r.Scale
	case r.Width > 0 && r.Height > 0:
		switch r.Fit {
		case "exact":
			if !r.Upscale && (r.Width > w || r.Height > h) {
				return w, h, false, nil
			}
			return r.Width, r.Height, false, nil
		case "cover":
			s = max(float64(r.Width)/fw, float64(r.Height)/fh)
			if !r.Upscale && s > 1 {
				return w, h, false, nil
			}
			return r.Width, r.Height, true, nil
		default:
			s = min(float64(r.Width)/fw, float64(r.Height)/fh)
		}
	case r.Width > 0:
		s = float64(r.Width) / fw
	case r.Height > 0:
		s = float64(r.Height) / fh
	}
	if s > 1 && !r.Upscale {
		s = 1
	}
	ow, oh = max(1, int(math.Round(fw*s))), max(1, int(math.Round(fh*s)))
	// Upscaling a thin image to a "short" edge can ask for billions of
	// pixels; recipes are untrusted input (docs/security.md).
	if fw*s > 65535 || fh*s > 65535 || float64(ow)*float64(oh) > 1<<30 {
		return 0, 0, false, fmt.Errorf("resize: output %.0fx%.0f exceeds 65535 per side or 1 gigapixel", fw*s, fh*s)
	}
	return ow, oh, false, nil
}

func coverSize(w, h, tw, th int) (int, int) {
	s := max(float64(tw)/float64(w), float64(th)/float64(h))
	return max(tw, int(math.Ceil(float64(w)*s))), max(th, int(math.Ceil(float64(h)*s)))
}

// kernel is a resampling filter: weight as a function of distance (in
// destination-scaled source pixels) and its support radius.
type kernel struct {
	support float64
	f       func(x float64) float64
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	x *= math.Pi
	return math.Sin(x) / x
}

var (
	lanczos3 = kernel{3, func(x float64) float64 {
		if x < 0 {
			x = -x
		}
		if x >= 3 {
			return 0
		}
		return sinc(x) * sinc(x/3)
	}}
	triangle = kernel{1, func(x float64) float64 {
		x = math.Abs(x)
		if x >= 1 {
			return 0
		}
		return 1 - x
	}}
	// box gives exact area averaging when downscaling: each output pixel
	// is the coverage-weighted mean of the source pixels under it.
	box = kernel{0.5, func(x float64) float64 {
		if x >= -0.5 && x < 0.5 {
			return 1
		}
		return 0
	}}
)

func kernelFor(name string) (kernel, error) {
	switch name {
	case "", "auto", "lanczos", "lanczos3":
		return lanczos3, nil
	case "bilinear", "linear", "triangle":
		return triangle, nil
	case "box", "area":
		return box, nil
	}
	return kernel{}, fmt.Errorf("resize.filter %q: want lanczos, bilinear or box", name)
}

// weights holds, for each destination coordinate, the first source index
// and the normalised filter weights (precomputed once per axis).
type weights struct {
	start []int
	n     int // taps per output pixel (padded)
	w     []float32
}

func makeWeights(src, dst int, k kernel) weights {
	scale := float64(src) / float64(dst)
	fscale := max(scale, 1) // widen the filter when downscaling (anti-alias)
	support := k.support * fscale
	lo0 := func(c float64) int { return int(math.Floor(c - support)) }
	n := int(math.Ceil(2*support)) + 2
	ws := weights{start: make([]int, dst), n: n, w: make([]float32, dst*n)}
	tmp := make([]float64, n)
	for i := 0; i < dst; i++ {
		centre := (float64(i)+0.5)*scale - 0.5
		lo := lo0(centre)
		var sum float64
		for j := 0; j < n; j++ {
			v := k.f((float64(lo+j) - centre) / fscale)
			tmp[j] = v
			sum += v
		}
		if sum == 0 { // a box narrower than the pixel spacing
			clear(tmp)
			tmp[int(math.Round(centre))-lo], sum = 1, 1
		}
		// Taps outside the image are clamped to the edge pixel when the
		// filter runs (resizeH/resizeV), which keeps borders unbiased.
		ws.start[i] = lo
		row := ws.w[i*n : (i+1)*n]
		for j := 0; j < n; j++ {
			row[j] = float32(tmp[j] / sum)
		}
	}
	return ws
}

// Resize scales img to w×h with Lanczos-3.
func ResizeTo(img *raster.Image, w, h int) *raster.Image { return ResizeWith(img, w, h, "") }

// ResizeWith scales img to w×h with the named filter (see Resize.Filter).
// Large reductions are done in two steps: an exact area average by an
// integer factor down to two to four times the target (cheap, and it
// removes all aliasing), then the requested filter for the remainder. The
// result matches a single wide Lanczos pass within noise at a fraction of
// the cost. Negative lobes can produce small negative values near hard
// edges; they are clamped to zero.
func ResizeWith(img *raster.Image, w, h int, filter string) *raster.Image {
	if w == img.W && h == img.H {
		return img
	}
	k, err := kernelFor(filter)
	if err != nil {
		k = lanczos3
	}
	if f := min(img.W/max(w, 1), img.H/max(h, 1)) / 2; f >= 2 && k.support > 0.5 {
		img = boxReduce(img, f)
	}
	tmp := img
	if w != img.W {
		tmp = resizeH(img, w, makeWeights(img.W, w, k))
	}
	if h != tmp.H {
		tmp = resizeV(tmp, h, makeWeights(tmp.H, h, k))
	}
	return tmp
}

// boxReduce averages f×f blocks (the right and bottom remainders are
// averaged over the pixels that exist).
func boxReduce(img *raster.Image, f int) *raster.Image {
	ow, oh := (img.W+f-1)/f, (img.H+f-1)/f
	out := raster.NewImage(ow, oh)
	raster.ParallelRows(oh, func(y0, y1 int) {
		acc := make([]float32, 3*ow)
		cnt := make([]float32, ow)
		for oy := y0; oy < y1; oy++ {
			clear(acc)
			clear(cnt)
			for sy := oy * f; sy < min((oy+1)*f, img.H); sy++ {
				row := img.Pix[3*sy*img.W : 3*(sy+1)*img.W]
				for sx := 0; sx < img.W; sx++ {
					ox := sx / f
					acc[3*ox] += row[3*sx]
					acc[3*ox+1] += row[3*sx+1]
					acc[3*ox+2] += row[3*sx+2]
					cnt[ox]++
				}
			}
			d := out.Pix[3*oy*ow : 3*(oy+1)*ow]
			for ox := 0; ox < ow; ox++ {
				inv := 1 / cnt[ox]
				d[3*ox], d[3*ox+1], d[3*ox+2] = acc[3*ox]*inv, acc[3*ox+1]*inv, acc[3*ox+2]*inv
			}
		}
	})
	return out
}

func clampIdx(i, n int) int {
	if i < 0 {
		return 0
	}
	if i >= n {
		return n - 1
	}
	return i
}

func resizeH(img *raster.Image, w int, ws weights) *raster.Image {
	out := raster.NewImage(w, img.H)
	sw := img.W
	raster.ParallelRows(img.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			src := img.Pix[3*y*sw : 3*(y+1)*sw]
			dst := out.Pix[3*y*w : 3*(y+1)*w]
			for x := 0; x < w; x++ {
				st := ws.start[x]
				wt := ws.w[x*ws.n : (x+1)*ws.n]
				var r, g, b float32
				if st >= 0 && st+ws.n <= sw { // interior: no clamping
					s := src[3*st : 3*(st+ws.n)]
					for j, v := range wt {
						r += s[3*j] * v
						g += s[3*j+1] * v
						b += s[3*j+2] * v
					}
				} else {
					for j, v := range wt {
						if v == 0 {
							continue
						}
						i := 3 * clampIdx(st+j, sw)
						r += src[i] * v
						g += src[i+1] * v
						b += src[i+2] * v
					}
				}
				dst[3*x], dst[3*x+1], dst[3*x+2] = max(r, 0), max(g, 0), max(b, 0)
			}
		}
	})
	return out
}

// resizeV filters columns by accumulating whole source rows into each
// output row, so memory is read sequentially.
func resizeV(img *raster.Image, h int, ws weights) *raster.Image {
	w := img.W
	out := raster.NewImage(w, h)
	raster.ParallelRows(h, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			dst := out.Pix[3*y*w : 3*(y+1)*w]
			st := ws.start[y]
			for j, v := range ws.w[y*ws.n : (y+1)*ws.n] {
				if v == 0 {
					continue
				}
				sy := clampIdx(st+j, img.H)
				src := img.Pix[3*sy*w : 3*(sy+1)*w]
				for i := range dst {
					dst[i] += src[i] * v
				}
			}
			for i, v := range dst {
				if v < 0 {
					dst[i] = 0
				}
			}
		}
	})
	return out
}

// Fit returns img scaled with an area-aware filter so that its long edge
// is at most maxDim (unchanged if already smaller or maxDim <= 0).
func Fit(img *raster.Image, maxDim int, filter string) *raster.Image {
	if maxDim <= 0 || max(img.W, img.H) <= maxDim {
		return img
	}
	r := Resize{Long: maxDim, Filter: filter}
	w, h, _, _ := r.Size(img.W, img.H)
	return ResizeWith(img, w, h, filter)
}
