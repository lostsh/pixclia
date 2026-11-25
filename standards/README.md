# Example recipes (redistributable)

Openly licensed colour recipes used to test pixclia, with their sources and
licences. Each folder keeps the upstream licence file. Files were copied
unmodified unless noted. Everything was downloaded on 2026-11-26.

| folder | content | source | licence |
|---|---|---|---|
| `haldclut/rawtherapee/` | 7 film simulation HaldCLUTs (level 12, 8-bit PNG) and the collection's README | RawTherapee Film Simulation Collection 2015-09-20, <http://rawtherapee.com/shared/HaldCLUT.zip> (MD5 `4742e362a70c1a1c0fb9042a17d285e1`, as published in the SlackBuilds `rawtherapee-haldclut.info`), by Pat David, Pavlov Dmitry and Michael Ezra | CC BY-SA 4.0 (stated in its README.txt; `LICENSE-CC-BY-SA-4.0.txt`) |
| `haldclut/patdavid-cyangraphics/` | `fuji_provia_100f.png` (level 8, 16-bit PNG) | <https://github.com/cyangraphics/clut> (colorslide/), presets by Pat David | CC BY-SA 4.0 (stated in the repository README) |
| `cube/rawtherapee-33/` | the 7 HaldCLUTs above converted to 33×33×33 `.cube` files | **modified**: made with `pixclia hald2cube <hald>.png <name>.cube --size 33` (tetrahedral resampling of the 144³ table) | CC BY-SA 4.0 (derivative of the collection above) |
| `cube/colour-science/` | test cubes, including the three sample files of the Adobe Cube LUT Specification Annex A (`ACES_Proxy_10_to_ACES`, `Demo`, `Three_Dimensional_Table`) | <https://github.com/colour-science/colour/tree/develop/colour/io/luts/tests/resources/iridas_cube> | BSD-3-Clause (`LICENSE`) |
| `cube/opencolorio/` | test cubes, including DOMAIN_MIN/MAX and the Resolve 1D-shaper + 3D form | <https://github.com/AcademySoftwareFoundation/OpenColorIO/tree/main/tests/data/files> | BSD-3-Clause (`LICENSE`) |
| `lut/opencolorio/` | 17 test LUTs in the other interchange formats: `.3dl` (Flame `discreet-3d-lut`, Lustre 33³), `.spi1d`, `.spi3d`, `.spimtx`, `.csp`, ASC CDL (`.cc`, `.ccc`, `.cdl`) and CLF process lists (LUT1D, LUT3D at 10i→12i, Matrix 3×4, Range, every Log, Exponent and ASC_CDL style, a mixed chain). Downloaded 2026-11-27 | <https://github.com/AcademySoftwareFoundation/OpenColorIO/tree/main/tests/data/files> (and `clf/`) | BSD-3-Clause (`LICENSE`) |
| `icc/saucecontrol/` | 11 compact ICC profiles: sRGB-v4, sRGB-v2-micro, sRGB-v2-nano, DisplayP3-v4, DisplayP3-v2-micro, AdobeCompat-v2, AdobeCompat-v4, ProPhoto-v4, ProPhoto-v2-micro, Rec2020-v4, sGrey-v4. Downloaded 2026-11-27 | Compact ICC Profiles by Clinton Ingram, <https://github.com/saucecontrol/Compact-ICC-Profiles> `profiles/` at commit `bdd84663061bc4ae95ca70decff54f581e27f702` | CC0 1.0 (`LICENSE`) |
| `xmp/peva3/` | 5 Lightroom/ACR XMP presets | <https://github.com/peva3/Lightroom-Presets> (`Presets/Color-Negative/`, `Presets/Black-White/`, `Presets/Creative/`, `research/OpenFilmStocks/`) | MIT (`LICENSE`) |
| `xmp/clebert/` | `example.xmp` (Lightroom 10+ colour-grading layout) | <https://github.com/clebert/lightroom-preset> | MIT (`LICENSE`) |

Film and camera names in the file names only say which stock a recipe
imitates. The makers are not affiliated with these files (see the
RawTherapee README disclaimer).

## Used for verification but not redistributed here

These files were used only locally, in a scratch directory:

* **Stuart Sowerby, "Fujifilm X-Trans III" HaldCLUTs** (Classic Chrome,
  Astia, ...). Originally at
  `https://blog.sowerby.me/wp-content/uploads/2018/01/Fujifilm-XTrans-III.zip`,
  which is now dead. The copy used was retrieved from the Wayback Machine
  (`web.archive.org/web/2019id_/...`). No licence is stated (see
  <https://discuss.pixls.us/t/new-fujifilm-xtrans-film-simulations/6333>),
  so the files are not copied here.
* **lucamauri/lightroompresets** `Vintage70s.lrtemplate`
  (<https://github.com/lucamauri/lightroompresets>). No licence is stated.
  It was used only to check the `.lrtemplate` parser by hand. The unit test
  uses a synthetic template instead.
* **Adobe Cube LUT Specification 1.0** (PDF). It is licensed CC BY-NC-SA 3.0,
  so it is cited rather than copied.

## Using them

```sh
pixclia in.jpg out.jpg --set "hald=standards/haldclut/rawtherapee/Fuji Provia 100F.png"
pixclia in.jpg out.jpg --set lut=standards/cube/rawtherapee-33/kodak_kodachrome_64.cube,lutAmount=70
pixclia xmp2json "standards/xmp/peva3/Fujifilm Classic Chrome.xmp" > cc.json && pixclia in.jpg out.jpg --params cc.json
```

`lut=` takes every format by extension (`.cube`, `.3dl`, `.spi1d`, `.spi3d`,
`.spimtx`, `.csp`, `.clf`/`.ctf`, `.cc`/`.ccc`/`.cdl` with an optional
`#id`, IRIDAS `.look`, and `.png` HaldCLUTs):

```sh
pixclia in.jpg out.jpg --set lut=standards/lut/opencolorio/discreet-3d-lut.3dl
pixclia in.jpg out.jpg --set "lut=standards/lut/opencolorio/cdl_test1.ccc#cc0003"
```

Every reader is checked black-box against OpenColorIO 2.6 on these files
and on synthetic ones: the largest difference is 1–4 float32 ulps (6e-5 on
the ACES proxy cube, whose outputs reach 704). See `verify/ocio/`, and
`internal/lut/testdata/ocio_golden.tsv` for the always-on unit test. The
ICC conversion was checked against littlecms 2 with `verify/icc/check.py`
(`verify/icc/results.tsv`): at most 1 level in 8 bits, all from rounding.

The HaldCLUTs expect an sRGB image with neutral rendering (RawTherapee's
advice is to apply them before other creative edits). pixclia applies them
after its tone and colour sliders, so set the sliders to neutral when you
want the recipe on its own.
