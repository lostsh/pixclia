package jpegx

import (
	"bytes"
	"image"
	"image/color"
	"testing"
)

// TestRestartMarkersAnyWorkerCount decodes files with restart markers (as
// rawroom's own encoder writes them) on 1, 2 and 8 workers: every scale
// and subsampling must give the same pixels. One worker used to ignore
// the markers and garble everything after the first interval, which is
// what a single-CPU machine runs.
func TestRestartMarkersAnyWorkerCount(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 333, 257))
	for y := 0; y < 257; y++ {
		for x := 0; x < 333; x++ {
			src.Set(x, y, color.RGBA{uint8(x * 3), uint8(y*2 + x/5), uint8(255 - y), 255})
		}
	}
	for _, sub := range []Subsampling{Subsample420, Subsample422, Subsample444} {
		var buf bytes.Buffer
		if err := Encode(&buf, src, &EncodeOptions{Quality: 90, Subsampling: sub}); err != nil {
			t.Fatal(err)
		}
		info, err := DecodeInfo(buf.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if info.RestartInterval == 0 {
			t.Fatalf("subsampling %d: encoder wrote no restart markers", sub)
		}
		for _, scale := range []int{1, 2, 8} {
			var ref *image.RGBA
			for _, workers := range []int{8, 2, 1} {
				img, _, err := Decode(buf.Bytes(), &Options{Workers: workers, ScaleDenom: scale})
				if err != nil {
					t.Fatal(err)
				}
				got := image.NewRGBA(img.Bounds())
				for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
					for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
						got.Set(x, y, img.At(x, y))
					}
				}
				if ref == nil {
					ref = got
					continue
				}
				if !bytes.Equal(ref.Pix, got.Pix) {
					t.Errorf("subsampling %d, scale 1/%d: %d workers differ from 8", sub, scale, workers)
				}
			}
		}
	}
}
