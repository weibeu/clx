#!/usr/bin/env bash
# Offline tests for cca: stub `claude` and `security`, throwaway dirs.
# Never reads or writes the real Keychain, ~/.claude or ~/.config.
set -o nounset -o pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
CCA=$root/bin/cca

STUB_DIR=$(mktemp -d)
trap 'rm -rf -- "$STUB_DIR"' EXIT
export STUB_DIR CCA
export CCA_CLAUDE_BIN=$here/stub-claude
export CCA_SECURITY_BIN=$here/stub-security
export CCA_CONFIG_DIR=$STUB_DIR/config
export CCA_STATE_DIR=$STUB_DIR/state
export CCA_SETTINGS_FILE=$STUB_DIR/claude/settings.json
export CCA_CLAUDE_JSON=$STUB_DIR/claude.json
export CCA_HOOK_BIN=$CCA
unset CCA_INSTANCE CLAUDE_CODE_OAUTH_TOKEN CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR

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

# Seed two token accounts the way `cca add` stores them (add itself is interactive).
seed() {
	printf 'add-generic-password -U -s cca-account -a %s -l cca-%s -w %s\n' "$1" "$1" "$2" | "$CCA_SECURITY_BIN" -i
	mkdir -p "$CCA_CONFIG_DIR"
	printf '%s\t%s\t%s\n' "$1" "$(date +%s)" "$(($(date +%s) + ${3:-365} * 86400))" >>"$CCA_CONFIG_DIR/accounts"
}
seed alpha "$TOK_A"
seed beta "$TOK_B" 5
echo '{"oauthAccount":{"emailAddress":"me@example.com"}}' >"$CCA_CLAUDE_JSON"

echo "accounts"
out=$("$CCA" ls 2>&1)
check "ls shows main with email" grep -q 'main .*browser login (me@example.com) \[default\]' <<<"$out"
check "ls shows alpha with expiry" grep -q 'alpha .*token, expires' <<<"$out"
check "unknown account rejected" bash -c '! "$CCA" use nope 2>/dev/null'
"$CCA" use alpha 2>/dev/null
check "use outside a session sets default" test "$("$CCA" default)" = alpha
"$CCA" default main 2>/dev/null
check "default back to main" test "$("$CCA" default)" = main

echo "launch"
reset_run
echo exit >"$STUB_DIR/actions"
CLAUDE_CODE_OAUTH_TOKEN=leaky "$CCA" --model opus "hello" 2>/dev/null
check "main: no token passed (an inherited one is removed)" has "$STUB_DIR/log" "account=main fd= envtok= tok= args=[--model][opus][hello]"

reset_run
echo exit >"$STUB_DIR/actions"
CLAUDE_CODE_OAUTH_TOKEN=leaky "$CCA" -A alpha 2>/dev/null
check "token account: its own token replaces an inherited one" has "$STUB_DIR/log" "account=alpha fd= envtok=$TOK_A tok= args="

reset_run
out=$("$CCA" -A beta -p hi 2>&1)
check "print mode passes through on the account" has "$STUB_DIR/log" "account=beta fd= envtok=$TOK_B tok= args=[-p][hi]"
check "expiry warning when < 14 days" grep -qE "expires in [45] day" <<<"$out"

reset_run
"$CCA" -A alpha mcp list 2>/dev/null
check "claude subcommand passes through" has "$STUB_DIR/log" "args=[mcp][list]"

echo "switching"
reset_run
"$CCA" install-hook 2>/dev/null
printf 'switch beta %s\nswitch main %s\nexit\n' "$SID1" "$SID2" >"$STUB_DIR/actions"
"$CCA" -A alpha --allowedTools Bash Read --model opus --permission-mode plan -c "first prompt" 2>"$STUB_DIR/err"
log=$(cat "$STUB_DIR/log")
[[ -n ${DEBUG:-} ]] && printf "%s\n" "$log"
check "1st run on alpha with original args" grep -qF "account=alpha fd= envtok=$TOK_A tok= args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][-c][first prompt]" <<<"$log"
check "claude got SIGTERM on switch" grep -q "got TERM" <<<"$log"
check "nothing ran past the kill" bash -c '! grep -q "not killed" "$STUB_DIR/log"'
check "2nd run on beta resumes SID1, flags kept, prompt/-c dropped" grep -qF "account=beta fd= envtok=$TOK_B tok= args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][--resume][$SID1]" <<<"$log"
check "3rd run back on main resumes SID2, no token" grep -qF "account=main fd= envtok= tok= args=[--allowedTools][Bash][Read][--model][opus][--permission-mode][plan][--resume][$SID2]" <<<"$log"
check "exactly 3 runs" test "$(grep -c '^account=' <<<"$log")" = 3
check "launcher told the user" grep -qF "now on 'beta' — resuming session $SID1" "$STUB_DIR/err"
check "instance dir cleaned up" test -z "$(ls -A "$CCA_STATE_DIR/run")"

