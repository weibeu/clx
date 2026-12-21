# clx

Run Claude Code on several accounts. See how much each has left, and move a
running session to another account without logging out. Settings, skills,
memory and history stay the same.

<img src="docs/ls.svg" alt="clx ls: each account's weekly usage left, when it resets or is back, best first" width="618">

## Install

macOS. Needs Go and Claude Code.

```sh
git clone git@github.com:weibeu/clx.git && ./clx/install.sh
```

Installs `clx` to `~/.local/bin` and adds two hooks and a status line to
`~/.claude/settings.json` (backed up first). Run it again to upgrade.

## Use

```sh
clx add work            # add an account (browser once; token lasts a year)
clx                     # start Claude Code on the default account
clx -A best             # …or on the best account now
clx ls                  # what each account has left, best first
! clx next              # inside a session: move to the best account with room
! clx use work          # inside a session: move to work
```

`main` is your normal `/login`. Anything that isn't a clx command goes to
Claude Code, so `clx --model opus` is `claude --model opus`.

## Commands

```
clx [-A <account|best>] [options]   start Claude Code
! clx use <account|best>            move this session to another account
! clx next                          move this session to the best account with room
! clx which                         this session's account

clx ls [--cached] [--json]          accounts and what each has left
clx plan [<account> <name> <size>]  each account's plan (badge) and size
clx queue [<account>…|off]          auto-switch on a usage limit, in this order
clx add | remove | test <account>   manage accounts
clx send <account> --to <code>      encrypt an account for another Mac
clx receive [<message>]             receive one
clx default [<account>]             account new sessions start on
```

## How it picks accounts

- **LEFT** is the weekly limit. The 5-hour limit only shows when it's nearly
  used up or hit.
- Ranking: usage left × plan size, over the time to the weekly reset. Usage
  you don't use by the reset is lost, so 20%+ left with a reset within a day
  is marked **use first**.
- Accounts other sessions already use rank a little lower.
- Moving a session costs a cold start (the prompt cache stays with the old
  account), so clx only moves to accounts with 25%+ weekly and 30%+ 5-hour
  left, and tells you to stay while yours has that much.
- `clx ls` checks every account (one tiny request each, about $0.001).
  `--cached` shows the last figures; running sessions keep them current.

Name each account's plan to get a badge, and give it a size so accounts
compare fairly: `clx plan work ultra 20` means Ultra, 20 times your smallest
plan. Accounts on the same plan share the size. Without one, clx measures it
from your sessions' cost and weekly usage.

## Auto-switch

Off by default. `clx queue personal team` turns it on. When a turn stops on a
usage limit, clx confirms it, moves the session to the first queued account
with room, and tells Claude to continue. At most 3 switches per 10 minutes.

## Share an account with another Mac

```sh
clx receive                     # receiving Mac: prints a one-time code
clx send work --to <code>       # other Mac: prints an encrypted message
clx receive <message>           # receiving Mac: saves work
```

Both are safe to send over any channel. Encrypted with
[age](https://github.com/FiloSottile/age) to a key that stays in the
receiving Mac's Keychain, lasts an hour and works once. Both Macs show a check
code; if they match, nothing was swapped.

## Notes

- Switching restarts Claude: do it when it's idle.
- Token accounts can't use claude.ai connectors or Remote Control, and
  `/status` shows the `main` email. The status line shows the real account.
- Usage counts against each account's plan, not API pricing.
- Tokens live only in the Keychain. Each is passed to its own `claude`
  process as `CLAUDE_CODE_OAUTH_TOKEN`, which Claude Code keeps out of the
  commands it runs.
- `clx remove` deletes a token but doesn't revoke it.

## Development

Go, with [Cobra](https://github.com/spf13/cobra) and Charm's
[Fang](https://github.com/charmbracelet/fang),
[Lip Gloss](https://github.com/charmbracelet/lipgloss) and
[Huh](https://github.com/charmbracelet/huh).

```sh
go test ./...     # unit tests
tests/run.sh      # end-to-end, with a fake claude and Keychain
docs/demo.sh      # clx ls with made-up accounts (--shots redraws the image)
```

## Uninstall

```sh
clx uninstall-hook && clx uninstall-statusline
for a in $(cut -f1 ~/.config/clx/accounts); do clx remove --yes "$a"; done
rm ~/.local/bin/clx && rm -rf ~/.config/clx ~/.local/state/clx
```

MIT license.
