#!/usr/bin/env bash
# support.sh SAMPLES_DIR OUT_TSV WORKDIR RAWROOM DTOPT
# Try every raw sample with every raw-capable tool (small export) and write a
# support matrix. ✓ = a valid image was produced, ✗ = failed / no output.
set -uo pipefail
samples=$1 out=$2 w=$3 rawroom=$4 dtopt=$5
B=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$w/support
rm -rf "$tmp"
mkdir -p "$tmp"

valid() { [[ -s $1 ]] && vipsheader "$1" >/dev/null 2>&1; }
try() { # name outfile cmd...
	local o=$2
	shift 2
	rm -f "$o"
	timeout 300 "$@" >/dev/null 2>&1
	valid "$o" && printf '✓' || printf '✗'
}

printf 'sample\tformat\trawroom\tdarktable\trawtherapee\timagemagick\tlibraw\trawpy\n' >"$out"
for f in "$samples"/*; do
	[[ -f $f ]] || continue
	n=$(basename "$f")
	ext=${n##*.}
	ext=${ext^^}
	echo "[support] $n" >&2
	px=$(try rawroom "$tmp/px.jpg" "$rawroom" preview "$f" "$tmp/px.jpg" --max 512)
	# shellcheck disable=SC2086
	dt=$(try darktable "$tmp/dt.jpg" darktable-cli "$f" "$tmp/dt.jpg" --width 512 --height 512 --hq false $dtopt)
	rt=$(try rawtherapee "$tmp/rt.jpg" rawtherapee-cli -q -Y -o "$tmp/rt.jpg" -d -p "$B/profiles/rt-t2-preview.pp3" -c "$f")
	im=$(try imagemagick "$tmp/im.jpg" magick "$f" -resize 512x512 "$tmp/im.jpg")
	lr=$(try libraw "$tmp/lr.jpg" bash -c 'dcraw_emu -h -w -Z - "$1" | vips thumbnail_source "[descriptor=0]" "$2" 512' _ "$f" "$tmp/lr.jpg")
	rp=$(try rawpy "$tmp/rp.jpg" rawpy-dev preview "$f" "$tmp/rp.jpg")
	printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$n" "$ext" "$px" "$dt" "$rt" "$im" "$lr" "$rp" >>"$out"
done
