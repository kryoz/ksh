#!/bin/sh
# End-to-end check of the dist installer and its first-run configurator:
# unpack-like package install, interactive model setup, web GUI launch, and
# preservation of an existing config on a second run. POSIX sh.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

fail() { printf 'installer_test: %s\n' "$*" >&2; exit 1; }
have() { grep -qF -- "$2" "$1" || fail "$3: missing $2"; }
same() { cmp -s "$1" "$2" || fail "$3: $1 changed"; }

case $(uname -s) in
Linux) os=linux ;;
Darwin) os=darwin ;;
*) fail "unsupported OS $(uname -s)" ;;
esac
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) fail "unsupported CPU $(uname -m)" ;;
esac
tag=$os-$arch

PKG=$TMP/pkg/ksh-test
mkdir -p "$PKG/bin/$tag" "$PKG/config" "$PKG/skills/auto-codereview"
GOTOOLCHAIN=auto go build -C "$ROOT" -trimpath -o "$PKG/bin/$tag/ksh" ./cmd/ksh
cp "$ROOT/install.sh" "$PKG/install.sh"
for name in models.json config.json .env.example; do
	cp "$ROOT/packaging/config/$name" "$PKG/config/$name"
done
cp "$ROOT/packaging/skills/auto-codereview/SKILL.md" "$PKG/skills/auto-codereview/SKILL.md"
if command -v sha256sum >/dev/null 2>&1; then
	(cd "$PKG" && sha256sum "bin/$tag/ksh" > sha256sums.txt)
else
	(cd "$PKG" && shasum -a 256 "bin/$tag/ksh" > sha256sums.txt)
fi

HOME=$TMP/home
PREFIX=$TMP/bin
CONFIG=$HOME/.ksh

# One answer per prompt: model name, engine, base URL, API key, vision, context.
printf '%s\n' 'my-model' 'openai-compatible' 'https://api.openai.com' 'test-installer-key' 'n' '128000' |
	HOME=$HOME sh "$PKG/install.sh" --prefix "$PREFIX" --config-dir "$CONFIG" --no-deps --ask \
		>"$TMP/install.out" 2>"$TMP/install.err" ||
	fail "first install failed"

have "$TMP/install.err" "checksum verified" "install output"
have "$TMP/install.out" "ksh serve" "install output"
have "$CONFIG/models.json" '"default": "my-model"' "catalog"
have "$CONFIG/models.json" '"baseURL": "https://api.openai.com/v1"' "catalog"
have "$CONFIG/models.json" '"id": "gpt-5.1-codex"' "catalog"
have "$CONFIG/.env" 'KSH_API_KEY=test-installer-key' "env"
[ -f "$CONFIG/config.json" ] || fail "starter config.json is missing"
case $(uname -s) in
Darwin) mode=$(stat -f %Lp "$CONFIG/.env") ;;
*) mode=$(stat -c %a "$CONFIG/.env") ;;
esac
[ "$mode" = 600 ] || fail ".env mode is $mode, want 600"
have "$CONFIG/skills/auto-codereview/SKILL.md" 'name: auto-codereview' "global skill"
have "$TMP/install.out" "wrote $CONFIG/skills/auto-codereview" "install output"

"$PREFIX/ksh" models > "$TMP/models.list" || fail "ksh models rejected the catalog"
have "$TMP/models.list" 'my-model' "model list"
have "$TMP/models.list" 'gpt-5.1-codex' "model list"

# A fresh web GUI must come up on the configured model and answer protocol commands.
(cd "$TMP" && exec "$PREFIX/ksh" serve --http 127.0.0.1:0 --token testtoken) \
	>"$TMP/serve.out" 2>"$TMP/serve.err" &
pid=$!
base=""
i=0
while [ $i -lt 50 ]; do
	base=$(sed -n 's#^ksh web: \(http://127.0.0.1:[0-9]*\)/?token=testtoken$#\1#p' "$TMP/serve.err")
	[ -n "$base" ] && break
	sleep 0.1
	i=$((i + 1))
done
[ -n "$base" ] || { cat "$TMP/serve.err" >&2; fail "web GUI did not print its address"; }

code=$(curl -fsS --connect-timeout 2 --max-time 5 -o "$TMP/page.html" -w '%{http_code}' "$base/?token=testtoken")
[ "$code" = 200 ] || fail "web GUI returned $code"
have "$TMP/page.html" '<title>ksh</title>' "web page"
curl -fsS --connect-timeout 2 --max-time 5 -X POST "$base/command?token=testtoken" \
	-H 'Content-Type: application/json' -d '{"id":"1","type":"get_state"}' > "$TMP/state.json"
have "$TMP/state.json" '"success":true' "get_state"
have "$TMP/state.json" '"model":"my-model"' "get_state"
curl -fsS --connect-timeout 2 --max-time 5 -X POST "$base/command?token=testtoken" \
	-H 'Content-Type: application/json' -d '{"id":"2","type":"skills"}' > "$TMP/skills.json"
have "$TMP/skills.json" '"name":"auto-codereview"' "skills command"
have "$TMP/skills.json" '"scope":"global"' "skills command"
# serve exits on SIGTERM, so a non-zero wait status is expected here.
kill "$pid"
wait "$pid" || true

# A second install must keep the user's catalog, key and edited skills.
cp "$CONFIG/models.json" "$TMP/models.before"
cp "$CONFIG/.env" "$TMP/env.before"
printf '%s\n' 'user edit' >> "$CONFIG/skills/auto-codereview/SKILL.md"
cp "$CONFIG/skills/auto-codereview/SKILL.md" "$TMP/skill.before"
printf '%s\n' 'other' 'openai' 'http://example.test/v1' 'other-key' 'y' '64000' |
	HOME=$HOME sh "$PKG/install.sh" --prefix "$PREFIX" --config-dir "$CONFIG" --no-deps --ask \
		>"$TMP/reinstall.out" 2>"$TMP/reinstall.err" ||
	fail "second install failed"
same "$TMP/models.before" "$CONFIG/models.json" "reinstall"
same "$TMP/env.before" "$CONFIG/.env" "reinstall"
have "$TMP/reinstall.err" 'kept '"$CONFIG"'/models.json' "reinstall output"
same "$TMP/skill.before" "$CONFIG/skills/auto-codereview/SKILL.md" "reinstall"
have "$TMP/reinstall.out" "kept $CONFIG/skills/auto-codereview" "reinstall output"

printf 'installer_test: ok\n'
