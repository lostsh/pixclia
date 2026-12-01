package jpegx

import (
	"bytes"
	"image"
	"image/jpeg"
	"io"
	"os"
	"sync"
	"testing"
)

// Benchmarks use $RAWROOM_BENCH_JPEG when set (for example a 24 MP camera
// JPEG), else a synthetic 6000x4000 image encoded at quality 90:
//
//	RAWROOM_BENCH_JPEG=photo.jpg go test ./internal/jpegx -bench . -benchtime 10x

var benchOnce sync.Once
var benchData []byte
var benchRGBA *image.RGBA

func benchInput(b *testing.B) ([]byte, *image.RGBA) {
	benchOnce.Do(func() {
		if f := os.Getenv("RAWROOM_BENCH_JPEG"); f != "" {
			benchData, _ = os.ReadFile(f)
		}
		if benchData == nil {
			var buf bytes.Buffer
			Encode(&buf, smoothImage(6000, 4000), &EncodeOptions{Quality: 90, Subsampling: Subsample420})
			benchData = buf.Bytes()
		}
		m, _, err := Decode(benchData, &Options{KeepOrientation: true})
		if err != nil {
			panic(err)
		}
		if r, ok := m.(*image.RGBA); ok {
			benchRGBA = r
		} else {
			benchRGBA = toRGBA(m)
		}
	})
	b.SetBytes(int64(benchRGBA.Bounds().Dx() * benchRGBA.Bounds().Dy()))
	b.ReportAllocs()
	return benchData, benchRGBA
}

func BenchmarkDecodeStdlib(b *testing.B) {
	data, _ := benchInput(b)
	for b.Loop() {
		if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeRGBA(b *testing.B) {
	data, _ := benchInput(b)
	for b.Loop() {
		if _, _, err := Decode(data, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeLinear(b *testing.B) {
	data, _ := benchInput(b)
	for b.Loop() {
		if _, _, err := DecodeLinear(data, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeLinear1Worker(b *testing.B) {
	data, _ := benchInput(b)
	for b.Loop() {
		if _, _, err := DecodeLinear(data, &Options{Workers: 1}); err != nil {
			b.Fatal(err)
		}
	}
}

func benchScaled(b *testing.B, den int) {
	data, _ := benchInput(b)
	for b.Loop() {
		if _, _, err := DecodeLinear(data, &Options{ScaleDenom: den}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeLinearHalf(b *testing.B)    { benchScaled(b, 2) }
func BenchmarkDecodeLinearQuarter(b *testing.B) { benchScaled(b, 4) }
func BenchmarkDecodeLinearEighth(b *testing.B)  { benchScaled(b, 8) }

func BenchmarkEncodeStdlib(b *testing.B) {
	_, m := benchInput(b)
	for b.Loop() {
		if err := jpeg.Encode(io.Discard, m, &jpeg.Options{Quality: 90}); err != nil {
			b.Fatal(err)
		}
	}
}

func benchEncode(b *testing.B, o EncodeOptions) {
	_, m := benchInput(b)
	for b.Loop() {
		if err := Encode(io.Discard, m, &o); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncode420(b *testing.B) {
	benchEncode(b, EncodeOptions{Quality: 90, Subsampling: Subsample420})
}
func BenchmarkEncode420Optimized(b *testing.B) {
	benchEncode(b, EncodeOptions{Quality: 90, Subsampling: Subsample420, OptimizeHuffman: true})
}
func BenchmarkEncode444Optimized(b *testing.B) {
	benchEncode(b, EncodeOptions{Quality: 90, Subsampling: Subsample444, OptimizeHuffman: true})
}
func BenchmarkEncode420Serial(b *testing.B) {
	benchEncode(b, EncodeOptions{Quality: 90, Subsampling: Subsample420, RestartRows: -1})
}

// Files written by Encode carry a restart marker per MCU row, which lets
// the decoder run the Huffman stage in parallel too.
var rstOnce sync.Once
var rstData []byte

func benchRestart(b *testing.B, den int) {
	_, m := benchInput(b)
	rstOnce.Do(func() {
		var buf bytes.Buffer
		Encode(&buf, m, &EncodeOptions{Quality: 90, Subsampling: Subsample420})
		rstData = buf.Bytes()
	})
	for b.Loop() {
		if _, _, err := DecodeLinear(rstData, &Options{ScaleDenom: den}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeRestartLinear(b *testing.B)       { benchRestart(b, 1) }
func BenchmarkDecodeRestartLinearEighth(b *testing.B) { benchRestart(b, 8) }

func BenchmarkDecodeRestartStdlib(b *testing.B) {
	_, m := benchInput(b)
	rstOnce.Do(func() {
		var buf bytes.Buffer
		Encode(&buf, m, &EncodeOptions{Quality: 90, Subsampling: Subsample420})
		rstData = buf.Bytes()
	})
	for b.Loop() {
		if _, err := jpeg.Decode(bytes.NewReader(rstData)); err != nil {
			b.Fatal(err)
		}
	}
}
