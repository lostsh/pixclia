#!/usr/bin/env bash
# Download the CC0 raw samples used by the raw decoder tests and the
# benchmark from raw.pixls.us into $PIXCLIA_SAMPLES (default: ./samples).
set -euo pipefail
dir=${PIXCLIA_SAMPLES:-$(dirname "$0")/../samples}
mkdir -p "$dir"
base=https://raw.pixls.us/data
while read -r p; do
  [ -z "$p" ] && continue
  name="$(dirname "$p" | sed 's/%20/_/g; s#/#_#g')__$(basename "$p")"
  [ -s "$dir/$name" ] && continue
  echo "fetching $name"
  curl -sfL "$base/$p" -o "$dir/$name.part" && mv "$dir/$name.part" "$dir/$name"
done < "$(dirname "$0")/samples.txt"
