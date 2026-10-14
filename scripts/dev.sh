#!/usr/bin/env bash

set -Eeuo pipefail

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
mode="all"
config_path="${TOKENMANAGER_CONFIG:-${repo_root}/configs/tokenmanager.example.yaml}"

usage() {
  cat <<'EOF'
用法: scripts/dev.sh [选项]

选项:
  --backend-only       只启动 Go 服务
  --frontend-only      只启动 Vite 开发服务器
  --config PATH        指定 TokenManager YAML 配置
  -h, --help           显示帮助

脚本不会自动加载 .env。需要覆盖配置时，请先在当前 shell 中导出环境变量。
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --backend-only)
      if [[ "$mode" != "all" ]]; then
        echo "--backend-only 与其他运行模式不能同时使用" >&2
        exit 2
      fi
      mode="backend"
      shift
      ;;
    --frontend-only)
      if [[ "$mode" != "all" ]]; then
        echo "--frontend-only 与其他运行模式不能同时使用" >&2
        exit 2
      fi
      mode="frontend"
      shift
      ;;
    --config)
      if [[ $# -lt 2 ]]; then
        echo "--config 需要一个文件路径" >&2
        exit 2
      fi
      config_path="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "未知选项: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

cd -- "$repo_root"

require_command() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "缺少必需命令: $1" >&2
    exit 1
  fi
}

start_backend() {
  require_command go
  if [[ ! -f "$config_path" ]]; then
    echo "配置文件不存在: $config_path" >&2
    exit 1
  fi
  exec go run ./cmd/tokenmanager --config "$config_path"
}

start_frontend() {
  require_command npm
  if [[ ! -d "$repo_root/web/node_modules" ]]; then
    echo "前端依赖尚未安装；请先运行 make deps" >&2
    exit 1
  fi
  prepare_frontend_proxy
  exec npm --prefix web run dev -- --host "${TOKENMANAGER_WEB_HOST:-127.0.0.1}"
}

prepare_frontend_proxy() {
  if [[ -z "${TOKENMANAGER_DEV_ADMIN_URL:-}" ]]; then
    require_command go
    if [[ ! -f "$config_path" ]]; then
      echo "配置文件不存在: $config_path" >&2
      exit 1
    fi
    TOKENMANAGER_DEV_ADMIN_URL="$(go run ./cmd/tokenmanager config admin-proxy-url --config "$config_path")"
  fi
  export TOKENMANAGER_DEV_ADMIN_URL
}

case "$mode" in
  backend)
    start_backend
    ;;
  frontend)
    start_frontend
    ;;
esac

require_command go
require_command npm

if ((BASH_VERSINFO[0] < 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] < 3))); then
  echo "同时启动前后端需要 Bash 4.3 或更高版本；也可分别使用 --backend-only 和 --frontend-only" >&2
  exit 1
fi

if [[ ! -f "$config_path" ]]; then
  echo "配置文件不存在: $config_path" >&2
  exit 1
fi

if [[ ! -d "$repo_root/web/node_modules" ]]; then
  echo "前端依赖尚未安装；请先运行 make deps" >&2
  exit 1
fi

backend_pid=""
frontend_pid=""

prepare_frontend_proxy

cleanup() {
  local status=$?
  trap - EXIT INT TERM

  if [[ -n "$backend_pid" ]] && kill -0 "$backend_pid" 2>/dev/null; then
    kill "$backend_pid" 2>/dev/null || true
  fi
  if [[ -n "$frontend_pid" ]] && kill -0 "$frontend_pid" 2>/dev/null; then
    kill "$frontend_pid" 2>/dev/null || true
  fi

  [[ -z "$backend_pid" ]] || wait "$backend_pid" 2>/dev/null || true
  [[ -z "$frontend_pid" ]] || wait "$frontend_pid" 2>/dev/null || true
  exit "$status"
}

trap cleanup EXIT INT TERM

go run ./cmd/tokenmanager --config "$config_path" &
backend_pid=$!

npm --prefix web run dev -- --host "${TOKENMANAGER_WEB_HOST:-127.0.0.1}" &
frontend_pid=$!

set +e
wait -n
process_status=$?
set -e

exit "$process_status"
