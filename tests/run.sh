#!/usr/bin/env bash
# Offline tests for clx: stub `claude` and `security`, throwaway dirs.
# Never reads or writes the real Keychain, ~/.claude or ~/.config.
set -o nounset -o pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
CLX=$root/bin/clx

STUB_DIR=$(mktemp -d)
trap 'rm -rf -- "$STUB_DIR"' EXIT
export STUB_DIR CLX
export CLX_CLAUDE_BIN=$here/stub-claude
export CLX_SECURITY_BIN=$here/stub-security
export CLX_CONFIG_DIR=$STUB_DIR/config
export CLX_STATE_DIR=$STUB_DIR/state
export CLX_SETTINGS_FILE=$STUB_DIR/claude/settings.json
export CLX_CLAUDE_JSON=$STUB_DIR/claude.json
export CLX_HOOK_BIN=$CLX
unset CLX_INSTANCE CLAUDE_CODE_OAUTH_TOKEN CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR

pass=0 fail=0
ok() { pass=$((pass + 1)); printf '  ok   %s\n' "$1"; }
no() { fail=$((fail + 1)); printf '  FAIL %s\n' "$1"; [[ -n ${2:-} ]] && printf '       %s\n' "$2"; }
check() { # name, condition-command...
	local n=$1; shift
	if "$@" >/dev/null; then ok "$n"; else no "$n"; fi
}
has() { grep -qF -- "$2" "$1"; }
reset_run() { : >"$STUB_DIR/log"; : >"$STUB_DIR/actions"; }

TOK_A=sk-ant-oat01-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA_aaaa
TOK_B=sk-ant-oat01-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBB-bbbb
SID1=11111111-2222-3333-4444-555555555555
SID2=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee

# Seed two token accounts the way `clx add` stores them (add itself is interactive).
seed() {
	printf 'add-generic-password -U -s clx-account -a %s -l clx-%s -w %s\n' "$1" "$1" "$2" | "$CLX_SECURITY_BIN" -i
	mkdir -p "$CLX_CONFIG_DIR"
	printf '%s\t%s\t%s\n' "$1" "$(date +%s)" "$(($(date +%s) + ${3:-365} * 86400))" >>"$CLX_CONFIG_DIR/accounts"
}
seed alpha "$TOK_A"
seed beta "$TOK_B" 5
echo '{"oauthAccount":{"emailAddress":"me@example.com"}}' >"$CLX_CLAUDE_JSON"

echo "accounts"
out=$("$CLX" ls 2>&1)
check "ls shows main with email" grep -q 'main .*browser login (me@example.com) \[default\]' <<<"$out"
check "ls shows alpha with expiry" grep -q 'alpha .*token, expires' <<<"$out"
check "unknown account rejected" bash -c '! "$CLX" use nope 2>/dev/null'
"$CLX" use alpha 2>/dev/null
check "use outside a session sets default" test "$("$CLX" default)" = alpha
"$CLX" default main 2>/dev/null
check "default back to main" test "$("$CLX" default)" = main

echo "launch"
reset_run
echo exit >"$STUB_DIR/actions"
CLAUDE_CODE_OAUTH_TOKEN=leaky "$CLX" --model opus "hello" 2>/dev/null
check "main: no token passed (an inherited one is removed)" has "$STUB_DIR/log" "account=main fd= envtok= tok= args=[--model][opus][hello]"

reset_run
echo exit >"$STUB_DIR/actions"
CLAUDE_CODE_OAUTH_TOKEN=leaky "$CLX" -A alpha 2>/dev/null
check "token account: its own token replaces an inherited one" has "$STUB_DIR/log" "account=alpha fd= envtok=$TOK_A tok= args="

reset_run
out=$("$CLX" -A beta -p hi 2>&1)
check "print mode passes through on the account" has "$STUB_DIR/log" "account=beta fd= envtok=$TOK_B tok= args=[-p][hi]"
check "expiry warning when < 14 days" grep -qE "expires in [45] day" <<<"$out"

reset_run
"$CLX" -A alpha mcp list 2>/dev/null
check "claude subcommand passes through" has "$STUB_DIR/log" "args=[mcp][list]"

echo "switching"
reset_run
"$CLX" install-hook 2>/dev/null
printf 'switch beta %s\nswitch main %s\nexit\n' "$SID1" "$SID2" >"$STUB_DIR/actions"
"$CLX" -A alpha --allowedTools Bash Read --model opus --permission-mode plan -c "first prompt" 2>"$STUB_DIR/err"
log=$(cat "$STUB_DIR/log")
[[ -n ${DEBUG:-} ]] && printf "%s\n" "$log"
check "1st run on alpha with original args" grep -qF "account=alpha fd= envtok=$TOK_A tok= args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][-c][first prompt]" <<<"$log"
check "claude got SIGTERM on switch" grep -q "got TERM" <<<"$log"
check "nothing ran past the kill" bash -c '! grep -q "not killed" "$STUB_DIR/log"'
check "2nd run on beta resumes SID1, flags kept, prompt/-c dropped" grep -qF "account=beta fd= envtok=$TOK_B tok= args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][--resume][$SID1]" <<<"$log"
check "3rd run back on main resumes SID2, no token" grep -qF "account=main fd= envtok= tok= args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][--resume][$SID2]" <<<"$log"
check "exactly 3 runs" test "$(grep -c '^account=' <<<"$log")" = 3
check "launcher told the user" grep -qF "now on 'beta' — resuming session $SID1" "$STUB_DIR/err"
check "instance dir cleaned up" test -z "$(ls -A "$CLX_STATE_DIR/run")"

