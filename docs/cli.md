# pixclia command-line reference

```
pixclia COMMAND [args] [--json]
```

Flags can go anywhere on the line, in the form `--k v` or `--k=v`; `--` ends the flags. With `--json`, each command
writes one JSON document to stdout. Errors go to stderr as `{"error":{"code","message","hint"}}`, and the process exits
with one of the codes in [Exit codes](#exit-codes). Without `--json`, output is short and meant for people.

## edit

```
pixclia edit IN -o OUT [options]
pixclia edit IN OUT [options]
pixclia edit IN... --out-dir DIR [--name TEMPLATE] [options]
pixclia IN OUT [options]                      # original form
```

| option | meaning |
|---|---|
| `--recipe R.json` | base recipe (repeatable; later recipes override earlier ones) |
| `--params P.json` | params or recipe merged on top |
| `--preset P` | `.xmp`, `.lrtemplate`, `.pp3`, `.costyle` or `.dtstyle`, applied under the params |
| `--set k=v,...` | parameters; geometry keys `rotate`, `flip`, `angle`, `resize`, `aspect` and `crop` also work |
| `--lut FILE`, `--lut-amount N` | LUT file (a `.png` is read as a HaldCLUT); blend 0..100 |
| `--crop l,t,r,b` / `px:x,y,w,h` / `...@W:H` | crop as fractions or pixels, with an optional aspect ratio inside |
| `--aspect W:H` | largest centred crop with that ratio |
| `--rotate 90\|180\|270`, `--flip h\|v\|hv`, `--angle DEG` | turn, mirror, straighten (−45..45, auto-cropped) |
| `--resize SPEC` | `2048` (long edge), `WxH` (fit inside), `Wx`, `xH`, `50%`; add `^` for cover (crop to the exact box) and `!` to allow upscaling |
| `--filter lanczos\|bilinear\|box` | resampling filter (default Lanczos-3) |
| `--quality Q` | JPEG quality 1..100 (default 95) |
| `--depth 8\|16` | 16 bits for PNG or TIFF |
| `--format jpeg\|png\|tiff` | default comes from the extension |
| `--max-dim N` | cap on the output long edge |
| `--max-bytes N` | JPEG: lower the quality (never below 50) until the file fits |
| `--color-space srgb` | output colour space (other spaces need a registered ICC engine) |
| `--raw-demosaic`, `--raw-wb`, `--raw-tint`, `--raw-highlights`, `--raw-base` | raw development options (`develop.Options`) |
| `--name TEMPLATE` | with `--out-dir`: `{name}` `{ext}` `{look}` `{index}` `{dir}` (default `{name}.{ext}`) |
| `--look NAME` | label stored in the recipe and used by `{look}` |
| `--jobs N` | images in flight (default: half the CPUs, between 2 and 6) |
| `--dry-run` | validate everything and print the plan; write nothing |
| `--save-recipe R.json` | write the merged recipe |
| `--times T.json` | write per-image timings |

Every job is validated before any pixel is processed. Outputs are written atomically: the file is written to a
temporary name, then renamed. An output path that equals the input is refused.

With `--json`, one image gives `{in, out, width, height, bytes, format, quality, seconds, timing, warnings}`. Several
images give `{ok, failed, seconds, results: [...]}`.

### Pipeline order and why

1. **Decode.** When the output is downscaled, the decoder receives a size hint (`LoadOptions.MaxDim`) so it can decode
   smaller: JPEG DCT scaling, or a half-size raw demosaic. The hint is computed from the resize, the crop fraction and
   the straighten angle, so the decoded image is never smaller than the output needs.
2. **Geometry.** Rotate, flip, straighten, crop, resize, then `max_dim`. This all runs before rendering, for two reasons:
   - It is faster. Render cost is proportional to pixel count, so a 24 MP photo delivered at 2048 px renders about 6×
     faster.
   - The result looks right at the output size. Sharpening radius, grain size, texture and the regional (highlights,
     shadows, clarity) operators are defined in output pixels or relative to the output frame, so they look the same
     whatever the source resolution. This is the same reason export sharpening is applied after resizing.

   Resizing happens in linear light: area averaging is physically correct there, and fine detail does not darken.
   Lanczos-3 is used for quality. Reductions larger than 4× first apply an exact area average by an integer factor.
3. **Render** (see README, "Pipeline"), then **encode**.

## batch

```
pixclia batch JOBS.json [options]
pixclia batch --recipe R.json --out-dir DIR [--name T] INPUTS...
pixclia --batch JOBS.json [--times T] [--jobs N]          # original form
```

A jobs file is either an array (the original format) or an object:

```json
[{"in": "a.jpg", "out": "b.jpg", "params": {...}, "quality": 95, "depth": 8, "recipe": "r.json", "look": "x"}]

{"recipe": "look.json", "inputs": ["photos/*.jpg", "more/"], "out_dir": "out", "name": "{name}_{look}.{ext}",
 "jobs": [{"in": "special.jpg", "params": {"exposure": 0.3}}]}
```

A job's `recipe` is either a path, resolved relative to the jobs file, or an inline object. Each job's recipe is the
shared recipe, then the job's own recipe, then its `params`, then the command-line options. Images run in parallel
under a memory budget of half of `MemAvailable`, estimated at about 36 bytes per pixel. A failed job does not stop the
others, and the batch exits with code 6.

## info

`pixclia info FILE...` reads the file headers only. It reports `format`, `bytes`, stored and display size, `orientation`,
`bit_depth`, `color_model` and `color_space` (`srgb`, `display-p3`, `adobe-rgb`, `prophoto`, `camera`, `other` or
`unknown`). Depending on the file it also gives:

- `icc`: description, version, whether the profile is equivalent to sRGB, and whether pixclia can use it;
- `jpeg`: estimated quality, progressive or not, chroma subsampling;
- `exif`: make, model, lens, ISO, shutter, aperture, focal length, date;
- `raw`: format, compression, bits, CFA, black and white levels, as-shot white balance, crop, embedded preview size.

## analyze

```
pixclia analyze FILE... [--max-dim 1024] [--face x0,y0,x1,y1] [--no-skin]
```

All measurements are made on display-encoded 8-bit values.

| key | meaning |
|---|---|
| `luma` | mean, p01..p99, a 10-bin histogram, and the share of shadows, midtones and highlights |
| `mean_ev`, `key_ev` | log2 of the mean (or log-average) luminance relative to 18 % grey |
| `clip` | share of pixels with a channel ≥ 250, share with every channel ≤ 5, and share at 255 per channel |
| `cast` | `grey_world` and `white_patch` channel ratios; Lab `a`/`b` of the least saturated midtones, which is the main cast measure; a `verdict` |
| `saturation` | mean, p95, share of near-neon pixels, Hasler–Süsstrunk colourfulness |
| `detail` | Laplacian sharpness and Immerkær noise sigma, both in 8-bit levels, at analysis `scale` |
| `dominant` | k-means palette: hex, share and a name |
| `skin` | box, source (`given` or `detected`), L, hue, sat |
| `frame` | the solver's measurements |
| `hints` | suggested actions that name the parameters |

Noise and sharpness depend on the analysis scale. Use `--max-dim 0` to judge them at 100 %.

## auto

```
pixclia auto FILE... [--look neutral|natural|crisp|moody|film] [--target k=v,...]
             [--face box | --faces faces.json | --detect-skin] [--style R.json] [--max-dim 400]
             [-o recipe.json | --out-dir DIR] [--render OUT | --render-dir DIR] [--jobs N]
```

`auto` renders the image at a small size and solves the variables one at a time by bisection:

1. exposure, on skin L (or the median luma when there is no skin);
2. temp, on the Lab b* of the neutrals;
3. tint, on skin hue (or the neutrals' a*);
4. highlights, on the clipped share;
5. whites, on p99;
6. blacks, on p01;
7. skin hue and skin saturation, through the red and orange HSL bands;
8. exposure again.

White balance, skin and exposure then get a second round. The result is deterministic. `limits_hit` lists the variables
that stayed at the end of their range without reaching the target.

The available targets are `skinL`, `skinHue`, `skinSat`, `frameL`, `b`, `a`, `p99`, `p01`, `clip` and `spread`. With
`spread` (p95 − p05), contrast is solved too. `--style` adds style parameters, such as a LUT, that are included during
the solve, and the style recipe's geometry and output settings carry over to the result.

**A batch of portraits.** Each photo has its own face, so `--face` (one box for every file) is not enough. Mark each
face once in a JSON file that maps a file (its path, its name, or its name without extension) to a box in fractions:

```json
{"IMG_0412.jpg": [0.40, 0.20, 0.60, 0.55], "IMG_0413": [0.35, 0.18, 0.52, 0.50]}
```

`--faces faces.json` grades each listed photo from its own skin; photos not in the file are solved on the frame.
`--out-dir DIR` saves one recipe per photo (`DIR/{name}.json`), and `--render-dir DIR` renders every photo with its
own recipe as one parallel batch (`DIR/{name}.jpg`, `--jobs N` as in `batch`). Solve, render, then review the result
with `contact`.

## preview

`pixclia preview IN OUT [--max 1024] [edit options]` renders a small result. With no edits, a raw file's embedded JPEG
preview is used. The result includes `source`: `embedded` or `render`.

## contact

```
pixclia contact FILES... -o sheet.jpg [--cell 256] [--cols N] [--label name|index|none] [--title T] [recipe options]
```

Builds a grid on a dark background. Under each picture it prints the 1-based index and the file name in a built-in 5×7
bitmap font. `cells[]` gives each picture's rectangle on the sheet. A picture that fails to load is marked ERROR and
listed in `errors`.

## Other commands

| command | does |
|---|---|
| `compare A B` | `mae_percent`, `mean_a`, `mean_b`, `mean_diff`, `delta_e76`, `max_diff` |
| `schema [recipe\|params\|batch]` | JSON Schema (draft 2020-12) |
| `params` | every parameter (`--json`: name, type, min, max, default, unit, group, doc). `--list-params` prints names only |
| `formats` | inputs (including registered raw formats), outputs, LUT extensions, preset formats, colour spaces, JPEG options, looks |
| `preset import FILE` (alias `xmp2json`) | preset to params JSON; warnings list everything not mapped |
| `lut convert IN OUT.cube [--size 33]` | any supported LUT to `.cube` (exact when possible, otherwise baked) |
| `hald2cube IN OUT.cube [--size N]` | HaldCLUT to `.cube` |
| `mcp` | MCP server on stdio ([mcp.md](mcp.md)) |
| `version` | version, Go, OS, architecture |

## Exit codes

| exit | code(s) |
|---|---|
| 0 | |
| 1 | `failed`, `too_large` |
| 2 | `usage`, `invalid_arguments`, `would_overwrite_input` |
| 3 | `invalid_recipe`, `size_mismatch` |
| 4 | `not_found` |
| 5 | `unsupported_format`, `not_implemented` |
| 6 | `batch_partial` |
