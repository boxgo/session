#!/usr/bin/env bash
# Build batchbench and run the sequential-vs-Batch Redis Cluster comparison.
set -euo pipefail

root=${1:?usage: ci-batchbench.sh <module-root> <output-jsonl> <cluster-dir>}
out=${2:?usage: ci-batchbench.sh <module-root> <output-jsonl> <cluster-dir>}
cluster_dir=${3:?usage: ci-batchbench.sh <module-root> <output-jsonl> <cluster-dir>}

if [ ! -d "$root/store/redis/cmd/batchbench" ]; then
  echo "batchbench is not present in $root" >&2
  exit 1
fi
if [ ! -f "$cluster_dir/addrs" ] || [ ! -f "$cluster_dir/password" ]; then
  echo "cluster dir $cluster_dir is missing addrs or password" >&2
  exit 1
fi

workers=${BATCHBENCH_WORKERS:-32}
calls=${BATCHBENCH_CALLS:-8000}
trials=${BATCHBENCH_TRIALS:-1}
addrs=$(cat "$cluster_dir/addrs")

mkdir -p "$(dirname "$out")"
: >"$out"

bin=$(mktemp "${TMPDIR:-/tmp}/batchbench.XXXXXX")
cleanup() { rm -f "$bin"; }
trap cleanup EXIT

(
  cd "$root"
  go build -o "$bin" ./store/redis/cmd/batchbench
)

export SESSION_BENCH_REDIS_PASSWORD
SESSION_BENCH_REDIS_PASSWORD=$(cat "$cluster_dir/password")

trial=1
while [ "$trial" -le "$trials" ]; do
  prefix="sessionbatch-$(openssl rand -hex 8)"
  echo "batchbench trial $trial/$trials prefix=$prefix calls=$calls" >&2
  "$bin" -workers "$workers" -calls "$calls" -addrs "$addrs" -prefix "$prefix" >>"$out"
  trial=$((trial + 1))
done
