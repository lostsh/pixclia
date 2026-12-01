# Colour standards: LUTs and presets

What rawroom reads, how each format maps onto the pipeline, and how the
LUT results were verified against ImageMagick, ffmpeg and OpenColorIO.

## Standards

rawroom reads three open, documented formats for colour recipes. Downloaded
example recipes that may be redistributed are in [`standards/`](../standards/),
with their licences and source URLs.

### Cube LUTs (`lut`)

Implements the Adobe **Cube LUT Specification 1.0** (2013, format
originally by IRIDAS):

* text lines; `#` comment lines anywhere; blank lines skipped;
* keywords before the table, each at most once: `TITLE "text"`,
  `DOMAIN_MIN r g b`, `DOMAIN_MAX r g b` (defaults 0 0 0 / 1 1 1, min must
  be below max), and `LUT_1D_SIZE N` (2..65536) or `LUT_3D_SIZE N` (2..256);
* 1D: N rows of `r g b`, three independent tables with linear
  interpolation; 3D: N³ rows with **red changing fastest** (index
  r + N·g + N²·b), interpolated **tetrahedrally** (what the spec asks for)
  or trilinearly;
* inputs are mapped through the per-channel domain and clamped to it.

The parser is strict. It rejects the following, naming the line: unknown
or repeated keywords, a keyword after the data, a row without exactly 3
numbers, NaN or Inf, a number beyond ±1e37, a size out of range, too few or
too many rows, and a min not below its max. It also accepts what common
tools write: CR or CRLF line ends, a trailing `# comment` after a data row,
and the DaVinci Resolve form with both `LUT_1D_SIZE` and `LUT_3D_SIZE` in
one file (the 1D shaper rows come first, then the 3D rows), with
`LUT_1D_INPUT_RANGE` / `LUT_3D_INPUT_RANGE lo hi`.

### HaldCLUT (`hald`)

A level-L HaldCLUT is a square image of L³×L³ pixels. It holds an N³ table
with N = L². Pixel i, in raster order, is the output for lattice point
r + N·g + N²·b = i, so red changes fastest, as in a cube. This is the
layout used by ImageMagick `-hald-clut`, G'MIC, darktable, RawTherapee
"Film Simulation" and ffmpeg `haldclut`. rawroom reads PNG (8 or 16 bit,
RGB, grey or palette) for levels 2..16. Level 12 (1728×1728, a 144³
table) is the RawTherapee standard. TIFF HaldCLUTs must be converted to
PNG first, because the Go standard library has no TIFF decoder. The table
is applied exactly like a 3D cube on [0,1], with the same interpolation
choice.

`rawroom hald2cube in.png out.cube --size 33` writes a HaldCLUT (or a
1D/3D cube) as a standard 3D cube. This lets the same recipe run in
ffmpeg, Resolve or OCIO.

### Lightroom / Camera Raw presets (`xmp2json`)

`rawroom xmp2json preset.xmp > params.json` reads the `crs:` namespace
(`http://ns.adobe.com/camera-raw-settings/1.0/`). It accepts settings
written as attributes or as child elements, tone curves as `rdf:Seq`, and
the profile as a nested `crs:Look`. It also reads the older Lua-literal
`.lrtemplate` format (literals only; nothing is evaluated). The output is
rawroom params JSON that `--params` and batch jobs accept unchanged. Only
non-neutral values are written. Warnings go to stderr:

* every setting that is not supported and has a non-neutral value, with
  its panel (calibration, B&W mix, lens, geometry, ...);
* one summary line listing the unsupported settings that sit at their
  neutral value (they have no effect);
* any value clamped to rawroom's range, any approximation, the profile
  (`crs:Look`), and structured settings such as masks or local
  adjustments.

Only preset metadata is skipped silently: `Name`, `UUID`, `Group`,
`Cluster`, `PresetType`, `Version`, `ProcessVersion`, `Supports*`,
`HasSettings`, `Copyright`, `ContactInfo`, `ShortName`, `SortName`,
`Description`, `RequiresRenditionBehavior` and `CameraModelRestriction`.