echo "hook"
mkdir -p "$CCA_STATE_DIR/run/fake"
echo $$ >"$CCA_STATE_DIR/run/fake/pid"
out=$(echo "{\"session_id\":\"$SID1\",\"transcript_path\":\"/p/$SID1.jsonl\"}" | CCA_INSTANCE=$CCA_STATE_DIR/run/fake "$CCA" hook session-start)
check "hook prints nothing" test -z "$out"
check "hook records session" test "$(cat "$CCA_STATE_DIR/run/fake/session")" = "$SID1"
echo "{\"session_id\":\"$SID2\",\"transcript_path\":\"/p/$SID1/subagents/a.jsonl\"}" | CCA_INSTANCE=$CCA_STATE_DIR/run/fake "$CCA" hook session-start
check "hook ignores subagent sessions" test "$(cat "$CCA_STATE_DIR/run/fake/session")" = "$SID1"
echo '{"session_id":"../../etc"}' | CCA_INSTANCE=$CCA_STATE_DIR/run/fake "$CCA" hook session-start
check "hook rejects non-uuid ids" test "$(cat "$CCA_STATE_DIR/run/fake/session")" = "$SID1"
mkdir -p "$STUB_DIR/elsewhere"
echo $$ >"$STUB_DIR/elsewhere/pid"
echo "{\"session_id\":\"$SID1\"}" | CCA_INSTANCE=$STUB_DIR/elsewhere "$CCA" hook session-start
check "hook ignores instance dirs outside the state dir" test ! -e "$STUB_DIR/elsewhere/session"
echo "{\"session_id\":\"$SID1\"}" | CCA_INSTANCE="$CCA_STATE_DIR/run/../../elsewhere" "$CCA" hook session-start
check "hook rejects .. in instance path" test ! -e "$STUB_DIR/elsewhere/session"
rm -rf "$CCA_STATE_DIR/run/fake"

echo "settings.json"
cat >"$CCA_SETTINGS_FILE" <<'J'
{"model":"opus","hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"rex session-start"}]}],"Stop":[{"hooks":[{"type":"command","command":"x"}]}]}}
J
"$CCA" install-hook 2>/dev/null
"$CCA" install-hook 2>/dev/null
check "install keeps other settings and hooks" jq -e '.model == "opus" and (.hooks.Stop | length) == 1 and .hooks.SessionStart[0].hooks[0].command == "rex session-start"' "$CCA_SETTINGS_FILE"
check "install is idempotent" jq -e '[.hooks.SessionStart[].hooks[].command | select(test("cca"))] | length == 1' "$CCA_SETTINGS_FILE"
check "settings.json stays 0600" test "$(stat -f %Lp "$CCA_SETTINGS_FILE")" = 600
"$CCA" uninstall-hook 2>/dev/null
check "uninstall removes only the cca hook" jq -e '(.hooks.SessionStart | length) == 1 and .hooks.SessionStart[0].hooks[0].command == "rex session-start" and .model == "opus"' "$CCA_SETTINGS_FILE"
echo '{not json' >"$CCA_SETTINGS_FILE"
check "refuses to edit invalid settings.json" bash -c '! "$CCA" install-hook 2>/dev/null && test "$(cat "$CCA_SETTINGS_FILE")" = "{not json"'

echo "secrets"
check "token never passed in security argv" bash -c '! grep -q "sk-ant" "$STUB_DIR/security-argv"'
"$CCA" remove beta 2>/dev/null
check "remove deletes Keychain item and entry" bash -c 'test ! -e "$STUB_DIR/kc/cca-account__beta" && ! grep -q "^beta" "$CCA_CONFIG_DIR/accounts"'
check "remove refuses main" bash -c '! "$CCA" remove main 2>/dev/null'

printf '\n%d passed, %d failed\n' "$pass" "$fail"
((fail == 0))
