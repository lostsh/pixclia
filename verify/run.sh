#!/bin/bash
# Reproduces the verification tables in README.md.
#   W=workdir with img/*.png, luts/hald/*.png, luts/cube/*.cube
#   PIXCLI, FFMPEG (with haldclut/lut3d/lut1d) and ImageMagick 6 `convert`/`compare` on PATH.
# Build the helpers first:  (cd verify/gen && go build -o gen .) ; (cd verify/ref && go build -o ref .)
#   verify/gen/gen $W/img     # synthetic charts
set -e
W=${1:?workdir}; D=$(cd "$(dirname "$0")" && pwd)
export REF=$D/ref/ref
mkdir -p $W/out
cd $W
for h in luts/hald/*.png; do for i in img/*.png; do echo "$h $i"; done; done | xargs -P 4 -n 2 $D/hald_one.sh $W > hald_results.tsv
for c in luts/cube/*.cube; do for i in img/*.png; do echo "$c $i"; done; done | xargs -P 4 -n 2 $D/cube_one.sh $W > cube_results.tsv
