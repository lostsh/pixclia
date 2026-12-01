package analyze

import (
	"fmt"
	"image"
	"math"
	"sort"

	"github.com/lostsh/rawroom/internal/colour"
	"github.com/lostsh/rawroom/internal/raster"
)

// Report is the output of Analyze. Keys are stable: agents parse them.
type Report struct {
	Width  int `json:"width"`  // analysed size (after downscaling)
	Height int `json:"height"` //
	// Luma: encoded (display) luma statistics, 0..1.
	Luma LumaStats `json:"luma"`
	// MeanEV is log2(mean linear luminance / 0.18): 0 means the average
	// is mid-grey, -1 one stop darker. KeyEV uses the log-average
	// (geometric mean), which ignores small bright areas such as lamps.
	MeanEV float64 `json:"mean_ev"`
	KeyEV  float64 `json:"key_ev"`
	Clip   Clip    `json:"clip"`
	Cast   Cast    `json:"cast"`
	Sat    Sat     `json:"saturation"`
	Detail Detail  `json:"detail"`
	// Dominant colours, largest share first.
	Dominant []Swatch `json:"dominant"`
	// Skin is present when skin was found (or a face box was given).
	Skin *SkinReport `json:"skin,omitempty"`
	// Frame repeats the solver measurements (see Frame).
	Frame Frame `json:"frame"`
	// Hints are short, actionable observations with suggested params.
	Hints []string `json:"hints"`
}

// LumaStats summarises the luma distribution.
type LumaStats struct {
	Mean float64 `json:"mean"`
	P01  float64 `json:"p01"`
	P05  float64 `json:"p05"`
	P25  float64 `json:"p25"`
	P50  float64 `json:"p50"`
	P75  float64 `json:"p75"`
	P95  float64 `json:"p95"`
	P99  float64 `json:"p99"`
	// Hist is a 10-bin histogram (shares, bins of 0.1) of encoded luma.
	Hist [10]float64 `json:"hist"`
	// Zones are the shares of shadows (< 0.25), midtones and highlights
	// (> 0.75).
	Shadows    float64 `json:"shadows"`
	Midtones   float64 `json:"midtones"`
	Highlights float64 `json:"highlights"`
}

// Clip reports clipped pixels.
type Clip struct {
	// Highlights: share of pixels with any channel >= 250/255.
	Highlights float64 `json:"highlights"`
	// Shadows: share of pixels with every channel <= 5/255.
	Shadows float64 `json:"shadows"`
	// Channels: share of pixels at 255 per channel (R, G, B); a single
	// clipped channel shifts hue (skin turning orange, skies cyan).
	Channels [3]float64 `json:"channels"`
}

// Cast estimates the colour cast three ways.
type Cast struct {
	// GreyWorld: mean linear R, G, B normalised to G = 1 (> 1 means that
	// channel is in excess over the whole frame).
	GreyWorld [3]float64 `json:"grey_world"`
	// WhitePatch: mean linear R, G, B of the brightest unclipped 2 %,
	// normalised to G = 1.
	WhitePatch [3]float64 `json:"white_patch"`
	// A, B: Lab a*, b* of the least saturated midtones (the most robust:
	// it measures what is probably meant to be grey). Typical pleasing
	// values: b* 3..10 (slightly warm), a* -1..3.
	A float64 `json:"a"`
	B float64 `json:"b"`
	// Verdict in words: "neutral", "warm", "very warm", "cool",
	// "green", "magenta" (combined with a comma).
	Verdict string `json:"verdict"`
}

// Sat summarises colourfulness.
type Sat struct {
	Mean float64 `json:"mean"` // mean HSV saturation
	P95  float64 `json:"p95"`
	// High is the share of pixels with HSV saturation > 0.8 (neon risk).
	High float64 `json:"high"`
	// Colourfulness is Hasler & Süsstrunk's M (0 grey, ~33 moderately,
	// ~59 quite, > 82 extremely colourful).
	Colourfulness float64 `json:"colourfulness"`
}

// Detail holds sharpness and noise estimates at the analysed scale.
type Detail struct {
	// Sharpness: standard deviation of the Laplacian of luma, in 8-bit
	// levels (higher is crisper; < 4 at 1024 px usually looks soft).
	Sharpness float64 `json:"sharpness"`
	// Noise: Immerkær's fast noise estimate (sigma, 8-bit levels).
	// Downscaling averages noise away, so analyse with max_dim 0 to judge
	// noise at 100 %.
	Noise float64 `json:"noise"`
	// Scale is analysed long edge / source long edge (1 = 100 %).
	Scale float64 `json:"scale"`
}

