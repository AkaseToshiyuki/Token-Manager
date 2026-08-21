#!/usr/bin/env bash

set -Eeuo pipefail

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd -- "$repo_root"

for command_name in go gofmt node npm make; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    echo "缺少必需命令: $command_name" >&2
    exit 1
  fi
done

exec make --no-print-directory ci
