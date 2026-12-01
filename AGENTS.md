# rawroom for AI agents

rawroom is a local, offline photo editor built for programs. It ships as one static binary written in pure Go with no
dependencies. Use it whenever you need to edit, grade, crop, resize, review or batch-process pictures. Everything here is
stable: every command takes `--json`, and its keys and exit codes do not change.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/lostsh/rawroom/main/install.sh | sh        # Linux, macOS, FreeBSD
irm https://raw.githubusercontent.com/lostsh/rawroom/main/install.ps1 | iex             # Windows PowerShell
npx -y rawroom version --json                                                           # any OS with Node 18+, no install
go install github.com/lostsh/rawroom@latest                                             # Go 1.27+
rawroom version --json
```

If you cannot install anything, prefix every command with `npx -y` (`npx -y rawroom analyze IMG.jpg --json`).

To use rawroom as an MCP server (tools instead of shell commands), see [docs/mcp.md](docs/mcp.md):
`claude mcp add rawroom -- npx -y rawroom mcp`. In Claude Code, the plugin installs the MCP server and the skill
together: `/plugin install rawroom --marketplace lostsh/rawroom`.

## The loop

1. `rawroom info` reads metadata from the file headers without decoding pixels (a few ms per file).
2. `rawroom analyze` gives the numbers you need to decide an edit without looking: exposure, clipping, cast, noise,
   skin, and hints that name the parameters to use.
3. `rawroom auto` solves exposure, white balance and white/black points toward a look's targets and writes a recipe.
4. `rawroom preview` renders a small (1024 px) result fast. Look at it.
5. `rawroom edit` / `batch` renders at full size. Then `rawroom contact` builds one image for reviewing the whole batch.

## Six workflows

```sh
# 1. Correct one photo automatically, then check it
rawroom analyze IMG.jpg --json                     # read .hints, .luma, .cast, .clip
rawroom auto IMG.jpg --look natural --face 0.40,0.20,0.60,0.55 -o r.json --render out/IMG.jpg --json
#    check .limits_hit (empty = targets reached) and .after; then view out/IMG.jpg

# 2. Apply explicit edits
rawroom edit IMG.jpg -o out.jpg --set exposure=0.4,temp=-15,highlights=-30,vibrance=10 --json

# 3. Deliver: crop to 4:5, straighten, resize, cap file size
rawroom edit IMG.jpg -o insta.jpg --aspect 4:5 --angle -1.2 --resize 1080x1350^ --max-bytes 900000 --json

# 4. One look on a whole folder (validated first, parallel, never overwrites inputs)
rawroom batch --recipe look.json --out-dir out/ --name '{name}_{look}.{ext}' photos/ --json
rawroom batch jobs.json --dry-run --json           # validate a job file without rendering

