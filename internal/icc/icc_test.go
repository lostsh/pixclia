package icc

import (
	"bytes"
	"compress/zlib"
	"crypto/md5"
	"encoding/binary"
	"hash/crc32"
	"math"
	"os"
	"testing"

	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/raster"
)

func matNear(t *testing.T, what string, got, want Mat3, tol float64) {
	t.Helper()
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			if math.Abs(got[i][j]-want[i][j]) > tol {
				t.Errorf("%s[%d][%d] = %.6f, want %.6f\n%v", what, i, j, got[i][j], want[i][j], got)
				return
			}
		}
	}
}

// Published matrices: IEC 61966-2-1 (sRGB, 4 decimals), Adobe RGB (1998)
// specification section 4.3.4.1, ITU-R BT.2020 derived values as listed
// by colour-science / Bruce Lindbloom, ROMM RGB (ISO 22028-2 Annex), and
// the Display P3 → sRGB matrix of CSS Color 4 (sample code, section 18).
func TestSpaceMatrices(t *testing.T) {
	matNear(t, "sRGB", RGBToXYZ(SRGB), Mat3{
		{0.4124, 0.3576, 0.1805}, {0.2126, 0.7152, 0.0722}, {0.0193, 0.1192, 0.9505}}, 1e-4)
	matNear(t, "AdobeRGB", RGBToXYZ(AdobeRGB), Mat3{
		{0.57667, 0.18556, 0.18823}, {0.29734, 0.62736, 0.07529}, {0.02703, 0.07069, 0.99134}}, 2e-4)
	matNear(t, "Rec2020", RGBToXYZ(Rec2020), Mat3{
		{0.636958, 0.144617, 0.168881}, {0.262700, 0.677998, 0.059302}, {0.000000, 0.028073, 1.060985}}, 2e-4)
	matNear(t, "ProPhoto", RGBToXYZ(ProPhoto), Mat3{
		{0.7977, 0.1352, 0.0313}, {0.2880, 0.7119, 0.0001}, {0.0000, 0.0000, 0.8249}}, 2e-4)
	matNear(t, "P3→sRGB", Matrix(DisplayP3, SRGB), Mat3{
		{1.2249402, -0.2249402, 0}, {-0.0420570, 1.0420570, 0}, {-0.0196376, -0.0786361, 1.0982736}}, 1e-6)
	matNear(t, "round trip", Matrix(ProPhoto, Rec2020).Mul(Matrix(Rec2020, ProPhoto)), Identity3, 1e-12)
	// White stays white across white points.
	w := Matrix(ProPhoto, SRGB).Apply([3]float64{1, 1, 1})
	for _, v := range w {
		if math.Abs(v-1) > 1e-9 {
			t.Fatalf("ProPhoto white → sRGB %v", w)
		}
	}
}

func load(t *testing.T, name string) *Profile {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(b)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return p
}

func TestParseCompactProfiles(t *testing.T) {
	for _, c := range []struct {
		file string
		srgb bool
		to   Space // expected primaries
	}{
		{"sRGB-v4.icc", true, SRGB},
		{"sRGB-v2-micro.icc", true, SRGB},
		{"sRGB-v2-nano.icc", true, SRGB},
		{"DisplayP3-v4.icc", false, DisplayP3},
		{"DisplayP3-v2-micro.icc", false, DisplayP3},
		{"AdobeCompat-v2.icc", false, AdobeRGB},
		{"AdobeCompat-v4.icc", false, AdobeRGB},
		{"ProPhoto-v4.icc", false, ProPhoto},
		{"ProPhoto-v2-micro.icc", false, ProPhoto},
		{"Rec2020-v4.icc", false, Rec2020},
	} {
		p := load(t, c.file)
		if p.IsSRGB() != c.srgb {
			t.Errorf("%s: IsSRGB = %v", c.file, p.IsSRGB())
		}
		matNear(t, c.file, p.ToLinearSRGBMatrix(), Matrix(c.to, SRGB), 3e-3)
		if p.Description == "" {
			t.Errorf("%s: no description", c.file)
		}
	}
	g := load(t, "sGrey-v4.icc")
	if !g.Gray || !g.IsSRGB() {
		t.Errorf("sGrey: gray=%v srgb=%v", g.Gray, g.IsSRGB())
	}
	// Adobe RGB's curve is a pure 563/256 gamma.
	a := load(t, "AdobeCompat-v4.icc")
	if v := a.TRC[0].Eval(0.5); math.Abs(v-math.Pow(0.5, 563.0/256)) > 5e-4 {
		t.Errorf("Adobe curve(0.5) = %v", v)
	}
}

