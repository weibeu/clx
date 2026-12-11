# clx

Run Claude Code on several accounts, see how much usage each one has left,
and move a running session to another account without logging out. Your
settings, skills, memory, MCP servers and history stay the same. Only the
account changes.

```sh
clx                  # start Claude Code
! clx use work       # inside the session: continue the same conversation on work
clx ls               # how much each account has left
```

## Install

macOS only. Requires Go and Claude Code.

```sh
git clone git@github.com:weibeu/clx.git
./clx/install.sh
```

This builds `clx` into `~/.local/bin`, then adds a `SessionStart` hook and a
status line to `~/.claude/settings.json`. The installer backs up
`settings.json` first, and it won't replace a status line you already have.
Run it again to upgrade.

## Add an account

```sh
clx add work
```

This runs `claude setup-token`. Sign in as that account in the browser, then
paste the token at the hidden prompt. The token is valid for one year and is
stored in the macOS Keychain.

`main` is your normal `/login` account. clx doesn't touch it.

## See what each account has left

```
$ clx ls

ACCOUNT      5-HOUR LEFT                 WEEKLY LEFT                     UPDATED    NOTES
──────────────────────────────────────────────────────────────────────────────────────────────
  main       —                            82%  ▰▰▰▰▰▱  Tue 17:30         2m ago     default
▸ work        24%  ▰▱▱▱▱▱  14:30           61%  ▰▰▰▰▱▱  Sat 09:00         just now   ● 2 sessions
  personal   limit until 11:40    60%  ▰▰▰▰▱▱  Sun 17:30         1h ago
  side       —                           limit until Mon 19:30   just now

  ▸ this session · main is your /login (you@example.com)
  Most room left: main. Switch a session with ! clx use main
```

Running sessions keep these numbers current through the status line, at no
cost. `clx ls -r` checks every account now by sending one tiny request on
each, about $0.001 of that plan's usage. `clx ls --json` prints the same data
for scripts.

The status line shows the same thing for the session it's in:

```
work │ 5h 24% left · 14:30 │ 7d 61% left · Sat 09:00
```

## Commands

```
clx [-A <account>] [claude options]   start Claude Code
! clx use <account>                   move this session to <account>
! clx next                            move this session to the next account
! clx which                           show this session's account

clx ls [-r] [--json]                  accounts and how much each has left
clx add <name>                        add an account
clx remove <name>                     delete an account's token (alias: rm)
clx test [<name>]                     check an account works
clx default [<name>]                  show or set the default account
clx install-hook | uninstall-hook
clx install-statusline [--force] | uninstall-statusline
```

Anything that isn't a clx command goes to Claude Code, so
`clx --dangerously-skip-permissions` is `claude --dangerously-skip-permissions`
on the default account. Use `clx -- <args>` for arguments that clash with clx
commands, such as `clx -- --help`. You can run different accounts in different
terminals at the same time.

## How it works

For accounts other than `main`, clx starts `claude` with that account's token
in `CLAUDE_CODE_OAUTH_TOKEN`. That variable takes priority over the Keychain
login. Usage counts against the account's plan, not API pricing.

The hook records the current session ID for each running clx session.
`clx use` stops Claude and starts it again on the new account with
`--resume <session id>`, keeping your flags. Claude Code reads its login only
once, when it starts, so a restart is the only way to change the account
without going through `/login` and the browser.

Usage figures come from Claude Code itself. The status line receives them on
every update, and `claude -p` reports them after a request. Claude's usage API
isn't an option, because setup-tokens lack the scope it requires.

## Limitations

- Switching restarts Claude, so do it when Claude is idle. Background tasks in
  that session are stopped.
- Token accounts can't use claude.ai connectors or Remote Control.
- On token accounts, Claude Code still shows the `main` email in `/status`.
  The status line and `! clx which` show the real account.
- The `main` login still expires about every 30 days, as it does without clx.
  Tokens last a year. clx warns 14 days before a token expires.

## Security

- Tokens are stored only in the Keychain. `~/.config/clx` holds account names
  and expiry dates. `~/.local/state/clx` holds running sessions and usage
  figures, with mode 0700.
- The token is set only in the environment of its own `claude` process. Claude
  Code removes it from the commands it runs, but other processes running as
  your user can still read it with `ps eww`. Those processes can read the
  Keychain too, so this doesn't widen access.
- `clx remove` deletes the stored token but doesn't revoke it.

## Development

Built with [Cobra](https://github.com/spf13/cobra) and Charm's
[Fang](https://github.com/charmbracelet/fang),
[Lip Gloss](https://github.com/charmbracelet/lipgloss) and
[Huh](https://github.com/charmbracelet/huh).

```sh
go test ./...      # unit tests
tests/run.sh       # end-to-end, against a fake claude and a fake Keychain
```

## Uninstall

```sh
clx uninstall-hook
clx uninstall-statusline
for a in $(cut -f1 ~/.config/clx/accounts); do clx remove --yes "$a"; done
rm ~/.local/bin/clx
rm -rf ~/.config/clx ~/.local/state/clx
```

## License

MIT
