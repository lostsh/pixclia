package raw

import (
	"encoding/binary"
	"hash/fnv"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Reference values for the CR3 samples of scripts/fetch-samples.sh. The
// hash is FNV-1a 64 over the full raw mosaic as little-endian uint16s and
// was checked against LibRaw 0.22.3 (raw_image after unpack()), so a match
// means bit-exact decoding. Black, white and WB were compared with
// raw-identify -v and exiftool.
var cr3Samples = []struct {
	file     string
	w, h     int
	crop     image.Rectangle
	hash     uint64
	compr    string
	wbR, wbB float32
	black    float32
	white    float32
	model    string
}{
	{"Canon_EOS_R6__Canon_EOS_R6_RAW_ISO_100_nocrop_nodual.CR3", 5568, 3708,
		image.Rect(84, 50, 5556, 3698), 0xbb6e4c49b9a90021, "CRX lossless", 1849.0 / 1024, 1678.0 / 1024, 512, 14008, "Canon EOS R6"},
	{"Canon_EOS_R6__Canon_EOS_R6_CRAW_ISO_100_nocrop_nodual.CR3", 5568, 3708,
		image.Rect(84, 50, 5556, 3698), 0xd3e0567e1ffb07f4, "CRX C-RAW", 1846.0 / 1024, 1680.0 / 1024, 512, 14008, "Canon EOS R6"},
	{"Canon_EOS_90D__Canon-90D-RAW-ISO-100.CR3", 7128, 4732,
		image.Rect(156, 84, 7116, 4724), 0x79523891317a8c57, "CRX lossless", 2097.0 / 1024, 1376.0 / 1024, 512, 13036, "Canon EOS 90D"},
	{"Canon_EOS_90D__Canon-90D-cRAW-ISO-100.CR3", 7128, 4732,
		image.Rect(156, 84, 7116, 4724), 0xfaac50ca858e5563, "CRX C-RAW", 2081.0 / 1024, 1404.0 / 1024, 512, 13036, "Canon EOS 90D"},
	{"Canon_EOS_R6_Mark_II__canon-r6m2-img_0346-raw-normal-full.cr3", 6188, 4120,
		image.Rect(168, 108, 6168, 4108), 0x025e97632ec1e75b, "CRX lossless", 2198.0 / 1024, 1324.0 / 1024, 512, 14008, "Canon EOS R6m2"},
}

func hashU16(d []uint16) uint64 {
	h := fnv.New64a()
	buf := make([]byte, 2*4096)
	for len(d) > 0 {
		n := min(len(d), 4096)
		for i, v := range d[:n] {
			binary.LittleEndian.PutUint16(buf[2*i:], v)
		}
		h.Write(buf[:2*n])
		d = d[n:]
	}
	return h.Sum64()
}

func near(a, b float32) bool { return a-b < 1e-4 && b-a < 1e-4 }

// TestCR3Samples decodes real files; it runs only when RAWROOM_SAMPLES
// names the sample directory.
func TestCR3Samples(t *testing.T) {
	dir := os.Getenv("RAWROOM_SAMPLES")
	if dir == "" {
		t.Skip("RAWROOM_SAMPLES not set")
	}
	for _, s := range cr3Samples {
		t.Run(s.file, func(t *testing.T) {
			path := filepath.Join(dir, s.file)
			if _, err := os.Stat(path); err != nil {
				t.Skip("sample missing")
			}
			start := time.Now()
			img, err := DecodeFile(path, Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("decode %v", time.Since(start))
			if img.W != s.w || img.H != s.h {
				t.Fatalf("size %dx%d, want %dx%d", img.W, img.H, s.w, s.h)
			}
			if got := hashU16(img.Data); got != s.hash {
				t.Errorf("hash %016x, want %016x (LibRaw)", got, s.hash)
			}
			if img.Crop != s.crop {
				t.Errorf("crop %v, want %v", img.Crop, s.crop)
			}
			if img.Meta.Compression != s.compr || img.Meta.Format != "CR3" || img.Meta.Model != s.model {
				t.Errorf("meta %+v", img.Meta)
			}
			if !near(img.WB[0], s.wbR) || img.WB[1] != 1 || !near(img.WB[2], s.wbB) {
				t.Errorf("WB %v, want %v 1 %v", img.WB, s.wbR, s.wbB)
			}
			for i := 0; i < 4; i++ {
				if img.Black[i] != s.black {
					t.Errorf("black %v, want %v", img.Black[:4], s.black)
					break
				}
			}
			if img.White != s.white {
				t.Errorf("white %v, want %v", img.White, s.white)
			}
			if img.CFA[0][0] != R || img.CFA[0][1] != G || img.CFA[1][0] != G || img.CFA[1][1] != B {
				t.Errorf("CFA %v", img.CFA)
			}
			if img.Orientation != 1 || img.Meta.ISO != 100 {
				t.Errorf("orientation %d ISO %v", img.Orientation, img.Meta.ISO)
			}
			if img.PreviewLength < 100000 {
				t.Errorf("preview %d bytes", img.PreviewLength)
			} else {
				fh, _ := os.Open(path)
				var soi [2]byte
				fh.ReadAt(soi[:], img.PreviewOffset)
				fh.Close()
				if soi != [2]byte{0xff, 0xd8} {
					t.Errorf("preview at %d does not start with SOI", img.PreviewOffset)
				}
			}
		})
	}
}

func BenchmarkCR3(b *testing.B) {
	dir := os.Getenv("RAWROOM_SAMPLES")
	if dir == "" {
		b.Skip("RAWROOM_SAMPLES not set")
	}
	for _, s := range cr3Samples {
		b.Run(s.file, func(b *testing.B) {
			path := filepath.Join(dir, s.file)
			if _, err := os.Stat(path); err != nil {
				b.Skip("sample missing")
			}
			for i := 0; i < b.N; i++ {
				if _, err := DecodeFile(path, Options{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
