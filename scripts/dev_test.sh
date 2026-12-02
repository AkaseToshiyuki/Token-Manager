#!/usr/bin/env bash
set -Eeuo pipefail

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
test_root="$(mktemp -d /tmp/tokenmanager-dev-test-XXXXXX)"
trap 'rm -rf -- "$test_root"' EXIT
fail() { echo "dev_test: $*" >&2; exit 1; }
bash -n "$repo_root/scripts/dev.sh"
mkdir -p "$test_root/repo/scripts" "$test_root/repo/web/node_modules" "$test_root/tools"
cp "$repo_root/scripts/dev.sh" "$test_root/repo/scripts/dev.sh"
export TOKENMANAGER_DEV_TEST_ROOT="$test_root"
cat >"$test_root/tools/go" <<'STUB'
#!/usr/bin/env bash
set -eu
if [[ "$1" == run ]]; then
  printf '%s\n' "$*" >"$TOKENMANAGER_DEV_TEST_ROOT/config-command"
  printf 'http://%s\n' "${TOKENMANAGER_ADMIN_ADDRESS:-127.0.0.1:19123}"
  exit
fi
if [[ "$1" != mod || "$2" != download ]]; then
  [[ -f "$TOKENMANAGER_DEV_TEST_ROOT/deps-ready" ]] || exit 31
fi
if [[ "$1" == build ]]; then
  [[ -f "$TOKENMANAGER_DEV_TEST_ROOT/race-ready" ]] || exit 32
fi
if [[ "$1" == test && "$2" == -race ]]; then
  touch "$TOKENMANAGER_DEV_TEST_ROOT/race-ready"
fi
STUB
cat >"$test_root/tools/npm" <<'STUB'
#!/usr/bin/env bash
set -eu
if [[ "$*" == *'run dev'* ]]; then
  printf '%s\n' "$TOKENMANAGER_DEV_ADMIN_URL" >"$TOKENMANAGER_DEV_TEST_ROOT/proxy-url"
  exit
fi
if [[ "$*" == *' ci' ]]; then
  sleep 0.2
  touch "$TOKENMANAGER_DEV_TEST_ROOT/deps-ready"
else
  [[ -f "$TOKENMANAGER_DEV_TEST_ROOT/deps-ready" ]] || exit 33
fi
if [[ "$*" == *'run build'* ]]; then
  mkdir -p web/dist
  touch web/dist/index.html
fi
STUB
chmod 0755 "$test_root/tools/go" "$test_root/tools/npm"
touch "$test_root/synthetic.yaml"
PATH="$test_root/tools:$PATH" TOKENMANAGER_ADMIN_ADDRESS=127.0.0.1:19123 \
  bash "$test_root/repo/scripts/dev.sh" --frontend-only --config "$test_root/synthetic.yaml"
[[ "$(<"$test_root/proxy-url")" == http://127.0.0.1:19123 ]] || fail "非默认端口未传给前端"
grep -qF "config admin-proxy-url --config $test_root/synthetic.yaml" "$test_root/config-command" || fail "未使用所选配置"
PATH="$test_root/tools:$PATH" TOKENMANAGER_DEV_ADMIN_URL=http://127.0.0.1:19124 \
  bash "$test_root/repo/scripts/dev.sh" --frontend-only
[[ "$(<"$test_root/proxy-url")" == http://127.0.0.1:19124 ]] || fail "显式 URL 未保留"

# Run the actual Make graph in a disposable fixture; npm ci is intentionally
# slow so an ordering regression is observable without touching real deps.
cp "$repo_root/Makefile" "$test_root/repo/Makefile"
cp /bin/true "$test_root/repo/scripts/install_test.sh"
cp /bin/true "$test_root/repo/scripts/dev_test.sh"
mkdir -p "$test_root/repo/internal/webui"
(
  cd "$test_root/repo"
  PATH="$test_root/tools:$PATH" make --no-print-directory -j8 ci >"$test_root/ci.log" 2>&1
) || { tail -20 "$test_root/ci.log" >&2; fail "并行 CI 越过依赖/门禁顺序"; }
[[ -f "$test_root/race-ready" ]] || fail "未执行 race 阶段"

# A first-time installer must fail before invoking build when deps are absent.
mkdir -p "$test_root/empty/scripts"
cp "$repo_root/scripts/install.sh" "$test_root/empty/scripts/install.sh"
if bash "$test_root/empty/scripts/install.sh" --non-interactive --systemd no \
  --install-dir "$test_root/not-installed" >"$test_root/install.log" 2>&1; then
  fail "缺少依赖时仍安装"
fi
grep -qF 'make deps && make build' "$test_root/install.log" || fail "缺少首次构建指引"
[[ ! -e "$test_root/not-installed" ]] || fail "依赖检查前写入安装目录"
echo "dev_test: ok"
