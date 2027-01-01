#!/bin/sh
# Install ksh: build it from this source tree, or unpack a dist tarball, put the
# binary on PATH and probe the machine it landed on. POSIX sh, no bashisms.
set -eu

PREFIX="${KSH_PREFIX:-$HOME/.local/bin}"
PACKAGE=""
URL=""
USE_SUDO=0
DEPS=1
ASK=auto
CONFIG_DIR="${KSH_CONFIG_DIR:-$HOME/.ksh}"
WRITE_CONFIG=1
WROTE_MODELS=0
PLATFORM="${KSH_PLATFORM:-}"
CONFIG_SRC=""
SKILLS_SRC=""

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
PROG=${0##*/}

usage() {
	cat <<'USAGE'
usage: install.sh [options]

  --prefix DIR     install directory for the ksh binary (default ~/.local/bin,
                   env KSH_PREFIX does the same)
  --package FILE   install from a dist tarball instead of building from source
  --url URL        fetch that tarball first (needs curl)
  --config-dir DIR write the starter config here (default ~/.ksh, env
                   KSH_CONFIG_DIR does the same)
  --no-config      do not write the starter config at all
  --sudo           raise privileges with sudo when the prefix is not writable
  --no-deps        do not install the external programs ksh calls
  --ask            ask for the model connection even with no terminal
  --no-ask         never ask: keep the connection defaults of the package
  -h, --help       this text

Run install.sh from the unpacked archive and it installs that archive: no flags.
A package carries one binary per platform under bin/<os>-<arch>: the script picks
the pair of this machine (uname -s and -m) and installs that one. KSH_PLATFORM
overrides the choice, e.g. KSH_PLATFORM=darwin-arm64.

The script needs no root: it installs one binary and never touches system
directories. The config it writes into ~/.ksh is written once: a file that already
exists is kept, never overwritten. On a fresh install with a terminal it asks for
the model name, endpoint, API key, engine, vision and context window and stores
the key in ~/.ksh/.env, mode 600.
The external programs ksh shells out to are installed at the end by 'ksh doctor
--fix', which runs only the commands needing no administrator shell and prints the
rest; --no-deps skips that step.

The project memory is on by default, and its semantic search calls an embeddings
server (TEI by default). The script probes that endpoint and, when it stays
silent, prints the command that runs one on this machine and the config block
that points ksh at it; the memory searches by words alone until then.
The package also ships global skills (SKILL.md directories), installed under
skills/ in the config directory for all projects; an existing skill is kept,
never overwritten.

After installation run 'ksh serve' to open the web GUI: the command prints a
link with an access token. 'ksh serve --http 127.0.0.1:8787' keeps it on this
machine alone.
USAGE
}

say() { printf '%s\n' "$*"; }
die() { printf '%s: %s\n' "$PROG" "$*" >&2; exit 1; }
# note speaks on stderr: the functions that return a path speak on stdout.
note() { printf '%s\n' "$*" >&2; }

while [ $# -gt 0 ]; do
	case "$1" in
	--prefix) [ $# -ge 2 ] || die "--prefix needs a directory"
		PREFIX=$2
		shift 2 ;;
	--package) [ $# -ge 2 ] || die "--package needs a file"
		PACKAGE=$2
		shift 2 ;;
	--url) [ $# -ge 2 ] || die "--url needs an address"
		URL=$2
		shift 2 ;;
	--config-dir) [ $# -ge 2 ] || die "--config-dir needs a directory"
		CONFIG_DIR=$2
		shift 2 ;;
	--no-config) WRITE_CONFIG=0
		shift ;;
	--sudo) USE_SUDO=1
		shift ;;
	--no-deps) DEPS=0
		shift ;;
	--ask) ASK=on
		shift ;;
	--no-ask) ASK=off
		shift ;;
	-h | --help) usage
		exit 0 ;;
	*) usage >&2
		die "unknown option $1" ;;
	esac
done

