package jpegx

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests compare with libjpeg-turbo through ImageMagick and libvips
// when they are installed, and are skipped otherwise.

func needTool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not installed", name)
	}
	// On Windows, "convert" is the system's FAT-to-NTFS tool, not ImageMagick.
	if name == "convert" {
		if out, _ := exec.Command(name, "-version").Output(); !strings.Contains(string(out), "ImageMagick") {
			t.Skip("convert is not ImageMagick")
		}
	}
}

// decodeWithTool decodes a JPEG with ImageMagick (libjpeg-turbo, fancy
// upsampling), optionally with libjpeg DCT scaling via jpeg:size.
func decodeWithTool(t *testing.T, path string, size string) image.Image {
	t.Helper()
	needTool(t, "convert")
	args := []string{}
	if size != "" {
		args = append(args, "-define", "jpeg:size="+size)
	}
	args = append(args, path, "png:-")
	out, err := exec.Command("convert", args...).Output()
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	m, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// makeWithTool writes src as a JPEG with ImageMagick and extra options.
func makeWithTool(t *testing.T, src image.Image, path string, opts ...string) {
	t.Helper()
	needTool(t, "convert")
	var buf bytes.Buffer
	png.Encode(&buf, src)
	args := append([]string{"png:-"}, opts...)
	cmd := exec.Command("convert", append(args, path)...)
	cmd.Stdin = &buf
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("convert: %v %s", err, out)
	}
}

// TestMatchesLibjpeg compares fancy upsampling and DCT scaling with
// libjpeg-turbo.
func TestMatchesLibjpeg(t *testing.T) {
	needTool(t, "convert")
	dir := t.TempDir()
	var files []string
	for _, sub := range []string{"4:2:0", "4:2:2", "4:4:0", "4:4:4"} {
		f := filepath.Join(dir, "s"+sub[2:3]+sub[4:5]+".jpg")
		makeWithTool(t, smoothImage(301, 203), f, "-sampling-factor", sub, "-quality", "85")
		files = append(files, f)
	}
	if pat := os.Getenv("RAWROOM_JPEGS"); pat != "" {
		more, _ := filepath.Glob(pat)
		files = append(files, more...)
	}
	for _, f := range files {
		data, _ := os.ReadFile(f)
		got, _, err := Decode(data, &Options{KeepOrientation: true})
		if err != nil {
			t.Fatal(err)
		}
		md, mean := maxDiff(t, got, decodeWithTool(t, f, ""))
		t.Logf("%-50s full: max %d mean %.3f", filepath.Base(f), md, mean)
		if mean > 0.5 {
			t.Errorf("%s: mean diff vs libjpeg %.3f", f, mean)
		}
		for _, den := range []int{2, 4, 8} {
			got, _, err := Decode(data, &Options{KeepOrientation: true, ScaleDenom: den})
			if err != nil {
				t.Fatal(err)
			}
			b := got.Bounds()
			ref := decodeWithTool(t, f, fmt.Sprintf("%dx%d", b.Dx(), b.Dy()))
			if ref.Bounds().Size() != b.Size() {
				t.Logf("1/%d: libjpeg size %v vs %v", den, ref.Bounds().Size(), b.Size())
				continue
			}
			md, mean := maxDiff(t, got, ref)
			t.Logf("%-50s 1/%d: max %d mean %.3f", filepath.Base(f), den, md, mean)
			if mean > 3 {
				t.Errorf("%s 1/%d: mean diff vs libjpeg %.3f", f, den, mean)
			}
		}
	}
}

// smoothImage is a photo-like image without pixel noise.
func smoothImage(w, h int) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := m.PixOffset(x, y)
			m.Pix[i] = uint8(x * 255 / max(w-1, 1))
			m.Pix[i+1] = uint8(y * 255 / max(h-1, 1))
			m.Pix[i+2] = uint8(128 + 100*((x/40+y/30)%2))
			m.Pix[i+3] = 255
		}
	}
	return m
}