# 5. Review a batch in one image (1-based index + file name under each cell)
rawroom contact out/*.jpg -o sheet.jpg --cell 320 --json   # .cells maps each index to its file

# 6. One look on a batch of portraits, graded from each face (faces.json: {"IMG_1.jpg": [x0,y0,x1,y1], ...})
rawroom auto photos/*.jpg --look film --faces faces.json --out-dir recipes/ --render-dir out/ --json
rawroom contact out/*.jpg -o sheet.jpg --json      # check .limits_hit per photo, then review the sheet
```

Style looks: apply a LUT with `--lut film.cube` (or `.3dl .csp .clf .cc .spi3d .look`, or a HaldCLUT `.png`) together
with `--set lutAmount=70`. Import a preset with `--preset x.xmp` (also `.lrtemplate .pp3 .costyle .dtstyle`). To see
what a preset maps to, run `rawroom preset import x.xmp --json`.

## Recipe (save, replay, share)

A recipe is one JSON file. `--save-recipe r.json` writes the recipe of an edit, and `--recipe r.json` replays it.

```json
{
  "look": "warm",
  "preset": "presets/classic.xmp",
  "params": {"exposure": 0.4, "temp": 8, "vibrance": 10, "curves": {"rgb": [[0, 0.03], [1, 1]]}},
  "rotate": 90, "flip": "h", "angle": -1.2,
  "crop": {"aspect": "4:5"},
  "resize": {"long": 2048},
  "raw": {"wb": "camera", "demosaic": "", "highlights": "", "base": ""},
  "output": {"format": "jpeg", "quality": 92, "max_bytes": 800000, "max_dim": 0}
}
```

- Precedence, lowest to highest: `preset` < `params` < `--params` file < `--set` < single flags.
- Parameters may also sit at the top level, so a plain `{"exposure": 0.3}` is a valid recipe.
- `"resize": 2048` is short for `"resize": {"long": 2048}`. Batch job files are strict: an unknown key is an error.
- Crop forms: `{"rect": [l, t, r, b]}` (fractions), `{"px": [x, y, w, h]}`, plus an optional `aspect`.
- Resize forms: `long`, `short`, `width`, `height`, `width`+`height` with `fit` (`inside`, `cover` or `exact`), or
  `scale`. Images are never upscaled unless `"upscale": true` is set.
- Geometry always runs before rendering, in this order: rotate, flip, angle, crop, resize. Sharpening, grain and
  vignette therefore apply at output size.
- Relative `lut`, `hald` and `preset` paths are looked up next to the recipe file first.
- `rawroom schema` prints the full JSON Schema, and `rawroom params --json` lists every parameter.

## Parameter cheat-sheet

Sliders run from -100 to 100 with 0 meaning no change, unless noted.

| param | range | use |
|---|---|---|
| exposure | -5..5 EV | +1 doubles brightness. Set it from the face, not the walls |
| contrast | | S-curve; 5..15 is plenty |
| highlights / shadows | | -40 recovers bright areas, +30 opens dark ones (regional, no halos) |
| whites / blacks | | white and black points; blacks -10 adds depth, + fades |
| temp / tint | | relative WB: temp − cooler / + warmer; tint − green / + magenta |
| vibrance / saturation | | prefer vibrance (protects skin); saturation -100 = grey |
| hsl_⟨band⟩_hue/sat/lum | bands red orange yellow green aqua blue purple magenta | e.g. hsl_green_sat -15 tames neon foliage |
| grade_⟨shadow,mid,high,global⟩_hue/sat/lum | hue 0..360, sat 0..100 | split toning: shadow 210/10 + high 40/8 = teal-orange |
| curves | `{"rgb":[[x,y],…],"r":…}` | points 0..1 |
| nrColor / nrLuma | 0..100 | noise reduction; nrColor 12 is safe on camera JPEGs |
| sharpAmount (+Radius, Masking) | 0..100 | **0 for camera JPEGs** |
| texture / clarity / dehaze | | local contrast; keep 0 on camera JPEGs and portraits |
| vigAmount | | -10..-20 for a subtle vignette |
| grainAmount | 0..100 | 10 for a film look |
| lut / hald, lutAmount, lutInterp | path, 0..100 | colour look-up table |
| bw | 0/1 | black and white |

Built-in looks for `auto --look`: `neutral` (correction only), `natural`, `crisp`, `moody`, `film`. Their targets can be
overridden with `--target skinL=0.6,b=9,p99=0.95`.

## Lessons (learned the hard way)

- **Do not sharpen camera JPEGs.** They are already sharpened, and adding sharpening, clarity or texture turns noise into
  speckle.
- **Grade from the skin.** Set exposure from face brightness and tint from skin hue. Pass a face box
  (`--face x0,y0,x1,y1`, as fractions). Skin auto-detection is opt-in (`--detect-skin`) because warm walls and wood can
  fool it.
- **Keep some warmth under tungsten.** Cooling hard turns skin and lips magenta. Use `--target b=9` for warm indoor
  portrait sets.
- **Check `limits_hit` in auto results.** A variable stuck at the end of its range means the target is unreachable or
  wrong for this photo.
- **Check at 100 %.** Downscaled previews hide noise, posterisation and halos. Crop a face at full resolution
  (`--crop px:…`) or run `analyze --max-dim 0`.
- **Review with a contact sheet** before calling a batch done. Fix the recipe rather than individual outputs, unless one
  photo is a genuine outlier.
- Photos underexposed by 2 to 3 stops can posterise in colour; consider `bw=1`.
- Never overwrite originals. rawroom refuses to write over an input file.

## Errors and exit codes

With `--json`, stderr carries `{"error":{"code","message","hint"}}`. The exit codes are:

| exit | meaning |
|---|---|
| 0 | ok |
| 1 | processing failed |
| 2 | usage error |
| 3 | invalid recipe, params or job |
| 4 | input not found |
| 5 | unsupported format or feature |
| 6 | batch partly failed |

The error codes are `usage`, `invalid_recipe`, `invalid_arguments`, `not_found`, `unsupported_format`,
`not_implemented`, `would_overwrite_input`, `too_large`, `size_mismatch`, `batch_partial` and `failed`.

Full reference: [docs/cli.md](docs/cli.md).
