#!/usr/bin/env bash
# bench/run.sh — run the rawroom comparison benchmark end to end.
#
#   bench/run.sh                 # setup check, all tasks, report
#   bench/run.sh T3 T4n          # only these tasks (report still covers all results on disk)
#   ONLY_TOOLS="rawroom imagemagick" bench/run.sh T3
#
# Environment:
#   RAWROOM_BIN      rawroom binary (default: build the repo into bench/.work/rawroom)
#   RAWROOM_SAMPLES  raw samples dir (default: samples/ at the repository root)
#   RUNS             hyperfine runs for single-image tasks (default 5; raw tasks use RUNS_RAW)
#   RUNS_RAW         runs for raw tasks T1/T2/T6 (default 3)
#   RUNS_BATCH       runs for batch tasks T5/T5n (default 2)
#   WARMUP           hyperfine warmup runs (default 1)
#   QUICK=1          1 run, no warmup (smoke test)
#   SKIP_SETUP=1     do not run setup.sh (only verify tools)
#   PRELIMINARY=1    label the report as preliminary
#
# Output: bench/results/json/*.json (hyperfine + meta per measurement),
#         bench/results/REPORT.md, bench/results/charts/*.svg,
#         bench/results/contact/*.jpg; images in bench/results/raw/ (gitignored).
set -uo pipefail

B=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd "$B/.." && pwd)
W=$B/.work
R=$B/results
TOOLS=$B/.tools
SAMPLES=${RAWROOM_SAMPLES:-$(cd "$B/.." && pwd)/samples}
NPROC=$(nproc)
RUNS=${RUNS:-5}
RUNS_RAW=${RUNS_RAW:-3}
RUNS_BATCH=${RUNS_BATCH:-2}
WARMUP=${WARMUP:-1}
if [[ ${QUICK:-0} == 1 ]]; then RUNS=1 RUNS_RAW=1 RUNS_BATCH=1 WARMUP=0; fi
LUT=$ROOT/standards/cube/rawtherapee-33/fuji_provia_100f.cube
HALD="$ROOT/standards/haldclut/rawtherapee/Fuji Provia 100F.png"

log() { printf '\033[1m[bench]\033[0m %s\n' "$*" >&2; }
die() { log "error: $*"; exit 1; }

# ---------------------------------------------------------------- setup check
if [[ ${SKIP_SETUP:-0} == 1 ]]; then
	"$B/setup.sh" --check || die "setup check failed"
else
	"$B/setup.sh" || die "setup failed"
fi
export PATH=$TOOLS/bin:$PATH
for t in hyperfine /usr/bin/time parallel vips vipsheader magick python3; do
	command -v "$t" >/dev/null || die "missing $t (run bench/setup.sh)"
done

mkdir -p "$W" "$R/json" "$R/raw" "$R/charts" "$R/contact" "$W/cmd" "$W/inputs"

if [[ -z ${RAWROOM_BIN:-} ]]; then
	log "building rawroom from $ROOT"
	(cd "$ROOT" && go build -o "$W/rawroom" .) || die "go build failed"
	RAWROOM_BIN=$W/rawroom
fi
RAWROOM=$(readlink -f "$RAWROOM_BIN")
[[ -x $RAWROOM ]] || die "RAWROOM_BIN=$RAWROOM_BIN is not executable"
RAWROOM_VERSION=$( (cd "$ROOT" && git describe --always --dirty 2>/dev/null) || echo unknown)
[[ $RAWROOM_BIN == "$W/rawroom" ]] || RAWROOM_VERSION="$RAWROOM_VERSION (RAWROOM_BIN=$RAWROOM_BIN)"

