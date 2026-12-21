#!/usr/bin/env bash
# Renders `clx ls` and the status line with made-up accounts, for the README
# screenshots. It never touches your real accounts, Keychain or settings.
#
#   go install github.com/charmbracelet/freeze@latest
#   docs/demo.sh --shots              # writes docs/ls.svg
#   docs/demo.sh [ls|statusline]      # just print it
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)

if [[ ${1:-} == --shots ]]; then
	command -v freeze >/dev/null || PATH=$PATH:$(go env GOPATH)/bin
	shot() { # name
		freeze --execute "$here/demo.sh $1" --output "$here/$1.svg" \
			--window --padding 20,26 --margin 0 --border.radius 10 \
			--font.size 14 --line-height 1.4 \
			--background "#16161e" </dev/null >/dev/null
		echo "wrote docs/$1.svg"
	}
	shot ls
	exit
fi

what=${1:-ls}

demo=$(mktemp -d)
trap 'rm -rf "$demo"' EXIT
clx=${CLX:-clx}
export CLX_CONFIG_DIR=$demo/config CLX_STATE_DIR=$demo/state CLX_CLAUDE_JSON=$demo/claude.json
export CLX_SETTINGS_FILE=$demo/settings.json CLICOLOR_FORCE=1
unset NO_COLOR CLX_INSTANCE CLX_ACCOUNT CLX_LAUNCHER_PID
mkdir -p "$CLX_CONFIG_DIR" "$CLX_STATE_DIR/usage" "$CLX_STATE_DIR/run"
chmod 700 "$CLX_STATE_DIR" "$CLX_STATE_DIR/run"
now=$(date +%s)
at() { echo $((now + $1)); }
echo '{"oauthAccount":{"emailAddress":"you@example.com"}}' >"$CLX_CLAUDE_JSON"

for a in work personal team side client lab; do
	printf '%s\t%s\t%s\n' "$a" "$now" "$(at $((300 * 86400)))" >>"$CLX_CONFIG_DIR/accounts"
done

# usage <account> <json windows> [error]
usage() {
	printf '{"account":"%s","at":%s,"source":"session","windows":%s%s}\n' "$1" "$((now - 120))" "$2" \
		"${3:+,\"error\":\"$3\"}" >"$CLX_STATE_DIR/usage/$1.json"
}
usage main "{\"five_hour\":{\"used\":30,\"resets_at\":$(at 9000)},\"seven_day\":{\"used\":76,\"resets_at\":$(at 280000)}}"
usage work "{\"five_hour\":{\"used\":45,\"resets_at\":$(at 6600)},\"seven_day\":{\"used\":39,\"resets_at\":$(at 190000)}}"
usage personal "{\"five_hour\":{\"used\":12,\"resets_at\":$(at 14000)},\"seven_day\":{\"used\":22,\"resets_at\":$(at 420000)}}"
usage side "{\"five_hour\":{\"used\":100,\"resets_at\":$(at 4800),\"status\":\"rejected\"},\"seven_day\":{\"used\":64,\"resets_at\":$(at 300000)}}"
usage client "{\"seven_day\":{\"used\":100,\"resets_at\":$(at 191000),\"status\":\"rejected\"}}"
usage team "{\"seven_day\":{\"used\":55,\"resets_at\":$(at 61000)}}"
printf 'personal\t1\tpro\nwork\t5\tmax\nteam\t20\tultra\n' >"$CLX_CONFIG_DIR/plans"

# Two running sessions on work; this command runs "inside" one of them.
for i in 1 2; do
	mkdir -p "$CLX_STATE_DIR/run/s$i"
	echo $$ >"$CLX_STATE_DIR/run/s$i/pid"
	echo work >"$CLX_STATE_DIR/run/s$i/account"
done

case $what in
ls)
	printf '\033[2m$\033[0m clx ls\n'
	CLX_INSTANCE=$CLX_STATE_DIR/run/s1 "$clx" ls --cached # made-up figures: never check
	;;
statusline)
	printf '{"rate_limits":{"five_hour":{"used_percentage":45,"resets_at":%s},"seven_day":{"used_percentage":39,"resets_at":%s}}}' \
		"$(at 6600)" "$(at 190000)" | "$clx" statusline
	;;
esac
