package jpegx

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// testImage is a synthetic photo-like pattern: smooth gradients, hard
// edges and noise, so every DCT frequency and both chroma planes are
// exercised.
func testImage(w, h int, seed int64) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(seed))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := x * 255 / max(w-1, 1)
			g := y * 255 / max(h-1, 1)
			b := (x*7 + y*13) % 256
			if (x/5+y/3)%4 == 0 {
				r, b = b, r
			}
			n := rng.Intn(40) - 20
			i := m.PixOffset(x, y)
			m.Pix[i] = uint8(min(max(r+n, 0), 255))
			m.Pix[i+1] = uint8(min(max(g-n, 0), 255))
			m.Pix[i+2] = uint8(min(max(b+n/2, 0), 255))
			m.Pix[i+3] = 255
		}
	}
	return m
}

// toRGBA converts any decoded image to RGBA.
func toRGBA(m image.Image) *image.RGBA {
	if r, ok := m.(*image.RGBA); ok {
		return r
	}
	b := m.Bounds()
	r := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(r, r.Bounds(), m, b.Min, draw.Src)
	return r
}

// maxDiff returns the largest per-channel difference and the mean
// absolute difference of two equally sized images.
func maxDiff(t *testing.T, a, b image.Image) (int, float64) {
	t.Helper()
	ra, rb := toRGBA(a), toRGBA(b)
	if ra.Bounds().Size() != rb.Bounds().Size() {
		t.Fatalf("size %v vs %v", ra.Bounds().Size(), rb.Bounds().Size())
	}
	md, sum := 0, 0
	for i := range ra.Pix {
		if i%4 == 3 {
			continue
		}
		d := int(ra.Pix[i]) - int(rb.Pix[i])
		if d < 0 {
			d = -d
		}
		md = max(md, d)
		sum += d
	}
	return md, float64(sum) / float64(len(ra.Pix)*3/4)
}

