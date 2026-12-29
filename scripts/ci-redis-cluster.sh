#!/usr/bin/env bash
# Start or stop a local 3-primary Redis Cluster for sessionbench.
set -euo pipefail

cmd=${1:?usage: ci-redis-cluster.sh start|stop <dir>}
dir=${2:?usage: ci-redis-cluster.sh start|stop <dir>}
ports=(17001 17002 17003)
maxmemory=${SESSIONBENCH_REDIS_MAXMEMORY:-512mb}

redis_cli() {
  local password=$1
  shift
  redis-cli -a "$password" --no-auth-warning "$@"
}

wait_ping() {
  local password=$1
  local port=$2
  local _
  for _ in $(seq 1 50); do
    if redis_cli "$password" -h 127.0.0.1 -p "$port" ping 2>/dev/null | grep -q PONG; then
      return 0
    fi
    sleep 0.1
  done
  echo "Redis on port $port did not become ready" >&2
  return 1
}

start_cluster() {
  mkdir -p "$dir"
  local password
  password=$(openssl rand -hex 16)
  printf '%s\n' "$password" >"$dir/password"
  chmod 600 "$dir/password"

  local port node
  local addrs=()
  for port in "${ports[@]}"; do
    node="$dir/$port"
    mkdir -p "$node"
    redis-server \
      --port "$port" \
      --bind 127.0.0.1 \
      --protected-mode yes \
      --dir "$node" \
      --save "" \
      --appendonly no \
      --cluster-enabled yes \
      --cluster-config-file nodes.conf \
      --cluster-node-timeout 5000 \
      --cluster-announce-ip 127.0.0.1 \
      --cluster-announce-port "$port" \
      --cluster-announce-bus-port "$((port + 10000))" \
      --maxmemory "$maxmemory" \
      --maxmemory-policy noeviction \
      --requirepass "$password" \
      --masterauth "$password" \
      --daemonize yes \
      --pidfile "$node/redis.pid" \
      --logfile "$node/redis.log"
    wait_ping "$password" "$port"
    addrs+=("127.0.0.1:$port")
  done

  redis_cli "$password" --cluster create \
    127.0.0.1:17001 127.0.0.1:17002 127.0.0.1:17003 \
    --cluster-replicas 0 --cluster-yes >/dev/null

  local _
  for _ in $(seq 1 50); do
    if redis_cli "$password" -h 127.0.0.1 -p 17001 cluster info 2>/dev/null | grep -q 'cluster_state:ok'; then
      local IFS=,
      printf '%s\n' "${addrs[*]}" >"$dir/addrs"
      echo "Redis Cluster ready: ${addrs[*]}"
      return 0
    fi
    sleep 0.1
  done
  echo "Redis Cluster did not reach cluster_state:ok" >&2
  return 1
}

stop_cluster() {
  local password=""
  if [ -f "$dir/password" ]; then
    password=$(cat "$dir/password")
  fi
  local port pidfile
  for port in "${ports[@]}"; do
    if [ -n "$password" ]; then
      redis_cli "$password" -h 127.0.0.1 -p "$port" shutdown nosave >/dev/null 2>&1 || true
    else
      redis-cli -h 127.0.0.1 -p "$port" shutdown nosave >/dev/null 2>&1 || true
    fi
    pidfile="$dir/$port/redis.pid"
    if [ -f "$pidfile" ]; then
      kill "$(cat "$pidfile")" >/dev/null 2>&1 || true
    fi
  done
}

case "$cmd" in
  start) start_cluster ;;
  stop) stop_cluster ;;
  *)
    echo "usage: ci-redis-cluster.sh start|stop <dir>" >&2
    exit 1
    ;;
esac
