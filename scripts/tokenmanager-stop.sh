#!/usr/bin/env bash

set -Eeuo pipefail

bin_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
install_dir="$(dirname -- "$bin_dir")"
binary="$bin_dir/tokenmanager"
config="$install_dir/config/tokenmanager.yaml"
pid_file="$install_dir/data/tokenmanager.pid"

if [[ ! -f "$pid_file" ]]; then
  echo "TokenManager 未运行（没有 PID 文件）"
  exit 0
fi

pid="$(<"$pid_file")"
if [[ ! "$pid" =~ ^[1-9][0-9]*$ ]]; then
  echo "PID 文件内容无效，拒绝发送信号: $pid_file" >&2
  exit 1
fi
if ! kill -0 "$pid" 2>/dev/null; then
  rm -f -- "$pid_file"
  echo "TokenManager 未运行（已清理过期 PID 文件）"
  exit 0
fi

if [[ ! -r "/proc/$pid/cmdline" ]]; then
  echo "无法核验 PID $pid 的命令行，拒绝发送信号" >&2
  exit 1
fi

mapfile -d '' -t command_line <"/proc/$pid/cmdline" || true
if [[ "${command_line[0]:-}" != "$binary" || "${command_line[1]:-}" != "--config" || "${command_line[2]:-}" != "$config" ]]; then
  echo "PID $pid 不属于此 TokenManager 实例，拒绝发送信号" >&2
  exit 1
fi

kill -TERM "$pid"
for ((attempt = 0; attempt < 150; attempt++)); do
  if ! kill -0 "$pid" 2>/dev/null; then
    rm -f -- "$pid_file"
    echo "TokenManager 已停止"
    exit 0
  fi
  sleep 0.2
done

echo "TokenManager 在 30 秒内未停止；未发送强制终止信号" >&2
exit 1
