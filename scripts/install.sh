#!/usr/bin/env bash

set -Eeuo pipefail
umask 077

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
install_dir="/opt/tokenmanager"
admin_port="9090"
openai_port="9091"
claude_port="9092"
systemd_mode=""
non_interactive=false
skip_build=false
force_config=false
with_searxng=false
binary_source=""

usage() {
  cat <<'EOF'
用法: scripts/install.sh [选项]

选项:
  --install-dir PATH    安装目录（默认 /opt/tokenmanager）
  --admin-port PORT     Web 管理端口（默认 9090，仅监听 127.0.0.1）
  --openai-port PORT    OpenAI 兼容端口（默认 9091，默认监听 127.0.0.1）
  --claude-port PORT    Claude 兼容端口（默认 9092，默认监听 127.0.0.1）
  --systemd yes|no      是否安装并立即启用 systemd 服务
  --non-interactive     不询问；未指定 --systemd 时默认为 no
  --skip-build          跳过构建，使用仓库 bin/tokenmanager
  --binary PATH         使用指定的可信二进制，同时跳过构建
  --with-searxng        安装 Claude 搜索依赖（需 make searxng 和 --systemd yes）
  --force-config        备份并替换已有配置
  -h, --help            显示帮助
EOF
}

need_value() {
  if [[ $# -lt 2 ]]; then
    echo "$1 需要一个值" >&2
    exit 2
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --install-dir)
      need_value "$@"; install_dir="$2"; shift 2 ;;
    --admin-port)
      need_value "$@"; admin_port="$2"; shift 2 ;;
    --openai-port)
      need_value "$@"; openai_port="$2"; shift 2 ;;
    --claude-port)
      need_value "$@"; claude_port="$2"; shift 2 ;;
    --systemd)
      need_value "$@"; systemd_mode="$2"; shift 2 ;;
    --binary)
      need_value "$@"; binary_source="$2"; skip_build=true; shift 2 ;;
    --non-interactive)
      non_interactive=true; shift ;;
    --skip-build)
      skip_build=true; shift ;;
    --with-searxng)
      with_searxng=true; shift ;;
    --force-config)
      force_config=true; shift ;;
    -h|--help)
      usage; exit 0 ;;
    *)
      echo "未知选项: $1" >&2
      usage >&2
      exit 2 ;;
  esac
done

prompt_default() {
  local label="$1"
  local current="$2"
  local answer=""
  read -r -p "$label [$current]: " answer || true
  printf '%s' "${answer:-$current}"
}

if [[ "$non_interactive" == false ]]; then
  install_dir="$(prompt_default "安装目录" "$install_dir")"
  admin_port="$(prompt_default "Web 管理端口" "$admin_port")"
  openai_port="$(prompt_default "OpenAI 兼容端口" "$openai_port")"
  claude_port="$(prompt_default "Claude 兼容端口" "$claude_port")"
  if [[ -z "$systemd_mode" ]]; then
    systemd_answer="$(prompt_default "安装并自动启动 systemd 服务？(yes/no)" "no")"
    systemd_mode="$systemd_answer"
  fi
fi
systemd_mode="${systemd_mode:-no}"

if [[ ! "$install_dir" =~ ^/[A-Za-z0-9._/-]+$ || "$install_dir" == "/" ]]; then
  echo "安装目录必须是仅含字母、数字、点、下划线、短横线的绝对路径，且不能为根目录" >&2
  exit 2
fi
install_dir="${install_dir%/}"
case "$install_dir" in
  /bin|/boot|/dev|/etc|/home|/lib|/lib64|/opt|/proc|/root|/run|/sbin|/srv|/sys|/tmp|/usr|/var)
    echo "安装目录范围过宽: $install_dir" >&2
    exit 2
    ;;
esac

