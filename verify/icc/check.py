#!/usr/bin/env python3
"""Black-box check of pixclia's ICC handling against littlecms.

usage: check.py PIXCLIA WORKDIR PROFILE.icc...

For each profile, an 8-bit lattice chart (every 5th code value, 52^3
colours) is written as a PNG with the profile embedded (iCCP), and as a
TIFF with it embedded (tag 34675). littlecms (through Pillow's ImageCms)
converts the chart to its built-in sRGB with relative colorimetric intent,
which for matrix/TRC profiles is the matrix path. pixclia decodes the
files and writes a 16-bit sRGB PNG (`--depth 16`, neutral parameters).
Out-of-gamut colours are clipped by both. Reports mean and max absolute
difference in 8-bit levels.

Needs Pillow and numpy (e.g. `uv venv; uv pip install pillow numpy`).
"""
import io
import os
import subprocess
import sys

import numpy as np
from PIL import Image, ImageCms

pixclia, work = sys.argv[1], sys.argv[2]
os.makedirs(work, exist_ok=True)

levels = np.arange(0, 256, 5, dtype=np.uint8)
r, g, b = np.meshgrid(levels, levels, levels, indexing="ij")
chart = np.stack([r.ravel(), g.ravel(), b.ravel()], axis=1).reshape(52 * 52, 52, 3)
src = Image.fromarray(chart, "RGB")
srgb = ImageCms.createProfile("sRGB")

print("profile\tcontainer\tmean\tmax")
for path in sys.argv[3:]:
    name = os.path.basename(path)
    data = open(path, "rb").read()
    prof = ImageCms.ImageCmsProfile(io.BytesIO(data))
    ref = ImageCms.profileToProfile(src, prof, srgb, renderingIntent=ImageCms.Intent.RELATIVE_COLORIMETRIC)
    ref = np.asarray(ref, dtype=np.float64)
    for ext in ("png", "tif"):
        inp = os.path.join(work, f"{name}.{ext}")
        out = os.path.join(work, f"{name}.{ext}.out.png")
        if ext == "png":
            src.save(inp, icc_profile=data)
        else:
            src.save(inp, icc_profile=data, compression="tiff_deflate")
        subprocess.run([pixclia, inp, out, "--depth", "16"], check=True, stdout=subprocess.DEVNULL)
        got = np.asarray(Image.open(out)).astype(np.float64)
        if got.dtype != np.float64 or got.max() > 255:
            got = got / 257.0
        d = np.abs(got - ref)
        print(f"{name}\t{ext}\t{d.mean():.3f}\t{d.max():.2f}")
