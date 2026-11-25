# develop: raw development

`develop.Develop(*raw.Image, Options)` turns sensor data from package `raw`
into linear-light float32 RGB with sRGB primaries, display-referred (0..1),
orientation applied: the input that package `render` expects.

## Passes

| path | passes over memory |
|---|---|
| full size (`""`, `rcd`, `mhc`, `bilinear`) | 1. levels + white balance + clip → float32 mosaic. 2. tiles of 176² (+ border, mirrored at the image edges, which keeps the CFA phase) demosaiced in per-worker buffers that stay in cache, then each row goes straight through highlight reconstruction, colour matrix (exposure folded in), gamut compression, base curve, and is stored at its oriented position. |
| half size (`half`, or `MaxDim` ≤ half the long edge) | 1 pass: every 2×2 (Bayer) or 3×3 (X-Trans) block, or (2k)² when `MaxDim` allows, is averaged per colour from the uint16 data and finished. No interpolation at all. |
| linear raw (Channels = 3) | 1 pass, with k×k box averaging for `MaxDim`. |

With `Highlights` at its default, a strided scan builds a coarse chroma grid
first (skipped entirely when nothing is clipped). Everything runs in
parallel with `raster.ParallelRows`; there are no per-pixel allocations.
The 3×3 matrix lives in locals, the curve is a table, and the inner loops
avoid the `min`/`max` builtins (NaN handling costs branches) and use
branch-free `abs` and select in RCD (on noisy data mispredicted branches
cost several times the arithmetic).

## Levels and white balance

`v = clamp((raw − black[pos]) · mul[c] / (white − black[pos]), 0, clip[c])`,
with the multipliers normalised so that the smallest is 1. Every channel
therefore saturates at its own level `clip[c] = mul[c]` (`clip`: at 1).

White balance (`WB`):

* `""`/`camera`: the as-shot multipliers; daylight if absent.
* `daylight`: the camera's response to D65 from the colour matrix,
  `mul = 1 / (ColorMatrix · XYZ_D65)`.
* `auto`: on superpixels (≤ 250 000 sampled), ignoring saturated and nearly
  black ones, the geometric mean of the grey-world and white-patch (brightest
  3 %) estimates.
* `"5200"` (kelvin) with `Tint`: chromaticity on the Planckian locus (Kang et
  al. 2002) below 4000 K, the CIE daylight locus above 5000 K, blended in
  CIE 1960 uv between; tint moves perpendicular to the locus by
  Duv = tint·0.0002 (positive = greener light assumed = more magenta image,
  as in common editors). xy → XYZ → camera through the colour matrix →
  multipliers.

## Highlight reconstruction (default `reconstruct`)

Clipped green with unclipped red and blue is the classic source of magenta
highlights; clipping all channels at the lowest level (`clip`) is neutral
but flat. Looking at one pixel is not enough to fill in a clipped channel
(in a blue sky with only green clipped, should green follow red or blue?),
so the colour of clipped areas is taken from their surroundings:

1. Superpixels are binned into 64-photosite cells; each accumulates the
   white-balanced RGB of its bright but unclipped pixels (all channels
   < 85 % of their clip level, weighted by brightness²) → local
   chromaticity k = rgb/(r+g+b).
2. Empty cells (inside clipped areas) take the mean of filled neighbours,
   ring by ring; the grid is then smoothed with a 3×3 binomial filter.
