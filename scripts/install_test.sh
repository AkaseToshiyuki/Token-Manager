#!/usr/bin/env bash

set -Eeuo pipefail

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
test_root="$(mktemp -d)"

cleanup() {
  if [[ -n "${test_root:-}" && -d "$test_root" && "$test_root" == /tmp/* ]]; then
    rm -rf -- "$test_root"
  fi
}
trap cleanup EXIT

fail() {
  echo "install_test: $*" >&2
  exit 1
}

for script_path in \
  "$repo_root/scripts/install-searxng.sh" \
  "$repo_root/scripts/prepare-searxng.sh" \
  "$repo_root/scripts/install.sh" \
  "$repo_root/scripts/tokenmanager-start.sh" \
  "$repo_root/scripts/tokenmanager-stop.sh" \
  "$repo_root/scripts/tokenmanager-status.sh"; do
  bash -n "$script_path"
done

fake_binary="$test_root/tokenmanager-fixture"
cp -- /bin/true "$fake_binary"
chmod 0755 -- "$fake_binary"

install_dir="$test_root/installed"
installer=(
  bash "$repo_root/scripts/install.sh"
  --non-interactive
  --systemd no
  --binary "$fake_binary"
  --install-dir "$install_dir"
)

"${installer[@]}" --admin-port 19090 --openai-port 19091 --claude-port 19092 >/dev/null

[[ -x "$install_dir/bin/tokenmanager" ]] || fail "未安装可执行文件"
[[ -x "$install_dir/bin/tokenmanager-start" ]] || fail "未安装启动脚本"
[[ -f "$install_dir/config/tokenmanager.yaml" ]] || fail "未生成配置"
[[ "$(stat -c '%a' "$install_dir/config/tokenmanager.yaml")" == "600" ]] || fail "配置权限不是 0600"
[[ "$(stat -c '%a' "$install_dir/data")" == "700" ]] || fail "数据目录权限不是 0700"
grep -qF 'address: 127.0.0.1:19090' "$install_dir/config/tokenmanager.yaml" || fail "管理端口错误"
grep -qF 'address: 127.0.0.1:19091' "$install_dir/config/tokenmanager.yaml" || fail "OpenAI 未默认绑定回环"
grep -qF 'address: 127.0.0.1:19092' "$install_dir/config/tokenmanager.yaml" || fail "Claude 未默认绑定回环"

# Simulate an existing deployment which explicitly opted into remote inference.
sed -i 's/127\.0\.0\.1:19091/0.0.0.0:19091/;s/127\.0\.0\.1:19092/192.168.1.20:19092/' "$install_dir/config/tokenmanager.yaml"
original_config_hash="$(sha256sum "$install_dir/config/tokenmanager.yaml" | cut -d ' ' -f 1)"
"${installer[@]}" --admin-port 20090 --openai-port 20091 --claude-port 20092 >/dev/null
preserved_config_hash="$(sha256sum "$install_dir/config/tokenmanager.yaml" | cut -d ' ' -f 1)"
[[ "$preserved_config_hash" == "$original_config_hash" ]] || fail "重复安装覆盖了已有配置"
grep -qF 'address: 0.0.0.0:19091' "$install_dir/config/tokenmanager.yaml" || fail "已有通配监听被迁移"
grep -qF 'address: 192.168.1.20:19092' "$install_dir/config/tokenmanager.yaml" || fail "已有网卡监听被迁移"

"${installer[@]}" --force-config --admin-port 21090 --openai-port 21091 --claude-port 21092 >/dev/null
grep -qF 'address: 127.0.0.1:21090' "$install_dir/config/tokenmanager.yaml" || fail "强制配置未生效"
compgen -G "$install_dir/config/tokenmanager.yaml.backup-*" >/dev/null || fail "强制配置未生成备份"
compgen -G "$install_dir/bin/tokenmanager.backup-*" >/dev/null || fail "二进制替换未生成备份"

if "${installer[@]}" --install-dir / --admin-port 22090 --openai-port 22091 --claude-port 22092 >/dev/null 2>&1; then
  fail "安装器接受了根目录"
fi
if "${installer[@]}" --admin-port 23090 --openai-port 23090 --claude-port 23092 >/dev/null 2>&1; then
  fail "安装器接受了冲突端口"
fi
if "${installer[@]}" --admin-port 0 --openai-port 24091 --claude-port 24092 >/dev/null 2>&1; then
  fail "安装器接受了无效端口"
fi

if "${installer[@]}" --with-searxng >/dev/null 2>&1; then
  fail "手动安装误启用系统级搜索依赖"
fi
pid_file="$install_dir/data/tokenmanager.pid"
printf '%s\n' "$$" >"$pid_file"
status=0
"$install_dir/bin/tokenmanager-start" >"$test_root/start.log" 2>&1 || status=$?
[[ "$status" == 4 && "$(<"$pid_file")" == "$$" ]] || fail "启动脚本未拒绝被复用的 PID"
grep -qF '属于其他进程' "$test_root/start.log" || fail "启动脚本未说明 PID 冲突"
echo "install_test: ok"
