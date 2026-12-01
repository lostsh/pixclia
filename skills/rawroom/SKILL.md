---
name: rawroom
description: Edit, correct, grade, crop, straighten, resize, convert or batch-process photos locally with rawroom (CLI or MCP server), including camera RAW files (CR2, CR3, ARW, RW2, DNG). Use when asked to develop a RAW, brighten or fix exposure, fix white balance or a colour cast, apply a look, LUT (.cube, HaldCLUT, .3dl, CLF) or Lightroom / RawTherapee / Capture One / darktable preset, crop to an aspect ratio, resize for web or social media, shrink a JPEG under a size limit, inspect photo metadata, measure a picture, make a contact sheet, or review a batch of edited pictures.
---

# rawroom

rawroom is a local photo editor for agents. Run `rawroom COMMAND ... --json`. Results are JSON on stdout. Errors are
`{"error":{code,message,hint}}` on stderr with exit codes 2 (usage), 3 (invalid recipe), 4 (not found),
5 (unsupported) and 6 (batch partly failed). The full manual is `AGENTS.md`; the reference is `docs/cli.md`.

When the rawroom MCP tools are available (`info`, `analyze`, `auto`, `edit`, `batch`, `preview`, `contact_sheet`, ...),
call them; otherwise use the CLI. If `rawroom` is not installed, run it with `npx -y rawroom ...` (Node 18+), or install
it: `curl -fsSL https://raw.githubusercontent.com/lostsh/rawroom/main/install.sh | sh` (Linux, macOS),
`irm https://raw.githubusercontent.com/lostsh/rawroom/main/install.ps1 | iex` (Windows) or
`go install github.com/lostsh/rawroom@latest`.

## Workflow

1. **Inspect**: `rawroom info FILE --json` gives the size, colour space, JPEG quality, EXIF and raw metadata. It needs
   no decode.
2. **Measure**: `rawroom analyze FILE --json`. Read `hints`, `luma.p50`, `clip.highlights`, `cast.verdict` (from
   `cast.b`/`cast.a`), `detail.noise` and `skin`.
3. **Solve**: for portraits, give a face box as fractions:
   ```sh
   rawroom auto FILE --look natural --face x0,y0,x1,y1 -o recipe.json --json
   ```
   For a batch of portraits, mark each face once in `faces.json` (`{"IMG_1.jpg": [x0,y0,x1,y1], ...}`) and solve and
   render every photo with its own recipe in one call:
   ```sh
   rawroom auto photos/*.jpg --look natural --faces faces.json --out-dir recipes/ --render-dir out/ --json
   ```
   Looks are `neutral`, `natural`, `crisp`, `moody` and `film`. If `limits_hit` is not empty, a target is unreachable:
   look at the photo and adjust it (`--target b=9,skinL=0.6`).
4. **Look**: `rawroom preview FILE /tmp/p.jpg --recipe recipe.json` and view `/tmp/p.jpg`. Tweak with `--set k=v`.
5. **Render**: `rawroom edit FILE -o OUT --recipe recipe.json` for one file, or
   `rawroom batch --recipe recipe.json --out-dir out/ --name '{name}_{look}.{ext}' photos/` for a folder.
   Add `--dry-run` to validate first.
6. **Review**: `rawroom contact out/*.jpg -o sheet.jpg --cell 320`, then view the sheet. Cells are numbered: map them
   back to files with `.cells`. Spot-check faces and the darkest photos at 100 % (`--crop px:x,y,w,h`).

## Quick recipes

- Web delivery: `--resize 2048 --quality 85`.
- Exact box: `--resize 1080x1350^`.
- Size cap: `--max-bytes 500000`.
- Straighten and crop: `--angle -1.5 --aspect 3:2`. Rotate: `--rotate 90`.
- Film look: `--lut film.cube --set lutAmount=70,grainAmount=10`. Preset: `--preset p.xmp`.
- Black and white: `--set bw=1,contrast=15`.
- Parameters and ranges: `rawroom params --json`. Recipe JSON Schema: `rawroom schema`.

## Rules

- Never sharpen camera JPEGs. Keep `sharpAmount`, `clarity` and `texture` at 0. `nrColor` 12 is fine.
- Set exposure from the face (skin luma about 0.55–0.6), not from the background. Keep b* at 7–10 for skin under
  tungsten light.
- Fix the recipe, not single outputs. Never overwrite originals; rawroom refuses to anyway.
- Photos are private: keep them local. Do not upload them or embed them anywhere.
