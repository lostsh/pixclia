package colour

import (
	"math"
	"testing"
)

func TestSRGBRoundTrip(t *testing.T) {
	for i := 0; i <= 1000; i++ {
		v := float64(i) / 1000
		if got := LinearToSRGB(SRGBToLinear(v)); math.Abs(got-v) > 1e-9 {
			t.Fatalf("round trip %v -> %v", v, got)
		}
		if got := ToGamma(ToLinear(float32(v))); math.Abs(float64(got)-v) > 2e-4 {
			t.Fatalf("LUT round trip %v -> %v", v, got)
		}
	}
	for i := 0; i < 256; i++ {
		back := math.Round(LinearToSRGB(float64(Decode8[i])) * 255)
		if int(back) != i {
			t.Fatalf("8-bit code %d -> %v", i, back)
		}
	}
}

func TestHSVRoundTrip(t *testing.T) {
	for r := float32(0); r <= 1; r += 0.05 {
		for g := float32(0); g <= 1; g += 0.05 {
			for b := float32(0); b <= 1; b += 0.05 {
				h, s, v := RGBToHSV(r, g, b)
				r2, g2, b2 := HSVToRGB(h, s, v)
				if d := max(abs32(r-r2), abs32(g-g2), abs32(b-b2)); d > 1e-5 {
					t.Fatalf("HSV round trip %v %v %v -> %v %v %v", r, g, b, r2, g2, b2)
				}
			}
		}
	}
	if h, _, _ := RGBToHSV(0, 1, 0); h != 120 {
		t.Fatalf("green hue = %v", h)
	}
}

func TestLabRoundTrip(t *testing.T) {
	for r := 0.0; r <= 1; r += 0.1 {
		for g := 0.0; g <= 1; g += 0.1 {
			for b := 0.0; b <= 1; b += 0.1 {
				l, a, bb := LinearToLab(r, g, b)
				r2, g2, b2 := LabToLinear(l, a, bb)
				if d := math.Max(math.Abs(r-r2), math.Max(math.Abs(g-g2), math.Abs(b-b2))); d > 1e-6 {
					t.Fatalf("Lab round trip %v %v %v -> %v %v %v", r, g, b, r2, g2, b2)
				}
			}
		}
	}
	if l, a, b := LinearToLab(1, 1, 1); math.Abs(l-100) > 1e-3 || math.Abs(a) > 1e-3 || math.Abs(b) > 1e-3 {
		t.Fatalf("white Lab = %v %v %v", l, a, b)
	}
}

func TestSplineThroughPoints(t *testing.T) {
	pts := [][2]float64{{0, 0.02}, {0.25, 0.235}, {0.75, 0.77}, {1, 0.985}}
	s, err := NewSpline(pts)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pts {
		if got := s.Eval(p[0]); math.Abs(got-p[1]) > 1e-12 {
			t.Fatalf("spline(%v) = %v, want %v", p[0], got, p[1])
		}
	}
	// Two points give a straight line.
	line, _ := NewSpline([][2]float64{{0, 0}, {1, 1}})
	if got := line.Eval(0.37); math.Abs(got-0.37) > 1e-12 {
		t.Fatalf("identity spline = %v", got)
	}
	if _, err := NewSpline([][2]float64{{0.5, 0.5}}); err == nil {
		t.Fatal("single point accepted")
	}
}

func abs32(x float32) float32 {
	if x < 0 {
		return -x
	}
	return x
}
