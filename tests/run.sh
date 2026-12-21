#!/usr/bin/env bash
# End-to-end tests for clx: builds the binary, then drives it against a fake
# `claude` and a fake Keychain in throwaway directories. Never reads or writes
# the real Keychain, ~/.claude or ~/.config.
set -o nounset -o pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)

STUB_DIR=$(mktemp -d)
trap 'rm -rf -- "$STUB_DIR"' EXIT
CLX=$STUB_DIR/bin/clx
(cd "$root" && go build -o "$CLX" ./cmd/clx) || exit 1

export STUB_DIR CLX NO_COLOR=1
export CLX_CLAUDE_BIN=$here/stub-claude
export CLX_SECURITY_BIN=$here/stub-security
export CLX_CONFIG_DIR=$STUB_DIR/config
export CLX_STATE_DIR=$STUB_DIR/state
export CLX_SETTINGS_FILE=$STUB_DIR/claude/settings.json
export CLX_CLAUDE_JSON=$STUB_DIR/claude.json
export CLX_HOOK_BIN=$CLX
unset CLX_INSTANCE CLX_ACCOUNT CLX_LAUNCHER_PID CLAUDE_CODE_OAUTH_TOKEN CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR

pass=0 fail=0
ok() { pass=$((pass + 1)); printf '  ok   %s\n' "$1"; }
no() { fail=$((fail + 1)); printf '  FAIL %s\n' "$1"; }
check() { # name, command…: passes when the command succeeds
	local n=$1
	shift
	if "$@" >/dev/null 2>&1; then ok "$n"; else no "$n"; fi
}
has() { grep -qF -- "$2" "$1"; }
reset_run() { : >"$STUB_DIR/log"; : >"$STUB_DIR/actions"; }

TOK_A=sk-ant-oat01-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA_aaaa
TOK_B=sk-ant-oat01-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBB-bbbb
SID1=11111111-2222-3333-4444-555555555555
SID2=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee

# Seed two token accounts the way `clx add` stores them (add is interactive).
seed() {
	printf 'add-generic-password -U -s clx-account -a %s -l clx-%s -w %s\n' "$1" "$1" "$2" | "$CLX_SECURITY_BIN" -i
	mkdir -p "$CLX_CONFIG_DIR"
	printf '%s\t%s\t%s\n' "$1" "$(date +%s)" "$(($(date +%s) + ${3:-365} * 86400))" >>"$CLX_CONFIG_DIR/accounts"
}
seed alpha "$TOK_A"
seed beta "$TOK_B" 5
echo '{"oauthAccount":{"emailAddress":"me@example.com"}}' >"$CLX_CLAUDE_JSON"

echo "accounts"
reset_run
out=$("$CLX" ls --cached 2>&1)
check "ls --cached sends no requests" test ! -s "$STUB_DIR/log"
check "ls lists every account" grep -qE 'main .* alpha|alpha' <<<"$out"
check "ls marks the default" grep -qE 'main .*default' <<<"$out"
check "ls warns about a token close to expiry" grep -qE 'beta .*token expires in [45]d' <<<"$out"
check "unknown account rejected" bash -c '! "$CLX" use nope'
"$CLX" use alpha 2>/dev/null
check "use outside a session sets the default" test "$("$CLX" default)" = alpha
"$CLX" default main 2>/dev/null
check "default back to main" test "$("$CLX" default)" = main

echo "launch"
reset_run
echo exit >"$STUB_DIR/actions"
CLAUDE_CODE_OAUTH_TOKEN=leaky "$CLX" --model opus "hello" 2>/dev/null
check "main: no token passed (an inherited one is removed)" has "$STUB_DIR/log" "account=main inst=set envtok= args=[--model][opus][hello]"

reset_run
echo exit >"$STUB_DIR/actions"
CLAUDE_CODE_OAUTH_TOKEN=leaky "$CLX" -A alpha 2>/dev/null
check "token account: its own token replaces an inherited one" has "$STUB_DIR/log" "account=alpha inst=set envtok=$TOK_A args="

reset_run
out=$(CLX_INSTANCE=$STUB_DIR/state/run/whatever "$CLX" -A beta -p hi 2>&1)
check "print mode passes through, without the session's instance" has "$STUB_DIR/log" "account=beta inst= envtok=$TOK_B args=[-p][hi]"
check "expiry warning when under 14 days" grep -qE "expires in [45] days" <<<"$out"

