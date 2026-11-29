"""libvips implementation of the T4 "agent edit" as one lazy pipeline.

  vips-edit in.jpg out.jpg [max_long_edge|0]
  vips-edit --list files.txt outdir [max_long_edge|0]   (sequential batch)

exposure +0.3 EV (x2^0.3 in linear light), contrast +10 (x1.1 around mid
grey), saturation +10 (chroma x1.1 in LCh), optional Lanczos3 resize to the
long edge (done first, like the ImageMagick command), light sharpen
(vips sharpen defaults), JPEG Q=90 4:2:0.
"""
import os
import sys

import pyvips


def edit(src, dst, size):
    im = pyvips.Image.new_from_file(src, access="sequential")
    if size:
        scale = size / max(im.width, im.height)
        if scale < 1:
            im = im.resize(scale, kernel="lanczos3")
    im = im.colourspace("scrgb").linear(2 ** 0.3, 0).colourspace("srgb")
    im = im.linear(1.1, -0.1 * 128).cast("uchar")
    lch = im.colourspace("lch")
    im = lch.linear([1, 1.1, 1], [0, 0, 0]).colourspace("srgb")
    im = im.sharpen()
    im.jpegsave(dst, Q=90, subsample_mode="on")


def main(argv):
    if argv[1] == "--list":
        size = int(argv[4]) if len(argv) > 4 else 0
        with open(argv[2]) as f:
            for line in f:
                p = line.strip()
                if p:
                    edit(p, os.path.join(argv[3], os.path.basename(p)), size)
        return
    edit(argv[1], argv[2], int(argv[3]) if len(argv) > 3 else 0)


main(sys.argv)
