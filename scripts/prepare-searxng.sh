#!/usr/bin/env bash
# Build an offline dependency tree as an unprivileged user.
set -euo pipefail
umask 022
root=$(cd "$(dirname "$0")/.." && pwd -P)
[[ $(uname -sm) == 'Linux x86_64' ]] || { echo '需要 Linux x86_64' >&2; exit 1; }
mkdir -p "$root/bin"
stage=$(mktemp -d "$root/bin/.searxng.XXXXXXXX")
rev=7338ddb4683a620c534c4803b7c29dc091949131
cd "$stage"
fetch() {
  curl -fsSL --proto '=https' --retry 3 --max-time 240 "$1" -o "$2"
  echo "$3  $2" | sha256sum -c -
}
fetch "https://codeload.github.com/searxng/searxng/tar.gz/$rev" source.tgz \
  17eb9a5d4230cebc1c88f2c7e92885fe973d0b84e4b377efb0ceccd053afeccb
fetch 'https://releases.astral.sh/github/python-build-standalone/releases/download/20260610/cpython-3.12.13%2B20260610-x86_64-unknown-linux-gnu-install_only_stripped.tar.gz' python.tgz \
  6682afef6b510037a0ad84e61150e5121af2e2785c9ca27b047e029270a840fe
mkdir bundle
tar xzf source.tgz -C bundle --strip-components=1 "searxng-$rev/searx" "searxng-$rev/LICENSE"
tar xzf python.tgz -C bundle
cd bundle
# The upstream release build also freezes this metadata for git-free installs.
cat >searx/version_frozen.py <<'PY'
VERSION_STRING = "2026.12.20+7338ddb46"
VERSION_TAG = "2026.12.20"
DOCKER_TAG = "2026.12.20-7338ddb46"
GIT_URL = "https://github.com/searxng/searxng"
GIT_BRANCH = "master"
PY
uv pip install --python "$PWD/python/bin/python3" --target "$PWD/site" --require-hashes \
  --python-platform x86_64-manylinux_2_28 --only-binary :all: -r "$root/scripts/searxng-requirements.lock"
PYTHONPATH="$PWD/site" python/bin/python3 -Bs -c 'import granian, flask, curl_cffi, lxml.etree, yaml'
echo "$rev" >REVISION
chmod -R a+rX,go-w .
if [[ -e "$root/bin/searxng" ]]; then
  mv -T "$root/bin/searxng" "$stage/previous"
fi
mv -T "$stage/bundle" "$root/bin/searxng"
echo "SearXNG $rev 已打包到 bin/searxng"