func stdDecode(t *testing.T, data []byte) image.Image {
	t.Helper()
	m, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestMatchesStdlib420 checks bit-exactness against image/jpeg (with
// nearest chroma, which is what image/jpeg does) on many sizes.
func TestMatchesStdlib420(t *testing.T) {
	sizes := [][2]int{{1, 1}, {2, 3}, {7, 9}, {8, 8}, {15, 17}, {16, 16}, {33, 17}, {17, 33}, {100, 75}, {257, 129}}
	for _, sz := range sizes {
		for _, q := range []int{10, 75, 100} {
			var buf bytes.Buffer
			src := testImage(sz[0], sz[1], int64(sz[0]*sz[1]))
			if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: q}); err != nil {
				t.Fatal(err)
			}
			want := stdDecode(t, buf.Bytes())
			for _, workers := range []int{1, 8} {
				got, _, err := Decode(buf.Bytes(), &Options{NearestChroma: true, Workers: workers})
				if err != nil {
					t.Fatal(err)
				}
				if md, _ := maxDiff(t, got, want); md != 0 {
					t.Errorf("%dx%d q%d workers %d: max diff %d", sz[0], sz[1], q, workers, md)
				}
			}
		}
		// Fancy upsampling differs from replication only near chroma
		// edges, so on a smooth image it must stay close on average (the
		// noisy pattern above has 1-3 pixel chroma detail where the two
		// legitimately differ; TestMatchesLibjpeg checks fancy exactly).
		if sz[0] < 100 {
			continue // too small for "smooth": chroma steps dominate
		}
		var buf bytes.Buffer
		jpeg.Encode(&buf, smoothImage(sz[0], sz[1]), &jpeg.Options{Quality: 90})
		got, _, err := Decode(buf.Bytes(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, mean := maxDiff(t, got, stdDecode(t, buf.Bytes())); mean > 2.5 {
			t.Errorf("%dx%d fancy: mean diff %.2f", sz[0], sz[1], mean)
		}
	}
}

// TestGray checks grayscale files.
func TestGray(t *testing.T) {
	for _, sz := range [][2]int{{1, 1}, {9, 7}, {64, 33}} {
		g := image.NewGray(image.Rect(0, 0, sz[0], sz[1]))
		src := testImage(sz[0], sz[1], 3)
		draw.Draw(g, g.Bounds(), src, image.Point{}, draw.Src)
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, g, &jpeg.Options{Quality: 90}); err != nil {
			t.Fatal(err)
		}
		got, info, err := Decode(buf.Bytes(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if info.ColorSpace != "Gray" {
			t.Errorf("colour space %q", info.ColorSpace)
		}
		if md, _ := maxDiff(t, got, stdDecode(t, buf.Bytes())); md != 0 {
			t.Errorf("%v: max diff %d", sz, md)
		}
	}
}

// TestFixtures decodes the files in testdata (made with ImageMagick:
// progressive, 4:4:4/4:2:2/4:4:0, restart intervals, CMYK) and compares
// them with image/jpeg.
func TestFixtures(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.jpg")
	if len(files) == 0 {
		t.Skip("no fixtures")
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		want := stdDecode(t, data)
		for _, workers := range []int{1, 8} {
			got, _, err := Decode(data, &Options{NearestChroma: true, KeepOrientation: true, Workers: workers})
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			if md, _ := maxDiff(t, got, want); md > 0 {
				t.Errorf("%s workers %d: max diff %d", filepath.Base(f), workers, md)
			}
		}
	}
}

// TestScaled checks DCT-domain scaling of a grayscale image against a
// box-filtered full decode: 1/2 and 1/4 average the full IDCT output and
// 1/8 is the block mean, so they agree up to rounding.
func TestScaled(t *testing.T) {
	const w, h = 203, 117
	g := image.NewGray(image.Rect(0, 0, w, h))
	draw.Draw(g, g.Bounds(), testImage(w, h, 9), image.Point{}, draw.Src)
	var buf bytes.Buffer
	jpeg.Encode(&buf, g, &jpeg.Options{Quality: 90})
	full, _, err := Decode(buf.Bytes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	fr := full.(*image.Gray)
	for _, den := range []int{2, 4, 8} {
		got, _, err := Decode(buf.Bytes(), &Options{ScaleDenom: den})
		if err != nil {
			t.Fatal(err)
		}
		b := got.Bounds()
		if b.Dx() != (w+den-1)/den || b.Dy() != (h+den-1)/den {
			t.Fatalf("1/%d: size %v", den, b.Size())
		}
		sm := got.(*image.Gray)
		worst := 0.0
		for y := 0; y < h/den; y++ {
			for x := 0; x < w/den; x++ {
				acc := 0
				for yy := 0; yy < den; yy++ {
					for xx := 0; xx < den; xx++ {
						acc += int(fr.GrayAt(x*den+xx, y*den+yy).Y)
					}
				}
				d := float64(acc)/float64(den*den) - float64(sm.GrayAt(x, y).Y)
				worst = max(worst, d, -d)
			}
		}
		// 1/8 uses the unclamped block mean, the others clamp first.
		if worst > 1 && den != 8 || worst > 4 {
			t.Errorf("1/%d: max diff vs box filter %.2f", den, worst)
		}
	}
}

// TestMaxDim checks the automatic scale choice.
func TestMaxDim(t *testing.T) {
	var buf bytes.Buffer
	jpeg.Encode(&buf, testImage(400, 300, 1), nil)
	for _, c := range []struct{ max, w int }{{0, 400}, {400, 400}, {399, 400}, {200, 200}, {150, 200}, {50, 50}, {10, 50}} {
		m, _, err := Decode(buf.Bytes(), &Options{MaxDim: c.max})
		if err != nil {
			t.Fatal(err)
		}
		if m.Bounds().Dx() != c.w {
			t.Errorf("MaxDim %d: width %d, want %d", c.max, m.Bounds().Dx(), c.w)
		}
	}
}

// TestOrientation checks that the EXIF orientation is applied.
func TestOrientationApplied(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 32, 16))
	for i := range src.Pix {
		src.Pix[i] = 0
		if i%4 == 3 {
			src.Pix[i] = 255
		}
	}
	// A white 8x8 block in the top-left corner.
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			src.Set(x, y, color.White)
		}
	}
	for o := 1; o <= 8; o++ {
		var buf bytes.Buffer
		if err := Encode(&buf, src, &EncodeOptions{Quality: 95, EXIF: exifOrientation(o)}); err != nil {
			t.Fatal(err)
		}
		m, info, err := Decode(buf.Bytes(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if info.Orientation != o {
			t.Fatalf("orientation %d read as %d", o, info.Orientation)
		}
		want := map[int][2]int{1: {0, 0}, 2: {31, 0}, 3: {31, 15}, 4: {0, 15}, 5: {0, 0}, 6: {15, 0}, 7: {15, 31}, 8: {0, 31}}[o]
		r := m.(*image.RGBA)
		if c := r.RGBAAt(want[0], want[1]); c.R < 200 {
			t.Errorf("orientation %d: corner %v not white (%v)", o, want, c)
		}
		lin, _, err := DecodeLinear(buf.Bytes(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if lin.W != r.Bounds().Dx() || lin.Pix[3*(want[1]*lin.W+want[0])] < 0.6 {
			t.Errorf("linear orientation %d wrong", o)
		}
	}
}

// exifOrientation builds a minimal little-endian TIFF with tag 0x0112.
func exifOrientation(o int) []byte {
	return []byte{'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 0x01, 3, 0, 1, 0, 0, 0, byte(o), 0, 0, 0, 0, 0, 0, 0}
}

// TestTruncated checks that damaged files do not panic.
func TestTruncated(t *testing.T) {
	var buf bytes.Buffer
	jpeg.Encode(&buf, testImage(64, 48, 2), nil)
	data := buf.Bytes()
	for n := 0; n < len(data); n += 37 {
		Decode(data[:n], nil)
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 200; i++ {
		d := append([]byte(nil), data...)
		for j := 0; j < 5; j++ {
			d[600+rng.Intn(len(d)-600)] = byte(rng.Intn(256))
		}
		Decode(d, nil)
	}
}

// TestRealPhotos compares against image/jpeg on camera JPEGs listed in
// $RAWROOM_JPEGS (a glob); skipped when unset.
func TestRealPhotos(t *testing.T) {
	pat := os.Getenv("RAWROOM_JPEGS")
	if pat == "" {
		t.Skip("RAWROOM_JPEGS not set")
	}
	files, _ := filepath.Glob(pat)
	for _, f := range files {
		data, _ := os.ReadFile(f)
		want, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			t.Logf("%s: stdlib: %v", f, err)
			continue
		}
		got, _, err := Decode(data, &Options{NearestChroma: true, KeepOrientation: true})
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		md, mean := maxDiff(t, got, want)
		fmt.Printf("%-60s max %d mean %.4f\n", filepath.Base(f), md, mean)
		if md > 1 {
			t.Errorf("%s: max diff %d", f, md)
		}
	}
}
