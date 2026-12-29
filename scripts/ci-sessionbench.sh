#!/usr/bin/env bash
# Build sessionbench and run the Redis Cluster workload used by CI.
set -euo pipefail

root=${1:?usage: ci-sessionbench.sh <module-root> <output-jsonl> <cluster-dir>}
out=${2:?usage: ci-sessionbench.sh <module-root> <output-jsonl> <cluster-dir>}
cluster_dir=${3:?usage: ci-sessionbench.sh <module-root> <output-jsonl> <cluster-dir>}

if [ ! -d "$root/store/redis/cmd/sessionbench" ]; then
  echo "sessionbench is not present in $root" >&2
  exit 1
fi
if [ ! -f "$cluster_dir/addrs" ] || [ ! -f "$cluster_dir/password" ]; then
  echo "cluster dir $cluster_dir is missing addrs or password" >&2
  exit 1
fi

users=${SESSIONBENCH_USERS:-1000,10000,100000}
workers=${SESSIONBENCH_WORKERS:-32}
samples=${SESSIONBENCH_SAMPLES:-5000}
trials=${SESSIONBENCH_TRIALS:-1}
codec=${SESSIONBENCH_CODEC:-json}
addrs=$(cat "$cluster_dir/addrs")

mkdir -p "$(dirname "$out")"
: >"$out"

bin=$(mktemp "${TMPDIR:-/tmp}/sessionbench.XXXXXX")
cleanup() { rm -f "$bin"; }
trap cleanup EXIT

(
  cd "$root"
  go build -o "$bin" ./store/redis/cmd/sessionbench
)

export SESSION_BENCH_REDIS_PASSWORD
SESSION_BENCH_REDIS_PASSWORD=$(cat "$cluster_dir/password")

trial=1
while [ "$trial" -le "$trials" ]; do
  prefix="sessionbench-$(openssl rand -hex 8)"
  echo "sessionbench trial $trial/$trials prefix=$prefix users=$users" >&2
  "$bin" -backend redis -codec "$codec" \
    -workers "$workers" -samples "$samples" -users "$users" \
    -addrs "$addrs" -prefix "$prefix" >>"$out"
  trial=$((trial + 1))
done
