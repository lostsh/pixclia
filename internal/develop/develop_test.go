package develop

import (
	"image"
	"math"
	"testing"

	"github.com/lostsh/rawroom/internal/raw"
)

// synthRGB makes a w×h test image (interleaved RGB, 0..1) with the
// structures that separate demosaic algorithms: smooth colour gradients,
// edges between saturated colours, thin lines, and a zone plate. Like a
// real photograph it is band-limited: each pixel is the mean of 4×4
// samples (an optical anti-aliasing filter), so the test measures
// interpolation quality rather than unavoidable aliasing.
func synthRGB(w, h int) []float32 {
	pix := make([]float32, w*h*3)
	const ss = 4
	for y := range h {
		for x := range w {
			var acc [3]float64
			for sy := range ss {
				for sx := range ss {
					c := synthAt(float64(x)+(float64(sx)+0.5)/ss-0.5, float64(y)+(float64(sy)+0.5)/ss-0.5, float64(w), float64(h))
					for k := range 3 {
						acc[k] += c[k]
					}
				}
			}
			i := 3 * (y*w + x)
			for k := range 3 {
				pix[i+k] = float32(acc[k] / (ss * ss))
			}
		}
	}
	return pix
}

func synthAt(x, y, w, h float64) [3]float64 {
	fx, fy := x/w, y/h
	r := 0.2 + 0.6*fx
	g := 0.3 + 0.5*fy
	b := 0.5 + 0.3*math.Sin(6*fx+4*fy)
	for k, cc := range [][3]float64{{0.9, 0.1, 0.1}, {0.1, 0.8, 0.2}, {0.15, 0.2, 0.9}, {0.95, 0.85, 0.1}} {
		cx, cy := w*(0.2+0.2*float64(k)), h*0.3
		if math.Hypot(x-cx, y-cy) < h*0.12 {
			r, g, b = cc[0], cc[1], cc[2]
		}
	}
	if fy > 0.55 {
		dx, dy := x-w/2, y-h*0.8
		v := 0.5 + 0.4*math.Cos(0.0012*(dx*dx+dy*dy))
		r, g, b = v*0.9, v, v*0.8
	}
	if math.Mod(x+2*y, 37) < 1.5 {
		r, g, b = 0.05, 0.05, 0.05
	}
	return [3]float64{r, g, b}
}

// demosaicRGB mosaics an RGB image with an RGGB pattern, demosaics it with
// algo through the tiled code path and returns the interleaved result.
func demosaicRGB(src []float32, w, h int, algo string) []float32 {
	p := &pipeline{cw: w, ch: h, pw: 2, ph: 2, bayer: true, demosaic: algo}
	p.col = [36]uint8{0, 1, 1, 2}
	p.clip = [3]float32{10, 10, 10}
	plane := make([]float32, w*h)
	for y := range h {
		for x := range w {
			plane[y*w+x] = src[3*(y*w+x)+int(p.col[(y&1)*2+x&1])]
		}
	}
	out := make([]float32, w*h*3)
	fn, border := p.algorithm()
	t := new(tile)
	for ty := 0; ty < h; ty += tileSize {
		for tx := 0; tx < w; tx += tileSize {
			tw, th := min(tileSize, w-tx), min(tileSize, h-ty)
			p.loadTile(t, plane, tx, ty, tw, th, border)
			fn(t, border)
			p.clampTile(t, border, tw, th)
			for y := range th {
				for x := range tw {
					i := (y+border)*t.s + x + border
					o := 3 * ((ty+y)*w + tx + x)
					out[o], out[o+1], out[o+2] = t.r[i], t.g[i], t.b[i]
				}
			}
		}
	}
	return out
}

// psnr compares two interleaved RGB images on gamma-encoded values (as
// demosaic benchmarks on sRGB images do), ignoring a margin of m pixels.
func psnr(a, b []float32, w, h, m int, peak float64) float64 {
	var se float64
	n := 0
	enc := func(v float32) float64 { return math.Pow(math.Max(float64(v)/peak, 0), 1/2.2) }
	for y := m; y < h-m; y++ {
		for x := m; x < w-m; x++ {
			for c := range 3 {
				i := 3*(y*w+x) + c
				d := enc(a[i]) - enc(b[i])
				se += d * d
				n++
			}
		}
	}
	return 10 * math.Log10(1/(se/float64(n)))
}