// Swatch is a dominant colour.
type Swatch struct {
	Hex   string  `json:"hex"`
	Share float64 `json:"share"`
	Name  string  `json:"name"`
}

// SkinReport describes the skin region used.
type SkinReport struct {
	// Box is x0, y0, x1, y1 as fractions of the frame.
	Box [4]float64 `json:"box"`
	// Source is "given" (a face box was passed) or "detected" (colour
	// heuristic: trust it less, check Share and the box).
	Source string `json:"source"`
	// Share of the frame covered by detected skin cells.
	Share float64 `json:"share"`
	Skin
}

// Options for Analyze.
type Options struct {
	// Face is a face box (fractions x0, y0, x1, y1) to measure skin in.
	// Nil means detect.
	Face *[4]float64
	// NoSkin disables skin detection.
	NoSkin bool
	// SourceLong is the long edge of the source file, for Detail.Scale.
	SourceLong int
}

// Analyze measures a linear-light image.
func Analyze(img *raster.Image, opt Options) *Report {
	rgba := ToRGBA(img)
	rep := &Report{Width: img.W, Height: img.H}
	n := img.W * img.H
	nf := float64(max(n, 1))

	var hist [1024]int
	var sumL, sumY, sumLogY float64
	var sumLin [3]float64
	var clipCh [3]int
	clipHi, clipLo := 0, 0
	var satSum float64
	satHist := [101]int{}
	highSat := 0
	var rgS, ybS, rgS2, ybS2 float64
	ys := make([]float32, n) // linear luminance, for the white patch
	for i := 0; i < n; i++ {
		p := rgba.Pix[4*i : 4*i+3]
		r, g, b := p[0], p[1], p[2]
		l := luma8(r, g, b)
		sumL += l
		hist[min(int(l*1023+0.5), 1023)]++
		lr, lg, lb := float64(img.Pix[3*i]), float64(img.Pix[3*i+1]), float64(img.Pix[3*i+2])
		y := 0.2126*lr + 0.7152*lg + 0.0722*lb
		ys[i] = float32(y)
		sumY += y
		sumLogY += math.Log2(y + 1e-4)
		sumLin[0] += lr
		sumLin[1] += lg
		sumLin[2] += lb
		if max(r, g, b) >= 250 {
			clipHi++
		}
		if max(r, g, b) <= 5 {
			clipLo++
		}
		for c, v := range p {
			if v == 255 {
				clipCh[c]++
			}
		}
		_, s := hsv8(r, g, b)
		satSum += s
		satHist[int(s*100+0.5)]++
		if s > 0.8 {
			highSat++
		}
		rg := float64(r) - float64(g)
		yb := 0.5*(float64(r)+float64(g)) - float64(b)
		rgS += rg
		ybS += yb
		rgS2 += rg * rg
		ybS2 += yb * yb
	}
	pct := func(p float64) float64 {
		k := int(nf * p)
		acc := 0
		for i, c := range hist {
			acc += c
			if acc > k {
				return round3(float64(i) / 1023)
			}
		}
		return 1
	}
	L := &rep.Luma
	L.Mean = round3(sumL / nf)
	L.P01, L.P05, L.P25, L.P50 = pct(0.01), pct(0.05), pct(0.25), pct(0.5)
	L.P75, L.P95, L.P99 = pct(0.75), pct(0.95), pct(0.99)
	for i, c := range hist {
		v := float64(i) / 1023
		L.Hist[min(int(v*10), 9)] += float64(c) / nf
		switch {
		case v < 0.25:
			L.Shadows += float64(c) / nf
		case v > 0.75:
			L.Highlights += float64(c) / nf
		default:
			L.Midtones += float64(c) / nf
		}
	}
	for i := range L.Hist {
		L.Hist[i] = round3(L.Hist[i])
	}
	L.Shadows, L.Midtones, L.Highlights = round3(L.Shadows), round3(L.Midtones), round3(L.Highlights)
	rep.MeanEV = round2(math.Log2(sumY/nf/0.18 + 1e-9))
	rep.KeyEV = round2(sumLogY/nf - math.Log2(0.18))
	rep.Clip = Clip{Highlights: round4(float64(clipHi) / nf), Shadows: round4(float64(clipLo) / nf)}
	for c := range clipCh {
		rep.Clip.Channels[c] = round4(float64(clipCh[c]) / nf)
	}

	// Casts.
	norm := func(v [3]float64) [3]float64 {
		if v[1] <= 0 {
			return [3]float64{1, 1, 1}
		}
		return [3]float64{round3(v[0] / v[1]), 1, round3(v[2] / v[1])}
	}
	rep.Cast.GreyWorld = norm(sumLin)
	sorted := append([]float32(nil), ys...)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a] < sorted[b] })
	thr := sorted[min(int(nf*0.98), n-1)]
	var wp [3]float64
	for i := 0; i < n; i++ {
		p := rgba.Pix[4*i : 4*i+3]
		if ys[i] >= thr && max(p[0], p[1], p[2]) < 250 {
			wp[0] += float64(img.Pix[3*i])
			wp[1] += float64(img.Pix[3*i+1])
			wp[2] += float64(img.Pix[3*i+2])
		}
	}
	rep.Cast.WhitePatch = norm(wp)
	rep.Frame = MeasureFrame(rgba)
	rep.Frame = roundFrame(rep.Frame)
	rep.Cast.A, rep.Cast.B = rep.Frame.A, rep.Frame.B
	rep.Cast.Verdict = castVerdict(rep.Frame.A, rep.Frame.B)

	// Saturation.
	acc, p95 := 0, 0.0
	for i, c := range satHist {
		acc += c
		if float64(acc) >= nf*0.95 {
			p95 = float64(i) / 100
			break
		}
	}
	mrg, myb := rgS/nf, ybS/nf
	srg := math.Sqrt(max(rgS2/nf-mrg*mrg, 0))
	syb := math.Sqrt(max(ybS2/nf-myb*myb, 0))
	rep.Sat = Sat{Mean: round3(satSum / nf), P95: p95, High: round4(float64(highSat) / nf),
		Colourfulness: round2(math.Hypot(srg, syb) + 0.3*math.Hypot(mrg, myb))}

	rep.Detail = detail(rgba)
	if opt.SourceLong > 0 {
		rep.Detail.Scale = round3(float64(max(img.W, img.H)) / float64(opt.SourceLong))
	} else {
		rep.Detail.Scale = 1
	}
	rep.Dominant = dominant(rgba, 5)

	if opt.Face != nil {
		idx := SkinIndex(rgba, *opt.Face)
		if len(idx) > 0 {
			rep.Skin = &SkinReport{Box: *opt.Face, Source: "given", Skin: roundSkin(MeasureSkin(rgba, idx))}
		}
	} else if !opt.NoSkin {
		if box, share, ok := DetectSkin(rgba); ok {
			idx := SkinIndex(rgba, box)
			if len(idx) > 0 {
				rep.Skin = &SkinReport{Box: box, Source: "detected", Share: round3(share), Skin: roundSkin(MeasureSkin(rgba, idx))}
			}
		}
	}
	rep.Hints = hints(rep)
	return rep
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