| XMP field(s) | rawroom | conversion |
|---|---|---|
| Exposure2012 | exposure | stops, 1:1 |
| Contrast2012, Highlights2012, Shadows2012, Whites2012, Blacks2012 | contrast, highlights, shadows, whites, blacks | 1:1 (−100..100) |
| IncrementalTemperature, IncrementalTint | temp, tint | 1:1 (Lightroom's relative sliders for JPEG/TIFF) |
| Temperature (K), or WhiteBalance = Daylight/Cloudy/Shade/Tungsten/Fluorescent/Flash | temp | **approximation**: shift from an assumed 5500 K shot, 1 unit per mired (`1e6/5500 − 1e6/K`), with a warning |
| Tint (absolute, ±150) | tint | **approximation**: ×100/150, with a warning |
| Vibrance, Saturation | vibrance, saturation | 1:1 |
| HueAdjustment⟨Band⟩, SaturationAdjustment⟨Band⟩, LuminanceAdjustment⟨Band⟩ (Red, Orange, Yellow, Green, Aqua, Blue, Purple, Magenta) | hsl_⟨band⟩_hue/sat/lum | 1:1 |
| SplitToningShadowHue/Saturation, SplitToningHighlightHue/Saturation (Lightroom 10+ colour grading writes these), ColorGradeMidtoneHue/Sat, ColorGradeGlobalHue/Sat, ColorGrade{Shadow,Midtone,Highlight,Global}Lum | grade_{shadow,mid,high,global}_hue/sat/lum | 1:1. `ColorGradeShadowHue/Sat` and `ColorGradeHighlightHue/Sat` (seen in some presets) are accepted as aliases. A hue with zero saturation is dropped. |
| ColorGradeBlending, SplitToningBalance (alias ColorGradeBalance) | grade_blend, grade_balance | 1:1 |
| ToneCurvePV2012, ToneCurvePV2012Red/Green/Blue | curves.rgb / r / g / b | points ÷255; identity curves omitted |
| ConvertToGrayscale = True, or Treatment = "Black & White" | bw = 1 | |
| PostCropVignetteAmount/Midpoint/Feather/Roundness | vigAmount/vigMidpoint/vigFeather/vigRoundness | 1:1 (Style and HighlightContrast are reported) |
| GrainAmount, GrainSize, GrainFrequency (alias GrainRoughness) | grainAmount, grainSize, grainRoughness | 1:1 |
| Sharpness (0..150), SharpenRadius, SharpenEdgeMasking | sharpAmount (×100/150), sharpRadius, sharpMasking | SharpenDetail is reported |
| LuminanceSmoothing, ColorNoiseReduction | nrLuma, nrColor | 1:1 (Detail/Contrast/Smoothness are reported) |
| Clarity2012, Texture, Dehaze | clarity, texture, dehaze | 1:1 |
| Parametric{Shadows,Darks,Lights,Highlights}, *Split | — | reported (use point curves) |
| GrayMixer⟨Band⟩, Red/Green/Blue Hue/Saturation, ShadowTint | — | reported (B&W mix, calibration) |
| Look / profile, RGBTable, Table_* | — | reported. Adobe's embedded profile tables are a proprietary binary. Export the look as a .cube or HaldCLUT and use `lut`/`hald`. |
| Lens*, Defringe*, Perspective*, Crop*, Auto*, masks and local corrections | — | reported |

Sharpness 40 and ColorNoiseReduction 25 are Lightroom's defaults for raw
files, so many presets carry them. They are mapped, and a note is printed.

**These are approximations.** Lightroom's slider semantics are not
published, and no Lightroom reference was available offline. The mapping
only carries each number to the rawroom slider with the same purpose and
range. Each rawroom slider follows its own documented algorithm (see
[the pipeline](pipeline.md)), so a converted preset gives the
same kind of edit, not Lightroom's exact pixels. The parser and the mapping
are unit-tested on 4 real public presets (MIT) and on synthetic XMP and
`.lrtemplate` files.

## LUT accuracy against reference implementations

**Method.** Reference tools: ImageMagick 6.9.11-60 Q16 (`convert in
hald -hald-clut out`, trilinear) and ffmpeg 7.0.2 static
(johnvansickle.com, MD5 verified against the published `.md5`):
`haldclut=interp=…`, `lut3d=file=…:interp=…` and `lut1d`. There is also an
independent float64 implementation (`verify/ref`, written separately from
rawroom), which follows the spec for DOMAIN handling. Test images: three
synthetic charts (a 52³ lattice of every 5th code value, hue/value/
saturation ramps with a grey ramp, and 262,144 random colours) plus three
751×1000 photos, decoded once to PNG so every tool reads identical pixels.
All metrics are on 8-bit RGB: MAE as a percentage of full scale (the same
as ImageMagick's normalised `compare -metric MAE`), and max as the largest
channel difference in 8-bit levels (`-metric PAE`). The scripts and raw
results are in [`verify/`](../verify/).

**Quantisation.** Both references *truncate* to 8 bits, and rawroom rounds
to nearest. ffmpeg's packed 8-bit path uses
`av_clip_uint8(v * 255.0f)`, a float-to-int conversion. ImageMagick's
`-hald-clut` result is exact in Q16 (it agrees with the float64 reference
to 0.002 levels), but its 8-bit PNG writer keeps the high byte. So
comparing the files as written mixes two rounding rules: every pixel
agrees within 1 level, and about 45 % of the values differ by exactly 1
level. The **matched** columns remove this. rawroom writes 16 bits
(`--depth 16`), which is then reduced to 8 bits with the same truncation.

HaldCLUTs: means over the 6 images, max over the 6 images.

| recipe (licence) | level | vs ImageMagick 8-bit as written, trilinear: MAE / max | vs ImageMagick 16-bit, trilinear: MAE / max | vs ImageMagick 8-bit, matched | vs ffmpeg haldclut 8-bit, matched, trilinear / tetrahedral: MAE / max | rawroom vs float64: max |
|---|---|---|---|---|---|---|
| RawTherapee Fuji Provia 100F (CC BY-SA) | 12 | 0.176 % / 1 | 0.0001 % / 0.00 | 0.0000 % / 1 | 0.0003 % / 0.0005 % / 1 | 0.01 |
| RawTherapee Fuji Velvia 100 Generic | 12 | 0.158 % / 1 | 0.0001 % / 0.00 | 0.0000 % / 1 | 0.0001 % / 0.0009 % / 1 | 0.01 |
| RawTherapee Fuji 400H 2 | 12 | 0.176 % / 1 | 0.0001 % / 0.01 | 0.0001 % / 1 | 0.0006 % / 0.0013 % / 1 | 0.01 |
| RawTherapee Kodak Kodachrome 64 | 12 | 0.178 % / 1 | 0.0001 % / 0.00 | 0.0000 % / 1 | 0.0004 % / 0.0011 % / 1 | 0.01 |
| RawTherapee Agfa Vista 200 | 12 | 0.164 % / 1 | 0.0001 % / 0.00 | 0.0000 % / 1 | 0.0006 % / 0.0016 % / 1 | 0.01 |
| RawTherapee Polaroid Polachrome | 12 | 0.181 % / 1 | 0.0001 % / 0.01 | 0.0000 % / 1 | 0.0005 % / 0.0017 % / 1 | 0.01 |
| RawTherapee BleachBypass2 | 12 | 0.168 % / 1 | 0.0001 % / 0.00 | 0.0001 % / 1 | 0.0008 % / 0.0035 % / 1 | 0.01 |
| Sowerby Fuji X-Trans III Classic Chrome (no licence; local only) | 12 | 0.158 % / 1 | 0.0001 % / 0.02 | 0.0001 % / 1 | 0.0004 % / 0.0040 % / 1 | 0.02 |
| Sowerby Fuji X-Trans III Astia (local only) | 12 | 0.146 % / 1 | 0.0001 % / 0.02 | 0.0001 % / 1 | 0.0004 % / 0.0045 % / 1 | 0.02 |
| Pat David Fuji Provia 100F, 16-bit PNG (CC BY-SA) | 8 | 0.189 % / 1 | 0.0001 % / 0.01 | 0.0000 % / 1 | 0.114 % / 0.115 % / 1 ¹ | 0.01 |

¹ ffmpeg converts the 16-bit CLUT to the 8-bit stream format before using
it. ImageMagick and rawroom use all 16 bits.

Cube LUTs against ffmpeg (`lut3d`, or `lut1d` for 1D tables), means over the
6 images and max over the 6 images:

| cube (licence) | type | matched, tetrahedral: MAE / max | matched, trilinear: MAE / max | 8-bit as written, tetrahedral: MAE / max | rawroom vs float64: max |
|---|---|---|---|---|---|
| colour-science `Colour_Correct` (BSD-3) | 3D 4³, outputs outside 0..1 | 0.0027 % / 1 | 0.0008 % / 1 | 0.18 % / 1 | 0.01 |
| colour-science `RGB_1_0.5_0.25` (BSD-3) | 3D 4³ | 0.113 % / 1 ² | 0.112 % / 1 ² | 0.17 % / 1 | 0.00 |
| colour-science `ACES_Proxy_10_to_ACES` (spec Annex A.2) | 1D 32, outputs up to 704 | 0.0000 % / 0 | — | 0.10 % / 1 | 0.00 |
| RawTherapee → 33³: Provia 100F / Velvia 100 Generic / Kodachrome 64 (CC BY-SA, made with `hald2cube`) | 3D 33³ | 0.0007 / 0.0028 / 0.0009 % / 1 | 0.0006 / 0.0027 / 0.0010 % / 1 | 0.17–0.19 % / 1 | 0.01 |
| Sowerby Classic Chrome → 33³ (local only) | 3D 33³ | 0.0020 % / 1 | 0.0018 % / 1 | 0.18 % / 1 | 0.02 |
| synthetic smooth (sin, products) | 3D 17³ | 0.0012 % / 1 | 0.0011 % / 1 | 0.19 % / 1 | 0.01 |
| synthetic rough (random lattice) | 3D 9³ | 0.0009 % / 1 | 0.0011 % / 1 | 0.20 % / 1 | 0.03 |
| synthetic channel swap (b, r, g) | 3D 2³ | 0.010 % / 1 ² | 0.009 % / 1 ² | 0.002 % / 1 | 0.00 |
| synthetic gamma 1/2.2 | 1D 1024 | 0.0000 % / 0 | — | 0.19 % / 1 | 0.01 |
| colour-science `eotf_sRGB_3D` (DOMAIN −0.1..1.5 / −0.15..2 / −0.2..3) | 3D 8³ | 8.4 % / 108 ³ | 8.4 % / 108 ³ | | 0.00 |
| OpenColorIO `iridas_3d` (DOMAIN 0..2 / 1..2 / 0..1) | 3D 2³ | 17.9 % / 255 ³ | 17.9 % / 255 ³ | | 0.01 |
| OpenColorIO `iridas_1d` (DOMAIN −2..2 / 1..2 / 0..1) | 1D 5 | 29.0 % / 255 ³ | — | | 0.00 |

² Ties. These tables produce output values that sit exactly on an 8-bit
level (e.g. g/2 for even g). Truncation then depends on the last float bit:
rawroom's 16-bit value rounds to the exact level, and ffmpeg's float32
result lands just below it. The float64 column shows rawroom is exact.

³ **ffmpeg does not implement DOMAIN_MIN.** ffmpeg 7.0 `vf_lut3d.c` sets
`scale = av_clipf(1/(max − min), 0, 1)` and never subtracts `min`. It also
cannot widen a domain narrower than 1. The Cube specification (5.6, 7.1)
maps DOMAIN_MIN to the first sample. rawroom does that and matches the
float64 reference and the unit tests, which include the spec's own Annex A
samples.

**Result.** With matched quantisation, rawroom reproduces ImageMagick and
ffmpeg on every HaldCLUT and every in-spec cube: mean error ≤ 0.003 %
(0.115 % where ffmpeg quantises a 16-bit CLUT, 0.11 % on exact-tie
tables), and never more than 1 level. Files as written differ by
0.15–0.20 % MAE and at most 1 level, all from round-to-nearest against
truncation. That is under the 0.5 % / 1-level target. At 16 bits, rawroom
agrees with ImageMagick's Q16 HaldCLUT result to 0.02 levels and with the
float64 reference to 0.03 levels. Tetrahedral and trilinear differ by only
0.01–0.03 % MAE (max 0.7 levels) on the film CLUTs, because those tables
are smooth. On a random lattice they differ by 5 %, which is why both are
offered.

Unit tests (`go test ./...`) also check the following. Identity cubes
(2³ to 65³) and identity HaldCLUTs (levels 2, 4, 8) map every 8-bit level
to itself. Through the whole decode → render → 8-bit pipeline, a 33³
identity cube and a level-8 identity HaldCLUT reproduce every input value
exactly (max difference 0). A channel-swap LUT and the spec's
`{r, (3g+b)/4, b}` table are exact. A 4096-point 1D gamma LUT is within
2e-3. On a smooth 33³ table, tetrahedral and trilinear agree within
0.5/255. Parser errors are covered too, and the CLI paths (PNG, 16-bit,
`hald2cube`, `xmp2json`) are exercised.

## Sources

Specifications and format references:

* Adobe, *Cube LUT Specification 1.0* (2013, CC BY-NC-SA 3.0). Originally
  at `wwwimages2.adobe.com/content/dam/acom/en/products/speedgrade/cc/pdfs/cube-lut-specification-1.0.pdf`
  (now 404). The mirror used is
  <https://kono.phpage.fr/images/a/a1/Adobe-cube-lut-specification-1.0.pdf>.
* DaVinci Resolve 1D+3D cube form, as handled by OpenColorIO
  (`tests/data/files/resolve_1d3d.cube`):
  <https://github.com/AcademySoftwareFoundation/OpenColorIO>.
* HaldCLUT: Eskil Steenberg, <http://www.quelsolaar.com/technology/clut.html>.
  ImageMagick `-hald-clut`:
  <https://imagemagick.org/script/command-line-options.php#hald-clut>.
  ffmpeg `haldclut`/`lut3d`/`lut1d`:
  <https://ffmpeg.org/ffmpeg-filters.html#haldclut> and the source
  <https://github.com/FFmpeg/FFmpeg/blob/release/7.0/libavfilter/vf_lut3d.c>.
  RawPedia "Film Simulation" (<https://rawpedia.rawtherapee.com/Film_Simulation>, which returned 404 on 2026-11-26; archived copies are on web.archive.org).
* Camera Raw settings (`crs:`) tag list: ExifTool XMP tags,
  <https://exiftool.org/TagNames/XMP.html#crs>. Adobe XMP specification:
  <https://github.com/adobe/XMP-Toolkit-SDK/tree/main/docs>.

Example recipes, with their licences: see
[`standards/README.md`](../standards/README.md). In short, the RawTherapee
Film Simulation Collection (CC BY-SA 4.0, Pat David, Pavlov Dmitry,
Michael Ezra, <http://rawtherapee.com/shared/HaldCLUT.zip>); Pat David's
CLUTs via <https://github.com/cyangraphics/clut> (CC BY-SA 4.0);
colour-science and OpenColorIO test cubes (BSD-3-Clause); presets from
<https://github.com/peva3/Lightroom-Presets> (MIT) and
<https://github.com/clebert/lightroom-preset> (MIT). The Sowerby Fuji
X-Trans III CLUTs (with Classic Chrome) and the lucamauri `.lrtemplate`
have no licence, so they were used only locally and are not in this
repository.
