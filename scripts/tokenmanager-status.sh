#!/usr/bin/env bash

set -Eeuo pipefail

bin_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
install_dir="$(dirname -- "$bin_dir")"
binary="$bin_dir/tokenmanager"
config="$install_dir/config/tokenmanager.yaml"
pid_file="$install_dir/data/tokenmanager.pid"

if [[ ! -f "$pid_file" ]]; then
  echo "TokenManager 未运行"
  exit 3
fi

pid="$(<"$pid_file")"
if [[ ! "$pid" =~ ^[1-9][0-9]*$ ]] || ! kill -0 "$pid" 2>/dev/null; then
  echo "TokenManager 未运行（PID 文件已过期）"
  exit 3
fi

if [[ ! -r "/proc/$pid/cmdline" ]]; then
  echo "TokenManager 状态未知：无法核验 PID $pid" >&2
  exit 4
fi

mapfile -d '' -t command_line <"/proc/$pid/cmdline" || true
if [[ "${command_line[0]:-}" != "$binary" || "${command_line[1]:-}" != "--config" || "${command_line[2]:-}" != "$config" ]]; then
  echo "TokenManager 未运行（PID $pid 属于其他进程）" >&2
  exit 4
fi

echo "TokenManager 正在运行 (PID $pid)"