if [ -n "$URL" ] && [ -z "$PACKAGE" ]; then
	PACKAGE=$URL
fi

TMP=""
PKG_ROOT=""
cleanup() {
	if [ -n "$TMP" ]; then
		rm -rf "$TMP"
	fi
}
trap cleanup EXIT

# platform names the os-arch pair this machine is, in the spelling the package
# directories use: bin/linux-amd64, bin/darwin-arm64.
platform() {
	if [ -n "$PLATFORM" ]; then
		printf '%s\n' "$PLATFORM"
		return 0
	fi

	case $(uname -s) in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "unsupported OS: $(uname -s): build ksh from source (docs/INSTALL.md)" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*) die "unsupported CPU: $(uname -m): build ksh from source (docs/INSTALL.md)" ;;
	esac
	printf '%s-%s\n' "$os" "$arch"
}

# checksum verifies the binary we are about to install against the package
# manifest, when the package ships one: sha256sums.txt carries the hash of ksh,
# and a binary that does not match it is not installed. The entry of the one file
# we install is compared by hand: a manifest with a malformed line must not read
# as a pass, which is what sha256sum -c does with it.
checksum() {
	root=$1
	name=$2
	manifest=$root/sha256sums.txt
	[ -f "$manifest" ] || return 0

	if command -v sha256sum >/dev/null 2>&1; then
		hasher=sha256sum
	elif command -v shasum >/dev/null 2>&1; then
		hasher="shasum -a 256"
	else
		die "no sha256 tool to verify the package"
	fi

	want=$(awk -v n="$name" '$2 == n { print $1; exit }' "$manifest")
	[ -n "$want" ] || die "the package manifest has no entry for $name"
	got=$($hasher "$root/$name" | awk '{print $1}')
	[ "$want" = "$got" ] || die "checksum mismatch for $name: the package is not the one it claims"
	note "checksum verified for $name"
}

# extract_package places a tarball and leaves its root directory in PKG_ROOT.
extract_package() {
	src=$1
	case $src in
	https://*)
		command -v curl >/dev/null 2>&1 || die "downloading needs curl"
		file=$TMP/$(basename "$src")
		note "fetching $src"
		curl -fSL --connect-timeout 10 --max-time 120 --proto '=https' --proto-redir '=https' -o "$file" "$src" ;;
	http://*)
		die "refusing to fetch over http: use an https address" ;;
	*)
		[ -f "$src" ] || die "no such package: $src"
		file=$src ;;
	esac

	mkdir -p "$TMP/pkg"
	tar xzf "$file" -C "$TMP/pkg" || die "not a .tar.gz package: $src"
	root=$(find "$TMP/pkg" -mindepth 1 -maxdepth 1 -type d | head -n 1)
	if [ -n "$root" ]; then
		PKG_ROOT=$root
	else
		PKG_ROOT=$TMP/pkg
	fi
}

# pick_binary echoes the binary of this machine: the package carries one per
# platform under bin/<os>-<arch>, and a single-platform package keeps its binary
# at the package root, which the fallback below still installs.
pick_binary() {
	tag=$(platform)
	note "platform $tag"
	if [ -f "$PKG_ROOT/bin/$tag/ksh" ]; then
		checksum "$PKG_ROOT" "bin/$tag/ksh"
		printf '%s\n' "$PKG_ROOT/bin/$tag/ksh"
		return 0
	fi

	[ -f "$PKG_ROOT/ksh" ] || die "the package has no ksh binary for $tag"
	checksum "$PKG_ROOT" ksh
	printf '%s\n' "$PKG_ROOT/ksh"
}

# build compiles this source tree into the temp directory.
build() {
	root=$SCRIPT_DIR
	[ -f "$root/go.mod" ] || die "no package here and no go.mod next to $PROG: run it from the unpacked archive, or pass --package FILE"
	command -v go >/dev/null 2>&1 || die "go is not in PATH: install Go 1.27 (docs/INSTALL.md)"

	note "building $root"
	# GOTOOLCHAIN=auto lets an older go fetch the pinned toolchain; local forbids it.
	cd "$root"
	GOTOOLCHAIN=auto CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$TMP/ksh" ./cmd/ksh
	printf '%s\n' "$TMP/ksh"
}

