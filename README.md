# clx

Use several Claude accounts with **one** Claude Code setup, and move a running
conversation from one account to another with a single command, without a browser
round-trip.

Only the account changes. Skills, settings, `CLAUDE.md`, memory, MCP servers, plugins
and session history all stay in `~/.claude`, shared by every account.

```text
clx                      # start Claude Code on your default account
# …account hits its usage limit…
! clx use work2          # ~3 s later: same conversation, now on work2
! clx use main           # and back
```

## How it works

| Account | Credential | Where it lives | Lifetime |
| --- | --- | --- | --- |
| `main` | your normal `/login` | macOS Keychain, `Claude Code-credentials` (clx never touches it) | ~30 days per login, as usual |
| any other | a [`claude setup-token`](https://code.claude.com/docs/en/authentication#generate-a-long-lived-token) | macOS Keychain, service `clx-account` | 1 year |

- **Launcher.** `clx` starts `claude` with the chosen account. For a token account it
  sets `CLAUDE_CODE_OAUTH_TOKEN` in that one process's environment. That variable
  [outranks the Keychain login](https://code.claude.com/docs/en/authentication#authentication-precedence),
  so the session uses that account while every other session keeps using its own.
  You can run different accounts in different terminals at the same time.
- **Session tracking.** A `SessionStart` hook records the live session ID for each `clx`
  instance. It fires on startup, `/resume`, `/clear` and compaction. It does nothing
  in sessions that `clx` didn't start.
- **Switching.** `! clx use <name>`, typed inside the session, records the target account
  and sends Claude `SIGTERM`. The conversation is already on disk. The launcher then
  starts Claude again on the new account with `--resume <same session id>`, keeping
  your flags such as `--model` and `--permission-mode` (the original prompt and
  `-c`/`-r` are dropped).

Why the restart? A running Claude Code session keeps its credential in memory and only
re-reads the Keychain when its own refresh fails, so there's no supported way to swap
the account underneath a live process (`/login` works, but always goes through the
browser). The restart takes a couple of seconds and costs nothing extra: prompt caches
are per account, so a first reply after any account change starts cold anyway.

## Install

Needs macOS, Claude Code, `jq` (built into macOS 15+), and a paid Claude plan on every
account.

```sh
git clone git@github.com:weibeu/clx.git ~/Projects/weibeu/clx
~/Projects/weibeu/clx/install.sh   # symlinks ~/.local/bin/clx, adds the hook
```

`install.sh` backs up `~/.claude/settings.json` before it adds the one hook entry, and
it changes nothing else in that file.

## Usage

```text
clx [-A <account>] [claude args…]   start Claude Code (default account unless -A)
clx -- <claude args…>               pass args that clash with clx commands

! clx use <account>                 inside a session: restart it on <account>, same conversation
! clx next                          same, cycling to the next account
! clx which                         account this session runs on

clx ls                              accounts, token expiry, default
clx add <name>                      save a 1-year token for another account (browser, once)
clx remove <name>                   delete a saved token from the Keychain
clx test [<name>]                   one tiny request to check an account works
clx default [<name>]                show / set the account new sessions start on
clx install-hook | uninstall-hook   manage the SessionStart hook
```

### Adding an account

```sh
clx add work2
```

1. `claude setup-token` opens the browser. Sign in as the account you want, then approve.
   If the browser is already signed in to a different Claude account, switch accounts
   there first.
2. Paste the printed token at the hidden prompt. It goes straight into the Keychain:
   never into a file, your shell history or a command line. `clx` then clears the screen
   and scrollback, because `setup-token` printed the token there.
3. Optionally, run `clx test work2` to check the account works.

Repeat about once a year. `clx` warns 14 days before a token expires.

### Tips

- `CLX_ACCOUNT` is set in every session `clx` starts, so a status line can show which
  account you're on.
- Print mode (`clx -A work2 -p "…"`) and subcommands (`clx -A work2 mcp list`) run once
  on that account, with no switching loop.
- Switch while Claude is idle, which it is once an account hits its limit. Background
  tasks or subagents running in that session are stopped by the restart.

## Limits of token accounts

`setup-token` tokens only carry inference access. While a session runs on one:

- claude.ai connectors and Remote Control aren't available. They are on `main`.
- `/status` shows `Auth token: CLAUDE_CODE_OAUTH_TOKEN` rather than an email address.

## Security

- **Storage.** Tokens are stored only in the macOS Keychain. The account list in
  `~/.config/clx/accounts` holds names and dates, never secrets. Per-instance state lives
  in `~/.local/state/clx/run/` with mode `0700`.
- **Who can see the token.** A token is only in the environment of the `claude` process
  it belongs to. Claude Code removes `CLAUDE_CODE_OAUTH_TOKEN` from the environment of
  the shell commands it runs. This was checked on Claude Code 2.1.337, where
  `! env | grep -c CLAUDE_CODE_OAUTH_TOKEN` printed `0`. Like any process environment,
  other processes running as your user can read it (`ps eww`). They could also read the
  Keychain item through `/usr/bin/security`, so that is the trust boundary, the same one
  your normal Claude login has.
- **`CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR` isn't used.** Passing the token through a
  pipe would hide it from `ps`. But when a Keychain login exists, Claude Code may quietly
  use that login for inference instead. Tests caught this: a session with an invalid
  piped token still got answers from the main account.
- **Hook.** The hook only writes UUID-shaped session IDs, only into
  `~/.local/state/clx/run/<instance>`, and prints nothing, so nothing enters Claude's
  context.
- **Leaked tokens.** `clx remove` deletes the stored copy, but a leaked token stays valid
  until it expires. Revoke it from that account's claude.ai settings.

## Tests

```sh
tests/run.sh   # offline: stub claude + stub Keychain, never touches real credentials
```

The tests cover the launcher, the passing of each account's credentials (including
removing an inherited token), the switch → `SIGTERM` → resume loop, argument rewriting,
hook input validation, settings.json merge/idempotency/uninstall, and keeping tokens out
of argv.

## Uninstall

```sh
clx uninstall-hook
for a in $(cut -f1 ~/.config/clx/accounts 2>/dev/null); do clx remove "$a"; done
rm ~/.local/bin/clx
rm -rf ~/.config/clx ~/.local/state/clx
```

## License

MIT