func TestDemosaicQuality(t *testing.T) {
	w, h := 400, 300
	src := synthRGB(w, h)
	got := map[string]float64{}
	for _, algo := range []string{"bilinear", "mhc", "rcd"} {
		got[algo] = psnr(src, demosaicRGB(src, w, h, algo), w, h, 4, 1)
		t.Logf("%-8s PSNR %.2f dB", algo, got[algo])
	}
	// Real photographs give larger margins (see README.md); this image
	// has many saturated colour edges, where every method struggles.
	if !(got["rcd"] > got["bilinear"]+1) || !(got["rcd"] > got["mhc"]) || !(got["mhc"] > got["bilinear"]) {
		t.Errorf("expected rcd > mhc > bilinear (rcd by > 1 dB): %v", got)
	}
	if got["rcd"] < 30 {
		t.Errorf("rcd PSNR %.2f too low", got["rcd"])
	}
}

func TestDemosaicFlat(t *testing.T) {
	// A flat colour must come back exactly (up to rounding) everywhere,
	// including the image borders (mirroring keeps the CFA phase).
	w, h := 37, 29
	src := make([]float32, w*h*3)
	for i := range w * h {
		src[3*i], src[3*i+1], src[3*i+2] = 0.7, 0.4, 0.2
	}
	for _, algo := range []string{"bilinear", "mhc", "rcd"} {
		out := demosaicRGB(src, w, h, algo)
		for i, v := range out {
			if math.Abs(float64(v-src[i])) > 1e-4 {
				t.Fatalf("%s: pixel %d channel %d = %g, want %g", algo, i/3, i%3, v, src[i])
			}
		}
	}
}

func TestTilingSeamless(t *testing.T) {
	w, h := 300, 220
	src := synthRGB(w, h)
	defer func(v int) { tileSize = v }(tileSize)
	for _, algo := range []string{"mhc", "rcd"} {
		tileSize = 1000
		ref := demosaicRGB(src, w, h, algo)
		tileSize = 64
		got := demosaicRGB(src, w, h, algo)
		for i := range ref {
			if ref[i] != got[i] {
				t.Fatalf("%s: tiled result differs at pixel %d (%d,%d): %g vs %g",
					algo, i/3, (i/3)%w, (i/3)/w, got[i], ref[i])
			}
		}
	}
}

// synthRaw builds a Bayer raw.Image from an RGB image in camera space
// (values relative to saturation), with levels and a matrix.
func synthRaw(src []float32, w, h int, wb [3]float32) *raw.Image {
	im := &raw.Image{W: w + 4, H: h + 2, Channels: 1, White: 16383, WB: wb}
	im.SetBayer("RGGB")
	im.Crop = image.Rect(4, 2, w+4, h+2)
	for i := range 4 {
		im.Black[i] = 512
	}
	// a Sony A7 III-like matrix
	im.ColorMatrix = [3][3]float64{{0.7374, -0.2389, -0.0551}, {-0.5435, 1.3162, 0.2519}, {-0.1006, 0.1795, 0.6552}}
	im.Data = make([]uint16, im.W*im.H)
	for i := range im.Data {
		im.Data[i] = 512
	}
	for y := range h {
		for x := range w {
			X, Y := x+4, y+2
			c := im.ColorAt(X, Y)
			v := src[3*(y*w+x)+int(c)] / wb[c]
			im.Data[Y*im.W+X] = uint16(512 + math.Round(float64(min(max(v, 0), 1))*(16383-512)))
		}
	}
	return im
}

