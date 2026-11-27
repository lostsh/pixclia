package imageio

import (
	"image"
	"image/color"
	"testing"
)

// TestOrientation checks that each EXIF orientation moves the source
// top-left pixel where the specification says it is displayed.
func TestOrientation(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 3, 2))
	src.SetGray(0, 0, color.Gray{Y: 255})
	// Expected display position of source (0,0) per orientation.
	want := map[int][2]int{1: {0, 0}, 2: {2, 0}, 3: {2, 1}, 4: {0, 1}, 5: {0, 0}, 6: {1, 0}, 7: {1, 2}, 8: {0, 2}}
	for o, p := range want {
		img := ToLinear(src, o)
		if o >= 5 && (img.W != 2 || img.H != 3) {
			t.Fatalf("orientation %d: size %dx%d", o, img.W, img.H)
		}
		if v := img.Pix[3*(p[1]*img.W+p[0])]; v != 1 {
			t.Errorf("orientation %d: pixel not at %v", o, p)
		}
	}
}