# ---------------------------------------------------------------- inputs
# T1/T2/T6 raw cases: one representative file per format (+ the GX80 RW2).
declare -A RAWCASE=(
	[CR2]=Canon_EOS_5D_Mark_IV__B13A0729.CR2
	[CR3]=Canon_EOS_R6__Canon_EOS_R6_RAW_ISO_100_nocrop_nodual.CR3
	[ARW]=Sony_ILCE-7M3___DSC0009.ARW
	[RW2]=Panasonic_DC-S5__P1047510.RW2
	[RW2-GX80]=Panasonic_DMC-GX80__P1010041.RW2
	[DNG]=Ricoh_GR_III__R0000357.DNG
)
T1_CASES="CR2 CR3 ARW RW2 RW2-GX80 DNG"
T2_CASES="CR2 CR3 ARW RW2 RW2-GX80 DNG"
T6_CASES="CR2 CR3 ARW RW2 DNG"
declare -A RAWIN
for c in "${!RAWCASE[@]}"; do
	f=$SAMPLES/${RAWCASE[$c]}
	[[ -f $f ]] || die "missing sample $f (scripts/fetch-samples.sh)"
	RAWIN[$c]=$W/inputs/$c.${f##*.}
	ln -sfn "$f" "${RAWIN[$c]}"
done

# JPEG test images: developed from raws with LibRaw (deterministic, q95).
J24=$W/inputs/jpeg24.jpg # Sony A7 III, 6024x4024 = 24.2 MP
J12=$W/inputs/jpeg12.jpg # iPhone 12 Pro DNG, 3024x4032 = 12.2 MP
mkjpeg() { # raw out
	[[ -s $2 ]] && return 0
	log "making $(basename "$2") from $(basename "$1")"
	dcraw_emu -w -Z - "$1" | vips copy stdin "$2[Q=95]" || die "cannot develop $1"
}
mkjpeg "$SAMPLES/Sony_ILCE-7M3___DSC0009.ARW" "$J24"
mkjpeg "$SAMPLES/Apple_iPhone_12_Pro__IMG_1361.DNG" "$J12"
# T5 batch: 20 JPEGs (10 x 24 MP, 10 x 12 MP copies under distinct names).
BATCH=$W/inputs/batch20
if [[ $(ls "$BATCH" 2>/dev/null | wc -l) != 20 ]]; then
	rm -rf "$BATCH" && mkdir -p "$BATCH"
	for i in $(seq -w 1 10); do cp "$J24" "$BATCH/b24_$i.jpg"; cp "$J12" "$BATCH/b12_$i.jpg"; done
fi
ls "$BATCH"/*.jpg >"$W/inputs/batch20.txt"

# tool side files
python3 "$B/lib/dt_xmp.py" lut "$W/dt-lut.xmp" "$(basename "$LUT")"
python3 "$B/lib/dt_xmp.py" edit "$W/dt-edit.xmp"
sed "s#@HALD@#$HALD#" "$B/profiles/rt-t3-lut.pp3" >"$W/rt-t3-lut.pp3"
mkdir -p "$W/dtcfg" "$W/rtcfg" "$W/rtcache"
export RT_SETTINGS=$W/rtcfg RT_CACHE=$W/rtcache
DTOPT="--apply-custom-presets false --core --configdir $W/dtcfg --library :memory: --conf plugins/imageio/format/jpeg/quality=90 --conf write_sidecar_files=never"

# ---------------------------------------------------------------- machine info
{
	printf '{\n'
	printf '  "date": "%s",\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	printf '  "cpu": "%s",\n' "$(lscpu | sed -n 's/^Model name: *//p' | head -1)"
	printf '  "cpus": %s,\n' "$NPROC"
	printf '  "ram_gb": %s,\n' "$(awk '/MemTotal/{printf "%.1f", $2/1048576}' /proc/meminfo)"
	printf '  "os": "%s",\n' "$(. /etc/os-release && echo "$PRETTY_NAME")"
	printf '  "kernel": "%s",\n' "$(uname -r)"
	printf '  "go": "%s",\n' "$(go version 2>/dev/null | awk '{print $3}')"
	printf '  "loadavg_start": "%s",\n' "$(cut -d' ' -f1-3 /proc/loadavg)"
	printf '  "rawroom": "%s",\n' "$RAWROOM_VERSION"
	printf '  "runs": {"jpeg": %s, "raw": %s, "batch": %s, "warmup": %s}\n' "$RUNS" "$RUNS_RAW" "$RUNS_BATCH" "$WARMUP"
	printf '}\n'
} >"$R/machine.json"
cp "$TOOLS/versions.tsv" "$R/versions.tsv"
printf 'rawroom\t%s\t%s\n' "$RAWROOM_VERSION" "built from source" >>"$R/versions.tsv"

toolver() {
	case $1 in
	rawroom) echo "$RAWROOM_VERSION" ;;
	imagemagick) awk -F'\t' '$1=="imagemagick7"{print $2}' "$R/versions.tsv" | awk '{print $1, $2}' ;;
	libvips) echo "$(awk -F'\t' '$1=="libvips"{print $2}' "$R/versions.tsv") + pyvips $(awk -F'\t' '$1=="pyvips"{print $2}' "$R/versions.tsv")" ;;
	*) awk -F'\t' -v t="$1" '$1==t{print $2}' "$R/versions.tsv" ;;
	esac
}

