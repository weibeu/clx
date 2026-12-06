# clx

Run Claude Code on several accounts and switch a running session to another
account without logging out. Your settings, skills, memory, MCP servers and
history stay the same. Only the account changes.

```sh
clx                 # start Claude Code
! clx use work2     # inside the session: continue the same conversation on work2
```

## Install

macOS only. Requires `claude` and `jq`.

```sh
git clone git@github.com:weibeu/clx.git
./clx/install.sh
```

This links `clx` into `~/.local/bin` and adds one `SessionStart` hook to
`~/.claude/settings.json`. The installer backs up `settings.json` first.

## Add an account

```sh
clx add work2
```

This runs `claude setup-token`. Sign in as that account in the browser, then
paste the token that gets printed. The token is valid for one year and is
stored in the macOS Keychain. Check that it works with `clx test work2`.

`main` is your normal `/login` account. clx doesn't touch it.

## Commands

```
clx [-A <account>] [claude args]   start Claude Code
! clx use <account>                switch this session to <account>
! clx next                         switch to the next account
! clx which                        show this session's account

clx ls                             list accounts and token expiry
clx add <name>                     add an account
clx remove <name>                  delete an account's token
clx test [<name>]                  send one small request to check an account
clx default [<name>]               show or set the default account
```

Use `clx -- <args>` to pass arguments that clash with clx commands. You can run
different accounts in different terminals at the same time.

## How it works

For accounts other than `main`, clx starts `claude` with that account's token
in `CLAUDE_CODE_OAUTH_TOKEN`. That variable takes priority over the Keychain
login.

The hook records the current session ID for each running clx session.

`clx use` stops Claude and starts it again on the new account with
`--resume <session id>`. Your flags, such as `--model`, are kept. Claude Code
reads its login only once, when it starts, so a restart is the only way to
change the account without going through `/login` and the browser.

## Limitations

- Switching restarts Claude, so do it when Claude is idle. Background tasks in
  that session are stopped.
- Token accounts can't use claude.ai connectors or Remote Control.
- The `main` login still expires about every 30 days, as it does without clx.
  Tokens last a year. clx warns 14 days before a token expires.

## Security

- Tokens are stored only in the Keychain. `~/.config/clx` holds account names
  and expiry dates.
- The token is set only in the environment of its own `claude` process. Claude
  Code removes it from the commands it runs, but other processes running as
  your user can still read it with `ps eww`. Those processes can read the
  Keychain too, so this doesn't widen access.
- `clx remove` deletes the stored token but doesn't revoke it.

## Tests

```sh
tests/run.sh
```

The tests use a fake `claude` and a fake Keychain, so they never touch real
credentials.

## Uninstall

```sh
clx uninstall-hook
for a in $(cut -f1 ~/.config/clx/accounts); do clx remove "$a"; done
rm ~/.local/bin/clx
rm -rf ~/.config/clx ~/.local/state/clx
```

## License

MIT