echo "hook"
mkdir -p "$CLX_STATE_DIR/run/fake"
echo $$ >"$CLX_STATE_DIR/run/fake/pid"
out=$(echo "{\"session_id\":\"$SID1\",\"transcript_path\":\"/p/$SID1.jsonl\"}" | CLX_INSTANCE=$CLX_STATE_DIR/run/fake "$CLX" hook session-start)
check "hook prints nothing" test -z "$out"
check "hook records session" test "$(cat "$CLX_STATE_DIR/run/fake/session")" = "$SID1"
echo "{\"session_id\":\"$SID2\",\"transcript_path\":\"/p/$SID1/subagents/a.jsonl\"}" | CLX_INSTANCE=$CLX_STATE_DIR/run/fake "$CLX" hook session-start
check "hook ignores subagent sessions" test "$(cat "$CLX_STATE_DIR/run/fake/session")" = "$SID1"
echo '{"session_id":"../../etc"}' | CLX_INSTANCE=$CLX_STATE_DIR/run/fake "$CLX" hook session-start
check "hook rejects non-uuid ids" test "$(cat "$CLX_STATE_DIR/run/fake/session")" = "$SID1"
mkdir -p "$STUB_DIR/elsewhere"
echo $$ >"$STUB_DIR/elsewhere/pid"
echo "{\"session_id\":\"$SID1\"}" | CLX_INSTANCE=$STUB_DIR/elsewhere "$CLX" hook session-start
check "hook ignores instance dirs outside the state dir" test ! -e "$STUB_DIR/elsewhere/session"
echo "{\"session_id\":\"$SID1\"}" | CLX_INSTANCE="$CLX_STATE_DIR/run/../../elsewhere" "$CLX" hook session-start
check "hook rejects .. in instance path" test ! -e "$STUB_DIR/elsewhere/session"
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
"$CLX" uninstall-hook 2>/dev/null
check "uninstall removes only the clx hook" jq -e '(.hooks.SessionStart | length) == 1 and .hooks.SessionStart[0].hooks[0].command == "rex session-start" and .model == "opus"' "$CLX_SETTINGS_FILE"
echo '{not json' >"$CLX_SETTINGS_FILE"
check "refuses to edit invalid settings.json" bash -c '! "$CLX" install-hook 2>/dev/null && test "$(cat "$CLX_SETTINGS_FILE")" = "{not json"'

echo "status line"
out=$(echo '{"rate_limits":{"five_hour":{"used_percentage":23.4,"resets_at":null},"seven_day":{"used_percentage":41.6}}}' | CLX_ACCOUNT=alpha "$CLX" statusline)
check "status line shows account and usage" test "$out" = "alpha · 5h 23% · 7d 42%"
check "status line without usage shows account" test "$(echo '{}' | CLX_ACCOUNT=alpha "$CLX" statusline)" = alpha
check "status line outside clx says main" test "$(echo 'not json' | "$CLX" statusline)" = main
echo '{"model":"opus"}' >"$CLX_SETTINGS_FILE"
"$CLX" install-statusline 2>/dev/null
check "install-statusline adds it, keeps settings" jq -e '.model == "opus" and (.statusLine.command | test("statusline"))' "$CLX_SETTINGS_FILE"
echo '{"statusLine":{"type":"command","command":"mine"}}' >"$CLX_SETTINGS_FILE"
check "install-statusline refuses to replace another one" bash -c '! "$CLX" install-statusline 2>/dev/null && jq -e ".statusLine.command == \"mine\"" "$CLX_SETTINGS_FILE"'
"$CLX" uninstall-statusline 2>/dev/null
check "uninstall-statusline leaves other status lines" jq -e '.statusLine.command == "mine"' "$CLX_SETTINGS_FILE"
"$CLX" install-statusline --force 2>/dev/null
"$CLX" uninstall-statusline 2>/dev/null
check "--force replaces; uninstall removes ours" jq -e '.statusLine == null' "$CLX_SETTINGS_FILE"

echo "secrets"
check "token never passed in security argv" bash -c '! grep -q "sk-ant" "$STUB_DIR/security-argv"'
"$CLX" remove beta 2>/dev/null
check "remove deletes Keychain item and entry" bash -c 'test ! -e "$STUB_DIR/kc/clx-account__beta" && ! grep -q "^beta" "$CLX_CONFIG_DIR/accounts"'
"$CLX" rm alpha 2>/dev/null
check "rm is an alias for remove" bash -c 'test ! -e "$STUB_DIR/kc/clx-account__alpha"'
check "remove refuses main" bash -c '! "$CLX" remove main 2>/dev/null'

printf '\n%d passed, %d failed\n' "$pass" "$fail"
((fail == 0))
