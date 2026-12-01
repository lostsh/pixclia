package geom

import (
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/lostsh/rawroom/internal/raster"
)

// ramp returns an image whose red channel encodes x and green encodes y,
// so every pixel's origin can be checked after an operation.
func ramp(w, h int) *raster.Image {
	img := raster.NewImage(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := 3 * (y*w + x)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2] = float32(x), float32(y), 1
		}
	}
	return img
}

func at(img *raster.Image, x, y int) (float32, float32) {
	i := 3 * (y*img.W + x)
	return img.Pix[i], img.Pix[i+1]
}

func TestRotateFlip(t *testing.T) {
	src := ramp(4, 3)
	r := Rotate(src, 90)
	if r.W != 3 || r.H != 4 {
		t.Fatalf("rotate 90 size %dx%d", r.W, r.H)
	}
	// Clockwise: the bottom-left source pixel (0,2) ends up top-left.
	if x, y := at(r, 0, 0); x != 0 || y != 2 {
		t.Errorf("rotate 90 top-left came from (%g,%g)", x, y)
	}
	if x, y := at(Rotate(src, 270), 0, 0); x != 3 || y != 0 {
		t.Errorf("rotate 270 top-left came from (%g,%g)", x, y)
	}
	if x, y := at(Rotate(src, 180), 0, 0); x != 3 || y != 2 {
		t.Errorf("rotate 180 top-left came from (%g,%g)", x, y)
	}
	// Four quarter turns are the identity.
	q := src
	for range 4 {
		q = Rotate(q, 90)
	}
	for i := range src.Pix {
		if q.Pix[i] != src.Pix[i] {
			t.Fatal("4×90° is not the identity")
		}
	}
	f := Flip(ramp(4, 3), true, true)
	if x, y := at(f, 0, 0); x != 3 || y != 2 {
		t.Errorf("flip hv top-left came from (%g,%g)", x, y)
	}
}

func TestCrop(t *testing.T) {
	src := ramp(100, 50)
	c := &Crop{Rect: &[4]float64{0.1, 0.2, 0.5, 1}}
	r, err := c.Resolve(100, 50)
	if err != nil || r != (Rect{10, 10, 40, 40}) {
		t.Fatalf("rect %+v %v", r, err)
	}
	out := CropRect(src, r)
	if x, y := at(out, 0, 0); x != 10 || y != 10 {
		t.Errorf("crop origin (%g,%g)", x, y)
	}
	r, _ = (&Crop{Aspect: "1:1"}).Resolve(100, 50)
	if r != (Rect{25, 0, 50, 50}) {
		t.Errorf("aspect 1:1 %+v", r)
	}
	r, _ = (&Crop{Px: &[4]int{10, 5, 20, 10}, Aspect: "1:1"}).Resolve(100, 50)
	if r != (Rect{15, 5, 10, 10}) {
		t.Errorf("px + aspect %+v", r)
	}
	if _, err := (&Crop{Px: &[4]int{90, 0, 20, 10}}).Resolve(100, 50); err == nil {
		t.Error("crop outside the image accepted")
	}
	if err := (&Crop{Rect: &[4]float64{0.5, 0, 0.4, 1}}).Validate(); err == nil {
		t.Error("inverted rect accepted")
	}
}

func TestResizeSizes(t *testing.T) {
	cases := []struct {
		spec   string
		w, h   int
		ow, oh int
	}{
		{"2000", 4000, 3000, 2000, 1500},
		{"2000", 1000, 500, 1000, 500}, // no upscale by default
		{"2000!", 1000, 500, 2000, 1000},
		{"800x800", 4000, 3000, 800, 600},
		{"800x", 4000, 3000, 800, 600},
		{"x300", 4000, 3000, 400, 300},
		{"50%", 4000, 3000, 2000, 1500},
		{"800x800^", 4000, 3000, 800, 800},
	}
	for _, c := range cases {
		r, err := ParseResize(c.spec)
		if err != nil {
			t.Fatal(c.spec, err)
		}
		ow, oh, _, err := r.Size(c.w, c.h)
		if err != nil || ow != c.ow || oh != c.oh {
			t.Errorf("%s on %dx%d: %dx%d %v, want %dx%d", c.spec, c.w, c.h, ow, oh, err, c.ow, c.oh)
		}
	}
	for _, bad := range []string{"", "abc", "0x0", "-5"} {
		if _, err := ParseResize(bad); err == nil {
			t.Errorf("ParseResize(%q) accepted", bad)
		}
	}
	// Cover through Spec.Apply gives the exact box.
	s := Spec{Resize: &Resize{Width: 30, Height: 30, Fit: "cover"}}
	out, err := s.Apply(ramp(120, 60))
	if err != nil || out.W != 30 || out.H != 30 {
		t.Fatalf("cover: %v %dx%d", err, out.W, out.H)
	}
}