func roundFrame(f Frame) Frame {
	return Frame{P01: round3(f.P01), P50: round3(f.P50), P99: round3(f.P99), Clip: round4(f.Clip),
		A: round2(f.A), B: round2(f.B), Spread: round3(f.Spread)}
}

func roundSkin(s Skin) Skin {
	return Skin{L: round3(s.L), Hue: round2(s.Hue), Sat: round3(s.Sat), Clip: round4(s.Clip), N: s.N}
}

func castVerdict(a, b float64) string {
	var parts []string
	switch {
	case b > 18:
		parts = append(parts, "very warm")
	case b > 10:
		parts = append(parts, "warm")
	case b < -6:
		parts = append(parts, "very cool")
	case b < -1:
		parts = append(parts, "cool")
	}
	switch {
	case a > 5:
		parts = append(parts, "magenta")
	case a < -4:
		parts = append(parts, "green")
	}
	if len(parts) == 0 {
		return "neutral"
	}
	s := parts[0]
	for _, p := range parts[1:] {
		s += ", " + p
	}
	return s
}

// detail estimates sharpness (Laplacian spread) and noise (Immerkær
// 1996: the mask [1 -2 1; -2 4 -2; 1 -2 1] cancels image structure up to
// second order, so what remains is mostly noise; sigma = sqrt(pi/2) /
// (6(W-2)(H-2)) · Σ|conv|). Very textured pictures read slightly noisy.
func detail(img *image.RGBA) Detail {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if w < 3 || h < 3 {
		return Detail{}
	}
	y := raster.NewPlane(w, h)
	for i := 0; i < w*h; i++ {
		p := img.Pix[4*i:]
		y.Pix[i] = float32(0.299*float64(p[0]) + 0.587*float64(p[1]) + 0.114*float64(p[2]))
	}
	var lapSum, lapSum2, noise float64
	cnt := 0
	for yy := 1; yy < h-1; yy++ {
		for x := 1; x < w-1; x++ {
			at := func(dx, dy int) float64 { return float64(y.Pix[(yy+dy)*w+x+dx]) }
			c := at(0, 0)
			lap := at(-1, 0) + at(1, 0) + at(0, -1) + at(0, 1) - 4*c
			lapSum += lap
			lapSum2 += lap * lap
			n := at(-1, -1) - 2*at(0, -1) + at(1, -1) - 2*at(-1, 0) + 4*c - 2*at(1, 0) + at(-1, 1) - 2*at(0, 1) + at(1, 1)
			noise += math.Abs(n)
			cnt++
		}
	}
	m := lapSum / float64(cnt)
	return Detail{
		Sharpness: round2(math.Sqrt(max(lapSum2/float64(cnt)-m*m, 0))),
		Noise:     round2(math.Sqrt(math.Pi/2) * noise / (6 * float64(cnt))),
	}
}