reset_run
"$CLX" -A alpha mcp list 2>/dev/null
check "claude subcommand passes through" has "$STUB_DIR/log" "args=[mcp][list]"

check "clx -- --help reaches claude" bash -c '"$CLX" -- --help | grep -q "Usage: claude"'
check "clx --help is clx's own help" bash -c '"$CLX" --help | grep -q "Inside a session"'

echo "switching"
reset_run
"$CLX" install-hook 2>/dev/null
printf 'switch beta %s\nswitch main %s\nexit\n' "$SID1" "$SID2" >"$STUB_DIR/actions"
"$CLX" -A alpha --allowedTools Bash Read --model opus --permission-mode plan -c "first prompt" 2>"$STUB_DIR/err"
log=$(cat "$STUB_DIR/log")
check "1st run on alpha with the original args" grep -qF "account=alpha inst=set envtok=$TOK_A args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][-c][first prompt]" <<<"$log"
check "Claude got SIGTERM on switch" grep -q "got TERM" <<<"$log"
check "nothing ran past the kill" bash -c '! grep -q "not killed" "$STUB_DIR/log"'
check "2nd run on beta resumes SID1; flags kept, prompt and -c dropped" grep -qF "account=beta inst=set envtok=$TOK_B args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][--resume][$SID1]" <<<"$log"
check "3rd run back on main resumes SID2 with no token" grep -qF "account=main inst=set envtok= args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][--resume][$SID2]" <<<"$log"
check "exactly 3 runs" test "$(grep -c '^account=' <<<"$log")" = 3
check "the launcher said where it is now" grep -qF "Now on beta, resuming the same conversation" "$STUB_DIR/err"
check "use explained the switch" grep -qF "Switching from alpha to beta" "$STUB_DIR/log"
check "instance dir cleaned up" test -z "$(ls -A "$CLX_STATE_DIR/run")"

echo "status line"
RL='{"rate_limits":{"five_hour":{"used_percentage":23.4,"resets_at":4102444800},"seven_day":{"used_percentage":41.6}}}'
reset_run
printf 'statusline %s\n' "$RL" >"$STUB_DIR/actions"
"$CLX" -A alpha 2>/dev/null
check "status line in a clx session shows its account and weekly usage" grep -qE '^statusline: alpha · 58% left$' "$STUB_DIR/log"
check "status line records the account's usage" test -f "$CLX_STATE_DIR/usage/alpha.json"
out=$(printf '%s' "$RL" | CLX_ACCOUNT=alpha "$CLX" statusline)
check "CLX_ACCOUNT alone is not trusted (a claude inside a session runs on main)" grep -qE '^main · ' <<<"$out"
check "status line without usage shows only the account" test "$(echo '{}' | "$CLX" statusline)" = main
check "status line survives bad input" test "$(echo 'not json' | "$CLX" statusline)" = main

echo "usage check"
reset_run
echo '{"status":"allowed","overageStatus":"rejected","unifiedWindows":{"seven_day":{"utilization":0.39,"resetsAt":4102444800,"status":"allowed"}}}' >"$STUB_DIR/rl-alpha.json"
out=$(CLX_INSTANCE=$STUB_DIR/state/run/whatever "$CLX" ls 2>&1)
check "ls checks every account" test "$(grep -c 'stream-json' "$STUB_DIR/log")" = 3
check "checks never carry the session's instance" bash -c '! grep "stream-json" "$STUB_DIR/log" | grep -q "inst=set"'
check "checks use each account's own token" grep -qF "account=beta inst= envtok=$TOK_B args=[-p]" "$STUB_DIR/log"
check "ls shows what is left" grep -qE 'alpha .* 61%' <<<"$out"
check "ls shows a failed check" grep -qE 'main .*no subscription .*check billing' <<<"$out"
check "ls suggests the best account" grep -qF 'Best now: alpha (61% left, resets in' <<<"$out"
reset_run
"$CLX" ls -r beta >/dev/null 2>&1
check "the old -r flag still works, and names pick accounts" test "$(grep -c 'stream-json' "$STUB_DIR/log")" = 1
json=$("$CLX" ls --cached --json)
check "ls --json is valid and carries what is left" jq -e '.[] | select(.account == "alpha") | .windows.seven_day.left_percent == 61' <<<"$json"
check "ls --json carries errors" jq -e '.[] | select(.account == "main") | .error | test("subscription")' <<<"$json"

