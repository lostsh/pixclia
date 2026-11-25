package render

import (
	"image"
	"math"
	"slices"
	"testing"

	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/raster"
)

// testPhoto builds a deterministic synthetic "photo" in 8-bit sRGB: hue
// sweeps horizontally, brightness vertically, saturation varies by band,
// with a bright sky-like top region and a dark bottom region so regional
// tools have something to work on.
func testPhoto(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			hue := float32(x) / float32(w) * 360
			sat := 0.2 + 0.6*float32((x/7+y/9)%4)/3
			val := 0.05 + 0.9*float32(h-1-y)/float32(h-1)
			// Medium-scale texture for local-contrast tools.
			val *= 1 + 0.2*float32(math.Sin(float64(x)/4)*math.Sin(float64(y)/4))
			r, g, b := colour.HSVToRGB(hue, sat, val)
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = q8(r), q8(g), q8(b), 255
		}
	}
	return img
}

func q8(v float32) uint8 { return uint8(clamp01(v)*255 + 0.5) }

// toLinear converts an 8-bit image into the renderer's input format.
func toLinear(src *image.RGBA) *raster.Image {
	b := src.Bounds()
	img := raster.NewImage(b.Dx(), b.Dy())
	for i := 0; i < b.Dx()*b.Dy(); i++ {
		for c := 0; c < 3; c++ {
			img.Pix[3*i+c] = colour.Decode8[src.Pix[4*i+c]]
		}
	}
	return img
}

