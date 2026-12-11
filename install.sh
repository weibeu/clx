#!/usr/bin/env bash
# Build clx, install it to ~/.local/bin, and add its hook and status line to
# Claude Code's settings. Safe to run again to upgrade.
set -euo pipefail
cd "$(dirname "$0")"

dest_dir=${CLX_INSTALL_DIR:-$HOME/.local/bin}
dest=$dest_dir/clx

say() { printf '› %s\n' "$*" >&2; }
die() { printf '✗ %s\n' "$*" >&2; exit 1; }

command -v go >/dev/null || die "Go is required: brew install go"
command -v claude >/dev/null || say "warning: claude is not on PATH"

# Refuse to replace an unrelated program called clx.
if [[ -f $dest && ! -L $dest ]] && ! "$dest" --version 2>/dev/null | grep -q '^clx '; then
	die "$dest exists and is not clx; not replacing it"
fi

version=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
mkdir -p "$dest_dir"
tmp=$(mktemp "$dest_dir/.clx.XXXXXX")
trap 'rm -f "$tmp"' EXIT
say "building clx $version"
go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$tmp" ./cmd/clx
chmod 755 "$tmp"
mv -f "$tmp" "$dest" # mv replaces an old symlink instead of writing through it
say "installed $dest"
case ":$PATH:" in *":$dest_dir:"*) ;; *) say "add $dest_dir to your PATH" ;; esac

hook_bin=$dest
[[ $dest == "$HOME/.local/bin/clx" ]] && hook_bin='$HOME/.local/bin/clx' # expanded when the hook runs
CLX_HOOK_BIN=$hook_bin "$dest" install-hook
CLX_HOOK_BIN=$hook_bin "$dest" install-statusline ||
	say "kept your existing status line; 'clx install-statusline --force' replaces it"
say "done. Add accounts with: clx add <name>"
