# Security and robustness

rawroom is driven by AI agents on files they did not choose: camera raws,
JPEG/PNG/TIFF images, LUTs, presets and recipes downloaded from anywhere.
A crash, hang or excessive memory use on a crafted file is a security bug
(see [SECURITY.md](../SECURITY.md) for reporting).

## Threat model

**Untrusted:** the bytes of every input file — raw files (DNG, CR2, CR3,
ARW, RW2), JPEG, PNG, TIFF, embedded ICC profiles and EXIF, LUTs (.cube,
HaldCLUT PNG, .3dl, .spi1d/.spi3d/.spimtx, .csp, CLF/CTF, CDL .cc/.ccc/.cdl,
.look), presets (.xmp, .lrtemplate, .pp3, .costyle, .dtstyle), recipe
JSON, and the JSON-RPC messages of `rawroom mcp`.

**Trusted:** the command line and the MCP tool arguments' *paths*. rawroom
reads and writes the paths it is given, with the permissions of the user
running it; it is not a sandbox. An agent host that wants to confine
rawroom to a directory must do so itself.

**Goal:** for any untrusted input, rawroom returns a result or an error
within time and memory roughly proportional to the input size (bounded by
the limits below). It never executes or evaluates input content (the
.lrtemplate reader parses a Lua table literal; it does not run Lua).

### File references

* A recipe's `preset`, `lut` and `hald` are file paths that are **read**.
  Relative paths are resolved next to the recipe when the file exists
  there, otherwise against the current directory; absolute paths are used
  as given. Recipes contain no output path and cannot make rawroom write
  anywhere.
* A RawTherapee .pp3 may name a film-simulation CLUT; it is used only if it
  exists as given or next to the .pp3 (read only).
* In batch mode, output names come from `--out-dir` and the `--name`
  template. `{look}` is taken from the recipe, so after expansion every
  output must stay inside `--out-dir`; a name that escapes it (for example
  a look of `../../x`) is rejected before any image is processed. Outputs
  that would overwrite an input are refused as before.
* A batch file (`jobs[]` with explicit `in`/`out`) names its outputs
  itself, so it is trusted like the command line: only run batch files you
  would run as commands.
* MCP tools (`edit`, `batch`, `preview`, `auto`, `contact_sheet`,
  `lut_apply`, ...) read and write the paths the client passes, like the
  CLI; `batch` applies the same `out_dir` containment rule.

## Limits

Checked before allocating, so a small file cannot ask for a large buffer:

| where | limit |
|---|---|
| raw (all formats) | ≤ 65535 pixels per side, ≤ 2^30 pixels, ≤ 4 samples per pixel |
| raw (all formats) | decoded samples ≤ 1024 × bytes of compressed data (deflate, the densest coding read, is ~1032:1; lossless JPEG needs ≥ 1 bit per sample) |
| lossless JPEG (DNG, CR2) | frame samples ≤ 1024 × stream bytes; Huffman tables checked for over-subscription before use |
| ARW lossless tiles | each tile inside the file, tile pixels ≤ 1024 × tile bytes |
| CR3 / CRX | image ≤ 65535 per side; tiles > 0 and ≤ 1024 tiles; header ≤ 1 MiB; image sample inside the file (overflow-safe check); ISOBMFF children may not overflow their parent |
| CR2 | ≤ 255 slices |
| TIFF/IFD (raw) | ≤ 4096 entries per IFD; ≤ 64 IFDs per chain, cycles detected; ≤ 16 SubIFDs followed per tag; tag values ≤ 64 MiB and inside the file |
| TIFF (imageio) | ≤ 2^17 per side, ≤ 2^30 pixels and ≤ 8192 pixels per file byte; strip/tile ≤ 2^17 per side and no larger than the image (or 1 MP); tag values ≤ the file size |
| PNG / JPEG via the standard library | header checked first: ≤ 2^30 pixels and ≤ 8192 pixels per file byte |
| JPEG (jpegx) | ≤ 1024 pixels per file byte (a block costs at least one bit); Huffman tables validated before use |
| ICC | ≤ 1000 tags; every tag inside the profile; zlib-compressed PNG profiles ≤ 64 MiB |
| resize (recipes) | output ≤ 65535 per side and ≤ 2^30 pixels |
| MCP | messages ≤ 16 MiB (longer lines get a parse error and are skipped); ≤ 16 concurrent tool calls (reading pauses beyond) |

`raw.Decode` and `imageio.LoadWith` also recover from panics and return an
error, as defence in depth; the MCP server does the same per tool call.
Panics in decoder worker goroutines cannot be recovered, so root causes are
fixed rather than relied on.

## Fuzzing

Every parser has a Go native fuzz target, seeded with small valid inputs
(synthetic files built by the test helpers, and the small test assets):

| package | targets |
|---|---|
| `internal/raw` | `FuzzDecode` (all containers through `raw.Decode`), `FuzzTIFF`, `FuzzLJPEG`, `FuzzSonyLJPEG`, `FuzzCRX`, `FuzzBMFF` |
| `internal/jpegx` | `FuzzDecode` |
| `internal/imageio` | `FuzzDecodeTIFF`, `FuzzLoad` (content sniffing, PNG, JPEG, raw) |
| `internal/icc` | `FuzzParse`, `FuzzEmbedded` |
| `internal/lut` | `FuzzCube`, `Fuzz3DL`, `FuzzSPI1D`, `FuzzSPI3D`, `FuzzSPIMTX`, `FuzzCSP`, `FuzzCLF`, `FuzzCDL`, `FuzzLook`, `FuzzHald` |
| `internal/preset` | `FuzzXMP`, `FuzzLRTemplate`, `FuzzPP3`, `FuzzCOStyle`, `FuzzDTStyle` |
| `internal/exif` | `FuzzOrientation` |
| `internal/recipe` | `FuzzParse`, `FuzzParseCrop` |
| `internal/mcp` | `FuzzServe` |

Run them all briefly (CI) or one for longer:

```
scripts/fuzz.sh                                  # 10s per target
FUZZTIME=2m scripts/fuzz.sh
go test -run '^$' -fuzz '^FuzzCRX$' -fuzztime 10m ./internal/raw/
```

A failing input is written to `testdata/fuzz/<Target>/` in the package.
Fix the bug and commit that file: plain `go test ./...` replays every
committed input, so it stays a regression test.

Some targets skip inputs announcing more than a few hundred thousand
pixels after the size checks: those are legal but slow, and the limits
have their own tests (`TestAllocLimits`).
