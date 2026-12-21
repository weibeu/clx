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

This builds `clx` into `~/.local/bin`, then adds two hooks (`SessionStart`
and `StopFailure`) and a status line to `~/.claude/settings.json`. The
installer backs up `settings.json` first, and it won't replace a status line
you already have. Run it again to upgrade.

## Add an account

```sh
clx add work
```

This runs `claude setup-token`. Sign in as that account in the browser, then
paste the token at the hidden prompt. The token is valid for one year and is
stored in the macOS Keychain.

`main` is your normal `/login` account. clx doesn't touch it.

## Share an account with another Mac

Move an account to another Mac running clx, end to end encrypted:

```sh
clx receive                     # on the receiving Mac: prints a one-time code
clx send work --to <code>       # on the Mac with the account: prints a message
clx receive <message>           # back on the receiving Mac: saves work
```

The code and the message are safe to send over any channel. The message is
encrypted with [age](https://github.com/FiloSottile/age) (post-quantum hybrid
keys) to a key whose private half never leaves the receiving Mac's Keychain.
That key lasts an hour and is deleted once used, so the message can't be
opened again. Both Macs show the same check code, such as `232A-BDB3-F94C`;
if they match, nobody swapped the code on the way. The token is never shown
on screen. `main` can't be sent, since it is the Mac's own Claude Code login.

## See what each account has left

<img src="docs/ls.svg" alt="clx ls: each account with how much of its weekly limit is left, when it resets or is back, best to use first" width="677">

- **LEFT** is how much of the account's weekly limit is left. The 5-hour
  limit only paces that: it shows up when it is nearly used up or hit.
- **NEXT** says when the weekly limit resets, or, for an account that is
  out, when it is back.
- Accounts are listed best to use first. Used-up ones follow, soonest back
  first.

Every `clx ls` checks each account now, in parallel, with one tiny request:
about $0.001 of that plan's usage, and a few seconds in all. `clx ls --cached`
skips the checks and shows the last known figures instantly; running
sessions keep those current through the status line. `clx ls --json` prints
the full detail, including each limit, for scripts.

The status line shows the same for the session it's in:

```
work · 55% left · resets in 3d 4h
```

### Which account is best

Usage you don't use by the weekly reset is lost. So clx ranks accounts by
the capacity they would otherwise lose: what is left, times the plan's size,
over the time until the weekly reset. Then:

- An account with plenty left (20% or more) that resets within a day is
  marked **use first**.
- Each other session already running on an account lowers it a little.
- An account whose 5-hour limit is nearly used up drops down, since it will
  stop soon.

### Switching accounts

Moving a session costs a cold start: the prompt cache belongs to the old
account, so the first request on the new one reads the whole conversation
again at full price. So clx moves a session only to an account with real
room (25% of its weekly limit, and 30% of its 5-hour limit if it has one),
and while your session's account still has that much, `clx ls` tells you to
stay.

- `! clx next` (or `! clx use best`) moves the session to the best account
  with room. `clx -A best` starts a new session on the best account.
- When the session's account runs low, the status line names where to go
  next: `work · 8% left · resets in 1d 0h · next: personal`.

### Auto-switch

Off until you give clx a queue:

```sh
clx queue personal team     # on a usage limit, move to personal, else team
clx queue                   # show it, and the last automatic switch
clx queue off
```

When a turn stops on a usage limit (or the account's subscription or token
stops working), clx checks that the limit is real and not a brief rate
limit, moves the session to the first queued account with room, and tells
Claude to continue the task. At most 3 automatic switches per 10 minutes.

### Plan sizes

60% left on a big plan is more than 60% left on a small one. Tell clx the
relative size of each account's plan, with your smallest plan as 1:

```sh
clx plan work 20       # work's plan is 20 times the smallest
clx plan               # every account's size and where it comes from
```

Without a size, clx measures one: each running session reports its cost and
the account's weekly percent, so clx works out how big each weekly limit is.
It needs about 5% of a week's usage seen in one session at a time.

## How it works

For accounts other than `main`, clx starts `claude` with that account's token
in `CLAUDE_CODE_OAUTH_TOKEN`. That variable takes priority over the Keychain
login. Usage counts against the account's plan, not API pricing.

The `SessionStart` hook records the current session ID for each running clx
session. The `StopFailure` hook does nothing unless a queue is set.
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
docs/demo.sh       # clx ls with made-up accounts (--shots redraws docs/ls.svg)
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
