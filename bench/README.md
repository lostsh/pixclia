# pixclia benchmark harness

Compares pixclia with **darktable-cli, rawtherapee-cli, ImageMagick 7, libvips
and LibRaw** (plus **rawpy**, LibRaw for Python) on equivalent tasks. One command:

```sh
bench/run.sh                      # setup → support matrix → T1..T6 → results/REPORT.md
PRELIMINARY=1 bench/run.sh        # same, report labelled preliminary
bench/run.sh T3 T4n               # only some tasks (REPORT.md covers every result on disk)
ONLY_TOOLS="pixclia imagemagick" bench/run.sh T3
QUICK=1 SKIP_SETUP=1 bench/run.sh # 1 run per measurement, no downloads (smoke test)
PIXCLIA_BIN=/path/to/pixclia bench/run.sh   # use a prebuilt binary (default: go build the repo)
```

A full run takes about **1 hour** on the 8-CPU reference container (about 43 min of
timed measurements, plus darktable/RT batches, the support matrix and the first-time
tool download). It will take longer once pixclia's raw rows stop being `pending`.
`results/machine.json` describes the most recent invocation.

Other knobs: `PIXCLIA_SAMPLES` (raw samples, default `samples/` at the repository root,
fetch with `scripts/fetch-samples.sh`), `RUNS` (default 5), `RUNS_RAW` (3),
`RUNS_BATCH` (2), `WARMUP` (1).

## Files

| path | what |
|---|---|
| `setup.sh` | installs tools into `.tools/` (gitignored), writes `.tools/versions.tsv`. Pinned versions; `LATEST=1` resolves the newest GitHub releases. `--check` only verifies. |
| `tasks.tsv` | **the** task table: one command template per task × tool, with status (`run` / `pending` / `na`) and notes. **pixclia's CLI syntax lives only here.** |
| `run.sh` | runner: inputs, per-measurement scripts, probe run (+peak RSS, output validation), hyperfine timing, contact sheets, report |
| `report.go` | `go run ./bench`: `results/REPORT.md`, `results/charts/*.svg` (hand-written SVG), MAE vs reference |
| `lib/dt_xmp.py` | writes darktable XMP sidecars (lut3d / exposure+colisa+sharpen) from the C param structs |
| `lib/vips_edit.py` | the T4 edit as one pyvips pipeline |
| `lib/mkjobs.sh` | writes a pixclia `--batch` jobs file |
| `lib/support.sh` | raw support matrix: every sample × every raw tool |
| `profiles/*.pp3` | RawTherapee partial profiles |
| `results/` | `json/` (hyperfine + meta per measurement), `REPORT.md`, `charts/`, `contact/`, `support.tsv`, `machine.json`, `versions.tsv`. Output images go to `results/raw/` (gitignored). |

## Tools as installed by `setup.sh`

* **darktable** official x86_64 AppImage, extracted with `--appimage-extract`
  (no FUSE). Run headless via `lib/appimage-run.sh` with
  `--apply-custom-presets false --core --configdir .work/dtcfg --library :memory:`
  and `write_sidecar_files=never`. The AppImage needs host `libwayland-client0`,
  `libdrm2`, `libgbm1`, `libx11-xcb1`, `libasound2`, `libusb-1.0-0` (lut3d!) —
  setup installs them. No OpenCL in the container → CPU path.
* **RawTherapee** official AppImage, extracted; `rawtherapee-cli` with
  `RT_SETTINGS`/`RT_CACHE` pointing into `.work/` (clean, reproducible options).
* **ImageMagick 7** official portable static Linux build (Q16-HDRI, OpenMP, built-in
  LibRaw 0.22.3 raw coder, built-in `.cube` reader). IM6 from apt is recorded but unused.
* **libvips** 8.14 from apt (CLI) + **pyvips** (pure-Python ABI mode, from PyPI
  sdist, needs apt `python3-cffi`) for multi-op pipelines.
* **LibRaw** 0.22.3 tools (`dcraw_emu`, `unprocessed_raw`) from a LibRaw build in `LIBRAW_DIR` (default `/usr/local`).
* **rawpy** 0.28.0 (Python bindings to LibRaw; its wheels bundle LibRaw 0.22.2) with
  Pillow 13.0.0, from PyPI, in a virtual environment under `.tools/`. It is what a
  Python script or agent would use to develop raw files; `lib/rawpy_dev.py` is the
  whole script.
* `hyperfine`, GNU `time`, GNU `parallel` from apt.

## Tasks

| id | what | inputs |
|---|---|---|
| T1 | raw → full-size JPEG q90, each tool's default development | CR2 (5D IV), CR3 (R6), ARW (A7 III), RW2 (S5), RW2-GX80, DNG (GR III) |
| T2 | raw → preview JPEG, long edge 1024, fastest legit path | same |
| T3 | JPEG → 33³ `.cube` (`fuji_provia_100f.cube`) → JPEG q90 | 24 MP + 12 MP JPEG |
| T4 | JPEG → exposure +0.3 EV, contrast +10, saturation +10, Lanczos resize 2048, light sharpen → q90 | 24 MP JPEG |
| T4n | T4 without resize (pixclia can do this today) | 24 MP JPEG |
| T5 / T5n | 20 JPEGs with the T4 / T4n edit, all cores | 10×24 MP + 10×12 MP |
| T6 | raw decode only (unpack CFA) | CR2 CR3 ARW RW2 DNG |
| support | every raw sample × every raw tool → ✓/✗ matrix | all 20 samples |