# copy_config copies the starter config the package ships under config/: the model
# catalog, the config sections, and the environment template landing on .env. A
# file that already exists is kept: the script never rewrites a config the user has
# edited. It reports whether the directory was there at all.
copy_config() {
	src=$1
	[ -d "$src" ] || return 1

	mkdir -p "$CONFIG_DIR" || die "cannot create $CONFIG_DIR"
	for name in models.json config.json; do
		[ -f "$src/$name" ] || continue
		if [ -f "$CONFIG_DIR/$name" ]; then
			say "kept $CONFIG_DIR/$name"
		else
			cp "$src/$name" "$CONFIG_DIR/$name"
			chmod 0644 "$CONFIG_DIR/$name"
			if [ "$name" = models.json ]; then
				WROTE_MODELS=1
			fi
			say "wrote $CONFIG_DIR/$name"
		fi
	done

	if [ -f "$src/.env.example" ]; then
		if [ -f "$CONFIG_DIR/.env" ]; then
			say "kept $CONFIG_DIR/.env"
		else
			cp "$src/.env.example" "$CONFIG_DIR/.env"
			chmod 0600 "$CONFIG_DIR/.env"
			say "wrote $CONFIG_DIR/.env"
		fi
	fi

	return 0
}

# copy_skills installs the global skills the package ships: one directory per
# skill under CONFIG_DIR/skills, leaving an existing skill of the same name alone.
copy_skills() {
	src=$1
	[ -d "$src" ] || return 0

	mkdir -p "$CONFIG_DIR/skills" || die "cannot create $CONFIG_DIR/skills"
	for dir in "$src"/*; do
		[ -d "$dir" ] || continue
		[ -f "$dir/SKILL.md" ] || continue
		name=${dir##*/}
		if [ -e "$CONFIG_DIR/skills/$name" ] || [ -L "$CONFIG_DIR/skills/$name" ]; then
			say "kept $CONFIG_DIR/skills/$name"
		else
			cp -R "$dir" "$CONFIG_DIR/skills/$name"
			say "wrote $CONFIG_DIR/skills/$name"
		fi
	done
}

# write_config lays the starter config down: the package's copy when it ships one,
# the minimal catalog below when ksh is built from this source tree.
write_config() {
	if [ "$WRITE_CONFIG" = 0 ]; then
		return 0
	fi

	copy_skills "$SKILLS_SRC"

	if [ -n "$CONFIG_SRC" ] && copy_config "$CONFIG_SRC"; then
		return 0
	fi

	mkdir -p "$CONFIG_DIR" || die "cannot create $CONFIG_DIR"

	if [ -f "$CONFIG_DIR/models.json" ]; then
		say "kept $CONFIG_DIR/models.json"
	else
		WROTE_MODELS=1
		cat > "$CONFIG_DIR/models.json" <<'JSON'
{
  "default": "local",
  "models": [
    {
      "id": "local",
      "provider": "llama.cpp",
      "baseURL": "http://127.0.0.1:8080/v1",
      "contextWindow": 32768,
      "maxOutput": 4096
    }
  ]
}
JSON
		chmod 0644 "$CONFIG_DIR/models.json"
		say "wrote $CONFIG_DIR/models.json"
	fi

	if [ -f "$CONFIG_DIR/.env" ]; then
		say "kept $CONFIG_DIR/.env"
	else
		cat > "$CONFIG_DIR/.env" <<'ENV'
# ksh environment: endpoint keys and mode switches, read when a project opens.
# Uncomment the key of the provider you picked in models.json and fill it in.
# KSH_STRATA_API_KEY=
# KSH_RTK_ENABLED=1
ENV
		chmod 0600 "$CONFIG_DIR/.env"
		say "wrote $CONFIG_DIR/.env"
	fi
}