echo "plans and best"
"$CLX" plan alpha 20 2>/dev/null
check "plan sets a size" grep -qF "alpha	20" "$CLX_CONFIG_DIR/plans"
check "plan shows it" grep -qE 'alpha +20×' <<<"$("$CLX" plan)"
check "plan rejects nonsense" bash -c '! "$CLX" plan alpha "@@"'
"$CLX" plan alpha auto 2>/dev/null
check "plan auto forgets it" bash -c '! grep -q alpha "$CLX_CONFIG_DIR/plans"'
reset_run
for step in '{"session_id":"s1","cost":{"total_cost_usd":0},"rate_limits":{"seven_day":{"used_percentage":10,"resets_at":4102444800}}}' \
	'{"session_id":"s1","cost":{"total_cost_usd":3},"rate_limits":{"seven_day":{"used_percentage":13,"resets_at":4102444800}}}' \
	'{"session_id":"s1","cost":{"total_cost_usd":6},"rate_limits":{"seven_day":{"used_percentage":16,"resets_at":4102444800}}}'; do
	printf 'statusline %s\n' "$step" >"$STUB_DIR/actions"
	"$CLX" -A alpha 2>/dev/null
done
check "sessions measure the plan size (\$6 for 6% = \$100 a week)" grep -qE 'alpha .*~\$100/week' <<<"$("$CLX" plan)"
"$CLX" plan alpha ultra 2>/dev/null
check "a plan name shows as a badge in ls" grep -qE '^alpha +ULTRA ' <<<"$("$CLX" ls --cached)"
reset_run
echo exit >"$STUB_DIR/actions"
"$CLX" -A best 2>"$STUB_DIR/err"
check "clx -A best starts on the best account" grep -qE '^account=alpha inst=set' "$STUB_DIR/log"
check "and says which" grep -qF 'Best now: alpha' "$STUB_DIR/err"

echo "auto-switch"
OUT='{"status":"rejected","unifiedWindows":{"seven_day":{"utilization":1,"resetsAt":4102444800,"status":"rejected"}}}'
ROOM='{"status":"allowed","unifiedWindows":{"seven_day":{"utilization":0.3,"resetsAt":4102444800,"status":"allowed"}}}'
"$CLX" install-hook >/dev/null 2>&1
echo "$OUT" >"$STUB_DIR/rl-alpha.json"
echo "$ROOM" >"$STUB_DIR/rl-beta.json"
reset_run
printf 'fail rate_limit %s 3\n' "$SID1" >"$STUB_DIR/actions"
"$CLX" -A alpha 2>/dev/null
check "no queue: a limit does not switch" bash -c '! grep -q "got TERM" "$STUB_DIR/log" && test "$(grep -c "^account=.*inst=set" "$STUB_DIR/log")" = 1'
"$CLX" queue beta main 2>/dev/null
check "queue turns auto-switch on" grep -qF "Auto-switching is on: beta → main" <<<"$("$CLX" queue 2>&1)"
reset_run
printf 'fail rate_limit %s 10\nexit\n' "$SID1" >"$STUB_DIR/actions"
"$CLX" -A alpha 2>"$STUB_DIR/err"
check "a real usage limit switches by itself" grep -q "got TERM" "$STUB_DIR/log"
check "to the queued account with room, resuming and continuing" grep -qF "account=beta inst=set envtok=$TOK_B args=[--resume][$SID1][$(printf '%s' 'The previous account hit a usage limit, so this session moved to another account. Continue the task where you left off.')]" "$STUB_DIR/log"
check "and says so" grep -qF "Auto-switch: alpha hit a usage limit; switched to beta (70% left)" "$STUB_DIR/err"
check "the switch is logged" grep -qF "switched to beta" "$CLX_STATE_DIR/autoswitch.log"
echo "$ROOM" >"$STUB_DIR/rl-alpha.json"
reset_run
printf 'fail rate_limit %s 3\n' "$SID1" >"$STUB_DIR/actions"
"$CLX" -A alpha 2>/dev/null
check "a brief rate limit with usage left does not switch" bash -c '! grep -q "got TERM" "$STUB_DIR/log"'
check "and the log says why" grep -qF "still has usage" "$CLX_STATE_DIR/autoswitch.log"
"$CLX" queue off 2>/dev/null
check "queue off turns it off" test ! -e "$CLX_CONFIG_DIR/queue"

