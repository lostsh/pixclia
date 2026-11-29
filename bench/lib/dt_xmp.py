#!/usr/bin/env python3
"""Write darktable XMP sidecars for the benchmark tasks (no darktable GUI needed).

darktable stores each history item's parameters as the raw bytes of the
module's C params struct, hex-encoded. The struct layouts below are copied
from darktable 5.6.x src/iop/*.c (DT_MODULE_INTROSPECTION version noted).

  dt_xmp.py lut   out.xmp <lut file name relative to lut3d def_path>
  dt_xmp.py edit  out.xmp            # T4 edit: exposure +0.3, colisa, sharpen
"""
import struct
import sys

# default blend params ("no blending") taken from darktable src/common/exif.cc
NO_BLEND = "gz11eJxjYGBgkGAAgRNODGiAEV0AJ2iwh+CRyscOAAdeGQQ="
NO_BLEND_VERSION = 13


def exposure(ev):
    # exposure v7: mode, black, exposure, deflicker_percentile,
    # deflicker_target_level, compensate_exposure_bias, compensate_hilite_pres
    return "exposure", 7, struct.pack("<iffffii", 0, 0.0, ev, 50.0, -4.0, 0, 1)


def colisa(contrast, brightness, saturation):
    # colisa v1 (deprecated but still processed): contrast, brightness, saturation in -1..1
    return "colisa", 1, struct.pack("<fff", contrast, brightness, saturation)


def sharpen(radius, amount, threshold):
    # sharpen v1
    return "sharpen", 1, struct.pack("<fff", radius, amount, threshold)


def lut3d(path):
    # lut3d v3: filepath[512], colorspace (0 = sRGB), interpolation (0 = tetrahedral),
    # nb_keypoints, c_clut[2048*2*3], lutname[128]
    p = path.encode()
    assert len(p) < 512
    return "lut3d", 3, (p.ljust(512, b"\0") + struct.pack("<iii", 0, 0, 0)
                        + b"\0" * (2048 * 2 * 3) + b"\0" * 128)


def xmp(items):
    lis = []
    for i, (op, ver, params) in enumerate(items):
        lis.append(
            f'''     <rdf:li
      darktable:num="{i}"
      darktable:operation="{op}"
      darktable:enabled="1"
      darktable:modversion="{ver}"
      darktable:params="{params.hex()}"
      darktable:multi_name=""
      darktable:multi_name_hand_edited="0"
      darktable:multi_priority="0"
      darktable:blendop_version="{NO_BLEND_VERSION}"
      darktable:blendop_params="{NO_BLEND}"/>''')
    return f'''<?xml version="1.0" encoding="UTF-8"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="XMP Core 4.4.0-Exiv2">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:darktable="http://darktable.sf.net/"
    darktable:xmp_version="5"
    darktable:auto_presets_applied="0"
    darktable:history_end="{len(items)}"
    darktable:iop_order_version="5">
   <darktable:history>
    <rdf:Seq>
{chr(10).join(lis)}
    </rdf:Seq>
   </darktable:history>
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>
'''


def main(argv):
    if len(argv) < 3:
        sys.exit(__doc__)
    kind, out = argv[1], argv[2]
    if kind == "lut":
        items = [lut3d(argv[3])]
    elif kind == "edit":
        items = [exposure(0.3), colisa(0.1, 0.0, 0.1), sharpen(2.0, 0.5, 0.5)]
    else:
        sys.exit(__doc__)
    with open(out, "w") as f:
        f.write(xmp(items))


if __name__ == "__main__":
    main(sys.argv)
