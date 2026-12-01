"""rawpy (Python bindings to LibRaw) for the benchmark, written the way a
Python script or agent would use it.

  rawpy_dev.py full IN OUT      RAW -> full-size JPEG q90 (camera WB, LibRaw defaults: AHD)
  rawpy_dev.py preview IN OUT   RAW -> 1024 px JPEG q90 (half-size develop, Lanczos resize)
  rawpy_dev.py unpack IN OUT    raw CFA values -> 16-bit PGM (no demosaic)
"""
import sys

import rawpy
from PIL import Image

mode, src, dst = sys.argv[1:4]
with rawpy.imread(src) as raw:
    if mode == "unpack":
        data = raw.raw_image_visible.astype(">u2")
        h, w = data.shape
        with open(dst, "wb") as f:
            f.write(b"P5\n%d %d\n65535\n" % (w, h))
            f.write(data.tobytes())
        sys.exit(0)
    rgb = raw.postprocess(use_camera_wb=True, half_size=(mode == "preview"))
img = Image.fromarray(rgb)
if mode == "preview":
    img.thumbnail((1024, 1024), Image.LANCZOS)
img.save(dst, quality=90)