validate_port() {
  local name="$1"
  local value="$2"
  if [[ ! "$value" =~ ^[0-9]+$ ]] || ((10#$value < 1 || 10#$value > 65535)); then
    echo "$name 必须是 1-65535 的端口号" >&2
    exit 2
  fi
}
validate_port "管理端口" "$admin_port"
validate_port "OpenAI 端口" "$openai_port"
validate_port "Claude 端口" "$claude_port"
if (( 10#$admin_port == 10#$openai_port || 10#$admin_port == 10#$claude_port )); then
  echo "管理端口必须独立于推理端口" >&2
  exit 2
fi
if [[ "$systemd_mode" != "yes" && "$systemd_mode" != "no" ]]; then
  echo "--systemd 只能为 yes 或 no" >&2
  exit 2
fi

if [[ "$with_searxng" == true && "$systemd_mode" != yes ]]; then
  echo "--with-searxng 需要 --systemd yes" >&2
  exit 2
fi

if [[ -z "$binary_source" ]]; then
  binary_source="$repo_root/bin/tokenmanager"
fi
if [[ "$skip_build" == false ]]; then
  if [[ ! -d "$repo_root/web/node_modules" ]]; then
    echo "前端依赖尚未安装；请以普通用户运行 make deps && make build，再使用 --skip-build 安装可信二进制。" >&2
    exit 1
  fi
  if ! command -v make >/dev/null 2>&1; then
    echo "缺少必需命令: make" >&2
    exit 1
  fi
  make -C "$repo_root" build
fi
if [[ ! -f "$binary_source" || ! -x "$binary_source" ]]; then
  echo "可信 TokenManager 二进制不存在或不可执行: $binary_source" >&2
  exit 1
fi

if [[ "$systemd_mode" == "yes" ]]; then
  if [[ "$EUID" -ne 0 ]]; then
    echo "安装 systemd 服务必须以 root 运行" >&2
    exit 1
  fi
  for command_name in systemctl useradd id getent; do
    if ! command -v "$command_name" >/dev/null 2>&1; then
      echo "缺少 systemd 安装所需命令: $command_name" >&2
      exit 1
    fi
  done
fi

bin_dir="$install_dir/bin"
config_dir="$install_dir/config"
data_dir="$install_dir/data"
config_path="$config_dir/tokenmanager.yaml"
timestamp="$(date -u +%Y%m%dT%H%M%SZ)"
backup_suffix="$timestamp-$$"

if [[ "$systemd_mode" == "yes" && -f "$data_dir/tokenmanager.pid" ]]; then
  manual_pid="$(<"$data_dir/tokenmanager.pid")"
  if [[ "$manual_pid" =~ ^[1-9][0-9]*$ ]] && kill -0 "$manual_pid" 2>/dev/null; then
    echo "检测到手工启动的实例 (PID $manual_pid)；请先停止后再启用 systemd" >&2
    exit 1
  fi
fi

if [[ "$with_searxng" == true ]]; then
  "$repo_root/scripts/install-searxng.sh" "$install_dir"
fi
install -d -m 0755 -- "$install_dir" "$bin_dir"
install -d -m 0700 -- "$config_dir" "$data_dir"

destination_binary="$bin_dir/tokenmanager"
if [[ -f "$destination_binary" ]]; then
  cp -p -- "$destination_binary" "$destination_binary.backup-$backup_suffix"
fi
binary_tmp="$destination_binary.install-$$"
install -m 0755 -- "$binary_source" "$binary_tmp"
mv -f -- "$binary_tmp" "$destination_binary"

install -m 0755 -- "$repo_root/scripts/tokenmanager-start.sh" "$bin_dir/tokenmanager-start"
install -m 0755 -- "$repo_root/scripts/tokenmanager-stop.sh" "$bin_dir/tokenmanager-stop"
install -m 0755 -- "$repo_root/scripts/tokenmanager-status.sh" "$bin_dir/tokenmanager-status"

write_config=false
config_preserved=false
if [[ ! -e "$config_path" ]]; then
  write_config=true
elif [[ "$force_config" == true ]]; then
  cp -p -- "$config_path" "$config_path.backup-$backup_suffix"
  write_config=true
else
  config_preserved=true
  echo "保留已有配置: $config_path"
fi

if [[ "$write_config" == true ]]; then
  config_tmp="$config_path.install-$$"
  cat >"$config_tmp" <<EOF
database:
  path: $data_dir/tokenmanager.db
listeners:
  admin:
    enabled: true
    address: 127.0.0.1:$admin_port
  openai:
    enabled: true
    address: 127.0.0.1:$openai_port
  anthropic:
    enabled: true
    address: 127.0.0.1:$claude_port
security:
  setup_token_path: $data_dir/setup-token
  master_key_path: $data_dir/master-key
  session_cookie_secure: false
logging:
  level: info
EOF
  chmod 0600 -- "$config_tmp"
  mv -f -- "$config_tmp" "$config_path"
fi

if [[ "$systemd_mode" == "yes" ]]; then
  if ! id -u tokenmanager >/dev/null 2>&1; then
    nologin_shell="$(command -v nologin || true)"
    nologin_shell="${nologin_shell:-/bin/false}"
    useradd --system --home-dir "$install_dir" --shell "$nologin_shell" --no-create-home tokenmanager
  else
    existing_shell="$(getent passwd tokenmanager | cut -d: -f7)"
    case "$existing_shell" in
      */nologin|*/false) ;;
      *)
        echo "现有 tokenmanager 用户允许交互登录，拒绝将其用作服务账户" >&2
        exit 1
        ;;
    esac
  fi
  tokenmanager_group="$(id -gn tokenmanager)"
  chown root:"$tokenmanager_group" -- "$config_dir" "$config_path"
  chmod 0750 -- "$config_dir"
  chmod 0640 -- "$config_path"
  chown -R tokenmanager:"$tokenmanager_group" -- "$data_dir"
  chmod 0700 -- "$data_dir"

  unit_path="/etc/systemd/system/tokenmanager.service"
  if [[ -f "$unit_path" ]]; then
    cp -p -- "$unit_path" "$unit_path.backup-$backup_suffix"
  fi
  unit_tmp="$unit_path.install-$$"
  cat >"$unit_tmp" <<EOF
[Unit]
Description=TokenManager local model gateway
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=tokenmanager
Group=$tokenmanager_group
WorkingDirectory=$install_dir
ExecStart=$destination_binary --config $config_path
Restart=on-failure
RestartSec=3s
TimeoutStopSec=30s
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
PrivateDevices=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
CapabilityBoundingSet=
ReadWritePaths=$data_dir

[Install]
WantedBy=multi-user.target
EOF
  chmod 0644 -- "$unit_tmp"
  mv -f -- "$unit_tmp" "$unit_path"
  systemctl daemon-reload
  systemctl enable tokenmanager.service
  systemctl restart tokenmanager.service
  echo "TokenManager 已安装并由 systemd 启动"
  echo "状态: systemctl status tokenmanager"
else
  echo "TokenManager 已安装（手工启动模式）"
  echo "启动: $bin_dir/tokenmanager-start"
fi

if [[ "$config_preserved" == true ]]; then
  echo "监听地址沿用已有配置，请查看: $config_path"
else
  echo "管理面板: http://127.0.0.1:$admin_port"
  echo "OpenAI API（网关本机）: http://127.0.0.1:$openai_port/v1"
  echo "Claude API（网关本机）: http://127.0.0.1:$claude_port/v1/messages"
  echo "远程接入建议使用同机 HTTPS 反向代理；原生推理端口不加密传输。"
fi
echo "首次启动后，setup token 仅写入 $data_dir/setup-token"
