package imageio

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lostsh/rawroom/internal/icc"
	"github.com/lostsh/rawroom/internal/raster"
)

func samePix(t *testing.T, what string, got, want *raster.Image, tol float32) {
	t.Helper()
	if got.W != want.W || got.H != want.H {
		t.Fatalf("%s: size %dx%d, want %dx%d", what, got.W, got.H, want.W, want.H)
	}
	var worst float32
	for i := range got.Pix {
		worst = max(worst, float32(math.Abs(float64(got.Pix[i]-want.Pix[i]))))
	}
	if worst > tol {
		t.Errorf("%s: max difference %g > %g", what, worst, tol)
	}
}

// The testdata TIFFs were written by ImageMagick 6.9.11 from one
// synthetic plasma image (see testdata/SOURCES.txt), each with a PNG of
// ImageMagick's own decode next to it. rawroom must read the same code
// values: LZW (with and without predictor), Deflate in tiles, PackBits,
// big-endian planar, grey, RGBA and an orientation tag.
func TestTIFFAgainstImageMagick(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.tif")
	if len(files) < 8 {
		t.Fatalf("testdata missing (%d files)", len(files))
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !sniffTIFF(data[:64], f) {
			t.Errorf("%s: not sniffed", f)
		}
		got, err := DecodeTIFF(data)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		rf, _ := os.ReadFile(strings.TrimSuffix(f, ".tif") + ".ref.png")
		ref, err := png.Decode(bytes.NewReader(rf))
		if err != nil {
			t.Fatal(err)
		}
		o := 1
		if strings.Contains(f, "orient6") {
			o = 6 // ImageMagick keeps the orientation as a tag
		}
		samePix(t, f, got, ToLinear(ref, o), 0)
	}
}

func randomImages() (*image.RGBA, *image.RGBA64, *image.Gray16) {
	r := rand.New(rand.NewPCG(1, 2))
	w, h := 301, 203
	a := image.NewRGBA(image.Rect(0, 0, w, h))
	b := image.NewRGBA64(image.Rect(0, 0, w, h))
	g := image.NewGray16(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// Smooth plus noise, so the predictor and Deflate both matter.
			v := uint16(x*200 + y*50 + r.IntN(300))
			a.Set(x, y, color.RGBA{uint8(x), uint8(y), uint8(r.IntN(256)), 255})
			b.SetRGBA64(x, y, color.RGBA64{v, ^v, uint16(r.Uint32()), 0xffff})
			g.SetGray16(x, y, color.Gray16{v})
		}
	}
	return a, b, g
}

func TestTIFFRoundTrip(t *testing.T) {
	a, b, g := randomImages()
	for _, img := range []image.Image{a, b, g} {
		for _, c := range []TIFFCompression{TIFFDeflate, TIFFNone} {
			var buf bytes.Buffer
			if err := EncodeTIFF(&buf, img, TIFFOptions{Compression: c}); err != nil {
				t.Fatal(err)
			}
			got, err := DecodeTIFF(buf.Bytes())
			if err != nil {
				t.Fatalf("%T %v: %v", img, c, err)
			}
			samePix(t, "round trip", got, ToLinear(img, 1), 0)
			// The embedded profile is sRGB.
			d, _ := readTIFFIFD(bytes.NewReader(buf.Bytes()))
			p, err := icc.Parse(d.tags[tagICCProfile].data)
			if err != nil || !p.IsSRGB() {
				t.Errorf("embedded profile: %v", err)
			}
		}
	}
}

func TestTIFFSniffRejectsRaw(t *testing.T) {
	var buf bytes.Buffer
	a, _, _ := randomImages()
	EncodeTIFF(&buf, a, TIFFOptions{})
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, b, 0o644)
		return p
	}
	if p := write("x.tif", buf.Bytes()); !sniffTIFF(buf.Bytes()[:64], p) {
		t.Error("own TIFF not sniffed")
	}
	if p := write("x.nef", buf.Bytes()); sniffTIFF(buf.Bytes()[:64], p) {
		t.Error("claimed a .nef")
	}
	// Turn Photometric into CFA (32803): must be left to raw decoders.
	b := bytes.Clone(buf.Bytes())
	d, _ := readTIFFIFD(bytes.NewReader(b))
	_ = d
	off := int(b[4]) | int(b[5])<<8 | int(b[6])<<16 | int(b[7])<<24
	n := int(b[off]) | int(b[off+1])<<8
	for i := 0; i < n; i++ {
		e := b[off+2+12*i:]
		if int(e[0])|int(e[1])<<8 == tagPhotometric {
			e[8], e[9] = 0x23, 0x80
		}
	}
	if p := write("cfa.tif", b); sniffTIFF(b[:64], p) {
		t.Error("claimed a CFA TIFF")
	}
}

