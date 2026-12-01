package jpegx

import (
	"bytes"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// psnr of two RGB images.
func psnr(t *testing.T, a, b image.Image) float64 {
	ra, rb := toRGBA(a), toRGBA(b)
	var se float64
	n := 0
	for i := range ra.Pix {
		if i%4 == 3 {
			continue
		}
		d := float64(ra.Pix[i]) - float64(rb.Pix[i])
		se += d * d
		n++
	}
	if se == 0 {
		return 99
	}
	return 10 * math.Log10(255*255/(se/float64(n)))
}

// TestEncodeMatchesStdlib checks that at 4:2:0 the quantised coefficients
// equal image/jpeg's (same colour conversion, chroma averaging, FDCT,
// tables and rounding), so both files decode to identical pixels whatever
// the Huffman tables and restart layout.
func TestEncodeMatchesStdlib(t *testing.T) {
	for _, sz := range [][2]int{{1, 1}, {7, 9}, {16, 16}, {33, 17}, {100, 75}, {257, 129}} {
		src := testImage(sz[0], sz[1], 7)
		for _, q := range []int{1, 30, 75, 95, 100} {
			var want bytes.Buffer
			jpeg.Encode(&want, src, &jpeg.Options{Quality: q})
			for _, o := range []EncodeOptions{
				{Quality: q, Subsampling: Subsample420},
				{Quality: q, Subsampling: Subsample420, OptimizeHuffman: true},
				{Quality: q, Subsampling: Subsample420, RestartRows: -1, Workers: 1},
				{Quality: q, Subsampling: Subsample420, RestartRows: 3, OptimizeHuffman: true},
			} {
				var got bytes.Buffer
				if err := Encode(&got, src, &o); err != nil {
					t.Fatal(err)
				}
				if md, _ := maxDiff(t, stdDecode(t, got.Bytes()), stdDecode(t, want.Bytes())); md != 0 {
					t.Errorf("%v q%d %+v: decoded max diff %d", sz, q, o, md)
				}
			}
		}
	}
}

// TestEncodeRoundTrip covers every subsampling, gray and 16-bit input.
func TestEncodeRoundTrip(t *testing.T) {
	src := smoothImage(301, 203)
	for _, sub := range []Subsampling{Subsample420, Subsample422, Subsample444, SubsampleAuto} {
		for _, opt := range []bool{false, true} {
			var buf bytes.Buffer
			if err := Encode(&buf, src, &EncodeOptions{Quality: 90, Subsampling: sub, OptimizeHuffman: opt}); err != nil {
				t.Fatal(err)
			}
			p := psnr(t, stdDecode(t, buf.Bytes()), src)
			ours, _, err := Decode(buf.Bytes(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if p < 35 || psnr(t, ours, src) < 35 {
				t.Errorf("subsampling %d optimise %v: PSNR %.1f", sub, opt, p)
			}
		}
	}
	// 16-bit input.
	m16 := image.NewRGBA64(src.Bounds())
	draw.Draw(m16, m16.Bounds(), src, image.Point{}, draw.Src)
	var a, b bytes.Buffer
	Encode(&a, m16, &EncodeOptions{Quality: 90})
	Encode(&b, src, &EncodeOptions{Quality: 90})
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Error("RGBA64 input encodes differently from the same 8-bit image")
	}
	// Gray.
	g := image.NewGray(src.Bounds())
	draw.Draw(g, g.Bounds(), src, image.Point{}, draw.Src)
	var gb bytes.Buffer
	if err := Encode(&gb, g, &EncodeOptions{Quality: 90, OptimizeHuffman: true}); err != nil {
		t.Fatal(err)
	}
	dg := stdDecode(t, gb.Bytes())
	if _, ok := dg.(*image.Gray); !ok || psnr(t, dg, g) < 38 {
		t.Errorf("gray: %T PSNR %.1f", dg, psnr(t, dg, g))
	}
}

// TestEncodeMetadata checks the EXIF and ICC segments.
func TestEncodeMetadata(t *testing.T) {
	icc := bytes.Repeat([]byte("icc-profile-bytes"), 9000) // > one APP2 chunk
	ex := exifOrientation(6)
	var buf bytes.Buffer
	if err := Encode(&buf, smoothImage(40, 30), &EncodeOptions{EXIF: ResetOrientation(ex), ICC: icc}); err != nil {
		t.Fatal(err)
	}
	info, err := DecodeInfo(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(info.ICC, icc) {
		t.Errorf("ICC round trip: %d bytes, want %d", len(info.ICC), len(icc))
	}
	if info.Orientation != 1 {
		t.Errorf("orientation %d after reset", info.Orientation)
	}
	if ex[18] != 6 {
		t.Error("ResetOrientation modified its input")
	}
	if _, err := jpeg.Decode(bytes.NewReader(buf.Bytes())); err != nil {
		t.Error(err)
	}
}

// TestEncodeWithTools checks that ImageMagick and libvips read every
// encoder mode, and compares size and PSNR with image/jpeg.
func TestEncodeWithTools(t *testing.T) {
	needTool(t, "convert")
	var src image.Image = smoothImage(640, 427)
	if f := os.Getenv("RAWROOM_BENCH_JPEG"); f != "" {
		data, _ := os.ReadFile(f)
		m, _, err := Decode(data, &Options{MaxDim: 1500})
		if err == nil {
			src = m
		}
	}
	dir := t.TempDir()
	var std bytes.Buffer
	jpeg.Encode(&std, src, &jpeg.Options{Quality: 85})
	t.Logf("stdlib 4:2:0 q85: %d bytes, PSNR %.2f", std.Len(), psnr(t, stdDecode(t, std.Bytes()), src))
	for _, c := range []struct {
		name string
		o    EncodeOptions
	}{
		{"420", EncodeOptions{Quality: 85, Subsampling: Subsample420}},
		{"420opt", EncodeOptions{Quality: 85, Subsampling: Subsample420, OptimizeHuffman: true}},
		{"422opt", EncodeOptions{Quality: 85, Subsampling: Subsample422, OptimizeHuffman: true}},
		{"444opt", EncodeOptions{Quality: 85, Subsampling: Subsample444, OptimizeHuffman: true}},
		{"norst", EncodeOptions{Quality: 85, Subsampling: Subsample420, RestartRows: -1}},
	} {
		var buf bytes.Buffer
		if err := Encode(&buf, src, &c.o); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(dir, c.name+".jpg")
		os.WriteFile(f, buf.Bytes(), 0o644)
		im := decodeWithTool(t, f, "")
		p := psnr(t, im, src)
		t.Logf("%-7s %d bytes, PSNR (ImageMagick decode) %.2f", c.name, buf.Len(), p)
		if p < 30 {
			t.Errorf("%s: PSNR %.2f", c.name, p)
		}
		if _, err := exec.LookPath("vips"); err == nil {
			out := filepath.Join(dir, c.name+".v.png")
			if b, err := exec.Command("vips", "copy", f+"[fail]", out).CombinedOutput(); err != nil {
				t.Errorf("vips %s: %v %s", c.name, err, b)
			}
		}
	}
}
