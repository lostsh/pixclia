#!/usr/bin/env python3
"""Black-box reference outputs from OpenColorIO for rawroom's LUT readers.

usage: ocio_ref.py OUTDIR [--synth] LUTFILE[:lo:hi] ...
       ocio_ref.py --golden OUT.tsv LUTFILE ...

For every LUT file, OCIO (PyOpenColorIO, FileTransform, no optimisation)
is applied to a fixed set of inputs: a 9^3 lattice offset by a quarter
step plus 4096 random colours, spread over [lo, hi] (default [0, 1]).
Each run writes OUTDIR/<n>.f32 (int32 count, then inputs and outputs as
float32 RGB) and a line "<n>\t<interp>\t<path>" in OUTDIR/manifest.tsv,
for both tetrahedral and trilinear interpolation. The Go test
TestAgainstOCIO (internal/lut, RAWROOM_OCIO_REF=OUTDIR) reads them.

Also writes synthetic samples with colour-science into OUTDIR/synth when
called with --synth (cinespace 1D/3D with pre-LUTs, spi1d 3-component,
spi3d, an IRIDAS .look), so formats without upstream samples are covered.

Setup (scratch venv, not part of rawroom):
  uv venv v && VIRTUAL_ENV=v uv pip install opencolorio numpy colour-science
"""
import os
import struct
import sys

import numpy as np
import PyOpenColorIO as ocio


def inputs(lo, hi):
    g = (np.arange(9) + 0.25) / 8.5
    lat = np.stack(np.meshgrid(g, g, g, indexing="ij"), -1).reshape(-1, 3)
    rnd = np.random.default_rng(1).random((4096, 3))
    x = np.concatenate([lat, rnd, [[0, 0, 0], [1, 1, 1], [0.5, 0.5, 0.5]]])
    return (lo + x * (hi - lo)).astype(np.float32)


def run(path, interp):
    cfg = ocio.Config.CreateRaw()
    base = path.split("#")[0]
    if base.lower().endswith((".cc", ".ccc", ".cdl")):
        # OCIO's FileTransform defaults CDLs to its no-clamp style; ASC CDL
        # v1.2 (and rawroom) clamp, so ask for the ASC style explicitly.
        cc = path.split("#")[1] if "#" in path else ""
        t = ocio.CDLTransform.CreateFromFile(os.path.abspath(base), cc)
        t.setStyle(ocio.CDL_ASC)
        return cfg.getProcessor(t).getOptimizedCPUProcessor(ocio.OPTIMIZATION_NONE)
    t = ocio.FileTransform(src=os.path.abspath(path), interpolation=interp,
                           direction=ocio.TRANSFORM_DIR_FORWARD)
    if "#" in path:
        p, cc = path.rsplit("#", 1)
        t.setSrc(os.path.abspath(p))
        t.setCCCId(cc)
    return cfg.getProcessor(t).getOptimizedCPUProcessor(ocio.OPTIMIZATION_NONE)