// The PackBits example of TIFF 6.0, section 9.
func TestPackBitsSpecExample(t *testing.T) {
	packed := []byte{0xFE, 0xAA, 0x02, 0x80, 0x00, 0x2A, 0xFD, 0xAA, 0x03, 0x80, 0x00, 0x2A, 0x22, 0xF7, 0xAA}
	want := []byte{0xAA, 0xAA, 0xAA, 0x80, 0x00, 0x2A, 0xAA, 0xAA, 0xAA, 0xAA, 0x80, 0x00, 0x2A, 0x22,
		0xAA, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA, 0xAA}
	got := make([]byte, len(want))
	if n := packBitsDecode(packed, got); n != len(want) || !bytes.Equal(got, want) {
		t.Fatalf("got %x (%d)", got, n)
	}
}

// lzwEncode is an independent TIFF LZW encoder (no string table reuse
// tricks) used to test the decoder on long inputs, including code width
// changes at 511/1023/2047 and a Clear when the table fills.
func lzwEncode(src []byte) []byte {
	var out []byte
	var acc uint64
	n := 0
	emit := func(code, width int) {
		acc = acc<<uint(width) | uint64(code)
		n += width
		for n >= 8 {
			n -= 8
			out = append(out, byte(acc>>uint(n)))
		}
	}
	dict := map[string]int{}
	width, next := 9, 258
	emit(256, width)
	w := ""
	for _, c := range src {
		wc := w + string([]byte{c})
		if _, ok := dict[wc]; ok || len(wc) == 1 {
			w = wc
			continue
		}
		code := int(w[0])
		if len(w) > 1 {
			code = dict[w]
		}
		emit(code, width)
		dict[wc] = next
		next++
		// The decoder adds this entry one code later, so its early
		// change at 2^width-1 is the encoder's 2^width.
		if next == 1<<width && width < 12 {
			width++
		}
		if next == 4093 {
			emit(256, width)
			dict = map[string]int{}
			width, next = 9, 258
		}
		w = string([]byte{c})
	}
	if w != "" {
		code := int(w[0])
		if len(w) > 1 {
			code = dict[w]
		}
		emit(code, width)
	}
	emit(257, width)
	if n > 0 {
		out = append(out, byte(acc<<uint(8-n)))
	}
	return out
}

func TestLZWLong(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	src := make([]byte, 200000)
	for i := range src {
		src[i] = byte(r.IntN(6)) + byte(i/1000)
	}
	enc := lzwEncode(src)
	got := make([]byte, len(src))
	n, err := lzwDecodeTIFF(enc, got)
	if err != nil || n != len(src) || !bytes.Equal(got, src) {
		k := 0
		for k < n && got[k] == src[k] {
			k++
		}
		t.Fatalf("n=%d err=%v first diff at %d", n, err, k)
	}
}

func BenchmarkDecodeTIFF16Deflate(b *testing.B) {
	benchTIFF(b, true, TIFFDeflate)
}

func BenchmarkDecodeTIFF8None(b *testing.B) {
	benchTIFF(b, false, TIFFNone)
}

func benchTIFF(b *testing.B, deep bool, c TIFFCompression) {
	w, h := 4000, 3000
	var img image.Image
	if deep {
		m := image.NewRGBA64(image.Rect(0, 0, w, h))
		for i := range m.Pix {
			m.Pix[i] = byte(i*7 + i/8000)
		}
		img = m
	} else {
		m := image.NewRGBA(image.Rect(0, 0, w, h))
		for i := range m.Pix {
			m.Pix[i] = byte(i*7 + i/8000)
		}
		img = m
	}
	var buf bytes.Buffer
	if err := EncodeTIFF(&buf, img, TIFFOptions{Compression: c}); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(w * h))
	b.ReportMetric(float64(buf.Len())/1e6, "MB-file")
	for b.Loop() {
		if _, err := DecodeTIFF(buf.Bytes()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodeTIFF16Deflate(b *testing.B) {
	m := image.NewRGBA64(image.Rect(0, 0, 4000, 3000))
	for i := range m.Pix {
		m.Pix[i] = byte(i*7 + i/8000)
	}
	b.SetBytes(4000 * 3000)
	for b.Loop() {
		var buf bytes.Buffer
		if err := EncodeTIFF(&buf, m, TIFFOptions{}); err != nil {
			b.Fatal(err)
		}
	}
}

// TestDumpTIFF writes 16-bit encoder output and the same pixels as PNG to
// $TIFF_DUMP_DIR, for checking the encoder with ImageMagick.
func TestDumpTIFF(t *testing.T) {
	dir := os.Getenv("TIFF_DUMP_DIR")
	if dir == "" {
		t.Skip("TIFF_DUMP_DIR not set")
	}
	_, b, g := randomImages()
	for name, img := range map[string]image.Image{"rgb16": b, "gray16": g} {
		for c, cn := range map[TIFFCompression]string{TIFFDeflate: "deflate", TIFFNone: "none"} {
			f, _ := os.Create(filepath.Join(dir, name+"_"+cn+".tif"))
			EncodeTIFF(f, img, TIFFOptions{Compression: c})
			f.Close()
		}
		f, _ := os.Create(filepath.Join(dir, name+".png"))
		png.Encode(f, img)
		f.Close()
	}
}
