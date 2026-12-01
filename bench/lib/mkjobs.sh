#!/usr/bin/env bash
# mkjobs.sh LIST OUTDIR QUALITY 'EXTRA_JSON_FIELDS' > jobs.json
# Writes a rawroom --batch jobs file: one job per input path in LIST, output
# OUTDIR/<basename>, with EXTRA_JSON_FIELDS (e.g. '"params":{...}') spliced in.
set -euo pipefail
list=$1 outdir=$2 q=$3 extra=${4:-}
[[ -n $extra ]] && extra=",$extra"
sep=""
echo "["
while IFS= read -r f; do
	[[ -z $f ]] && continue
	printf '%s  {"in":"%s","out":"%s/%s","quality":%s%s}' "$sep" "$f" "$outdir" "$(basename "$f")" "$q" "$extra"
	sep=$',\n'
done <"$list"
printf '\n]\n'