# cfg_field reads one string field of the catalog, and cfg_num one number: the
# catalog this script writes and ships is flat, one field per line, so the first
# line naming the key carries the value.
cfg_field() {
	awk -v k="$2" 'index($0, "\"" k "\"") > 0 { split($0, a, "\""); print a[4]; exit }' "$1"
}

cfg_num() {
	awk -v k="$2" 'index($0, "\"" k "\"") > 0 { sub(/^[^:]*:[ \t]*/, ""); gsub(/[^0-9]/, ""); print; exit }' "$1"
}

cfg_bool() {
	awk -v k="$2" 'index($0, "\"" k "\"") > 0 { split($0, a, ":"); gsub(/[^a-z]/, "", a[2]); print a[2]; exit }' "$1"
}

# normalize_url turns the answer of the endpoint prompt into the baseURL the
# harness posts to: a bare host gets http://, trailing slashes go, and an
# OpenAI-style origin without a path gets /v1.
normalize_url() {
	u=$1
	case $u in
	http://* | https://*) ;;
	*) u="http://$u" ;;
	esac
	while :; do
		case $u in
		*/) u=${u%/} ;;
		*) break ;;
		esac
	done
	case $2 in
	openai | openai-compatible | openai-responses | qwen | llama.cpp | vllm | ollama)
		authority=${u#*://}
		if [ "${authority#*/}" = "$authority" ]; then
			u="$u/v1"
		fi ;;
	esac
	printf '%s\n' "$u"
}

# other_models prints the entries of the flat catalog after its first model, so
# an interactive setup can change the default without erasing the other models.
other_models() {
	end=$(awk '/^    \{$/ { if (!started) { started=1 } next }
		started && /^    \},?$/ { print NR; exit }' "$1")
	[ -n "$end" ] || die "cannot update $1: unexpected catalog layout"
	tail -n +$((end + 1)) "$1"
}

# self_package reports whether the directory this script sits in is a package: it
# carries the binary of this machine, or a flat one. A source tree has neither, and
# there the script builds ksh instead.
self_package() {
	tag=$(platform)
	[ -f "$SCRIPT_DIR/bin/$tag/ksh" ] || [ -f "$SCRIPT_DIR/ksh" ]
}

ask() {
	printf '%s [%s]: ' "$1" "$2" >&2
	read -r answer || answer=""
	if [ -z "$answer" ]; then
		printf '%s\n' "$2"
	else
		printf '%s\n' "$answer"
	fi
}

# ask_secret reads a key with the terminal echo off where the terminal allows it.
# The value is never printed.
ask_secret() {
	printf '%s: ' "$1" >&2
	if stty -echo >/dev/null 2>&1; then
		read -r secret || secret=""
		stty echo >/dev/null 2>&1
		printf '\n' >&2
	else
		read -r secret || secret=""
	fi
	printf '%s\n' "$secret"
}

# ask_digits, ask_yes_no, ask_engine, ask_model_name and ask_url re-ask an answer
# the catalog cannot carry or that would break the catalog. The default of the
# package is always valid, so an empty answer never loops.
ask_digits() {
	while :; do
		answer=$(ask "$1" "$2")
		case $answer in
		*[!0-9]*)
			printf '%s: %s needs a number\n' "$PROG" "$1" >&2 ;;
		*)
			printf '%s\n' "$answer"
			return 0 ;;
		esac
	done
}

ask_yes_no() {
	while :; do
		answer=$(ask "$1 (y/n)" "$2")
		case $answer in
		y | Y | yes | true) answer=true ;;
		n | N | no | false) answer=false ;;
		*)
			printf '%s: answer y or n\n' "$PROG" >&2
			continue ;;
		esac
		printf '%s\n' "$answer"
		return 0
	done
}