func renderWith(t *testing.T, src *image.RGBA, set string) *image.RGBA {
	t.Helper()
	p := NewParams()
	if err := p.SetString(set); err != nil {
		t.Fatal(err)
	}
	out, err := Render(toLinear(src), p)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// stats over an 8-bit image (values 0..1).
type stats struct {
	r, g, b, luma []float64
}

func measure(img *image.RGBA) stats {
	var s stats
	for i := 0; i+3 < len(img.Pix); i += 4 {
		r, g, b := float64(img.Pix[i])/255, float64(img.Pix[i+1])/255, float64(img.Pix[i+2])/255
		s.r, s.g, s.b = append(s.r, r), append(s.g, g), append(s.b, b)
		s.luma = append(s.luma, 0.2126*r+0.7152*g+0.0722*b)
	}
	return s
}

func mean(v []float64) float64 {
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

func stddev(v []float64) float64 {
	m := mean(v)
	var s float64
	for _, x := range v {
		s += (x - m) * (x - m)
	}
	return math.Sqrt(s / float64(len(v)))
}

func percentile(v []float64, p float64) float64 {
	c := slices.Clone(v)
	slices.Sort(c)
	return c[int(p*float64(len(c)-1))]
}

func meanSat(img *image.RGBA) float64 {
	var s float64
	n := 0
	for i := 0; i+3 < len(img.Pix); i += 4 {
		_, sat, _ := colour.RGBToHSV(float32(img.Pix[i])/255, float32(img.Pix[i+1])/255, float32(img.Pix[i+2])/255)
		s += float64(sat)
		n++
	}
	return s / float64(n)
}

func TestIdentityRender(t *testing.T) {
	src := testPhoto(97, 61)
	out := renderWith(t, src, "")
	for i := range src.Pix {
		if d := int(src.Pix[i]) - int(out.Pix[i]); d < -1 || d > 1 {
			t.Fatalf("identity render changed byte %d: %d -> %d", i, src.Pix[i], out.Pix[i])
		}
	}
}

func TestSliderDirections(t *testing.T) {
	src := testPhoto(160, 120)
	base := measure(src)
	type check struct {
		set  string
		desc string
		ok   func(s stats, img *image.RGBA) bool
	}
	ratio := func(a, b []float64) float64 { return mean(a) / mean(b) }
	checks := []check{
		{"exposure=1", "mean luminance rises", func(s stats, _ *image.RGBA) bool { return mean(s.luma) > mean(base.luma)+0.05 }},
		{"exposure=-1", "mean luminance falls", func(s stats, _ *image.RGBA) bool { return mean(s.luma) < mean(base.luma)-0.05 }},
		{"contrast=50", "luma spread grows", func(s stats, _ *image.RGBA) bool { return stddev(s.luma) > stddev(base.luma)*1.03 }},
		{"contrast=-50", "luma spread shrinks", func(s stats, _ *image.RGBA) bool { return stddev(s.luma) < stddev(base.luma)*0.97 }},
		{"temp=-20", "R/B ratio falls", func(s stats, _ *image.RGBA) bool { return ratio(s.r, s.b) < ratio(base.r, base.b)*0.95 }},
		{"temp=20", "R/B ratio rises", func(s stats, _ *image.RGBA) bool { return ratio(s.r, s.b) > ratio(base.r, base.b)*1.05 }},
		{"tint=-20", "green rises vs magenta", func(s stats, _ *image.RGBA) bool {
			return mean(s.g)/(mean(s.r)+mean(s.b)) > mean(base.g)/(mean(base.r)+mean(base.b))*1.02
		}},
		{"tint=20", "magenta rises vs green", func(s stats, _ *image.RGBA) bool {
			return mean(s.g)/(mean(s.r)+mean(s.b)) < mean(base.g)/(mean(base.r)+mean(base.b))*0.98
		}},
		{"highlights=-50", "99th percentile drops more than the median", func(s stats, _ *image.RGBA) bool {
			d99 := percentile(base.luma, 0.99) - percentile(s.luma, 0.99)
			d50 := percentile(base.luma, 0.5) - percentile(s.luma, 0.5)
			return d99 > 0.02 && d99 > d50
		}},
		{"shadows=50", "10th percentile rises relatively more than the 90th", func(s stats, _ *image.RGBA) bool {
			r10 := percentile(s.luma, 0.1) / percentile(base.luma, 0.1)
			r90 := percentile(s.luma, 0.9) / percentile(base.luma, 0.9)
			return r10 > 1.15 && r10 > r90+0.1
		}},
		{"whites=50", "95th percentile rises", func(s stats, _ *image.RGBA) bool { return percentile(s.luma, 0.95) > percentile(base.luma, 0.95)+0.02 }},
		{"blacks=-50", "5th percentile falls", func(s stats, _ *image.RGBA) bool { return percentile(s.luma, 0.05) < percentile(base.luma, 0.05)-0.01 }},
		{"blacks=50", "5th percentile rises", func(s stats, _ *image.RGBA) bool { return percentile(s.luma, 0.05) > percentile(base.luma, 0.05)+0.01 }},
		{"vibrance=60", "saturation rises", func(_ stats, img *image.RGBA) bool { return meanSat(img) > meanSat(src)+0.02 }},
		{"saturation=50", "saturation rises", func(_ stats, img *image.RGBA) bool { return meanSat(img) > meanSat(src)+0.03 }},
		{"saturation=-100", "image is grey", func(_ stats, img *image.RGBA) bool { return meanSat(img) < 0.01 }},
		{"bw=1", "image is grey", func(_ stats, img *image.RGBA) bool { return meanSat(img) < 0.005 }},
		{"clarity=60", "medium-scale contrast rises", func(_ stats, img *image.RGBA) bool { return mediumContrast(img) > mediumContrast(src)*1.03 }},
		{"clarity=-60", "medium-scale contrast falls", func(_ stats, img *image.RGBA) bool { return mediumContrast(img) < mediumContrast(src)*0.97 }},
		{"texture=60", "local contrast rises", func(_ stats, img *image.RGBA) bool { return localContrast(img) > localContrast(src)*1.02 }},
		{"dehaze=50", "local contrast rises", func(_ stats, img *image.RGBA) bool { return localContrast(img) > localContrast(src)*1.05 }},
		{"dehaze=-50", "spread shrinks", func(s stats, _ *image.RGBA) bool { return stddev(s.luma) < stddev(base.luma)*0.98 }},
		{"sharpAmount=80", "local contrast rises", func(_ stats, img *image.RGBA) bool { return localContrast(img) > localContrast(src)*1.02 }},
		{"grade_shadow_hue=240,grade_shadow_sat=60", "dark pixels turn blue", func(s stats, _ *image.RGBA) bool {
			return darkMean(s.b, base.luma) > darkMean(base.b, base.luma)+0.02
		}},
	}
	for _, c := range checks {
		out := renderWith(t, src, c.set)
		if !c.ok(measure(out), out) {
			t.Errorf("%s: expected %s", c.set, c.desc)
		}
	}
}

// darkMean averages v over pixels whose reference luma is in the darkest third.
func darkMean(v, refLuma []float64) float64 {
	var s float64
	n := 0
	for i, l := range refLuma {
		if l < 0.25 {
			s += v[i]
			n++
		}
	}
	return s / float64(n)
}

// localContrast is the mean absolute difference between horizontal neighbours.
func localContrast(img *image.RGBA) float64 {
	var s float64
	w := img.Bounds().Dx()
	for i := 4; i < len(img.Pix); i += 4 {
		if (i/4)%w == 0 {
			continue
		}
		for c := 0; c < 3; c++ {
			s += math.Abs(float64(img.Pix[i+c]) - float64(img.Pix[i-4+c]))
		}
	}
	return s
}

// mediumContrast is the mean absolute difference between luma and its
// 15x15 box mean (detail at the scale clarity works on).
func mediumContrast(img *image.RGBA) float64 {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	l := measure(img).luma
	var s float64
	n := 0
	for y := 7; y < h-7; y += 2 {
		for x := 7; x < w-7; x += 2 {
			var m float64
			for dy := -7; dy <= 7; dy++ {
				for dx := -7; dx <= 7; dx++ {
					m += l[(y+dy)*w+x+dx]
				}
			}
			s += math.Abs(l[y*w+x] - m/225)
			n++
		}
	}
	return s / float64(n)
}

func TestHSLGreenSat(t *testing.T) {
	// Left half saturated green, right half saturated red, plus a grey strip.
	src := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for y := 0; y < 30; y++ {
		for x := 0; x < 40; x++ {
			c := [3]uint8{40, 170, 50}
			if x >= 20 {
				c = [3]uint8{190, 40, 35}
			}
			if y >= 25 {
				c = [3]uint8{120, 121, 120}
			}
			i := src.PixOffset(x, y)
			copy(src.Pix[i:], c[:])
			src.Pix[i+3] = 255
		}
	}
	out := renderWith(t, src, "hsl_green_sat=-100")
	at := func(img *image.RGBA, x, y int) []uint8 { i := img.PixOffset(x, y); return img.Pix[i : i+3] }
	g := at(out, 5, 5)
	if _, s, _ := colour.RGBToHSV(float32(g[0])/255, float32(g[1])/255, float32(g[2])/255); s > 0.02 {
		t.Errorf("green saturation not removed: %v (sat %.3f)", g, s)
	}
	if r, r0 := at(out, 30, 5), at(src, 30, 5); !slices.Equal(r, r0) {
		t.Errorf("red pixel changed: %v -> %v", r0, r)
	}
	if n, n0 := at(out, 5, 27), at(src, 5, 27); !slices.Equal(n, n0) {
		t.Errorf("near-grey pixel changed: %v -> %v", n0, n)
	}
}

func TestBandWeightsSumToOne(t *testing.T) {
	for h := float32(0); h < 360; h += 0.5 {
		i, j, wi, wj := bandWeights(h)
		if math.Abs(float64(wi+wj-1)) > 1e-6 || wi < 0 || wj < 0 || i == j && wj != 0 {
			t.Fatalf("hue %v: weights %v %v", h, wi, wj)
		}
	}
	// At a band centre the band has full weight.
	for k, b := range HSLBands {
		i, _, wi, _ := bandWeights(b.Centre)
		if i != k || wi != 1 {
			t.Errorf("centre of %s: band %d weight %v", b.Name, i, wi)
		}
	}
}

func TestToneCurvesMonotone(t *testing.T) {
	increasing := func(name string, f func(float64) float64) {
		prev := math.Inf(-1)
		for i := 0; i <= 2000; i++ {
			y := f(float64(i) / 2000)
			if y < prev-1e-9 {
				t.Errorf("%s decreases at x=%v", name, float64(i)/2000)
				return
			}
			prev = y
		}
	}
	for _, ev := range []float32{-3, -1, 0.5, 1, 2.89, 5} {
		f := exposureCurve(ev)
		increasing("exposure", func(x float64) float64 { return float64(f(float32(x))) })
	}
	for _, c := range []float64{-1, -0.5, 0.06, 0.5, 1} {
		increasing("contrast", contrastCurve(c))
	}
	for _, w := range []float64{-1, 0, 1} {
		for _, b := range []float64{-1, 0, 1} {
			increasing("whites/blacks", whitesBlacks(w, b))
		}
	}
	// A spline through monotone points that would overshoot.
	f, err := splineFunc([][2]float64{{0, 0}, {0.1, 0.5}, {0.2, 0.52}, {1, 1}})
	if err != nil {
		t.Fatal(err)
	}
	increasing("curve", f)
}

func TestCurves(t *testing.T) {
	src := testPhoto(64, 48)
	p := NewParams()
	if err := p.SetJSON([]byte(`{"curves":{"rgb":[[0,0],[0.5,0.65],[1,1]]}}`)); err != nil {
		t.Fatal(err)
	}
	out, err := Render(toLinear(src), p)
	if err != nil {
		t.Fatal(err)
	}
	if mean(measure(out).luma) <= mean(measure(src).luma)+0.03 {
		t.Error("lifting the rgb curve did not brighten the image")
	}
	p = NewParams()
	p.SetJSON([]byte(`{"curves":{"b":[[0,0],[1,0.5]]}}`))
	out, _ = Render(toLinear(src), p)
	if mean(measure(out).b) > mean(measure(src).b)*0.6 {
		t.Error("blue curve did not reduce blue")
	}
}

func TestVignette(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for i := range src.Pix {
		src.Pix[i] = 128
	}
	out := renderWith(t, src, "vigAmount=-50")
	centre := out.Pix[out.PixOffset(60, 40)]
	corner := out.Pix[out.PixOffset(1, 1)]
	if centre < 127 || corner > 100 {
		t.Errorf("vignette centre %d corner %d", centre, corner)
	}
}

// noisy returns a mid-grey image with deterministic per-pixel noise.
func noisy(chroma bool) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for i := 0; i < 96*96; i++ {
		n := hashNoise(int32(i), 7, 1) * 20
		m := hashNoise(int32(i), 9, 3) * 20
		v := [3]float32{120 + n, 120 + n, 120 + n}
		if chroma {
			v = [3]float32{120 + n, 120 - n/2 + m/3, 120 + m}
		}
		for c := 0; c < 3; c++ {
			img.Pix[4*i+c] = uint8(v[c])
		}
		img.Pix[4*i+3] = 255
	}
	return img
}

func TestNoiseReduction(t *testing.T) {
	chromaSpread := func(img *image.RGBA) float64 {
		s := measure(img)
		d := make([]float64, len(s.r))
		for i := range d {
			d[i] = s.r[i] - s.b[i]
		}
		return stddev(d)
	}
	src := noisy(true)
	out := renderWith(t, src, "nrColor=50")
	if chromaSpread(out) > chromaSpread(src)*0.5 {
		t.Errorf("nrColor: chroma noise %.4f -> %.4f", chromaSpread(src), chromaSpread(out))
	}
	if d := math.Abs(mean(measure(out).luma) - mean(measure(src).luma)); d > 0.01 {
		t.Errorf("nrColor shifted luminance by %.4f", d)
	}
	src = noisy(false)
	out = renderWith(t, src, "nrLuma=60")
	if stddev(measure(out).luma) > stddev(measure(src).luma)*0.7 {
		t.Errorf("nrLuma: noise %.4f -> %.4f", stddev(measure(src).luma), stddev(measure(out).luma))
	}
}

func TestGrain(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 200, 150))
	for i := range src.Pix {
		src.Pix[i] = 128
	}
	out := renderWith(t, src, "grainAmount=50")
	s := measure(out)
	if stddev(s.luma) < 0.01 || math.Abs(mean(s.luma)-128.0/255) > 0.01 {
		t.Errorf("grain: std %.4f mean %.4f", stddev(s.luma), mean(s.luma))
	}
	if meanSat(out) > 0.01 {
		t.Error("grain is not monochrome")
	}
}

