package imageio

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/lostsh/rawroom/internal/colour"
	"github.com/lostsh/rawroom/internal/icc"
)

// withICCP inserts an iCCP chunk after IHDR.
func withICCP(pngData, profile []byte) []byte {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(profile)
	zw.Close()
	body := append([]byte("ICC Profile\x00\x00"), z.Bytes()...)
	ch := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
	ch = append(ch, "iCCP"...)
	ch = append(ch, body...)
	ch = binary.BigEndian.AppendUint32(ch, crc32.ChecksumIEEE(ch[4:]))
	const ihdrEnd = 8 + 8 + 13 + 4
	out := append([]byte(nil), pngData[:ihdrEnd]...)
	out = append(out, ch...)
	return append(out, pngData[ihdrEnd:]...)
}

func writePNG(t *testing.T, img image.Image, profile []byte) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	if profile != nil {
		data = withICCP(data, profile)
	}
	p := filepath.Join(t.TempDir(), "x.png")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPNG16FullPrecision(t *testing.T) {
	m := image.NewRGBA64(image.Rect(0, 0, 256, 1))
	for x := 0; x < 256; x++ {
		v := uint16(x * 3) // codes that 8 bits cannot hold
		m.SetRGBA64(x, 0, color.RGBA64{v, v + 1, v + 2, 0xffff})
	}
	img, err := Load(writePNG(t, m, nil))
	if err != nil {
		t.Fatal(err)
	}
	for x := 0; x < 256; x++ {
		for c := 0; c < 3; c++ {
			want := colour.SRGBToLinear(float64(x*3+c) / 65535)
			if got := img.Pix[3*x+c]; math.Abs(float64(got)-want) > 1e-7 {
				t.Fatalf("x=%d c=%d: %g, want %g", x, c, got, want)
			}
		}
	}
}

func TestPNGDisplayP3(t *testing.T) {
	m := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	m.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 255})
	m.SetNRGBA(1, 0, color.NRGBA{128, 128, 128, 255})
	path := writePNG(t, m, icc.DisplayP3Profile())
	head, _ := os.ReadFile(path)
	if !sniffPNG16(head[:64], path) {
		t.Fatal("iCCP PNG not claimed")
	}
	img, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	// P3 red is outside sRGB: (1.2249, -0.0421, -0.0196) → clipped.
	g := colour.Decode8[128]
	want := []float32{1.2249402, 0, 0, g, g, g}
	for i, v := range img.Pix {
		if math.Abs(float64(v-want[i])) > 2e-5 {
			t.Errorf("pix[%d] = %v, want %v", i, v, want[i])
		}
	}
	// The JPEG hook gives the same result on an sRGB-decoded image.
	raw, _ := os.ReadFile(path)
	m8 := ToLinear(m, 1)
	if err := ApplyEmbeddedProfile(m8, raw); err != nil {
		t.Fatal(err)
	}
	for i, v := range m8.Pix {
		if math.Abs(float64(v-want[i])) > 3e-4 {
			t.Errorf("hook pix[%d] = %v, want %v", i, v, want[i])
		}
	}
}

func TestPlainPNGNotClaimed(t *testing.T) {
	m := image.NewRGBA(image.Rect(0, 0, 4, 4))
	path := writePNG(t, m, nil)
	head, _ := os.ReadFile(path)
	if sniffPNG16(head[:64], path) {
		t.Error("plain 8-bit PNG claimed")
	}
}
