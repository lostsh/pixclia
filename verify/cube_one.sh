#!/bin/bash
# usage: cube_one.sh V lut.cube image.png -> TSV:
#  cube image | trunc(px16tet)~ff8tet | trunc(px16tri)~ff8tri | px8tet~ff8tet | px16tet~float64 | px16tri~float64
V=$1; L=$2; I=$3
P=${PIXCLI:-pixclia}
FF=${FFMPEG:-ffmpeg}
cn=$(basename $L .cube); in=$(basename $I .png); o=$V/out/cube/$cn/$in; mkdir -p $o
oned=$(grep -c '^LUT_1D_SIZE' $L)
for m in trilinear tetrahedral; do
  $P $I $o/px16_$m.png --depth 16 --set "lut=$L,lutInterp=$m" >/dev/null
  convert $o/px16_$m.png -depth 8 $o/px16t8_$m.png
  if [ $oned = 1 ]; then f="lut1d=file=$L:interp=linear"; else f="lut3d=file=$L:interp=$m"; fi
  $FF -v error -y -i $I -vf "$f" -frames:v 1 -pix_fmt rgb24 $o/ff8_$m.png
done
$P $I $o/px8_tetrahedral.png --set "lut=$L" >/dev/null
met() {
  local mae=$(compare -metric MAE $1 $2 null: 2>&1 | sed 's/.*(\(.*\))/\1/')
  local pae=$(compare -metric PAE $1 $2 null: 2>&1 | sed 's/.*(\(.*\))/\1/')
  awk -v a=$mae -v p=$pae 'BEGIN{printf "%.4f\t%.2f", a*100, p*255}'
}
ref() { ${REF:-$V/ref/ref} $I $L $1 $2 | sed 's/.*mean|e| \([0-9.]*\)  max \([0-9.]*\).*/\1\t\2/'; }
printf "%s\t%s\t%s\t%s\t%s\t%s\t%s\n" $cn $in \
 "$(met $o/px16t8_tetrahedral.png $o/ff8_tetrahedral.png)" "$(met $o/px16t8_trilinear.png $o/ff8_trilinear.png)" \
 "$(met $o/px8_tetrahedral.png $o/ff8_tetrahedral.png)" \
 "$(ref tetrahedral $o/px16_tetrahedral.png)" "$(ref trilinear $o/px16_trilinear.png)"