func TestBuildRoundTrip(t *testing.T) {
	for _, c := range []struct {
		b []byte
		s Space
	}{{SRGBProfile(), SRGB}, {DisplayP3Profile(), DisplayP3}} {
		p, err := Parse(c.b)
		if err != nil {
			t.Fatal(err)
		}
		if p.Version != 0x04300000 || p.Chad == nil || len(c.b)%4 != 0 {
			t.Errorf("%s: version %x chad %v len %d", c.s, p.Version, p.Chad, len(c.b))
		}
		matNear(t, c.s.String(), p.ToLinearSRGBMatrix(), Matrix(c.s, SRGB), 1e-4)
		for i := 0; i <= 255; i++ {
			x := float64(i) / 255
			if d := p.TRC[1].Eval(x) - colour.SRGBToLinear(x); math.Abs(d) > 2e-5 {
				t.Fatalf("%s TRC(%d) off by %g", c.s, i, d)
			}
		}
		// Profile ID is the MD5 of the profile with the ID zeroed.
		z := bytes.Clone(c.b)
		clear(z[84:100])
		if s := md5sum(z); !bytes.Equal(s, c.b[84:100]) {
			t.Errorf("%s: bad profile ID", c.s)
		}
	}
	if !mustParse(t, SRGBProfile()).IsSRGB() || mustParse(t, DisplayP3Profile()).IsSRGB() {
		t.Error("IsSRGB wrong on built profiles")
	}
	if p := mustParse(t, SRGBProfile()); p.Description != "sRGB (pixclia)" {
		t.Errorf("desc %q", p.Description)
	}
}

func mustParse(t *testing.T, b []byte) *Profile {
	p, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParametricTypes(t *testing.T) {
	for _, c := range []struct {
		typ  int
		p    [7]float64
		x, y float64
	}{
		{0, [7]float64{2}, 0.5, 0.25},
		{1, [7]float64{2, 2, -0.5}, 0.2, 0},
		{1, [7]float64{2, 2, -0.5}, 0.5, 0.25},
		{2, [7]float64{2, 2, -0.5, 0.1}, 0.2, 0.1},
		{3, [7]float64{1, 1, 0, 0.5, 0.5}, 0.25, 0.125},
		{4, [7]float64{1, 1, 0, 0.5, 0.5, 0.1, 0.2}, 0.25, 0.325},
		{4, [7]float64{1, 1, 0, 0.5, 0.5, 0.1, 0.2}, 0.75, 0.85},
	} {
		cv := &Curve{Kind: "para", ParaType: c.typ, Params: c.p}
		if got := cv.Eval(c.x); math.Abs(got-c.y) > 1e-12 {
			t.Errorf("type %d at %g = %g, want %g", c.typ, c.x, got, c.y)
		}
	}
}

func TestRejects(t *testing.T) {
	b := bytes.Clone(SRGBProfile())
	copy(b[16:], "CMYK")
	if _, err := Parse(b); err == nil {
		t.Error("CMYK accepted")
	}
	b = bytes.Clone(SRGBProfile())
	copy(b[20:], "Lab ")
	if _, err := Parse(b); err == nil {
		t.Error("Lab PCS accepted")
	}
	if _, err := Parse([]byte("short")); err == nil {
		t.Error("short accepted")
	}
}

func TestFromJPEGChunks(t *testing.T) {
	prof := DisplayP3Profile()
	// Split over two APP2 segments, written out of order.
	seg := func(seq int, part []byte) []byte {
		body := append([]byte("ICC_PROFILE\x00"), byte(seq), 2)
		body = append(body, part...)
		s := []byte{0xFF, 0xE2, 0, 0}
		binary.BigEndian.PutUint16(s[2:], uint16(len(body)+2))
		return append(s, body...)
	}
	j := []byte{0xFF, 0xD8}
	j = append(j, seg(2, prof[200:])...)
	j = append(j, seg(1, prof[:200])...)
	j = append(j, 0xFF, 0xDA, 0, 2)
	if got := FromJPEG(j); !bytes.Equal(got, prof) {
		t.Fatalf("reassembled %d bytes, want %d", len(got), len(prof))
	}
	p, err := Embedded(j)
	if err != nil || p == nil || p.IsSRGB() {
		t.Fatalf("Embedded: %v %v", p, err)
	}
}

func TestFromPNG(t *testing.T) {
	prof := SRGBProfile()
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(prof)
	zw.Close()
	data := append([]byte("ICC\x00\x00"), z.Bytes()...)
	chunk := func(typ string, d []byte) []byte {
		b := make([]byte, 8, 12+len(d))
		binary.BigEndian.PutUint32(b, uint32(len(d)))
		copy(b[4:], typ)
		b = append(b, d...)
		return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:]))
	}
	png := []byte("\x89PNG\r\n\x1a\n")
	png = append(png, chunk("IHDR", make([]byte, 13))...)
	png = append(png, chunk("iCCP", data)...)
	png = append(png, chunk("IDAT", nil)...)
	if got := FromPNG(png); !bytes.Equal(got, prof) {
		t.Fatal("iCCP not extracted")
	}
}

