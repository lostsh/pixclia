package main

// End-to-end benchmarks of the edit path on real files. They need sample
// files and are skipped otherwise:
//
//	RAWROOM_SAMPLES=/path/to/samples-raw go test -run '^$' -bench . -benchtime 3x
//	RAWROOM_BENCH_JPEG=/path/to/24mp.jpg  (optional, for the JPEG benchmarks)
//
// docs/performance.md records the results.

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lostsh/rawroom/internal/develop"
	"github.com/lostsh/rawroom/internal/raw"
	"github.com/lostsh/rawroom/internal/recipe"
)

const benchRaw = "Sony_ILCE-7M3___DSC0009.ARW" // 24 MP, the reference size

func benchSample(b *testing.B, name string) string {
	dir := os.Getenv("RAWROOM_SAMPLES")
	if dir == "" {
		b.Skip("RAWROOM_SAMPLES not set")
	}
	p := filepath.Join(dir, name)
	if _, err := os.Stat(p); err != nil {
		b.Skip(err)
	}
	return p
}

func benchJob(b *testing.B, in, out string, r *recipe.Recipe) job {
	c, err := r.Compile()
	if err != nil {
		b.Fatal(err)
	}
	f, err := c.Output.CheckOutputPath(out)
	if err != nil {
		b.Fatal(err)
	}
	return job{In: in, Out: out, Recipe: r, C: c, Format: f}
}

// BenchmarkEditRaw is `rawroom edit X.ARW -o out.jpg --quality 90`, with
// the stage times reported as metrics.
func BenchmarkEditRaw(b *testing.B) {
	in := benchSample(b, benchRaw)
	j := benchJob(b, in, filepath.Join(b.TempDir(), "o.jpg"), &recipe.Recipe{Output: &recipe.Output{Quality: 90}})
	var dec, ren, enc float64
	for b.Loop() {
		r := process(j)
		if r.Error != nil {
			b.Fatal(r.Error.Message)
		}
		dec += r.Timing.Decode
		ren += r.Timing.Render
		enc += r.Timing.Encode
	}
	n := float64(b.N)
	b.ReportMetric(dec/n, "decode-s")
	b.ReportMetric(ren/n, "render-s")
	b.ReportMetric(enc/n, "encode-s")
}

// BenchmarkRawPhases separates raw decoding from development.
func BenchmarkRawPhases(b *testing.B) {
	in := benchSample(b, benchRaw)
	var dec, dev time.Duration
	for b.Loop() {
		t := time.Now()
		im, err := raw.DecodeFile(in, raw.Options{})
		if err != nil {
			b.Fatal(err)
		}
		dec += time.Since(t)
		t = time.Now()
		if _, err := develop.Develop(im, develop.Options{}); err != nil {
			b.Fatal(err)
		}
		dev += time.Since(t)
	}
	b.ReportMetric(dec.Seconds()/float64(b.N), "rawdecode-s")
	b.ReportMetric(dev.Seconds()/float64(b.N), "develop-s")
}

// BenchmarkPreviewRaw is `rawroom edit X.ARW -o out.jpg --resize 1024`:
// the half-size development path.
func BenchmarkPreviewRaw(b *testing.B) {
	in := benchSample(b, benchRaw)
	r := &recipe.Recipe{}
	if err := r.SetParam("resize", "1024"); err != nil {
		b.Fatal(err)
	}
	j := benchJob(b, in, filepath.Join(b.TempDir(), "o.jpg"), r)
	for b.Loop() {
		if r := process(j); r.Error != nil {
			b.Fatal(r.Error.Message)
		}
	}
}

func benchJPEG(b *testing.B) string {
	p := os.Getenv("RAWROOM_BENCH_JPEG")
	if p == "" {
		b.Skip("RAWROOM_BENCH_JPEG not set")
	}
	return p
}

// BenchmarkEditJPEG is `rawroom edit X.jpg -o out.jpg` at full size.
func BenchmarkEditJPEG(b *testing.B) {
	j := benchJob(b, benchJPEG(b), filepath.Join(b.TempDir(), "o.jpg"), &recipe.Recipe{})
	for b.Loop() {
		if r := process(j); r.Error != nil {
			b.Fatal(r.Error.Message)
		}
	}
}

// BenchmarkEditJPEGResize is `rawroom edit X.jpg -o out.jpg --resize 2048`.
func BenchmarkEditJPEGResize(b *testing.B) {
	r := &recipe.Recipe{}
	if err := r.SetParam("resize", "2048"); err != nil {
		b.Fatal(err)
	}
	j := benchJob(b, benchJPEG(b), filepath.Join(b.TempDir(), "o.jpg"), r)
	for b.Loop() {
		if r := process(j); r.Error != nil {
			b.Fatal(r.Error.Message)
		}
	}
}

// BenchmarkAuto is `rawroom auto X.jpg` (solve only, no render).
func BenchmarkAuto(b *testing.B) {
	in := benchJPEG(b)
	for b.Loop() {
		if err := runIO([]string{"auto", in, "--json"}, nil, io.Discard, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkAnalyze is `rawroom analyze X.jpg`.
func BenchmarkAnalyze(b *testing.B) {
	in := benchJPEG(b)
	for b.Loop() {
		if err := runIO([]string{"analyze", in, "--json"}, nil, io.Discard, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}
