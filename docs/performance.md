# Performance

How rawroom's speed is measured, what has changed, and what is still slow.

## How to measure

```sh
# whole command: wall time, CPU time (user+sys), peak RSS
/usr/bin/time -v rawroom edit X.ARW -o out.jpg --quality 90

# CPU / allocation profile of any command (environment only; the CLI surface is unchanged)
RAWROOM_CPUPROFILE=cpu.prof rawroom edit X.ARW -o out.jpg && go tool pprof -top rawroom cpu.prof
RAWROOM_MEMPROFILE=mem.prof rawroom edit X.ARW -o out.jpg

# stage benchmarks (bench_test.go): raw decode vs develop, edit raw/JPEG, preview, auto, analyze
RAWROOM_SAMPLES=/path/to/samples-raw RAWROOM_BENCH_JPEG=/path/to/24mp.jpg \
  go test -run '^$' -bench . -benchtime 3x .
```

The samples are the CC0 files from `scripts/fetch-samples.sh` (raw.pixls.us).

## Results

Machine: Intel Core Ultra 7 258V (4 P-cores and 4 LP E-cores), Go 1.27.4.
Each cell is the best of 3 to 5 runs. These were taken on a busy machine,
so compare CPU time and peak RSS; idle-machine wall times are in
[`bench/results/REPORT.md`](../bench/results/REPORT.md).

`rawroom edit IN -o out.jpg --quality 90`:

| input | before: wall / CPU / RSS | after: wall / CPU / RSS |
|---|---|---|
| GX80 RW2, 16 MP | 1.22 s / 4.01 s / 436 MB | (load) / 3.94 s / 441 MB |
| A7 III ARW, 24 MP | 1.58 s / 6.16 s / 650 MB | (load) / 5.79 s / 650 MB |
| 5D IV CR2, 30 MP | 3.59 s / 7.21 s / 820 MB | 3.89 s / 6.98 s / 781 MB |
| A1 ARW, 50 MP | 5.36 s / 12.70 s / 1346 MB | 4.96 s / 12.39 s / 1309 MB |
| A7R IV ARW, 61 MP | 7.55 s / 14.71 s / 1630 MB | 7.47 s / 13.95 s / 1561 MB |
| JPEG 6000×4000 | 1.86 s / 3.31 s / 660 MB | 1.38 s / 3.14 s / 604 MB |

Other paths:

| command | before: wall / CPU / RSS | after |
|---|---|---|
| `edit 24mp.jpg --resize 2048` | 0.73 s / 1.21 s / 217 MB | 0.82 s / 1.10 s / 216 MB |
| `edit A7III.ARW --resize 1024` (half-size develop) | 0.48 s / 0.76 s / 100 MB | 0.63 s / 0.72 s / 101 MB |
| `auto r6.jpg` (1.6 MP) | 6.9 s CPU | 7.0 s CPU (unchanged, see below) |

Where the CPU goes for a 24 MP raw (A7 III, before): RCD demosaic 28 %,
develop's colour/curve pass (`finishRow` + base curve) 25 %, JPEG encode
(FDCT, quantisation, Huffman) 30 %, render 15 %, raw decode 4 %.

## Changes

1. **Render and encode fused.** `render.Prepare` runs only the stages
   that need the whole image (noise reduction, the regional and texture
   maps, sharpening) and returns a `render.Frame`. The per-pixel stages
   that follow the last whole-image stage (white balance and exposure, tone
   and colour, vignette, grain, quantisation) now run inside
   `jpegx.EncodeRows`'s row callback, in the encoder's workers.
   Removed: up to three full passes over the float image (exposure, tone,
   finish) and the `*image.RGBA` copy (4 B/px, 96 MB at 24 MP) with the
   RGBA→RGB repack in the encoder. With default parameters the float image
   is now read once after development and never written. `edit` and
   `batch` use this path for 8-bit sRGB JPEG output without `--max-bytes`.
   PNG, TIFF, 16-bit and `--max-bytes` (which re-encodes) still render to
   an image first, through the same `Frame` code.
2. **Identity exposure stage skipped.** With temp, tint and exposure at 0
   the white balance and exposure stage is not run at all (it was a full
   read-modify-write pass that left the pixels unchanged).
3. **Profiling hooks.** `RAWROOM_CPUPROFILE` and `RAWROOM_MEMPROFILE`
   (environment variables, so the stable CLI contract is unchanged).
4. **Benchmarks.** `bench_test.go` in the main package: `BenchmarkEditRaw`
   (reports decode, render and encode seconds), `BenchmarkRawPhases`
   (raw decode compared with develop), `BenchmarkPreviewRaw`,
   `BenchmarkEditJPEG`, `BenchmarkEditJPEGResize`, `BenchmarkAuto`,
   `BenchmarkAnalyze`.

**Output.** Pixels are bit-identical. Every stage keeps its order and its
arithmetic; only where it runs changed. This was checked on 48 outputs
(6 inputs, including RW2, ARW, CR3 and DNG, × 5 parameter sets covering
regional tools, texture, dehaze, noise reduction, sharpening, vignette,
grain, black and white, HSL and grading, as PNG, plus JPEG at q90, edited,
and resized to 1024). All 48 files are byte-identical to the previous
build.

`--resize` on raw inputs was checked and does use half-size development:
LoadHint passes MaxDim to develop. A 24 MP raw edited to 1024 px peaks at
100 MB and uses 0.7 s of CPU, including raw decoding.

## Remaining hot spots (not done yet)

These are listed in priority order.

- **`auto` is about 7 s of CPU on a 1.6 MP JPEG.** The solver renders
  full candidates (`internal/analyze/auto.go` calls `render.Render` per
  evaluation). Fix: decode at MaxDim ≈ 1024, evaluate candidates on a
  ≤ 512 px proxy, or on histograms of precomputed statistics. This is
  expected to give 20 to 50× and to meet the < 0.3 s target. Results must
  be re-checked for drift.
- **Peak RSS is set by develop, not encode.** At 24 MP, the peak holds
  the uint16 raw (48 MB), the float32 levels mosaic (96 MB) and the
  float32 RGB output (288 MB) together, plus GC slack. Removing the mosaic
  by applying levels while loading each tile from the uint16 data would
  save 96 MB and one pass. Dropping `raw.Image.Data` before the output is
  allocated is not possible as structured. `debug.SetMemoryLimit` or a
  lower GOGC for the single-image CLI should also be tried.
- **JPEG encoder.** `quantise` takes about 8 % of CPU (a 64-bit multiply
  per coefficient). The quantised coefficients of the whole image are kept
  in memory (2 B per sample, 144 MB at 24 MP in 4:4:4) for the
  optimal-Huffman second pass.
- **Develop.** RCD (1.7 s CPU at 24 MP) and `finishRow` with four
  base-curve lookups per pixel (1.5 s) together are about half of the raw
  path.
- **Batch.** `estimateBytes` assumes 36 B/px. It could drop to about
  24 B/px now that the RGBA copy is gone, which allows more images in
  flight. Images per second for 20 × 24 MP JPEGs and 10 raws were not
  measured on this loaded machine.
