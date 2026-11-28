#!/bin/bash
# usage: hald_one.sh V clut.png image.png -> one TSV line (MAE in %, max in 8-bit levels):
#  clut image | px8tri~im8 | px16tri~im16 | trunc(px16tri)~im8 | trunc(px16tri)~ff8tri | trunc(px16tet)~ff8tet | px16tri~float64 | px16tet~float64
V=$1; H=$2; I=$3
P=${PIXCLI:-pixclia}
FF=${FFMPEG:-ffmpeg}
hn=$(basename $H .png); in=$(basename $I .png); o=$V/out/hald/$hn/$in; mkdir -p $o
convert $I -depth 16 $o/in16.png
convert $I $H -hald-clut $o/im8.png
convert $o/in16.png $H -hald-clut -depth 16 $o/im16.png
$P $I $o/px8_trilinear.png --set "hald=$H,lutInterp=trilinear" >/dev/null
for m in trilinear tetrahedral; do
  $P $I $o/px16_$m.png --depth 16 --set "hald=$H,lutInterp=$m" >/dev/null
  convert $o/px16_$m.png -depth 8 $o/px16t8_$m.png   # IM's PNG writer keeps the high byte = truncation
  $FF -v error -y -i $I -i $H -filter_complex "[0:v][1:v]haldclut=interp=$m" -frames:v 1 -pix_fmt rgb24 $o/ff8_$m.png
done
met() {
  local mae=$(compare -metric MAE $1 $2 null: 2>&1 | sed 's/.*(\(.*\))/\1/')
  local pae=$(compare -metric PAE $1 $2 null: 2>&1 | sed 's/.*(\(.*\))/\1/')
  awk -v a=$mae -v p=$pae 'BEGIN{printf "%.4f\t%.2f", a*100, p*255}'
}
ref() { ${REF:-$V/ref/ref} $I $H $1 $2 | sed 's/.*mean|e| \([0-9.]*\)  max \([0-9.]*\).*/\1\t\2/'; }
printf "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n" $hn $in \
 "$(met $o/px8_trilinear.png $o/im8.png)" "$(met $o/px16_trilinear.png $o/im16.png)" \
 "$(met $o/px16t8_trilinear.png $o/im8.png)" "$(met $o/px16t8_trilinear.png $o/ff8_trilinear.png)" \
 "$(met $o/px16t8_tetrahedral.png $o/ff8_tetrahedral.png)" \
 "$(ref trilinear $o/px16_trilinear.png)" "$(ref tetrahedral $o/px16_tetrahedral.png)"