3. Per pixel, with `w_c = smoothstep(0.90, 0.99, c/clip[c])` and k
   interpolated bilinearly (and blended toward neutral by `min w`: if every
   channel is clipped the colour is unknown and white is the safe guess):
   `L = max(Σ(1−w)c / Σ(1−w)k, max w·c/k)` (fitted to the unclipped
   channels, at least each clipped channel's lower bound), and
   `c' = c + w_c · max(0, k_c·L − c)`.

Unclipped pixels are untouched and clipped channels are only raised. The
result exceeds 1; the base curve's white point is the highest clip level,
so the shoulder rolls it into white.

## Demosaicing

Measured on natural content: the superpixel (half-size) image of every
Bayer sample is a ground truth with no interpolation; it is mosaiced again
and demosaiced, PSNR on gamma-encoded values, 1200×800 centre crops of the
19 Bayer samples (`TestSamplesDemosaicPSNR`):

| algorithm | mean PSNR | notes |
|---|---|---|
| bilinear | 36.7 dB | baseline |
| mhc (Malvar-He-Cutler 2004) | 36.5 dB | 5×5 gradient-corrected linear filters; good on smooth content, loses on saturated edges and on this sharp (unfiltered) data |
| **rcd** (default) | **38.8 dB** | best on every sample, +2.1 dB over bilinear |

RCD (after L. Sanz Rodríguez's Ratio Corrected Demosaicing, written from
its description; see rcd.go for the derivation): vertical/horizontal
discrimination from a 7-tap high-pass `[1 −3 −1 6 −1 −3 1]` that ignores
both colours of a CFA line, a 3×3 binomial low-pass as a CFA-invariant
luminance, green at red/blue sites by ratio correction against that
luminance with inverse-squared-gradient weights, then red/blue on colour
differences along the diagonals and finally at green sites.

X-Trans and other non-Bayer patterns use a same-colour-neighbour weighted
mean (3×3, widened to 5×5) and 3×3 superpixels for `half`: a robust
fallback, not a high-quality X-Trans demosaic.

## Colour

`ColorMatrix` is the DNG-style XYZ(D65) → camera matrix. If it is zero the
built-in table is used (cameras_cddl.go: Adobe DNG Converter matrices as
collected by LibRaw, CDDL-1.0, ~790 bodies, matched by maker and model
prefix after normalising the maker, stripping it from the model, and
resolving Canon Rebel/Kiss and Panasonic regional aliases such as
DMC-GX80 → DMC-GX85), else the mean of a few modern sensors.

`camFromSRGB = ColorMatrix · sRGB→XYZ`, each row scaled so sRGB white maps
to camera (1,1,1) (white normalisation: this is what white balance does to
the data), then inverted: white-balanced camera white lands on sRGB white
whatever the illuminant.

### DNG camera profiles

DNGs carry their own profile (`raw.Image.Calibrations`: ColorMatrix,
CameraCalibration and ForwardMatrix per calibration illuminant, plus
AnalogBalance), used per the DNG specification chapter 6 (dngcolour.go)
instead of a single D65 matrix:

1. The white being balanced to (the camera neutral `1/mul` of whatever WB
   mode is chosen) is turned into a chromaticity iteratively: start at D50,
   interpolate the matrices for its correlated colour temperature, map the
   neutral to XYZ, repeat until it converges.
2. Matrices are interpolated linearly in inverse CCT between the two
   calibrations bracketing the white (clamped outside: the Leica Q2 has
   only StdA and D50 matrices; it used to have its D50 matrix treated as
   D65). CCT is the nearest point of the Planckian locus (Kang et al.) in
   CIE 1960 uv, found by a scan in mireds plus golden-section search.
3. Camera → XYZ D50: with ForwardMatrix, `FM · diag(1/refNeutral) ·
   (AB·CC)⁻¹`; without, `Bradford(white → D50) · (AB·CC·CM)⁻¹`. Then
   Bradford D50 → D65 and XYZ → sRGB, normalised so camera white has
   luminance 1 (as for the D65 path).

`daylight` and kelvin white balances pick their multipliers through the
matrix interpolated for their own white. Non-DNG files keep the D65 path
above. Not implemented: ProfileHueSatMap / ProfileLookTable, dual-illuminant
`Other` (IlluminantData), BaselineExposureOffset.

Mean ΔE76 against `dcraw_emu -w -o 1 -h` on the DNGs decoded by pixclia
(`TestSamplesDNGColour`; LibRaw uses one matrix and no ForwardMatrix, so
this measures the size of the change, not an error):

| file | D65 matrix | DNG profile |
|---|---|---|
| Leica Q2 (StdA + D50 matrices) | 0.01 | 0.18 |
| Ricoh GR III (StdA + D65) | 0.01 | 0.25 |
| Canon 7D Mark II, Adobe DNG (ForwardMatrix + hue/sat and look tables) | 0.05 | 0.67 |
| iPhone 12 Pro (LinearRaw) | 24.5 | 24.3 (LibRaw renders this linear DNG differently; not a matrix issue) |

ForwardMatrix is used only when the profile has no ProfileHueSatMap /
ProfileLookTable: Adobe fits the ForwardMatrix together with those tables,
and without them it renders much less saturated (7D Mark II: ΔE 7.0 instead
of 0.67, visibly washed out).

### DNG OpcodeList3

Lens corrections stored in OpcodeList3 (opcodes.go) are applied to the
demosaiced active area in camera space, before the colour matrix, as the
specification orders: WarpRectilinear (radial + tangential, per-plane
coefficients so lateral CA is corrected too), WarpFisheye,
FixVignetteRadial, MapTable, MapPolynomial, DeltaPerRow/Column,
ScalePerRow/Column. When a file has any, development stages the whole
active area as planar float32 white-balanced camera RGB (highlights already
reconstructed), runs the point opcodes in place and fuses the last warp
into the final pass: each output pixel of the DefaultCrop is mapped through
the warp per colour plane and sampled with Catmull-Rom bicubic, then goes
through the colour matrix and tone curve. The optical centre is relative to
the active area and radii are normalised by the distance to its farthest
corner. Staging costs one more full-size float RGB buffer (≈ 560 MB and
~2 s for the 47 MP Leica Q2 at full size; previews stage at their reduced
size). TrimBounds and WarpRectilinear2 are not implemented.

OpcodeList1/2 (applied by the decoder on raw data) cover GainMap, the bad
pixel fixes, MapTable, MapPolynomial, DeltaPer* and ScalePer*.

### Gamut

Out-of-gamut colours (a negative channel) are desaturated toward their own
luminance just enough to bring the lowest channel to 0: luminance and hue
are kept and the mapping is continuous (no per-channel clip).

Against LibRaw `dcraw_emu -w -o 1 -4 -h -H 0` (same matrices, linear
output, clipped highlights) the mean ΔE76 over mid-tones is 0.00-0.05 on
16 of 19 files (`TestSamplesVsLibRaw`).

## Exposure and base curve

Gain = 2^(BaselineExposure + 1.2) (`Base: "linear"`: BaselineExposure
only). The 1.2 stops bring mid grey where cameras put it in their JPEGs:
the median luminance of our rendering matches the embedded camera JPEGs of
the 20 samples to within 0.1 EV on average (per file −0.8 to +1.2 EV: Canon renders
brighter, and one Sony JPEG is deliberately dark;
`TestSamplesBrightness`).

The curve is a Naka-Rushton sigmoid in log exposure,
`f(x) = a·x^c/(x^c + k)`, c = 1.18, with f(0.18) = 0.18 (mid grey kept:
sRGB 0.46) and f(white) = 1, where white is the largest value the pipeline
can produce (gain × highest clip level), so highlights roll off instead of
clipping. It is applied 60 % per channel (as camera JPEG engines do: bright
saturated colours desaturate toward white, everything stays within 0..1)
and 40 % on luminance with the RGB ratios kept (no hue shifts in the
mid-tones), the same split `render` uses for exposure. It is tabulated on
the float32 bit pattern (128 entries per octave, linear interpolation), so
it is exact to 1e-4 from 2^-14 to the white point.

## Testing

Unit tests use synthetic mosaics (flat fields, tiling seams, orientation,
blown highlights, X-Trans, linear raw, kelvin WB, camera lookup). Sample
tests run only with `PIXCLIA_SAMPLES` set; they decode through LibRaw as a
black box (`testdata/librawdump/librawdump.c`, built on the fly) so the
developer can be checked independently of pixclia's decoders. See the top
of samples_test.go for the environment variables.
