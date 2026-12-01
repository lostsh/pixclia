package main

import (
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// meanRGB decodes a JPEG or PNG with the standard library (no colour
// management) and returns its mean 8-bit R, G, B.
func meanRGB(t *testing.T, path string) [3]float64 {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var img image.Image
	if filepath.Ext(path) == ".png" {
		img, err = png.Decode(f)
	} else {
		img, err = jpeg.Decode(f)
	}
	if err != nil {
		t.Fatal(err)
	}
	var s [3]float64
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			s[0] += float64(r >> 8)
			s[1] += float64(g >> 8)
			s[2] += float64(bl >> 8)
		}
	}
	n := float64(b.Dx() * b.Dy())
	return [3]float64{s[0] / n, s[1] / n, s[2] / n}
}

// TestJPEGOutputMatchesPNG guards the JPEG output path (render fused with
// the parallel encoder) against the PNG path on every platform CI runs:
// apart from compression, both must hold the same colours, with and
// without edits, and a no-op edit must keep the input's colours.
func TestJPEGOutputMatchesPNG(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jpg")
	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	for y := 0; y < 480; y++ {
		for x := 0; x < 640; x++ {
			img.Set(x, y, color.RGBA{uint8(40 + x/4), uint8(60 + y/3), uint8(200 - x/5), 255})
		}
	}
	f, err := os.Create(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	want := meanRGB(t, in)

	for _, set := range []string{"exposure=0", "temp=5"} {
		var means [2][3]float64
		for i, ext := range []string{".jpg", ".png"} {
			out := filepath.Join(dir, "out"+ext)
			if _, stderr, code := pix(t, "edit", in, "-o", out, "--set", set); code != 0 {
				t.Fatalf("edit %s %s: exit %d: %s", set, ext, code, stderr)
			}
			means[i] = meanRGB(t, out)
		}
		for c := 0; c < 3; c++ {
			if d := math.Abs(means[0][c] - means[1][c]); d > 1.5 {
				t.Errorf("--set %s: channel %d mean JPEG %.2f vs PNG %.2f", set, c, means[0][c], means[1][c])
			}
			if set == "exposure=0" {
				if d := math.Abs(means[0][c] - want[c]); d > 1.5 {
					t.Errorf("no-op edit: channel %d mean %.2f, input %.2f", c, means[0][c], want[c])
				}
			}
		}
	}
}
