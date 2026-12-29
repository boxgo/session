#!/usr/bin/env bash
# Run the repository Go benchmarks and write the raw output to a file.
set -euo pipefail

root=${1:?usage: ci-benchmark.sh <module-root> <output-file>}
out=${2:?usage: ci-benchmark.sh <module-root> <output-file>}
count=${BENCH_COUNT:-5}
benchtime=${BENCH_TIME:-300ms}

cd "$root"
mkdir -p "$(dirname "$out")"

{
  echo "goos: $(go env GOOS)"
  echo "goarch: $(go env GOARCH)"
  echo "pkg-root: github.com/boxgo/session"
  go test -run='^$' -bench=. -benchmem -count="$count" -benchtime="$benchtime" ./...
  echo "pkg-root: github.com/boxgo/session/store/redis"
  go test -run='^$' -bench=. -benchmem -count="$count" -benchtime="$benchtime" ./store/redis/...
} | tee "$out"