func TestConvertFromSRGBDecoded(t *testing.T) {
	// A Display P3 pixel decoded as if it were sRGB: P3 (1, 0, 0) must
	// become sRGB (1.2249, 0, 0) after the negative channels are clipped.
	img := raster.NewImage(2, 1)
	copy(img.Pix, []float32{1, 0, 0, colour.Decode8[128], colour.Decode8[128], colour.Decode8[128]})
	ConvertFromSRGBDecoded(img, mustParse(t, DisplayP3Profile()))
	want := []float32{1.2249, 0, 0, colour.Decode8[128], colour.Decode8[128], colour.Decode8[128]}
	for i, v := range img.Pix {
		if math.Abs(float64(v-want[i])) > 3e-4 {
			t.Errorf("pix[%d] = %v, want %v", i, v, want[i])
		}
	}
	// Adobe RGB: grey code 128 → gamma 2.2 linear, not sRGB linear.
	img = raster.NewImage(1, 1)
	g := colour.Decode8[128]
	copy(img.Pix, []float32{g, g, g})
	ConvertFromSRGBDecoded(img, load(t, "AdobeCompat-v2.icc"))
	if w := math.Pow(128.0/255, 563.0/256); math.Abs(float64(img.Pix[1])-w) > 1e-3 {
		t.Errorf("Adobe grey = %v, want %v", img.Pix, w)
	}
}

func BenchmarkConvertFromSRGBDecoded(b *testing.B) {
	img := raster.NewImage(1000, 1000)
	for i := range img.Pix {
		img.Pix[i] = float32(i%255) / 255
	}
	p, _ := Parse(DisplayP3Profile())
	b.SetBytes(int64(len(img.Pix)))
	for b.Loop() {
		ConvertFromSRGBDecoded(img, p)
	}
}

func md5sum(b []byte) []byte { s := md5.Sum(b); return s[:] }

// TestDumpProfiles writes the built profiles to $ICC_DUMP_DIR for the
// black-box check in verify/icc.
func TestDumpProfiles(t *testing.T) {
	dir := os.Getenv("ICC_DUMP_DIR")
	if dir == "" {
		t.Skip("ICC_DUMP_DIR not set")
	}
	os.WriteFile(dir+"/pixclia-sRGB.icc", SRGBProfile(), 0o644)
	os.WriteFile(dir+"/pixclia-DisplayP3.icc", DisplayP3Profile(), 0o644)
}