ask_engine() {
	while :; do
		answer=$(ask "$1 (openai, openai-compatible, openai-responses, qwen, llama.cpp, vllm, ollama, strata, gufo)" "$2")
		case $answer in
		openai | openai-compatible | openai-responses | qwen | llama.cpp | vllm | ollama | strata | gufo)
			printf '%s\n' "$answer"
			return 0 ;;
		*)
			printf '%s: unknown engine\n' "$PROG" >&2 ;;
		esac
	done
}

# ask_model_name rejects characters that would break the JSON catalog and ids
# already present among the models this setup keeps.
ask_model_name() {
	while :; do
		answer=$(ask "model name (sent to the endpoint)" "$1")
		case $answer in
		*'"'* | *'\\'*) note "$PROG: a model name cannot contain quotes or backslashes" ;;
		*)
			if [ -n "$answer" ] && printf '%s\n' "$OTHER_MODELS" | grep -Fq "\"id\": \"$answer\""; then
				note "$PROG: $answer is already in this catalog; pick another name"
				continue
			fi
			printf '%s\n' "$answer"
			return 0 ;;
		esac
	done
}

# ask_url asks for one full base URL: a separate port prompt produced broken
# addresses whenever the user pasted a URL that already carried a port or path.
ask_url() {
	while :; do
		answer=$(ask "$1 (scheme, port and /v1 when the endpoint needs it)" "$2")
		case $answer in
		*'"'* | *'\\'*) note "$PROG: an address cannot contain quotes or backslashes" ;;
		*)
			[ -n "$answer" ] || answer=$2
			printf '%s\n' "$(normalize_url "$answer" "$3")"
			return 0 ;;
		esac
	done
}

# set_env_key writes one key into the environment file, replacing an old value of
# the same name. The file holds secrets, so it stays readable by its owner alone.
set_env_key() {
	tmp=$TMP/env
	if ! grep -v "^$1=" "$3" > "$tmp" 2>/dev/null; then
		: > "$tmp"
	fi
	printf '%s=%s\n' "$1" "$2" >> "$tmp"
	cat "$tmp" > "$3"
	chmod 0600 "$3"
	say "wrote $1 into $3"
}

# ask_connection configures the default model of the catalog when this run wrote
# it. A catalog the user already had is kept untouched: asking for an endpoint
# there would silently discard every answer but the key.
ask_connection() {
	if [ "$WRITE_CONFIG" = 0 ] || [ "$ASK" = off ]; then
		return 0
	fi
	if [ "$ASK" = auto ] && ! [ -t 0 ]; then
		note "no terminal: keeping the connection defaults of the package"
		return 0
	fi

	catalog=$CONFIG_DIR/models.json
	[ -f "$catalog" ] || return 0
	if [ "$WROTE_MODELS" = 0 ]; then
		note "kept $catalog: edit it to change the model connection (docs/INSTALL.md, section 4)"
		return 0
	fi

	OTHER_MODELS=$(other_models "$catalog")
	id=$(cfg_field "$catalog" id)
	provider=$(cfg_field "$catalog" provider)
	url=$(cfg_field "$catalog" baseURL)
	keyenv=$(cfg_field "$catalog" apiKeyEnv)
	ctx=$(cfg_num "$catalog" contextWindow)
	max=$(cfg_num "$catalog" maxOutput)
	vision=$(cfg_bool "$catalog" vision)
	[ -n "$id" ] || id=ksh-model
	[ -n "$provider" ] || provider=openai-compatible
	[ -n "$url" ] || url=http://127.0.0.1:8080/v1
	[ -n "$keyenv" ] || keyenv=KSH_API_KEY
	[ -n "$ctx" ] || ctx=32768
	[ -n "$max" ] || max=4096
	[ -n "$vision" ] || vision=false

	say ""
	say "model connection: empty answer keeps the value in brackets"
	id=$(ask_model_name "$id")
	provider=$(ask_engine "engine" "$provider")
	url=$(ask_url "endpoint base URL" "$url" "$provider")
	key=$(ask_secret "API key (typed blind, empty keeps the current one)")
	vision=$(ask_yes_no "vision, the model takes images" "$vision")
	ctx=$(ask_digits "context window, tokens" "$ctx")

	if [ -n "$key" ]; then
		set_env_key "$keyenv" "$key" "$CONFIG_DIR/.env"
	fi
	write_catalog
}

