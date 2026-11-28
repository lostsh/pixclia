# Edit pipeline and algorithms

The parameters of the edit pipeline and the algorithm behind each one. Raw
development (before this pipeline) is described in
[`internal/develop/README.md`](../internal/develop/README.md).

## Parameters

Sliders run from -100 to 100 with 0 meaning no change, unless a different
range is given.

| name | range (default) | meaning |
|---|---|---|
| exposure | -5..5 stops | brightness in linear light, with a soft highlight shoulder |
| contrast | | positive: S-curve around mid-grey; negative: flattens (lifts blacks, dims whites) |
| highlights / shadows | | regional: highlights acts on bright regions (negative recovers them), shadows on dark regions (positive opens them) |
| whites / blacks | | move the white point and the black point |
| temp / tint | | relative white balance. temp: negative cooler, positive warmer. tint: negative greener, positive more magenta |
| vibrance | | raises saturation, most in muted colours |
| saturation | | uniform saturation (-100 gives grey) |
| hsl_<band>_hue/sat/lum | bands red, orange, yellow, green, aqua, blue, purple, magenta | hue shift (±100 ≈ ±30°), saturation scale, value ±60% |
| grade_<shadow/mid/high/global>_hue | 0..360 | tint hue of the zone |
| grade_<zone>_sat | 0..100 | tint strength |
| grade_<zone>_lum | | lightness of the zone |
| grade_blend | 0..100 (50) | how much the zones overlap |
| grade_balance | | moves the split between shadows and highlights |
| curves | `{"rgb":[[x,y],…],"r":…,"g":…,"b":…}`, points in 0..1 | natural cubic splines: rgb first, then the channel curve |
| bw | 0/1 | black and white (Rec.709 luminance) |
| vigAmount | (0) | post-crop vignette (negative darkens the edges) |
| vigMidpoint / vigFeather | 0..100 (50) | where the fall-off starts, and how wide it is |
| vigRoundness | (0) | 0 follows the frame, +100 circle, -100 rounded rectangle |
| nrColor | 0..100 | colour (chroma) noise reduction |
| nrLuma | 0..100 | luminance noise reduction |
| sharpAmount | 0..100 | unsharp mask on luma |
| sharpRadius | 0.5..3 (1) | Gaussian sigma in pixels |
| sharpMasking | 0..100 | restricts sharpening to edges |
| texture | | fine local contrast (negative smooths) |
| clarity | | local contrast at region scale (negative smooths) |
| dehaze | | removes (positive) or adds (negative) haze |
| grainAmount / grainSize / grainRoughness | 0..100 (0 / 25 / 50) | monochrome film grain |
| lut | path | a LUT file (`.cube`, `.3dl`, `.spi1d`, `.spi3d`, `.csp`, `.clf`, `.cc`/`.ccc`/`.cdl`, `.look`, or a HaldCLUT `.png`), see [standards.md](standards.md) |
| hald | path | a HaldCLUT PNG of any level 2..16 (not together with `lut`) |
| lutInterp | `tetrahedral` (default) or `trilinear` | 3D interpolation for `lut` and `hald` |
| lutAmount | 0..100 (100) | blend between the input and the LUT result |

`lut`, `hald` and `lutInterp` are text: `--set lut=looks/a.cube` or
`{"lut": "looks/a.cube"}`. Relative paths are relative to the current
directory. The file is read and checked when the parameters are read, so a
bad file fails before any image is processed. Each file is parsed once per
run, even in a batch.

## Pipeline and algorithms

The image is held as float32 RGB. White balance, exposure and the regional
tools work in linear light. Tone and colour work in sRGB-encoded values. Rows
are spread over every core.

1. **Decode**: stdlib `image/jpeg`. YCbCr is converted to RGB in parallel, the
   EXIF orientation is applied, and a 256-entry table converts to linear light.
2. **Noise reduction**: works on Y′ and the colour differences Cb = B′−Y′ and
   Cr = R′−Y′. A separable cross-bilateral filter guided by Y′ smooths
   without crossing brightness edges. Chroma is filtered at half resolution
   (camera JPEGs store chroma at half resolution anyway) and upsampled
   bilinearly. Luma is filtered at full resolution.
3. **White balance**: channel gains in log2 space. temp tilts red against blue,
   tint moves green against red and blue. Green keeps gain 1, so luminance
   stays roughly constant.