echo "hook"
mkdir -p "$CLX_STATE_DIR/run/fake"
echo $$ >"$CLX_STATE_DIR/run/fake/pid"
out=$(echo "{\"session_id\":\"$SID1\",\"transcript_path\":\"/p/$SID1.jsonl\"}" | CLX_INSTANCE=$CLX_STATE_DIR/run/fake "$CLX" hook session-start)
check "hook prints nothing" test -z "$out"
check "hook records the session" test "$(cat "$CLX_STATE_DIR/run/fake/session")" = "$SID1"
echo "{\"session_id\":\"$SID2\",\"transcript_path\":\"/p/$SID1/subagents/a.jsonl\"}" | CLX_INSTANCE=$CLX_STATE_DIR/run/fake "$CLX" hook session-start
check "hook ignores subagent sessions" test "$(cat "$CLX_STATE_DIR/run/fake/session")" = "$SID1"
echo '{"session_id":"../../etc"}' | CLX_INSTANCE=$CLX_STATE_DIR/run/fake "$CLX" hook session-start
check "hook rejects ids that are not UUIDs" test "$(cat "$CLX_STATE_DIR/run/fake/session")" = "$SID1"
mkdir -p "$STUB_DIR/elsewhere"
echo $$ >"$STUB_DIR/elsewhere/pid"
echo "{\"session_id\":\"$SID1\"}" | CLX_INSTANCE=$STUB_DIR/elsewhere "$CLX" hook session-start
check "hook ignores directories outside the state dir" test ! -e "$STUB_DIR/elsewhere/session"
echo "{\"session_id\":\"$SID1\"}" | CLX_INSTANCE="$CLX_STATE_DIR/run/../../elsewhere" "$CLX" hook session-start
check "hook rejects .. in the instance path" test ! -e "$STUB_DIR/elsewhere/session"
rm -rf "$CLX_STATE_DIR/run/fake"