# write_catalog replaces only the first model of the flat catalog, keeping the
# other entries verbatim so an interactive setup does not erase them.
write_catalog() {
	comma=""
	if printf '%s\n' "$OTHER_MODELS" | grep -q '^    {'; then
		comma=","
	fi
	tmp=$TMP/catalog
	{
		printf '{\n'
		printf '  "default": "%s",\n' "$id"
		printf '  "models": [\n'
		printf '    {\n'
		printf '      "id": "%s",\n' "$id"
		printf '      "provider": "%s",\n' "$provider"
		printf '      "baseURL": "%s",\n' "$url"
		printf '      "apiKeyEnv": "%s",\n' "$keyenv"
		printf '      "contextWindow": %s,\n' "$ctx"
		printf '      "maxOutput": %s,\n' "$max"
		printf '      "vision": %s\n' "$vision"
		printf '    }%s\n' "$comma"
		printf '%s\n' "$OTHER_MODELS"
	} > "$tmp"
	cat "$tmp" > "$catalog"
	chmod 0644 "$catalog"
	say "wrote $catalog"
}

# mem_field reads one string field of the memory section the way cfg_field reads
# the catalog, with one tightening: the key must open the line. A config the user
# compacted to one line answers cfg_field with the value of a neighbour, and a
# garbage endpoint is worse than the default of the binary this falls back to.
mem_field() {
	awk -v k="$2" '$0 ~ "^[ \t]*\"" k "\"" { split($0, a, "\""); print a[4]; exit }' "$1"
}

# tei_run prints the command that starts an embeddings server on this machine:
# the CPU image of the machine's CPU, and the container engine the machine has.
# The GPU images are named in a line of their own, because the flag that selects
# a GPU differs between docker and podman and the script cannot probe the driver.
tei_run() {
	case $(uname -m) in
	arm64 | aarch64) tag=cpu-arm64-1.10 ;;
	*) tag=cpu-1.10 ;;
	esac

	cli=""
	command -v docker >/dev/null 2>&1 && cli=docker
	[ -n "$cli" ] || { command -v podman >/dev/null 2>&1 && cli=podman; }
	if [ -z "$cli" ]; then
		say "  no container engine here: TEI is one binary too (docs/INSTALL.md, section 5)"
		return 0
	fi

	say "  $cli run -p 8001:80 -v \$HOME/.cache/tei:/data --pull always \\"
	say "    ghcr.io/huggingface/text-embeddings-inference:$tag --model-id BAAI/bge-m3"
	say "  with an NVIDIA GPU: the cuda-1.10 image, and the flag that passes the GPU in"
}