// dominant finds k colour clusters with k-means in Lab on a regular
// subsample. Initialisation is deterministic (farthest-point traversal
// from the sample nearest the mean), so the same picture always gives the
// same swatches.
func dominant(img *image.RGBA, k int) []Swatch {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	step := max(1, int(math.Sqrt(float64(w*h)/12000)))
	var pts [][3]float64
	for y := step / 2; y < h; y += step {
		for x := step / 2; x < w; x += step {
			p := img.Pix[4*(y*w+x):]
			l, a, b := lab8(p[0], p[1], p[2])
			pts = append(pts, [3]float64{l, a, b})
		}
	}
	if len(pts) == 0 {
		return nil
	}
	k = min(k, len(pts))
	d2 := func(a, b [3]float64) float64 {
		return (a[0]-b[0])*(a[0]-b[0]) + (a[1]-b[1])*(a[1]-b[1]) + (a[2]-b[2])*(a[2]-b[2])
	}
	var mean [3]float64
	for _, p := range pts {
		for c := range mean {
			mean[c] += p[c] / float64(len(pts))
		}
	}
	best := 0
	for i, p := range pts {
		if d2(p, mean) < d2(pts[best], mean) {
			best = i
		}
	}
	cent := [][3]float64{pts[best]}
	dist := make([]float64, len(pts))
	for i := range dist {
		dist[i] = d2(pts[i], cent[0])
	}
	for len(cent) < k {
		far := 0
		for i := range pts {
			if dist[i] > dist[far] {
				far = i
			}
		}
		cent = append(cent, pts[far])
		for i := range pts {
			dist[i] = min(dist[i], d2(pts[i], pts[far]))
		}
	}
	assign := make([]int, len(pts))
	for iter := 0; iter < 12; iter++ {
		var sum = make([][4]float64, k)
		for i, p := range pts {
			bi, bd := 0, math.Inf(1)
			for j, c := range cent {
				if d := d2(p, c); d < bd {
					bi, bd = j, d
				}
			}
			assign[i] = bi
			sum[bi][0] += p[0]
			sum[bi][1] += p[1]
			sum[bi][2] += p[2]
			sum[bi][3]++
		}
		for j := range cent {
			if sum[j][3] > 0 {
				cent[j] = [3]float64{sum[j][0] / sum[j][3], sum[j][1] / sum[j][3], sum[j][2] / sum[j][3]}
			}
		}
	}
	counts := make([]int, k)
	for _, a := range assign {
		counts[a]++
	}
	var out []Swatch
	for j, c := range cent {
		if counts[j] == 0 {
			continue
		}
		r, g, b := colour.LabToLinear(c[0], c[1], c[2])
		r8, g8, b8 := enc8(r), enc8(g), enc8(b)
		out = append(out, Swatch{Hex: fmt.Sprintf("#%02x%02x%02x", r8, g8, b8),
			Share: round3(float64(counts[j]) / float64(len(pts))), Name: colourName(r8, g8, b8)})
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Share > out[b].Share })
	return out
}