# ---------------------------------------------------------------- measurement
json_str() { python3 -c 'import json,sys; print(json.dumps(sys.argv[1]))' "$1"; }

# write_meta id key=value...  (values already JSON-encoded)
write_meta() {
	local id=$1; shift
	{
		printf '{'
		local first=1 kv
		for kv in "$@"; do
			((first)) || printf ','
			first=0
			printf '"%s":%s' "${kv%%=*}" "${kv#*=}"
		done
		printf '}\n'
	} >"$R/json/$id.meta.json"
}

# check_output task outdir -> prints "ok WxH bytes n" or "bad reason"
check_output() {
	local task=$1 dir=$2 n=0 bytes=0 dims="" f w h maxe=0
	case $task in T2) maxe=1024 ;; T4 | T5) maxe=2048 ;; esac
	local want=1
	[[ $task == T5* ]] && want=20
	shopt -s nullglob
	for f in "$dir"/*; do
		[[ -f $f ]] || continue
		w=$(vipsheader -f width "$f" 2>/dev/null) || { echo "bad unreadable $(basename "$f")"; return; }
		h=$(vipsheader -f height "$f")
		if ((maxe)) && ((w > maxe || h > maxe)); then echo "bad not-resized ${w}x${h}"; return; fi
		((n++))
		bytes=$((bytes + $(stat -c %s "$f")))
		[[ -z $dims ]] && dims=${w}x$h
	done
	((n == want)) || { echo "bad got-$n-files-want-$want"; return; }
	echo "ok $dims $bytes $n"
}

measure() { # task case tool status cmd notes prep in
	local task=$1 case=$2 tool=$3 status=$4 cmd=$5 notes=$6 prep=$7 in=$8
	local id="${task}__${case}__${tool}"
	local runs=$RUNS
	case $task in T1 | T2 | T6) runs=$RUNS_RAW ;; T5*) runs=$RUNS_BATCH ;; esac
	local outdir=$R/raw/$task/$case/$tool ext=jpg
	[[ $task == T6 ]] && ext=pgm
	local base=(task="$(json_str "$task")" case="$(json_str "$case")" tool="$(json_str "$tool")"
		version="$(json_str "$(toolver "$tool")")" notes="$(json_str "$notes")"
		command="$(json_str "$cmd")" input="$(json_str "$in")" runs="$runs")
	rm -f "$R/json/$id".*.json
	if [[ $status == na ]]; then
		write_meta "$id" "${base[@]}" status='"n/a"'
		log "$id: n/a"
		return
	fi
	# per-measurement script: variables + the templated command
	local s=$W/cmd/$id.sh p=$W/cmd/$id.prepare.sh
	{
		echo "set -eo pipefail"
		echo "export PATH=$(printf %q "$PATH") RT_SETTINGS=$(printf %q "$RT_SETTINGS") RT_CACHE=$(printf %q "$RT_CACHE")"
		printf 'B=%q W=%q IN=%q OUT=%q OUTDIR=%q LIST=%q INDIR=%q NPROC=%q LUT=%q HALD=%q RAWROOM=%q DTOPT=%q\n' \
			"$B" "$W" "$in" "$outdir/out.$ext" "$outdir" "$W/inputs/batch20.txt" "$BATCH" "$NPROC" "$LUT" "$HALD" "$RAWROOM" "$DTOPT"
	} >"$s.vars"
	{ cat "$s.vars"; echo "$cmd"; } >"$s"
	printf 'rm -rf %q && mkdir -p %q\n' "$outdir" "$outdir" >"$p"
	if [[ -n $prep ]]; then
		{ cat "$s.vars"; echo "$prep"; } >"$W/cmd/$id.prep.sh"
		bash "$W/cmd/$id.prep.sh" || log "$id: prep failed"
	fi
	# probe run: correctness + peak RSS (GNU time, max RSS of the largest process)
	bash "$p"
	local tv=$W/cmd/$id.time log=$W/cmd/$id.log rc
	/usr/bin/time -v -o "$tv" bash "$s" >"$log" 2>&1
	rc=$?
	local rss chk
	rss=$(sed -n 's/.*Maximum resident set size (kbytes): //p' "$tv")
	chk=$(check_output "$task" "$outdir")
	if [[ $rc != 0 || $chk != ok* ]]; then
		local why="exit $rc"
		[[ $rc == 0 ]] && why=${chk#bad }
		local st='"FAIL"'
		[[ $status == pending ]] && st='"pending"'
		write_meta "$id" "${base[@]}" status="$st" error="$(json_str "$why: $(grep -v -e "^\s*$" "$log" | head -3 | head -c 300)")"
		log "$id: ${st//\"/} ($why)"
		return
	fi
	read -r _ dims bytes nfiles <<<"$chk"
	# timing
	hyperfine -N --warmup "$WARMUP" --runs "$runs" --prepare "bash $p" \
		--export-json "$R/json/$id.hf.json" "bash $s" >"$W/cmd/$id.hf.log" 2>&1 ||
		{ write_meta "$id" "${base[@]}" status='"FAIL"' error='"hyperfine failed"'; log "$id: hyperfine FAIL"; return; }
	# keep one output for the report (contact sheets, MAE)
	write_meta "$id" "${base[@]}" status='"ok"' rss_kb="${rss:-0}" out_bytes="$bytes" \
		out_dims="$(json_str "$dims")" out_files="$nfiles" outdir="$(json_str "$outdir")"
	log "$id: ok $(python3 -c 'import json,sys;r=json.load(open(sys.argv[1]))["results"][0];print("%.3fs ± %.3f"%(r["mean"],r["stddev"] or 0))' "$R/json/$id.hf.json") rss ${rss}KB"
}

cases_for() {
	case $1 in
	T1) echo "$T1_CASES" ;; T2) echo "$T2_CASES" ;; T6) echo "$T6_CASES" ;;
	T3) echo "jpeg24 jpeg12" ;; T4 | T4n) echo "jpeg24" ;; T5 | T5n) echo "batch20" ;;
	esac
}
input_for() {
	case $1 in
	jpeg24) echo "$J24" ;; jpeg12) echo "$J12" ;; batch20) echo "$BATCH" ;;
	*) echo "${RAWIN[$1]}" ;;
	esac
}

WANT_TASKS=" $* "
[[ -z ${*:-} ]] && WANT_TASKS=" support T1 T2 T3 T4 T4n T5 T5n T6 "
WANT_TOOLS=" ${ONLY_TOOLS:-rawroom imagemagick libvips darktable rawtherapee libraw rawpy} "

if [[ $WANT_TASKS == *" support "* ]]; then
	log "raw support matrix (all samples x all raw tools)"
	bash "$B/lib/support.sh" "$SAMPLES" "$R/support.tsv" "$W" "$RAWROOM" "$DTOPT"
fi

while IFS=$'\t' read -r task tool status cmd notes prep; do
	[[ -z $task || $task == \#* ]] && continue
	[[ $WANT_TASKS == *" $task "* && $WANT_TOOLS == *" $tool "* ]] || continue
	for c in $(cases_for "$task"); do
		measure "$task" "$c" "$tool" "$status" "$cmd" "$notes" "$prep" "$(input_for "$c")"
	done
done <"$B/tasks.tsv"

# ---------------------------------------------------------------- contact sheets
# T1/T2: raw development is a look, not comparable numerically -> eyeball it.
for task in T1 T3 T4n; do
	for c in $(cases_for "$task"); do
		args=()
		for tool in rawroom darktable rawtherapee imagemagick libraw rawpy libvips; do
			f=$R/raw/$task/$c/$tool/out.jpg
			[[ -s $f ]] && args+=(-label "$tool" "$f")
		done
		((${#args[@]})) || continue
		font=$(fc-match -f '%{file}' sans 2>/dev/null)
		magick montage -define jpeg:size=1200x1200 ${font:+-font "$font"} "${args[@]}" -geometry 480x480+6+6 -tile 3x \
			-pointsize 22 -title "$task $c" -quality 80 "$R/contact/$task-$c.jpg" 2>/dev/null ||
			log "contact sheet $task $c failed"
	done
done

# ---------------------------------------------------------------- report
log "writing report"
(cd "$ROOT" && go run ./bench -results "$R" -tasks "$B/tasks.tsv" ${PRELIMINARY:+-preliminary}) || die "report failed"
log "done: $R/REPORT.md"