# memory_note speaks about the embeddings server the semantic half of the memory
# search calls. The memory is on by default and works on words alone without it,
# so a silent endpoint is a note here, not a failed install. The endpoint and the
# model are read from the config this run wrote; the values named as defaults are
# the defaults of the binary, and a server that answers is the whole setup.
memory_note() {
	if [ "$WRITE_CONFIG" = 0 ]; then
		return 0
	fi

	config=$CONFIG_DIR/config.json
	endpoint=""
	model=""
	if [ -f "$config" ]; then
		endpoint=$(mem_field "$config" endpoint)
		model=$(mem_field "$config" model)
	fi
	[ -n "$endpoint" ] || endpoint=http://127.0.0.1:8001
	[ -n "$model" ] || model=bge-m3

	if command -v curl >/dev/null 2>&1 &&
		curl -fsS --connect-timeout 2 -m 3 -o /dev/null -X POST -H 'Content-Type: application/json' \
			-d "{\"model\": \"$model\", \"input\": [\"ksh\"]}" \
			"$endpoint/v1/embeddings" 2>/dev/null; then
		say ""
		say "embeddings endpoint $endpoint answers: the memory search is hybrid"
		return 0
	fi

	say ""
	say "project memory: its semantic search calls an embeddings server, TEI by"
	say "default. ksh posts to $endpoint/v1/embeddings with model $model; while the"
	say "server is silent the memory searches by words alone, which is a working"
	say "fallback, not an error. To run a server on this machine:"
	tei_run
	say "to point ksh at another address, add to $config (docs/INSTALL.md, section 5):"
	say '  "memory": { "embeddings": {'
	say "    \"enabled\": true, \"endpoint\": \"$endpoint\", \"model\": \"BAAI/bge-m3\" } }"
	say "the model name must be the one the server serves; after the server is up,"
	say "rebuild the vectors: ksh mem reindex"
}

TMP=$(mktemp -d)

if [ -n "$PACKAGE" ]; then
	extract_package "$PACKAGE"
elif self_package; then
	# The script ships inside the package: its own directory is the package root,
	# so running install.sh from the unpacked archive needs no flags.
	PKG_ROOT=$SCRIPT_DIR
	note "installing the package this script came from"
fi

if [ -n "$PKG_ROOT" ]; then
	BIN=$(pick_binary)
	CONFIG_SRC="$PKG_ROOT/config"
	SKILLS_SRC="$PKG_ROOT/skills"
else
	BIN=$(build)
	# A source tree carries the same neutral starter config as the dist archive.
	CONFIG_SRC="$SCRIPT_DIR/packaging/config"
	SKILLS_SRC="$SCRIPT_DIR/packaging/skills"
fi

if ! mkdir -p "$PREFIX" 2>/dev/null || ! touch "$PREFIX/.ksh-write-test" 2>/dev/null; then
	rm -f "$PREFIX/.ksh-write-test" 2>/dev/null || true
	[ "$USE_SUDO" = 1 ] || die "$PREFIX is not writable: rerun with --sudo, or --prefix DIR"
	command -v sudo >/dev/null 2>&1 || die "sudo is not in PATH: install with --prefix DIR"
	sudo mkdir -p "$PREFIX"
	sudo cp "$BIN" "$PREFIX/ksh"
	sudo chmod 0755 "$PREFIX/ksh"
else
	rm -f "$PREFIX/.ksh-write-test"
	cp "$BIN" "$PREFIX/ksh"
	chmod 0755 "$PREFIX/ksh"
fi
say "installed $PREFIX/ksh"

case ":$PATH:" in
*":$PREFIX:"*) ;;
*) say "add $PREFIX to PATH to run ksh" ;;
esac

# A package built for another OS installs a binary that will not run here: the
# probe says so in words, where the user reads it, before any config is written.
if ! "$PREFIX/ksh" --help >/dev/null 2>&1; then
	die "$PREFIX/ksh does not run on this machine: the package is built for another OS/arch"
fi

write_config
ask_connection
memory_note
[ -f "$CONFIG_DIR/models.json" ] ||
	say "next: write $CONFIG_DIR/models.json, a prompt needs it (docs/INSTALL.md, section 4)"

# The doctor reports the programs ksh shells out to, and --fix installs the ones
# that need no administrator shell. It exits 1 when a required program is still
# missing, which is a report, not a failed install.
say ""
if [ "$DEPS" = 1 ]; then
	say "installing the external programs ksh calls:"
	"$PREFIX/ksh" doctor --fix || true
else
	say "external programs on this machine:"
	"$PREFIX/ksh" doctor || true
fi

say ""
say "next: run '$PREFIX/ksh serve' to open the web GUI (the command prints a link with an access token)"
say "      'ksh serve --http 127.0.0.1:8787' keeps it on this machine alone"