func enc8(v float64) uint8 {
	return uint8(min(max(colour.LinearToSRGB(max(v, 0)), 0), 1)*255 + 0.5)
}

// colourName gives a coarse English name ("dark muted orange") so a
// language model can reason about a palette without decoding hex.
func colourName(r, g, b uint8) string {
	h, s, v := colour.RGBToHSV(float32(r)/255, float32(g)/255, float32(b)/255)
	light := ""
	switch {
	case v < 0.2:
		return "black"
	case v < 0.45:
		light = "dark "
	case v > 0.85 && s < 0.25:
		light = "light "
	}
	if s < 0.12 {
		if v > 0.9 {
			return "white"
		}
		return light + "grey"
	}
	names := []struct {
		h    float32
		name string
	}{{15, "red"}, {45, "orange"}, {70, "yellow"}, {160, "green"}, {200, "cyan"}, {255, "blue"}, {290, "purple"}, {335, "magenta"}, {361, "red"}}
	name := "red"
	for _, n := range names {
		if h < n.h {
			name = n.name
			break
		}
	}
	if name == "orange" && v < 0.6 {
		name = "brown"
	}
	muted := ""
	if s < 0.35 {
		muted = "muted "
	}
	return light + muted + name
}

// DetectSkin finds the largest connected group of skin-coloured cells on
// a coarse grid and returns its bounding box (fractions) and the share
// of the frame it covers. Skin is classified in YCbCr (BT.601) with the
// widely used Chai & Ngan ranges Cb 77..127, Cr 133..173, plus a minimum
// brightness. It is a heuristic: wood, sand and warm walls also match, so
// groups covering more than 35 % of the frame are rejected.
func DetectSkin(img *image.RGBA) (box [4]float64, share float64, ok bool) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	const grid = 32
	cw, ch := max(1, w/grid), max(1, h/grid)
	gw, gh := (w+cw-1)/cw, (h+ch-1)/ch
	skin := make([]bool, gw*gh)
	for gy := 0; gy < gh; gy++ {
		for gx := 0; gx < gw; gx++ {
			n, s := 0, 0
			for y := gy * ch; y < min((gy+1)*ch, h); y++ {
				for x := gx * cw; x < min((gx+1)*cw, w); x++ {
					p := img.Pix[4*(y*w+x):]
					r, g, b := float64(p[0]), float64(p[1]), float64(p[2])
					yy := 0.299*r + 0.587*g + 0.114*b
					cb := 128 - 0.168736*r - 0.331264*g + 0.5*b
					cr := 128 + 0.5*r - 0.418688*g - 0.081312*b
					// Also require a skin-like HSV hue (red to orange) and
					// saturation, which rejects greys and olive tones the
					// YCbCr box alone lets through.
					mx, mn := max(r, g, b), min(r, g, b)
					sat := (mx - mn) / max(mx, 1)
					hue := 60 * (g - b) / max(mx-mn, 1) // r is the max here
					if yy > 50 && cb >= 77 && cb <= 127 && cr >= 133 && cr <= 173 && r > g && r > b &&
						sat >= 0.15 && sat <= 0.7 && hue >= 0 && hue <= 45 {
						s++
					}
					n++
				}
			}
			skin[gy*gw+gx] = n > 0 && s*2 > n
		}
	}
	// Largest 4-connected component.
	seen := make([]bool, len(skin))
	bestN := 0
	var bestBox [4]int
	for start := range skin {
		if !skin[start] || seen[start] {
			continue
		}
		stack := []int{start}
		seen[start] = true
		n := 0
		bx := [4]int{gw, gh, 0, 0}
		for len(stack) > 0 {
			c := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			n++
			x, y := c%gw, c/gw
			bx = [4]int{min(bx[0], x), min(bx[1], y), max(bx[2], x+1), max(bx[3], y+1)}
			for _, d := range [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}} {
				nx, ny := x+d[0], y+d[1]
				if nx >= 0 && ny >= 0 && nx < gw && ny < gh && skin[ny*gw+nx] && !seen[ny*gw+nx] {
					seen[ny*gw+nx] = true
					stack = append(stack, ny*gw+nx)
				}
			}
		}
		if n > bestN {
			bestN, bestBox = n, bx
		}
	}
	share = float64(bestN) / float64(gw*gh)
	if bestN < 3 || share > 0.35 {
		return box, share, false
	}
	box = [4]float64{round3(float64(bestBox[0]) / float64(gw)), round3(float64(bestBox[1]) / float64(gh)),
		round3(float64(bestBox[2]) / float64(gw)), round3(float64(bestBox[3]) / float64(gh))}
	return box, share, true
}