Test JPEGs are developed with `dcraw_emu -w` → vips Q95 from the Sony A7 III
ARW (6024×4024) and the iPhone 12 Pro DNG (3024×4032).

## Measurement

* Each tool command becomes a script `.work/cmd/<task>__<case>__<tool>.sh`
  (variables + the template from `tasks.tsv`), run as `bash script` — the same
  ~2 ms bash start-up for every tool.
* **Probe run** first (untimed, also warms the page cache): `/usr/bin/time -v`
  gives peak RSS (max RSS of the largest process in the tree — for `parallel`
  batches it is *per process*, not the sum), then the output is validated
  (readable by vips, expected count, long edge ≤ 1024/2048 where a resize is
  required). Failure → `FAIL`, or `pending` for rows marked pending.
* **Timing**: `hyperfine -N --warmup 1 --runs N --prepare <empty the output dir>`.
  Output dirs are emptied before every run (darktable would otherwise write
  `out_01.jpg`).
* Quality: T3/T4/T4n report MAE (0–255) vs the ImageMagick output (over the
  overlapping area; images differing by > 2 px are not compared). For T1 there
  is no meaningful metric — each tool's default look differs — so the runner
  writes **contact sheets** (`results/contact/`) for a human to eyeball.

## Fairness rules

1. **Warm cache**: inputs are read once by the probe run plus warmup before timing.
2. **Same output contract**: 8-bit sRGB JPEG, quality 90, **4:2:0 chroma
   subsampling forced everywhere** (`-sampling-factor 2x2`, `subsample-mode=on`,
   `-js1`; darktable and Go encoders default to 4:2:0). Same dimensions within
   a couple of pixels (darktable rounds 2048→2047 on some aspect ratios; raw
   crops differ by a few pixels between decoders).
3. **Threads**: every tool runs with its default threading on all 8 CPUs for
   single-image tasks (IM OpenMP, vips thread pool, darktable/RT OpenMP,
   pixclia goroutines). Exception: `dcraw_emu` is single-threaded by design.
   For batches each tool uses the cores the way a user would: `parallel -j8`
   with `MAGICK_THREAD_LIMIT=1` / `VIPS_CONCURRENCY=1` for IM and vips (one
   single-threaded process per core); darktable folder mode and RT batch mode
   (one process, images in sequence, each image multi-threaded — that is how
   those CLIs work); pixclia `--batch --jobs 8`.
4. **Start-up is included**: darktable-cli pays ~1–1.5 s of start-up (module
   loading, in-memory library) per invocation, RT ~0.3 s, pyvips ~0.1 s. That
   is the real cost an agent pays per call.
5. **Each tool's legit fast path** is allowed in T2 (darktable `--hq false`,
   LibRaw `-h` half-size); tools without one do a full decode + resize.

## Known non-equivalences

* **T1/T2 looks differ by design**: darktable applies its scene-referred
  defaults (exposure +0.7 EV, sigmoid tone mapping, highlight reconstruction),
  RT its default raw profile (AMaZE, auto-matched curve…), IM and LibRaw
  dcraw-style processing (AHD, gamma 2.2 BT.709 curve, no tone mapping).
  LibRaw T1 uses vips only for JPEG encoding of the piped PPM.
* **T3**: RT can't read `.cube`; it uses the matching HaldCLUT PNG
  (`standards/haldclut/rawtherapee/Fuji Provia 100F.png`, level 12 = 144³
  entries vs 33³). IM7 reads the `.cube` itself (interpolated Hald). darktable
  uses its lut3d module in sRGB, tetrahedral interpolation. libvips has no 3D
  LUT operation (`maplut` is 1-D) → n/a.
* **T4 parameters are approximate**: there is no common definition of
  "contrast +10". Used: IM `-sigmoidal-contrast 1.5x50%` and `-modulate 100,110`,
  vips linear ×1.1 around mid-grey and LCh chroma ×1.1, darktable `colisa`
  (contrast 0.1, saturation 0.1; deprecated module but still processed) +
  `exposure` +0.3 + `sharpen` defaults, RT Exposure/Contrast/Saturation 10 +
  USM. Exposure is applied in linear light everywhere. MAE vs IM is a sanity
  check, not a ranking.
* **Operation order**: IM and vips resize *first* then edit at 2048 px (what an
  efficient user writes); darktable (`--hq true`) and RT process at full size
  then downscale. That is a real implementation advantage, kept on purpose and
  noted here.
* **rawpy** timings include starting Python and importing rawpy, NumPy and
  Pillow (about 0.15 s), as running a script does. rawpy only develops raw
  files, so it is n/a for the JPEG tasks (T3 to T5).
* **T6**: LibRaw `unprocessed_raw` writes a 16-bit PGM (the write is included);
  pixclia's decode-only command is a placeholder (`pending`).
* darktable has no CPU/OpenCL choice to make here (no GPU in the container).
* The JPEG decoders differ (libjpeg-turbo in IM/vips/RT/darktable vs pixclia's own).

## Updating the results

1. Every tool's command is one row of `tasks.tsv`. A row's status is `run`,
   `pending` (measured if it works, never fails the run) or `na`.
2. `PIXCLIA_BIN=/path/to/pixclia bench/run.sh` (or let it `go build`).
3. Commit `bench/results/` (json, REPORT.md, charts, contact sheets; the
   images under `results/raw/` stay ignored), then regenerate the README
   charts with `bench/viz/measure.sh` and `python3 bench/viz/make.py`.