// TestResizeKeepsMeanAndFlat checks that every filter preserves a flat
// field exactly and the mean of a fine pattern (linear-light averaging).
func TestResizeKeepsMeanAndFlat(t *testing.T) {
	for _, f := range []string{"lanczos", "bilinear", "box"} {
		flat := raster.NewImage(97, 61)
		for i := range flat.Pix {
			flat.Pix[i] = 0.25
		}
		for _, sz := range [][2]int{{40, 25}, {13, 9}, {200, 130}} {
			out := ResizeWith(flat, sz[0], sz[1], f)
			for _, v := range out.Pix {
				if math.Abs(float64(v-0.25)) > 1e-5 {
					t.Fatalf("%s %v: flat field changed to %g", f, sz, v)
				}
			}
		}
		// Checkerboard 0/1 downscaled 10× averages to 0.5.
		cb := raster.NewImage(400, 300)
		for y := 0; y < 300; y++ {
			for x := 0; x < 400; x++ {
				if (x+y)%2 == 0 {
					i := 3 * (y*400 + x)
					cb.Pix[i], cb.Pix[i+1], cb.Pix[i+2] = 1, 1, 1
				}
			}
		}
		out := ResizeWith(cb, 40, 30, f)
		for _, v := range out.Pix {
			if math.Abs(float64(v-0.5)) > 0.02 {
				t.Fatalf("%s: checkerboard averaged to %g", f, v)
			}
		}
	}
}

func TestResizeKeepsPosition(t *testing.T) {
	// A smooth horizontal ramp keeps its value at the same relative
	// position: the sampling grid is centred, not shifted.
	src := ramp(300, 10)
	out := ResizeWith(src, 100, 10, "lanczos")
	for x := 5; x < 95; x++ {
		want := (float32(x)+0.5)*3 - 0.5
		if got, _ := at(out, x, 5); math.Abs(float64(got-want)) > 0.05 {
			t.Fatalf("x=%d: %g want %g", x, got, want)
		}
	}
}

func TestStraighten(t *testing.T) {
	w, h := StraightenSize(1000, 500, 5)
	if w >= 1000 || h >= 500 || math.Abs(float64(w)/float64(h)-2) > 0.01 {
		t.Fatalf("straighten size %dx%d", w, h)
	}
	// Every output pixel must come from inside the source: with a constant
	// image and the crop, no edge clamping can show as a different value.
	src := raster.NewImage(300, 200)
	for i := range src.Pix {
		src.Pix[i] = 0.5
	}
	out := Straighten(src, 7)
	for _, v := range out.Pix {
		if math.Abs(float64(v-0.5)) > 1e-5 {
			t.Fatalf("straighten value %g", v)
		}
	}
	// A tiny angle on the coordinate ramp keeps the centre in place.
	r := Straighten(ramp(201, 101), 0.5)
	x, y := at(r, r.W/2, r.H/2)
	if math.Abs(float64(x)-100) > 1 || math.Abs(float64(y)-50) > 1 {
		t.Errorf("centre moved to (%g,%g)", x, y)
	}
}

func TestSpecValidateAndHint(t *testing.T) {
	bad := []Spec{{Rotate: 45}, {Flip: "x"}, {Angle: 60}, {Crop: &Crop{}}, {Resize: &Resize{}}}
	for _, s := range bad {
		if err := s.Validate(); err == nil {
			t.Errorf("%+v accepted", s)
		}
	}
	s := Spec{Crop: &Crop{Rect: &[4]float64{0, 0, 0.5, 0.5}}, Resize: &Resize{Long: 1000}}
	if h := s.LoadHint(6000, 4000); h != 2000 {
		t.Errorf("hint %d want 2000", h)
	}
	if h := (&Spec{Resize: &Resize{Long: 1000}, Crop: &Crop{Px: &[4]int{0, 0, 10, 10}}}).LoadHint(6000, 4000); h != 0 {
		t.Errorf("pixel crop hint %d want 0", h)
	}
}

func TestDrawText(t *testing.T) {
	for i, g := range font5x7 {
		empty := g == [5]byte{}
		if empty != (i == 0) {
			t.Errorf("glyph %q empty=%v", rune(i+32), empty)
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, 40, 10))
	DrawText(img, 0, 0, "I", 1, color.RGBA{255, 255, 255, 255})
	// 'I' has its vertical bar in column 2, rows 0..6.
	for y := 0; y < 7; y++ {
		if img.RGBAAt(2, y).R != 255 {
			t.Fatalf("missing bar pixel at row %d", y)
		}
	}
	if img.RGBAAt(0, 3).R != 0 {
		t.Error("unexpected pixel")
	}
	if s := FitText("P1120341_natural_final.jpg", 60, 1); len(s) != 10 || s[4:7] != "..." {
		t.Errorf("FitText %q", s)
	}
}

func BenchmarkResize24MPto2048(b *testing.B) {
	src := raster.NewImage(6000, 4000)
	for i := range src.Pix {
		src.Pix[i] = float32(i%251) / 251
	}
	b.ResetTimer()
	for b.Loop() {
		ResizeWith(src, 2048, 1365, "lanczos")
	}
}