echo "settings.json"
cat >"$CLX_SETTINGS_FILE" <<'J'
{"model":"opus","hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"rex session-start"}]}],"Stop":[{"hooks":[{"type":"command","command":"x"}]}]}}
J
"$CLX" install-hook 2>/dev/null
"$CLX" install-hook 2>/dev/null
check "install keeps other settings and hooks" jq -e '.model == "opus" and (.hooks.Stop | length) == 1 and .hooks.SessionStart[0].hooks[0].command == "rex session-start"' "$CLX_SETTINGS_FILE"
check "install is idempotent" jq -e '[.hooks.SessionStart[].hooks[].command | select(test("clx"))] | length == 1' "$CLX_SETTINGS_FILE"
check "settings.json stays 0600" test "$(stat -f %Lp "$CLX_SETTINGS_FILE")" = 600
"$CLX" install-statusline 2>/dev/null
check "install-statusline adds it" jq -e '.statusLine.command | test("statusline")' "$CLX_SETTINGS_FILE"
"$CLX" uninstall-statusline 2>/dev/null
"$CLX" uninstall-hook 2>/dev/null
check "uninstall removes only clx's entries" jq -e '(.hooks.SessionStart | length) == 1 and .hooks.SessionStart[0].hooks[0].command == "rex session-start" and .model == "opus" and .statusLine == null' "$CLX_SETTINGS_FILE"
echo '{"statusLine":{"type":"command","command":"mine"}}' >"$CLX_SETTINGS_FILE"
check "install-statusline refuses to replace another one" bash -c '! "$CLX" install-statusline && jq -e ".statusLine.command == \"mine\"" "$CLX_SETTINGS_FILE"'
echo '{not json' >"$CLX_SETTINGS_FILE"
check "refuses to edit invalid settings.json" bash -c '! "$CLX" install-hook && test "$(cat "$CLX_SETTINGS_FILE")" = "{not json"'

echo "send and receive"
# A second Mac: its own config, state and Keychain.
B=$STUB_DIR/b
mkdir -p "$B"
onB() { STUB_DIR=$B CLX_CONFIG_DIR=$B/config CLX_STATE_DIR=$B/state "$CLX" "$@"; }
line=$(onB receive 2>"$B/err1")
code=${line##* }
check "receive prints the send line with a one-time code" grep -qE '^clx send <account> --to age1pq1[0-9a-z]+$' <<<"$line"
check "the private key stays in the receiver's Keychain" grep -q 'AGE-SECRET-KEY-PQ-1' "$B/kc/clx-receive__pending"
msg=$("$CLX" send alpha --to "$code" 2>"$STUB_DIR/send-err")
check "send prints one encrypted line" grep -qE '^clx1\.[A-Za-z0-9_-]+$' <<<"$msg"
check "both Macs show the same check code" test "$(grep -oE '[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}' "$B/err1")" = "$(grep -oE '[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}' "$STUB_DIR/send-err")"
check "the token is never printed" bash -c '! grep -rqF "$0" "$1" "$2" <<<"$3$4"' "$TOK_A" "$B/err1" "$STUB_DIR/send-err" "$line" "$msg"
onB receive "$msg" 2>"$B/err2"
check "receive saves the account" test "$(cat "$B/kc/clx-account__alpha")" = "$TOK_A"
check "with its name and expiry" grep -q "^alpha	" "$B/config/accounts"
check "and its plan" grep -q "^alpha	.*	ultra$" "$B/config/plans"
check "and deletes the one-time key" test ! -e "$B/kc/clx-receive__pending"
check "a used message is refused" bash -c 'STUB_DIR=$1 CLX_CONFIG_DIR=$1/config CLX_STATE_DIR=$1/state "$0" receive "$2" 2>&1 | grep -qi "no receive is pending"' "$CLX" "$B" "$msg"
onB receive >/dev/null 2>&1
check "a message for an older code is refused" bash -c 'STUB_DIR=$1 CLX_CONFIG_DIR=$1/config CLX_STATE_DIR=$1/state "$0" receive "$2" 2>&1 | grep -q "not made for this"' "$CLX" "$B" "$msg"
line=$(onB receive 2>/dev/null)
msg=$("$CLX" send alpha --to "${line##* }" 2>/dev/null)
check "an existing name is not replaced silently" bash -c 'STUB_DIR=$1 CLX_CONFIG_DIR=$1/config CLX_STATE_DIR=$1/state "$0" receive "$2" </dev/null 2>&1 | grep -q "already exists"' "$CLX" "$B" "$msg"
onB receive --as alpha2 "$msg" 2>/dev/null
check "--as saves it under another name" test "$(cat "$B/kc/clx-account__alpha2")" = "$TOK_A"
line=$(onB receive 2>/dev/null)
sed -i '' 's/^[0-9]*:/1000:/' "$B/kc/clx-receive__pending"
msg=$("$CLX" send alpha --to "${line##* }" 2>/dev/null)
check "an expired code is refused" bash -c 'STUB_DIR=$1 CLX_CONFIG_DIR=$1/config CLX_STATE_DIR=$1/state "$0" receive "$2" 2>&1 | grep -q "expired"' "$CLX" "$B" "$msg"
check "main cannot be sent" bash -c '"$0" send main --to "$1" 2>&1 | grep -q "cannot be sent"' "$CLX" "${line##* }"
check "a damaged message is refused" bash -c 'STUB_DIR=$1 CLX_CONFIG_DIR=$1/config CLX_STATE_DIR=$1/state "$0" receive clx1.AAAA 2>&1 | grep -qE "damaged|not made|pending"' "$CLX" "$B"

echo "secrets and removal"
check "token never passed in security's arguments" bash -c '! grep -q "sk-ant" "$STUB_DIR/security-argv"'
check "remove asks first when not told --yes" bash -c '! "$CLX" remove beta </dev/null'
"$CLX" remove --yes beta 2>/dev/null
check "remove deletes the Keychain item and the entry" bash -c 'test ! -e "$STUB_DIR/kc/clx-account__beta" && ! grep -q "^beta" "$CLX_CONFIG_DIR/accounts"'
"$CLX" rm -y alpha 2>/dev/null
check "rm is an alias for remove" test ! -e "$STUB_DIR/kc/clx-account__alpha"
check "remove refuses main" bash -c '! "$CLX" remove --yes main'

printf '\n%d passed, %d failed\n' "$pass" "$fail"
((fail == 0))
