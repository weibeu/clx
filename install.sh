#!/usr/bin/env bash
# Install clx: symlink it into ~/.local/bin and add its SessionStart hook.
set -euo pipefail
src=$(cd "$(dirname "$0")" && pwd)/bin/clx
dest=${CLX_INSTALL_DIR:-$HOME/.local/bin}/clx

command -v jq >/dev/null || { echo "install.sh: jq is required" >&2; exit 1; }
command -v claude >/dev/null || echo "install.sh: warning: claude not found on PATH" >&2

mkdir -p "$(dirname "$dest")"
if [[ -e $dest && ! -L $dest ]]; then
	echo "install.sh: $dest exists and is not a symlink; not overwriting" >&2
	exit 1
fi
ln -sfn "$src" "$dest"
echo "install.sh: linked $dest -> $src"
case ":$PATH:" in *":$(dirname "$dest"):"*) ;; *) echo "install.sh: add $(dirname "$dest") to your PATH" >&2 ;; esac

hook_bin=$dest
[[ $dest == "$HOME/.local/bin/clx" ]] && hook_bin='$HOME/.local/bin/clx' # expanded when the hook runs
CLX_HOOK_BIN=$hook_bin "$dest" install-hook
CLX_HOOK_BIN=$hook_bin "$dest" install-statusline ||
	echo "install.sh: kept your existing status line; 'clx install-statusline --force' replaces it" >&2
echo "install.sh: done. Add accounts with: clx add <name>"