func TestDevelopModes(t *testing.T) {
	w, h := 240, 160
	im := synthRaw(synthRGB(w, h), w, h, [3]float32{2, 1, 1.5})
	for _, o := range []Options{
		{}, {Demosaic: "half"}, {Demosaic: "bilinear"}, {Demosaic: "mhc"},
		{WB: "auto"}, {WB: "daylight"}, {WB: "3200", Tint: 20}, {Highlights: "clip"},
		{Highlights: "none", Base: "linear"}, {MaxDim: 50},
	} {
		out, err := Develop(im, o)
		if err != nil {
			t.Fatalf("%+v: %v", o, err)
		}
		wantW, wantH := w, h
		if o.Demosaic == "half" {
			wantW, wantH = w/2, h/2
		}
		if o.MaxDim == 50 {
			wantW, wantH = w/4, h/4 // half (120) then box 2 → 60 ≥ 50
		}
		if out.W != wantW || out.H != wantH {
			t.Errorf("%+v: size %dx%d, want %dx%d", o, out.W, out.H, wantW, wantH)
		}
		for i, v := range out.Pix {
			if math.IsNaN(float64(v)) || v < 0 || (o.Base == "" && v > 1) {
				t.Fatalf("%+v: bad value %g at %d", o, v, i)
			}
		}
	}
	if _, err := Develop(im, Options{WB: "bogus"}); err == nil {
		t.Error("bogus WB accepted")
	}
}

func TestOrientation(t *testing.T) {
	w, h := 64, 40
	src := synthRGB(w, h)
	im := synthRaw(src, w, h, [3]float32{2, 1, 1.5})
	ref, _ := Develop(im, Options{Demosaic: "half"})
	for o := 1; o <= 8; o++ {
		im.Orientation = o
		got, err := Develop(im, Options{Demosaic: "half"})
		if err != nil {
			t.Fatal(err)
		}
		// Check a few pixels against the oriented reference.
		for _, pt := range [][2]int{{0, 0}, {5, 3}, {ref.W - 1, 2}, {7, ref.H - 1}} {
			x, y := pt[0], pt[1]
			_, _, base, sx, sy := orientAffine(ref.W, ref.H, o)
			j := base + x*sx + y*sy
			if got.Pix[3*j] != ref.Pix[3*(y*ref.W+x)] {
				t.Errorf("orientation %d: pixel (%d,%d) misplaced", o, x, y)
			}
		}
		if o >= 5 && (got.W != ref.H || got.H != ref.W) {
			t.Errorf("orientation %d: size %dx%d", o, got.W, got.H)
		}
	}
}

func TestHighlightsNeutral(t *testing.T) {
	// A blown sky: every photosite saturated. Must come out neutral
	// white, not magenta, with reconstruct and clip.
	w, h := 32, 32
	src := make([]float32, w*h*3)
	for i := range src {
		src[i] = 5 // far above saturation in every channel
	}
	im := synthRaw(src, w, h, [3]float32{1, 1, 1}) // pre-WB data saturated
	im.WB = [3]float32{2.2, 1, 1.6}
	for _, hl := range []string{"", "clip"} {
		for _, dm := range []string{"", "half"} {
			out, err := Develop(im, Options{Highlights: hl, Demosaic: dm})
			if err != nil {
				t.Fatal(err)
			}
			i := 3 * (out.W*out.H/2 + out.W/2)
			r, g, b := out.Pix[i], out.Pix[i+1], out.Pix[i+2]
			if math.Abs(float64(r-g)) > 0.01 || math.Abs(float64(b-g)) > 0.01 || g < 0.95 {
				t.Errorf("hl=%q dm=%q: saturated area = (%g,%g,%g), want white", hl, dm, r, g, b)
			}
		}
	}
}

