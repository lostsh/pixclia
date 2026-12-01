#!/usr/bin/env bash
# measure.sh: the extra measurements behind the README visuals, beyond the
# tool comparison in run.sh. Writes bench/results/viz.json.
#
#   1. core scaling: one 24 MP raw -> JPEG pinned to 1, 2, 4, 8 cores
#      (taskset; Go sizes its worker pools from the affinity mask)
#   2. batch scaling: 20 x 24 MP JPEGs, edit + resize, --jobs 1, 2, 4, 8
#   3. agent-loop latency: info, analyze, auto, preview, contact (20 images)
#   4. payload sizes: bytes of the --json output an agent reads per step
#
# Needs bench/run.sh to have prepared bench/.work/inputs. Usage:
#   RAWROOM_BIN=/path/to/rawroom bench/viz/measure.sh
set -euo pipefail
B=$(cd "$(dirname "$0")/.." && pwd)
W=$B/.work
IN=$W/inputs
OUT=$W/viz
P=${RAWROOM_BIN:-$W/rawroom-final}
mkdir -p "$OUT"
cores=$(nproc)
runs=${RUNS:-5}

hf() { # name, command...
	local name=$1
	shift
	hyperfine -N --warmup 1 --runs "$runs" --export-json "$OUT/$name.json" "$*" >/dev/null 2>&1 ||
		hyperfine --warmup 1 --runs "$runs" --export-json "$OUT/$name.json" "$*" >/dev/null
	jq -r '.results[0].mean' "$OUT/$name.json"
}

json='{'
sep=''
add() { json+="$sep\"$1\": $2"; sep=', '; }

# 1. core scaling (single image)
scale='{'
s2=''
for n in 1 2 4 8; do
	((n > cores)) && continue
	t=$(hf "cores-$n" taskset -c "0-$((n - 1))" "$P" "$IN/ARW.ARW" "$OUT/cores.jpg" --quality 90)
	scale+="$s2\"$n\": $t"
	s2=', '
done
add raw_core_scaling "$scale}"

# 2. batch scaling
mkjobs() { "$B/lib/mkjobs.sh" "$W/inputs/batch20.txt" "$OUT/batch" 90 \
	'"params":{"exposure":0.3,"contrast":10,"saturation":10,"sharpAmount":25,"resize":2048}' >"$OUT/jobs.json"; }
mkdir -p "$OUT/batch"
mkjobs
bs='{'
s2=''
for j in 1 2 4 8; do
	t=$(hf "batch-$j" "$P" --batch "$OUT/jobs.json" --jobs "$j")
	bs+="$s2\"$j\": $t"
	s2=', '
done
add batch_jobs_scaling "$bs}"

# 3. agent loop latency (24 MP raw and 24 MP JPEG)
mapfile -t batch <"$W/inputs/batch20.txt"
add info_raw "$(hf info-raw "$P" info --json "$IN/ARW.ARW")"
add info_exiftool "$(hf info-exiftool exiftool -json "$IN/ARW.ARW")"
add analyze_raw "$(hf analyze-raw "$P" analyze --json "$IN/ARW.ARW")"
add analyze_jpeg "$(hf analyze-jpeg "$P" analyze --json "$IN/jpeg24.jpg")"
add auto_jpeg "$(hf auto-jpeg "$P" auto --json "$IN/jpeg24.jpg")"
add preview_raw "$(hf preview-raw "$P" preview "$IN/ARW.ARW" "$OUT/p.jpg" --max 1024)"
add contact_20 "$(hf contact-20 "$P" contact "${batch[@]}" -o "$OUT/sheet.jpg")"

# 4. payload sizes (bytes an agent reads) and the contact sheet's size
"$P" info --json "$IN/ARW.ARW" >"$OUT/info.json"
"$P" analyze --json "$IN/jpeg24.jpg" >"$OUT/analyze.json"
"$P" auto --json "$IN/jpeg24.jpg" >"$OUT/auto.json"
add bytes_info "$(wc -c <"$OUT/info.json")"
add bytes_analyze "$(wc -c <"$OUT/analyze.json")"
add bytes_auto "$(wc -c <"$OUT/auto.json")"
add contact_px "$("$P" info --json "$OUT/sheet.jpg" | jq -c '[.width,.height]')"
add preview_px "$("$P" info --json "$OUT/p.jpg" | jq -c '[.width,.height]')"
add batch_count "${#batch[@]}"
add cores "$cores"
add cpu "\"$(lscpu | sed -n 's/^Model name: *//p' | head -1)\""

echo "$json}" | jq . >"$B/results/viz.json"
echo "wrote $B/results/viz.json"