func TestFastMath(t *testing.T) {
	for x := float32(1e-4); x < 100; x *= 1.07 {
		if d := math.Abs(float64(fastLog2(x)) - math.Log2(float64(x))); d > 1e-5 {
			t.Fatalf("fastLog2(%v) error %v", x, d)
		}
	}
	for x := float32(-20); x < 20; x += 0.013 {
		want := math.Exp2(float64(x))
		if d := math.Abs(float64(fastExp2(x))-want) / want; d > 1e-5 {
			t.Fatalf("fastExp2(%v) rel error %v", x, d)
		}
	}
}

func TestGaussianBlurKeepsMean(t *testing.T) {
	for _, sigma := range []float32{0.8, 2.5, 9} {
		p := raster.NewPlane(64, 40)
		for i := range p.Pix {
			p.Pix[i] = float32(i%7) / 7
		}
		b := gaussianBlur(p, sigma)
		var s0, s1 float64
		for i := range p.Pix {
			s0 += float64(p.Pix[i])
			s1 += float64(b.Pix[i])
		}
		if math.Abs(s0-s1)/s0 > 0.01 {
			t.Errorf("sigma %v: mean changed %v -> %v", sigma, s0, s1)
		}
	}
}

func TestParams(t *testing.T) {
	p := NewParams()
	if err := p.SetString("exposure=0.3,temp=-20"); err != nil || p.Get("temp") != -20 {
		t.Fatalf("SetString: %v", err)
	}
	if err := p.SetString("nosuch=1"); err == nil {
		t.Error("unknown name accepted")
	}
	if err := p.SetString("exposure=9"); err == nil {
		t.Error("out-of-range value accepted")
	}
	if err := p.SetJSON([]byte(`{"bogus": 1}`)); err == nil {
		t.Error("unknown JSON name accepted")
	}
	if err := p.SetJSON([]byte(`{"curves": {"x": [[0,0],[1,1]]}}`)); err == nil {
		t.Error("unknown curve accepted")
	}
	if p.Get("grade_blend") != 50 || p.Get("sharpRadius") != 1 {
		t.Error("defaults not set")
	}
}

// BenchmarkRender renders a 12-megapixel synthetic image with a typical
// parameter set (go test -bench Render -cpuprofile cpu.out).
func BenchmarkRender(b *testing.B) {
	src := toLinear(testPhoto(4000, 3000))
	p := NewParams()
	err := p.SetJSON([]byte(`{"exposure":1.3,"contrast":6,"highlights":-10,"shadows":20,"whites":-5,"blacks":-9,
		"temp":-39,"tint":-28,"vibrance":10,"saturation":-4,"vigAmount":-10,"vigMidpoint":40,"vigFeather":75,"nrColor":15,
		"hsl_red_hue":6,"hsl_red_sat":-39,"hsl_orange_hue":10,"hsl_green_lum":-8,"grade_shadow_hue":210,"grade_shadow_sat":10,
		"grade_high_hue":40,"grade_high_sat":8,"grade_blend":60,"grade_balance":-5,
		"curves":{"rgb":[[0,0.02],[0.25,0.235],[0.75,0.77],[1,0.985]]}}`))
	if err != nil {
		b.Fatal(err)
	}
	img := raster.NewImage(src.W, src.H)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(img.Pix, src.Pix)
		if _, err := Render(img, p); err != nil {
			b.Fatal(err)
		}
	}
}
