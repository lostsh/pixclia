package analyze

import (
	"math"
	"testing"

	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/raster"
)

// scene builds a synthetic photo: a grey-ish background with a gradient,
// some colour patches and a skin-coloured "face", all scaled by gain and
// tinted by (cr, cb) channel gains to simulate exposure and casts.
func scene(w, h int, gain, cr, cb float32) *raster.Image {
	img := raster.NewImage(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			fx, fy := float32(x)/float32(w), float32(y)/float32(h)
			r, g, b := 0.05+0.5*fx, 0.05+0.5*fx, 0.05+0.5*fx // neutral ramp
			switch {
			case fx > 0.4 && fx < 0.6 && fy > 0.2 && fy < 0.5: // face
				r, g, b = 0.45, 0.25, 0.17
			case fy > 0.8 && fx < 0.3:
				r, g, b = 0.05, 0.3, 0.06 // green
			case fy > 0.8 && fx > 0.7:
				r, g, b = 0.04, 0.08, 0.4 // blue
			}
			// a little deterministic texture
			t := float32((x*7+y*13)%5) * 0.004
			i := 3 * (y*w + x)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2] = (r+t)*gain*cr, (g+t)*gain, (b+t)*gain*cb
		}
	}
	return img
}

func TestAnalyzeReport(t *testing.T) {
	dark := Analyze(scene(320, 240, 0.25, 1, 1), Options{})
	bright := Analyze(scene(320, 240, 1, 1, 1), Options{})
	if !(dark.KeyEV < bright.KeyEV-1.5) {
		t.Errorf("key EV dark %g bright %g", dark.KeyEV, bright.KeyEV)
	}
	if len(dark.Hints) == 0 || dark.Luma.P50 >= bright.Luma.P50 {
		t.Errorf("dark: hints %v p50 %g", dark.Hints, dark.Luma.P50)
	}
	warm := Analyze(scene(320, 240, 1, 1.3, 0.7), Options{NoSkin: true})
	cool := Analyze(scene(320, 240, 1, 0.8, 1.3), Options{NoSkin: true})
	if !(warm.Cast.B > 8 && cool.Cast.B < -3) {
		t.Errorf("cast b* warm %g cool %g", warm.Cast.B, cool.Cast.B)
	}
	if warm.Cast.GreyWorld[0] <= 1 || cool.Cast.GreyWorld[2] <= 1 {
		t.Errorf("grey world %v %v", warm.Cast.GreyWorld, cool.Cast.GreyWorld)
	}
	if len(bright.Dominant) == 0 || bright.Dominant[0].Share <= 0 {
		t.Errorf("dominant %v", bright.Dominant)
	}
	var sum float64
	for _, v := range bright.Luma.Hist {
		sum += v
	}
	if math.Abs(sum-1) > 0.01 {
		t.Errorf("histogram sums to %g", sum)
	}
	// The face is detected near where it was drawn.
	if s := bright.Skin; s == nil || s.Box[0] > 0.45 || s.Box[2] < 0.55 || s.Box[1] > 0.25 {
		t.Errorf("skin %+v", bright.Skin)
	}
	// Determinism.
	again := Analyze(scene(320, 240, 1, 1, 1), Options{})
	if again.Dominant[0] != bright.Dominant[0] || again.Detail != bright.Detail {
		t.Error("analysis not deterministic")
	}
}

func TestNoiseEstimate(t *testing.T) {
	flat := raster.NewImage(200, 200)
	noisy := raster.NewImage(200, 200)
	seed := uint32(1)
	for i := range flat.Pix {
		flat.Pix[i] = 0.2
		seed = seed*1664525 + 1013904223
		n := (float32(seed>>8)/float32(1<<24) - 0.5) * 0.08
		noisy.Pix[i] = colour.ToLinear(colour.ToGamma(0.2) + n)
	}
	a, b := Analyze(flat, Options{NoSkin: true}), Analyze(noisy, Options{NoSkin: true})
	if a.Detail.Noise > 0.5 || b.Detail.Noise < 2 {
		t.Errorf("noise flat %g noisy %g", a.Detail.Noise, b.Detail.Noise)
	}
}

func TestAutoHitsTargets(t *testing.T) {
	img := scene(240, 180, 0.3, 1.25, 0.75) // dark and warm
	face := [4]float64{0.4, 0.2, 0.6, 0.5}
	res, err := Auto(img, AutoOptions{Look: "neutral", Face: &face})
	if err != nil {
		t.Fatal(err)
	}
	if res.Skin == nil || res.After.Skin == nil {
		t.Fatal("skin not used")
	}
	if d := math.Abs(res.After.Skin.L - res.Targets.SkinL); d > 0.03 {
		t.Errorf("skin L %g target %g (%+v)", res.After.Skin.L, res.Targets.SkinL, res.Solved)
	}
	if res.Solved["exposure"] <= 0 {
		t.Errorf("exposure %g for a dark photo", res.Solved["exposure"])
	}
	if res.Params["exposure"] == nil || res.Renders < 20 {
		t.Errorf("params %v renders %d", res.Params, res.Renders)
	}
	// Without a face: frame median target, and determinism.
	r1, err := Auto(img, AutoOptions{Look: "natural"})
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := Auto(img, AutoOptions{Look: "natural"})
	if math.Abs(r1.After.Frame.P50-r1.Targets.FrameL) > 0.04 {
		t.Errorf("frame p50 %g target %g", r1.After.Frame.P50, r1.Targets.FrameL)
	}
	if r1.Solved["temp"] >= 0 {
		t.Errorf("temp %g for a warm photo", r1.Solved["temp"])
	}
	for k, v := range r1.Solved {
		if r2.Solved[k] != v {
			t.Fatal("auto not deterministic")
		}
	}
	if _, err := Auto(img, AutoOptions{Look: "nope"}); err == nil {
		t.Error("unknown look accepted")
	}
}

func TestHueDiff(t *testing.T) {
	if d := HueDiff(350, 10); d != -20 {
		t.Errorf("HueDiff(350,10) = %g", d)
	}
	if d := HueDiff(10, 350); d != 20 {
		t.Errorf("HueDiff(10,350) = %g", d)
	}
}
