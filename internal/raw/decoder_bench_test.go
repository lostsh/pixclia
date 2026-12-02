package raw

import (
	"bytes"
	"math/rand"
	"strings"
	"testing"
)

// BenchmarkDecodeSamples decodes each CR3 and RawFormat 8 sample through
// the public API (raw.Decode on the file's bytes, so disk speed does not
// count). SetBytes uses the file size; peak-MB is the live heap peak of
// one decode above the heap before it (see peakHeap). Compare two trees
// with benchstat:
//
//	RAWROOM_SAMPLES=... go test ./internal/raw -run '^$' -bench DecodeSamples -count 10 > new.txt
//	benchstat old.txt new.txt
func BenchmarkDecodeSamples(b *testing.B) {
	for _, s := range decodeSamples(b, true) {
		name := strings.TrimSuffix(s.name, "."+strings.ToLower(s.kind))
		name = strings.TrimSuffix(name, "."+s.kind)
		b.Run(name, func(b *testing.B) {
			data := mustRead(b, s.path)
			dec := func() *Image {
				im, err := Decode(bytes.NewReader(data), int64(len(data)), Options{})
				if err != nil {
					b.Fatal(err)
				}
				return im
			}
			peak := peakHeap(func() { dec() })
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				dec()
			}
			b.StopTimer()
			b.ReportMetric(float64(peak)/1e6, "peak-MB")
		})
	}
}

// BenchmarkCRXSynthetic needs no samples: crxDecode on a synthetic
// sample (valid headers, random coded data).
func BenchmarkCRXSynthetic(b *testing.B) {
	cmp1 := cmp1Payload(64, 64, 64, 64, 14, 4, 0, 0)
	hdr, err := parseCrxHeader(cmp1)
	if err != nil {
		b.Fatal(err)
	}
	data := crxSeedSample(rand.New(rand.NewSource(1)), 1<<16)
	out := make([]uint16, hdr.fWidth*hdr.fHeight)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		crxDecode(hdr, data, out)
	}
}