4. **Exposure**: a generalised Reinhard shoulder `y = Gx / (1 + (G^p−1)x^p)^(1/p)`
   with p = 1.15 and G = 2^(1.42·ev). Its slope in the shadows is G, and input
   1.0 maps exactly to 1.0, so there is no hard clip. Mid-grey moves by about
   +ev stops. The result is a 60/40 blend of the curve applied per channel and
   the curve applied to luminance with the colour ratios kept (gamut-fitted).
   Negative ev is a plain gain.
5. **Regional map** (highlights, shadows, clarity, dehaze): the mean log2
   luminance and the mean darkest channel are taken over a grid of 96 cells on
   the long edge. The grid gets two 5×5 bilateral passes (range σ = 1 stop).
   Each pixel reads it back by joint bilateral upsampling: the 4 nearest cells
   are weighted bilinearly and by how close their log luminance is to the
   pixel's own. This avoids halos.
   * shadows: `+1.45·s·(1−smoothstep(0,1,v))` stops; highlights:
     `+0.86·h·√v` stops, where v is the perceptual brightness of the region.
     The gain multiplies all three channels, so local contrast and colour are
     kept.
   * clarity: `0.5·c·clamp(L−R, ±2)` stops in the midtones (L is the pixel's
     log luminance, R the region's).
   * dehaze: inverts the haze model I = J·t + A(1−t). The transmission t comes
     from the regional dark channel, and the airlight A is the 99th percentile
     of the regional luminance. A negative amount blends toward A.
6. **Texture**: `0.6·t·clamp(L − blur(L), ±1)` stops. The blur is a Gaussian
   with σ = long edge / 700, done as three running-sum box blurs, O(1) per
   pixel.
7. **Saturation / vibrance**: scaling around linear luminance, so luminance is
   unchanged. Vibrance is weighted by (1−s)², where s = 1 − √(min/max).
8. **Tone table**: whites/blacks levels (white point ÷(1−0.23w) or
   ×(1+0.12w); black point lift 0.157b or crush 0.17b), then contrast (a
   normalised logistic S-curve, or a linear squeeze toward 0.5 when negative).
   All of this is baked into one 4096-entry table read with interpolation.
9. **HSL**: works in HSV. The 8 bands cross-fade with smoothstep between
   neighbouring centres, so the weights always sum to 1. Every effect fades in
   with `smoothstep(0.02, 0.15, S)`, so near-grey pixels are untouched.
10. **B&W**: Rec.709 luminance.
11. **Colour grading**: shadow, mid and highlight weights from smoothsteps of
    luma (split = 0.5 − 0.3·balance, overlap from blend). Each zone adds a
    luma-neutral offset toward its hue, plus lightness.
12. **Curves**: natural cubic splines (tridiagonal Thomas solve), clamped to
    0..1. When the points are monotone, a running maximum removes overshoot.
    The splines are baked into per-channel tables.
12b. **LUT** (`lut` / `hald`): applied to the display-referred,
    sRGB-encoded values that LUT authors expect (the same values a JPEG
    holds), after every tone and colour slider and the curves, and before
    sharpening, vignette and grain. Inputs outside the table's domain are
    clamped to it. The output is not clamped until the final quantisation.
    `lutAmount` mixes linearly with the input:
    `out = in + amount·(LUT(in) − in)`.
13. **Sharpening**: unsharp mask on luma with the detail clamped to limit
    halos. The masking threshold applies to the gradient of the blurred luma.
14. **Vignette**: superellipse distance with a smoothstep fall-off, starting at
    0.29 + 0.7·midpoint and as wide as 0.05 + 1.05·feather. The value is
    multiplied by (1 + 0.95·amount·w).
15. **Grain**: two octaves of value noise from an integer avalanche hash
    (deterministic, no shared RNG state), weighted toward the midtones,
    monochrome.
16. **Quantise and encode**: values are clamped and rounded to nearest in
    parallel into an `image.RGBA` (or `image.RGBA64` for `--depth 16`), then
    encoded with stdlib `image/jpeg` (4:2:0 chroma) or `image/png`.

**Speed techniques**:

* Fast log2 and exp2 on float bits plus short series (error about 1e-6).
* Tables for the sRGB transfer function, the tone curves, the exposure curve
  and the bilateral range weights.
* Half-resolution chroma noise reduction.
* Running-sum box blurs, and a vertical pass that reads row by row.
* Plain-comparison clamps: Go's float min/max are slower in hot loops.
