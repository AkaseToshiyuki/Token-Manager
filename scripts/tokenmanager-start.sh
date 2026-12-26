#!/usr/bin/env bash

set -Eeuo pipefail
umask 077

bin_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
install_dir="$(dirname -- "$bin_dir")"
binary="$bin_dir/tokenmanager"
config="$install_dir/config/tokenmanager.yaml"
data_dir="$install_dir/data"
pid_file="$data_dir/tokenmanager.pid"
log_file="$data_dir/tokenmanager.log"

if [[ ! -x "$binary" ]]; then
  echo "TokenManager 二进制不存在或不可执行: $binary" >&2
  exit 1
fi
if [[ ! -r "$config" ]]; then
  echo "TokenManager 配置不存在或不可读: $config" >&2
  exit 1
fi

mkdir -p -- "$data_dir"
chmod 0700 -- "$data_dir"

if [[ -f "$pid_file" ]]; then
  pid="$(<"$pid_file")"
  if [[ "$pid" =~ ^[1-9][0-9]*$ ]] && kill -0 "$pid" 2>/dev/null; then
    # A live PID may have been reused after a crash. Keep the file on
    # mismatch so an operator can inspect it before starting another copy.
    exec "$bin_dir/tokenmanager-status"
  fi
  rm -f -- "$pid_file"
fi

nohup "$binary" --config "$config" >>"$log_file" 2>&1 &
pid=$!
pid_tmp="$pid_file.$pid.tmp"
printf '%s\n' "$pid" >"$pid_tmp"
mv -f -- "$pid_tmp" "$pid_file"

sleep 1
if ! kill -0 "$pid" 2>/dev/null; then
  wait "$pid" 2>/dev/null || true
  rm -f -- "$pid_file"
  echo "TokenManager 启动失败，请检查日志: $log_file" >&2
  exit 1
fi

echo "TokenManager 已启动 (PID $pid)，日志: $log_file"