// hints turns the report into short suggestions with parameter names, so
// an agent can act on them directly.
func hints(r *Report) []string {
	var h []string
	key := r.Luma.P50
	ref := key
	what := "median luma"
	if r.Skin != nil {
		ref, what = r.Skin.L, "skin luma"
	}
	target := 0.45
	if r.Skin != nil {
		target = 0.58
	}
	if ref > 0.02 {
		// Encoded luma to linear, then the stop difference.
		ev := math.Log2(colour.SRGBToLinear(target) / colour.SRGBToLinear(ref))
		switch {
		case ev > 0.4:
			h = append(h, fmt.Sprintf("underexposed: %s %.2f; try exposure %+.1f (or run rawroom auto)", what, ref, math.Min(ev*0.8, 3)))
		case ev < -0.4:
			h = append(h, fmt.Sprintf("bright: %s %.2f; try exposure %+.1f or highlights -30", what, ref, math.Max(ev*0.8, -2)))
		}
	}
	if r.Clip.Highlights > 0.01 {
		h = append(h, fmt.Sprintf("%.1f%% of pixels clipped in highlights: highlights -40, whites -15 (clipped JPEG detail cannot be recovered)", 100*r.Clip.Highlights))
	}
	if r.Clip.Shadows > 0.02 {
		h = append(h, fmt.Sprintf("%.1f%% of pixels crushed to black: shadows +30 or blacks +10", 100*r.Clip.Shadows))
	}
	if r.Luma.P99 < 0.8 && r.Clip.Highlights < 0.001 {
		h = append(h, fmt.Sprintf("no true whites (p99 %.2f): whites +20 or a curve", r.Luma.P99))
	}
	if r.Luma.P01 > 0.12 {
		h = append(h, fmt.Sprintf("lifted/hazy blacks (p01 %.2f): blacks -20 or dehaze +15", r.Luma.P01))
	}
	switch {
	case r.Cast.B > 14:
		h = append(h, fmt.Sprintf("warm cast (neutral b* %.0f): temp -15..-40; keep b* 7..10 for skin under tungsten", r.Cast.B))
	case r.Cast.B < -3:
		h = append(h, fmt.Sprintf("cool cast (neutral b* %.0f): temp +10..+30", r.Cast.B))
	}
	switch {
	case r.Cast.A > 5:
		h = append(h, fmt.Sprintf("magenta cast (neutral a* %.0f): tint -10..-25", r.Cast.A))
	case r.Cast.A < -4:
		h = append(h, fmt.Sprintf("green cast (neutral a* %.0f): tint +10..+25", r.Cast.A))
	}
	if r.Sat.High > 0.05 {
		h = append(h, fmt.Sprintf("%.0f%% of pixels near full saturation: avoid vibrance/saturation boosts", 100*r.Sat.High))
	} else if r.Sat.Mean < 0.12 && r.Sat.Colourfulness < 15 {
		h = append(h, "muted colours: vibrance +15 lifts them without oversaturating skin")
	}
	if r.Detail.Noise > 2.5 {
		h = append(h, fmt.Sprintf("visible noise (sigma %.1f levels at %.0f%% scale): nrLuma 15..30, nrColor 20; no sharpening", r.Detail.Noise, 100*r.Detail.Scale))
	}
	if r.Skin != nil {
		if d := HueDiff(r.Skin.Hue, 22); d < -8 {
			h = append(h, fmt.Sprintf("skin hue %.0f° is red/magenta (pleasing ~18-26°): tint -5..-15 or hsl_red_hue +10", r.Skin.Hue))
		} else if d > 10 {
			h = append(h, fmt.Sprintf("skin hue %.0f° is yellow/sallow: tint +5..+15", r.Skin.Hue))
		}
	}
	if h == nil {
		h = []string{}
	}
	return h
}
