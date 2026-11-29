#!/bin/sh
# Runs every fuzz target for a short time (CI smoke run).
#
#   scripts/fuzz.sh            # 10s per target
#   FUZZTIME=5m scripts/fuzz.sh
#   scripts/fuzz.sh ./internal/raw FuzzCRX   # one target
#
# A failure leaves the input in testdata/fuzz/<Target>/ of the package:
# fix the bug and commit that file as a regression seed (plain `go test`
# replays it). See docs/security.md.
set -eu
cd "$(dirname "$0")/.."
FUZZTIME=${FUZZTIME:-10s}

run() {
	echo "== $1 $2 ($FUZZTIME)"
	go test -run '^$' -fuzz "^$2\$" -fuzztime "$FUZZTIME" "$1"
}

if [ $# -eq 2 ]; then
	run "$1" "$2"
	exit
fi

for pkg in $(go list ./internal/...); do
	dir=$(go list -f '{{.Dir}}' "$pkg")
	for t in $(grep -ho '^func Fuzz[A-Za-z0-9_]*' "$dir"/*_test.go 2>/dev/null | sed 's/^func //'); do
		run "$pkg" "$t"
	done
done
