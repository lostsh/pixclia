# Contributing to pixclia

## Ground rules

* **Pure Go, standard library only.** No cgo and no third-party modules in
  the main module. A single static binary that `go install` can build on any
  platform is the point of the project. Tools under `verify/` and `bench/`
  may use anything, but are separate modules or scripts.
* **Every change keeps `gofmt`, `go vet ./...` and `go test ./...` clean.**
* **Measure before you optimise.** Performance claims go into `bench/` with
  the command that produced them.

## Licensing and clean-room policy

pixclia is MIT licensed. Raw decoding is an area where most existing code is
GPL or LGPL, so these rules are strict:

1. **Allowed sources:** published specifications (TIFF 6.0, Adobe DNG
   specification, ITU-T T.81 lossless JPEG, ISO/IEC 14496-12 ISOBMFF,
   EXIF), public format write-ups (for example Laurent Clévy's CR2 and CR3
   documentation, ExifTool tag documentation), academic papers for
   algorithms, and **black-box comparison** against reference tools
   (LibRaw `dcraw_emu`, `unprocessed_raw`, `raw-identify`; ImageMagick;
   ffmpeg).
2. **Never copy or translate** GPL or LGPL code: dcraw, RawTherapee,
   darktable, rawspeed, Adobe DNG SDK samples under restrictive licences.
3. **LibRaw exception.** LibRaw is dual licensed LGPL-2.1 / CDDL-1.0. Code
   ported from LibRaw is accepted only under its CDDL-1.0 option, and only
   in files that carry the LibRaw copyright and a CDDL-1.0 header, listed
   in `NOTICE`. CDDL is a file-level licence, so these files stay CDDL while
   the rest of the project stays MIT. Prefer writing from the
   specification; port only where no usable documentation exists (the
   Canon CRX codec, camera colour-matrix tables).
4. Test assets must be openly licensed (CC0, CC BY, CC BY-SA, MIT, BSD) and
   keep their licence file next to them. Raw samples are not committed: run
   `scripts/fetch-samples.sh` (CC0 files from raw.pixls.us).

## Layout

| path | what |
|---|---|
| `main.go`, `*.go` | the `pixclia` command |
| `internal/raw` | raw containers and decompressors (one file per format, self-registering) |
| `internal/develop` | raw development: black/white levels, white balance, highlight recovery, demosaicing, camera colour |
| `internal/imageio` | decoder/encoder registry, JPEG/PNG/TIFF I/O, orientation |
| `internal/render` | the edit pipeline |
| `internal/lut`, `internal/preset` | LUT formats and preset import |
| `bench/` | benchmark harness against other tools |
| `verify/` | accuracy checks against reference implementations |