func TestLinearInput(t *testing.T) {
	w, h := 20, 10
	im := &raw.Image{W: w, H: h, Channels: 3, White: 1000, Crop: image.Rect(0, 0, w, h), WB: [3]float32{1, 1, 1}}
	im.Data = make([]uint16, w*h*3)
	for i := range im.Data {
		im.Data[i] = 300
	}
	out, err := Develop(im, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if out.W != w || out.H != h {
		t.Fatalf("size %dx%d", out.W, out.H)
	}
	// Grey in, grey out (white-normalised matrix).
	if d := math.Abs(float64(out.Pix[0] - out.Pix[1])); d > 1e-3 {
		t.Errorf("grey not neutral: %v", out.Pix[:3])
	}
}

func TestXTransFallback(t *testing.T) {
	pat := []string{"GGRGGB", "GGBGGR", "BRGRBG", "GGBGGR", "GGRGGB", "RBGBRG"}
	w, h := 60, 48
	im := &raw.Image{W: w, H: h, Channels: 1, White: 4000, Crop: image.Rect(0, 0, w, h), CFAW: 6, CFAH: 6, WB: [3]float32{1, 1, 1}}
	for y, row := range pat {
		for x, c := range row {
			im.CFA[y][x] = map[rune]uint8{'R': 0, 'G': 1, 'B': 2}[c]
		}
	}
	im.Data = make([]uint16, w*h)
	for i := range im.Data {
		im.Data[i] = 2000
	}
	for _, o := range []Options{{}, {Demosaic: "half"}} {
		out, err := Develop(im, o)
		if err != nil {
			t.Fatal(err)
		}
		if out.W == 0 || math.Abs(float64(out.Pix[0]-out.Pix[1])) > 1e-3 {
			t.Errorf("%+v: X-Trans grey not neutral: %v", o, out.Pix[:3])
		}
	}
}

func TestBaseCurve(t *testing.T) {
	bc := newBaseCurve(2.5, false)
	if v := bc.at(0.18); math.Abs(float64(v)-0.18) > 1e-3 {
		t.Errorf("f(0.18) = %g", v)
	}
	if v := bc.at(2.5); v != 1 {
		t.Errorf("f(white) = %g", v)
	}
	prev := float32(-1)
	for x := float32(0); x < 3; x += 0.0005 {
		v := bc.at(x)
		if v < prev {
			t.Fatalf("not monotone at %g", x)
		}
		prev = v
	}
	// LUT accuracy against the closed form.
	c, m, wh := curveContrast, curveMid, 2.5
	r := math.Pow(m/wh, c)
	k := (1 - m) * math.Pow(m, c) / (m - r)
	a := (math.Pow(wh, c) + k) / math.Pow(wh, c)
	for _, x := range []float64{0.001, 0.01, 0.05, 0.18, 0.5, 1, 2} {
		want := a * math.Pow(x, c) / (math.Pow(x, c) + k)
		if got := float64(bc.at(float32(x))); math.Abs(got-want) > 1e-4*math.Max(want, 0.01) {
			t.Errorf("f(%g) = %g, want %g", x, got, want)
		}
	}
}

func TestWhiteBalanceKelvin(t *testing.T) {
	cm := mat3{{0.7374, -0.2389, -0.0551}, {-0.5435, 1.3162, 0.2519}, {-0.1006, 0.1795, 0.6552}}
	day, _ := whiteMultipliers(cm, d65)
	x, y := cctToXY(6504, 0)
	k, _ := whiteMultipliers(cm, xyToXYZ(x, y))
	for c := range 3 {
		if math.Abs(k[c]/day[c]-1) > 0.02 {
			t.Errorf("6504 K multipliers %v differ from D65 %v", k, day)
		}
	}
	// Warmer light needs more blue gain.
	x, y = cctToXY(3000, 0)
	warm, _ := whiteMultipliers(cm, xyToXYZ(x, y))
	if !(warm[2] > day[2] && warm[0] < day[0]) {
		t.Errorf("3000 K multipliers %v vs daylight %v", warm, day)
	}
	// Positive tint (magenta) means more green gain relative to R and B.
	x, y = cctToXY(5000, 50)
	mg, _ := whiteMultipliers(cm, xyToXYZ(x, y))
	x, y = cctToXY(5000, 0)
	nt, _ := whiteMultipliers(cm, xyToXYZ(x, y))
	if !(mg[0] > nt[0] && mg[2] > nt[2]) {
		t.Errorf("tint +50 %v vs 0 %v", mg, nt)
	}
}

func TestCameraLookup(t *testing.T) {
	for _, c := range []struct {
		mk, model, want string
	}{
		{"Canon", "Canon EOS R6", "EOS R6"},
		{"Canon", "Canon EOS R6 Mark II", "EOS R6 Mark II"},
		{"Canon", "Canon EOS 5D Mark IV", "EOS 5D Mark IV"},
		{"Canon", "Canon EOS Rebel T7i", "EOS 800D"},
		{"SONY", "ILCE-7M3", "ILCE-7M3"},
		{"Panasonic", "DMC-GX80", "DMC-GX85"},
		{"Panasonic", "DMC-GX7MK2", "DMC-GX85"},
		{"NIKON CORPORATION", "NIKON Z 6_2", "Z 6_2"},
		{"RICOH IMAGING COMPANY, LTD.", "PENTAX K-1 Mark II", "K-1 Mark II"},
	} {
		_, model := normaliseCamera(c.mk, c.model)
		if model != c.want {
			t.Errorf("%s %s: model %q, want %q", c.mk, c.model, model, c.want)
		}
	}
	for _, c := range [][2]string{
		{"Canon", "Canon EOS 5D Mark IV"}, {"Canon", "Canon EOS 7D Mark II"}, {"Canon", "Canon EOS 90D"},
		{"Canon", "Canon EOS R6"}, {"Canon", "Canon EOS R6 Mark II"}, {"SONY", "ILCE-7M3"},
		{"SONY", "ILCE-7RM4"}, {"SONY", "ILCE-1"}, {"Panasonic", "DMC-GX80"}, {"Panasonic", "DMC-GX85"},
		{"Panasonic", "DC-GH5"}, {"Panasonic", "DC-S5"}, {"Panasonic", "DC-G9M2"},
		{"NIKON CORPORATION", "NIKON D850"}, {"FUJIFILM", "X-T4"}, {"OM Digital Solutions", "OM-1"},
	} {
		if _, ok := lookupMatrix(c[0], c[1]); !ok {
			t.Errorf("no matrix for %s %s", c[0], c[1])
		}
	}
	// GX80 must not fall through to the GX8 entry.
	gx80, _ := lookupMatrix("Panasonic", "DMC-GX80")
	gx85, _ := lookupMatrix("Panasonic", "DMC-GX85")
	if gx80 != gx85 {
		t.Error("DMC-GX80 does not use the GX85 matrix")
	}
	r6, _ := lookupMatrix("Canon", "Canon EOS R6")
	r6m2, _ := lookupMatrix("Canon", "Canon EOS R6 Mark II")
	if r6 == r6m2 {
		t.Error("R6 and R6 Mark II share a matrix (prefix order)")
	}
	if m := genericMatrix(); m.isZero() {
		t.Error("no generic matrix")
	}
}

func TestCamToSRGBWhite(t *testing.T) {
	cm := mat3{{0.7374, -0.2389, -0.0551}, {-0.5435, 1.3162, 0.2519}, {-0.1006, 0.1795, 0.6552}}
	m, ok := camToSRGB(cm)
	if !ok {
		t.Fatal("not invertible")
	}
	v := m.apply([3]float64{1, 1, 1})
	for c := range 3 {
		if math.Abs(v[c]-1) > 1e-9 {
			t.Errorf("camera white -> %v", v)
		}
	}
}

func BenchmarkDevelop(b *testing.B) {
	w, h := 6000, 4000
	src := synthRGB(w/4, h/4)
	big := make([]float32, w*h*3)
	for y := range h {
		for x := range w {
			copy(big[3*(y*w+x):3*(y*w+x)+3], src[3*((y/4)*(w/4)+x/4):])
		}
	}
	im := synthRaw(big, w, h, [3]float32{2, 1, 1.5})
	for _, o := range []Options{{}, {Demosaic: "mhc"}, {Demosaic: "bilinear"}, {Demosaic: "half"}, {MaxDim: 1024}} {
		b.Run(o.Demosaic+itoa(o.MaxDim), func(b *testing.B) {
			for b.Loop() {
				if _, err := Develop(im, o); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func itoa(n int) string {
	if n == 0 {
		return ""
	}
	return "max" + string(rune('0'+n/1000)) + "k"
}
