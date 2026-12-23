#!/usr/bin/env bash
# Install only the search dependency. Gateway upgrades may preserve custom units.
set -Eeuo pipefail
umask 077
root=$(cd "$(dirname "$0")/.." && pwd -P)
dest=${1:-/opt/tokenmanager}
bundle="$root/bin/searxng"
unit=tokenmanager-searxng.service
units=/etc/systemd/system
drop="$units/tokenmanager.service.d"
if [[ $EUID != 0 || ! $dest =~ ^/[A-Za-z0-9._/-]+$ || $(realpath -m "$dest") != "$dest" || $dest == / ]]; then
  echo "搜索服务需要 root 和规范化安装目录" >&2
  exit 1
fi
if [[ ! -x "$bundle/python/bin/python3" || ! -f "$bundle/searx/webapp.py" || ! -d "$bundle/site/granian" || ! -s "$bundle/REVISION" ]]; then
  echo "请先在构建机运行 make searxng 并提供完整的 bin/searxng" >&2
  exit 1
fi
command -v curl >/dev/null
command -v systemctl >/dev/null
if ! systemctl is-active --quiet "$unit" && (echo > /dev/tcp/127.0.0.1/18888) 2>/dev/null; then
  echo "SearXNG 回环端口 18888 已被占用" >&2
  exit 1
fi
install -d -m 0755 "$dest" "$drop"
settings="$dest/searxng-settings.yml"
stage=$(mktemp -d "$dest/.searxng.XXXXXXXX")
cp -a --no-preserve=ownership "$bundle" "$stage/new"
chmod -R a+rX,go-w "$stage/new"
if [[ ! -e $settings ]]; then
  secret=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
  [[ ${#secret} == 64 ]]
  cat > "$stage/settings.yml" <<EOF
use_default_settings:
  engines:
    keep_only: [360search, yandex]
engines:
  - name: 360search
    disabled: false
    timeout: 5.0
  - name: yandex
    disabled: false
    timeout: 5.0
general:
  enable_metrics: false
server:
  secret_key: "$secret"
  port: 18888
  method: POST
  limiter: false
  image_proxy: false
search:
  formats: [html, json]
outgoing:
  request_timeout: 5.0
  max_request_timeout: 6.0
EOF
  mv "$stage/settings.yml" "$settings"
fi
cat > "$stage/unit" <<EOF
[Unit]
Description=TokenManager SearXNG
After=network-online.target
Wants=network-online.target

[Service]
Type=exec
DynamicUser=yes
WorkingDirectory=$dest/searxng
LoadCredential=settings.yml:$settings
Environment=PYTHONPATH=$dest/searxng/site:$dest/searxng
Environment=HOME=/var/cache/tokenmanager-searxng
CacheDirectory=tokenmanager-searxng
ExecStart=/usr/bin/env SEARXNG_SETTINGS_PATH=\${CREDENTIALS_DIRECTORY}/settings.yml $dest/searxng/python/bin/python3 -Bs -m granian --interface wsgi --host 127.0.0.1 --port 18888 --blocking-threads 4 searx.webapp:app
Restart=on-failure
RestartSec=5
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
MemoryMax=512M
TasksMax=96
StandardOutput=null
StandardError=null

[Install]
WantedBy=multi-user.target
EOF
cat > "$stage/drop" <<EOF
[Unit]
Wants=$unit
After=$unit

[Service]
Environment=TOKENMANAGER_ANTHROPIC_WEB_SEARCH_PORT=18888
EOF
if [[ -f "$units/$unit" ]]; then cp -p "$units/$unit" "$stage/old-unit"; fi
if [[ -f "$drop/60-searxng.conf" ]]; then cp -p "$drop/60-searxng.conf" "$stage/old-drop"; fi
echo "搜索服务备份目录 $stage"
if [[ -e "$dest/searxng" ]]; then mv -T "$dest/searxng" "$stage/previous"; fi
recover() {
  trap - ERR
  systemctl stop "$unit" || true
  if [[ -e "$dest/searxng" ]]; then mv -T "$dest/searxng" "$stage/failed"; fi
  if [[ -d "$stage/previous" ]]; then mv -T "$stage/previous" "$dest/searxng"; fi
  if [[ -f "$stage/old-unit" ]]; then
    cp -p "$stage/old-unit" "$units/$unit"
  elif [[ -f "$units/$unit" ]]; then
    systemctl disable "$unit" || true
    mv "$units/$unit" "$stage/failed-unit"
  fi
  if [[ -f "$stage/old-drop" ]]; then
    cp -p "$stage/old-drop" "$drop/60-searxng.conf"
  elif [[ -f "$drop/60-searxng.conf" ]]; then
    mv "$drop/60-searxng.conf" "$stage/failed-drop"
  fi
  systemctl daemon-reload
  if [[ -f "$stage/old-unit" ]]; then systemctl start "$unit"; fi
  echo "SearXNG 安装失败，已恢复原目录和服务配置" >&2
  exit 1
}
trap recover ERR
mv -T "$stage/new" "$dest/searxng"
install -m 0644 "$stage/unit" "$units/$unit"
systemctl daemon-reload
systemctl restart "$unit"
ready() {
  systemctl is-active --quiet "$unit" &&
    [[ $(curl --noproxy '*' -fs --max-time 2 http://127.0.0.1:18888/healthz) == OK ]]
}
for _ in {1..40}; do if ready; then break; fi; sleep .5; done
ready
systemctl enable "$unit"
install -m 0644 "$stage/drop" "$drop/60-searxng.conf"
systemctl daemon-reload
trap - ERR
echo "SearXNG 已就绪，网关下次启动时加载搜索配置"
