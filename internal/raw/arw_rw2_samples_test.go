package raw

import (
	"crypto/sha256"
	"encoding/hex"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// arwSamplesDir returns the raw sample directory when RAWROOM_SAMPLES is set
// (its value, or the default location when the value is not a directory).
func arwSamplesDir(t *testing.T) string {
	v := os.Getenv("RAWROOM_SAMPLES")
	if v == "" {
		t.Skip("RAWROOM_SAMPLES not set")
	}
	if st, err := os.Stat(v); err != nil || !st.IsDir() {
		t.Skipf("RAWROOM_SAMPLES=%s is not a directory", v)
	}
	return v
}

// arwSHA256 hashes Data as little-endian 16-bit words.
func arwSHA256(d []uint16) string {
	b := make([]byte, 2*len(d))
	for i, v := range d {
		b[2*i], b[2*i+1] = byte(v), byte(v>>8)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// TestSonyPanasonicSamples checks the decoders against values verified
// with LibRaw 0.22.3: the checksums are of Data compared value for value
// with `unprocessed_raw` output (raw_image, same dimensions), and the
// levels against `raw-identify -v`.
func TestSonyPanasonicSamples(t *testing.T) {
	dir := arwSamplesDir(t)
	cases := []struct {
		file      string
		w, h      int
		sha       string
		black     float32 // CFA position 0
		white     float32
		wbR, wbB  float32
		crop      image.Rectangle
		cfa       string
		comp      string
		previewSz int64
	}{
		{"Sony_ILCE-7M3___DSC0009.ARW", 6048, 4024, "89ceacf8cfa2ce810a67646a6c423f6fd0ad280ef6e8a5d83744c239c2ad8f2f", 512, 16383, 2272.0 / 1024, 1800.0 / 1024, image.Rect(12, 12, 6012, 4012), "RGGB", "Sony ARW2", 1150105},
		{"Sony_ILCE-7M3__UNCOMPRESSED_14bit.ARW", 6048, 4024, "d135a2f7f1c9dc0987ce1703a15b07bf4b9f48f754ef7bbd6a1d56b7f10ca158", 512, 16383, 2340.0 / 1024, 1664.0 / 1024, image.Rect(12, 12, 6012, 4012), "RGGB", "uncompressed", 1181733},
		{"Sony_ILCE-7RM4__DSC00395.ARW", 9600, 6376, "18e1f6d2681af04a7286aa608f0b8920bd2c1176376b67decfe39bc4491fafbe", 512, 16380, 3076.0 / 1024, 1572.0 / 1024, image.Rect(0, 20, 9504, 6356), "RGGB", "uncompressed", 553344},
		{"Sony_ILCE-1__A1_full_lossless_compressed.ARW", 8704, 6144, "6653f2429954b8e29c03a863efedf5fcabb7d980cc21a7f1f8b2072b3e551acd", 512, 16383, 2424.0 / 1024, 1670.0 / 1024, image.Rect(12, 12, 8652, 5772), "RGGB", "lossless JPEG", 0},
		{"Sony_ILCE-1__A1_full_compressed.ARW", 8672, 5784, "94b412bfefde2b9b0e47aaa3ec5fe26fccfc55c0c76062fe1da75646f9dcc4f5", 512, 16383, 2430.0 / 1024, 1667.0 / 1024, image.Rect(12, 12, 8652, 5772), "RGGB", "Sony ARW2", 0},
		{"Panasonic_DMC-GX80__P1010041.RW2", 4816, 3464, "5d0e3df90fa735a80935f23e7841980c7fde7c41d137f25514a458a2baa98003", 143, 4079, 630.0 / 256, 410.0 / 256, image.Rect(8, 8, 4600, 3456), "BGGR", "RawFormat 4", 669184},
		{"Panasonic_DC-GH5___T012010.RW2", 5264, 3904, "64dc7152e29a6bab38cfe28614ffe16c0725d433dcae4878ae6fffad389bf756", 144, 4079, 606.0 / 256, 456.0 / 256, image.Rect(12, 8, 5196, 3896), "RGGB", "RawFormat 4", 713278},
		{"Panasonic_DC-S5__P1047510.RW2", 6048, 4016, "88b28ad4e9708eda5bb2aa0df1bd9f6713593b73b1e4042d3f37d398195828d0", 512, 16319, 488.0 / 256, 542.0 / 256, image.Rect(12, 8, 6012, 4008), "RGGB", "RawFormat 7", 335209},
		{"Panasonic_DC-G9M2__P1000019.RW2", 5784, 4344, "df074c6aff53a07e25890ce5822b94faa2ab7243657fef3e29c2dab31aa876a0", 2048, 65535, 680.0 / 256, 364.0 / 256, image.Rect(4, 4, 5780, 4340), "RGGB", "RawFormat 8", 843486},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			path := filepath.Join(dir, c.file)
			if _, err := os.Stat(path); err != nil {
				t.Skip(err)
			}
			t0 := time.Now()
			im, err := DecodeFile(path, Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("decoded in %v", time.Since(t0))
			if im.W != c.w || im.H != c.h || len(im.Data) != c.w*c.h {
				t.Fatalf("size %d×%d, want %d×%d", im.W, im.H, c.w, c.h)
			}
			if got := arwSHA256(im.Data); got != c.sha {
				t.Errorf("data sha256 %s, want %s", got, c.sha)
			}
			if im.Black[0] != c.black || im.White != c.white {
				t.Errorf("black %v white %v, want %v %v", im.Black[0], im.White, c.black, c.white)
			}
			if !arwNear(im.WB[0], c.wbR) || im.WB[1] != 1 || !arwNear(im.WB[2], c.wbB) {
				t.Errorf("WB %v, want %v 1 %v", im.WB, c.wbR, c.wbB)
			}
			if im.Crop != c.crop {
				t.Errorf("crop %v, want %v", im.Crop, c.crop)
			}
			var want Image
			want.SetBayer(c.cfa)
			if im.CFA != want.CFA || im.CFAW != 2 || im.CFAH != 2 {
				t.Errorf("CFA %v, want %s", im.CFA[:2], c.cfa)
			}
			if !arwContains(im.Meta.Compression, c.comp) {
				t.Errorf("compression %q, want it to mention %q", im.Meta.Compression, c.comp)
			}
			if c.previewSz != 0 && im.PreviewLength != c.previewSz {
				t.Errorf("preview length %d, want %d", im.PreviewLength, c.previewSz)
			}
			if im.Meta.Make == "" || im.Meta.Model == "" || im.Meta.ISO == 0 || im.Meta.ExposureTime == 0 || im.Meta.FNumber == 0 {
				t.Errorf("incomplete meta %+v", im.Meta)
			}
			if im.Orientation != 1 {
				t.Errorf("orientation %d", im.Orientation)
			}
		})
	}
}

func arwNear(a, b float32) bool { return a-b < 1e-5 && b-a < 1e-5 }

func arwContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