def synth(d):
    import colour
    os.makedirs(d, exist_ok=True)
    x = np.linspace(0, 1, 1024)
    # 3-channel spi1d over [-0.125, 1.125]
    t = colour.LUT3x1D(np.stack([x ** 0.5, x ** 0.8, x ** 1.7], -1) * 1.1 - 0.05,
                       domain=np.array([[-0.125] * 3, [1.125] * 3]), name="synth")
    colour.write_LUT(t, os.path.join(d, "synth_3c.spi1d"))
    # cinespace 3D with a log pre-LUT over [0, 8] (scene-linear input)
    pre_in = np.array([0, 0.01, 0.05, 0.18, 0.5, 1, 2, 4, 8.0])
    pre_out = np.log2(pre_in * 64 + 1) / np.log2(8 * 64 + 1)
    n = 17
    g = np.linspace(0, 1, n)
    b_, g_, r_ = np.meshgrid(g, g, g, indexing="ij")
    tab = np.stack([np.sin(r_ * 2) * 0.6 + g_ * 0.3, g_ ** 1.5 + 0.1 * b_, (b_ + r_ * g_) / 2], -1).reshape(-1, 3)
    with open(os.path.join(d, "synth_prelut.csp"), "w") as f:
        f.write("CSPLUTV100\n3D\n\nBEGIN METADATA\nsynthetic\nEND METADATA\n\n")
        for c in range(3):
            f.write("%d\n%s\n%s\n" % (len(pre_in), " ".join("%.8g" % v for v in pre_in), " ".join("%.8g" % v for v in pre_out)))
        f.write("\n%d %d %d\n" % (n, n, n))
        for row in tab:
            f.write("%.7f %.7f %.7f\n" % tuple(row))
    # cinespace 1D with a pre-LUT
    with open(os.path.join(d, "synth_1d.csp"), "w") as f:
        f.write("CSPLUTV100\n1D\n\n")
        for c in range(3):
            f.write("3\n0 0.5 2\n0 0.7 1\n")
        m = 64
        f.write("\n%d\n" % m)
        for v in np.linspace(0, 1, m):
            f.write("%.7f %.7f %.7f\n" % (v ** 0.6, v, v ** 1.8))
    # spi3d, lattice points in shuffled order
    n = 9
    with open(os.path.join(d, "synth.spi3d"), "w") as f:
        f.write("SPILUT 1.0\n3 3\n%d %d %d\n" % (n, n, n))
        idx = [(i, j, k) for i in range(n) for j in range(n) for k in range(n)]
        np.random.default_rng(2).shuffle(idx)
        for i, j, k in idx:
            r, gg, b = i / (n - 1), j / (n - 1), k / (n - 1)
            f.write("%d %d %d %.7f %.7f %.7f\n" % (i, j, k, r * 0.8 + b * 0.2, gg ** 2, (r + gg + b) / 3))
    # IRIDAS .look with a baked 3D LUT, red fastest
    n = 5
    vals = []
    for b in range(n):
        for gg in range(n):
            for r in range(n):
                vals += [r / (n - 1) * 0.9 + 0.05, (gg / (n - 1)) ** 2, 1 - b / (n - 1) * 0.5]
    hexdata = "".join(struct.pack("<f", v).hex().upper() for v in vals)
    with open(os.path.join(d, "synth.look"), "w") as f:
        f.write('<?xml version="1.0" ?>\n<look>\n  <shaders>\n    <base>\n      <visible>"1"</visible>\n    </base>\n  </shaders>\n'
                '  <LUT>\n    <size>"%d"</size>\n    <data>"\n      %s\n    "</data>\n  </LUT>\n</look>\n' % (n, hexdata))


def golden(out, args):
    """Writes a small TSV of OCIO outputs (24 inputs per file) that the
    always-on unit test TestOCIOGolden checks."""
    x = inputs(0.0, 1.0)[::200]
    with open(out, "w") as f:
        f.write("# OpenColorIO %s outputs, written by verify/ocio/ocio_ref.py --golden\n" % ocio.__version__)
        for a in args:
            for name, it in (("tetrahedral", ocio.INTERP_BEST), ("trilinear", ocio.INTERP_LINEAR)):
                y = x.copy()
                run(a, it).applyRGB(y)
                for xi, yi in zip(x, y):
                    f.write("%s\t%s\t%s\t%s\n" % (os.path.basename(a), name,
                            " ".join("%.9g" % v for v in xi), " ".join("%.9g" % v for v in yi)))


def main():
    out = sys.argv[1]
    args = sys.argv[2:]
    if out == "--golden":
        golden(args[0], args[1:])
        return
    if args and args[0] == "--synth":
        synth(os.path.join(out, "synth"))
        args = args[1:] + [os.path.join(out, "synth", f) for f in sorted(os.listdir(os.path.join(out, "synth")))]
    os.makedirs(out, exist_ok=True)
    k = 0
    with open(os.path.join(out, "manifest.tsv"), "w") as man:
        for a in args:
            lo, hi = 0.0, 1.0
            parts = a.split(":")
            if len(parts) == 3:
                a, lo, hi = parts[0], float(parts[1]), float(parts[2])
            x = inputs(lo, hi)
            for name, it in (("tetrahedral", ocio.INTERP_BEST), ("trilinear", ocio.INTERP_LINEAR)):
                try:
                    y = x.copy()
                    run(a, it).applyRGB(y)
                except Exception as e:  # noqa: BLE001
                    print("ocio failed on %s: %s" % (a, e), file=sys.stderr)
                    break
                with open(os.path.join(out, "%d.f32" % k), "wb") as f:
                    f.write(struct.pack("<i", len(x)))
                    f.write(x.astype("<f4").tobytes())
                    f.write(y.astype("<f4").tobytes())
                man.write("%d\t%s\t%s\n" % (k, name, os.path.abspath(a.split("#")[0]) + ("#" + a.split("#")[1] if "#" in a else "")))
                k += 1


main()
