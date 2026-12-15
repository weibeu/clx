package clx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"charm.land/fang/v2"
	"charm.land/huh/v2"
	"charm.land/huh/v2/spinner"
	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"github.com/tidwall/gjson"
	"golang.org/x/term"
)

// Main runs clx and returns the exit code. Anything that is not a clx
// command starts Claude Code: `clx --model opus` is `claude --model opus`
// on the default account.
func Main(args []string, version string) int {
	loadConfig()
	if len(args) > 0 {
		// The hook and status line run on every session start and screen
		// update, so they skip the command framework entirely.
		switch args[0] {
		case "hook":
			return runHook(args[1:])
		case "statusline":
			return runStatusline()
		}
	}
	root := newRoot()
	if len(args) == 0 || !isCommand(root, args[0]) {
		return launch(args)
	}
	root.SetArgs(args)
	if err := fang.Execute(context.Background(), root, fang.WithVersion(version), fang.WithoutManpage(), fang.WithoutCompletions()); err != nil {
		return 1
	}
	return 0
}

// isCommand reports whether arg is a clx command (or help/version), as
// opposed to an argument for Claude Code.
func isCommand(root *cobra.Command, arg string) bool {
	switch arg {
	case "help", "-h", "--help", "-v", "--version", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return true
	}
	for _, c := range root.Commands() {
		if c.Name() == arg || slices.Contains(c.Aliases, arg) {
			return true
		}
	}
	return false
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "clx [-A account] [claude options]",
		Short: "Run Claude Code on several accounts and switch between them mid-session",
		Long: `Starts Claude Code on one of your accounts.

Inside a session, ` + "`! clx use <account>`" + ` moves the conversation to
another account: Claude restarts on it and resumes.

Anything that isn't a clx command goes to Claude Code, so
` + "`clx --model opus`" + ` is ` + "`claude --model opus`" + ` on the default account.

main is your normal Claude Code login. Other accounts are
1-year tokens from ` + "`claude setup-token`" + `, kept in the Keychain.`,
		Example: `# Start on the default account
clx

# Start on another account, with your usual flags
clx -A work --dangerously-skip-permissions

# Inside a session: continue this conversation on work
! clx use work

# See how much usage each account has left
clx ls`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddGroup(
		&cobra.Group{ID: "session", Title: "Inside a session (run as ! clx …)"},
		&cobra.Group{ID: "accounts", Title: "Accounts"},
		&cobra.Group{ID: "setup", Title: "Setup"},
	)
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetHelpCommandGroupID("setup")
	root.AddCommand(
		cmdUse(), cmdNext(), cmdWhich(),
		cmdLs(), cmdAdd(), cmdRemove(), cmdTest(), cmdDefault(),
		cmdCompletion(),
		cmdInstall("install-hook", "Add the SessionStart hook", func(bool) (bool, error) { return installHook() }),
		cmdInstall("uninstall-hook", "Remove the SessionStart hook", func(bool) (bool, error) { return uninstallHook() }),
		cmdInstall("install-statusline", "Add the status line (account and usage)", installStatusline),
		cmdInstall("uninstall-statusline", "Remove the status line", func(bool) (bool, error) { return uninstallStatusline() }),
	)
	return root
}

func accountNames(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	accts, _ := loadAccounts()
	var names []string
	for _, a := range accts {
		names = append(names, a.Name)
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

// ---------------------------------------------------------------- session --

func cmdUse() *cobra.Command {
	return &cobra.Command{
		Use:               "use <account>",
		Short:             "Move this session to another account",
		Long:              "Inside a session, `! clx use <account>` moves the conversation to\n<account>: Claude restarts on it and resumes.\n\nOutside a session it sets the account new sessions start on.",
		GroupID:           "session",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: accountNames,
		RunE:              func(_ *cobra.Command, args []string) error { return useAccount(args[0]) },
	}
}

func useAccount(target string) error {
	acct, err := mustAccount(target)
	if err != nil {
		return err
	}
	inst := currentInstance()
	if inst == "" {
		if err := setDefault(acct.Name); err != nil {
			return err
		}
		success("New clx sessions will start on %s", name(acct.Name))
		hint("To move a running session, type this inside it: ! clx use %s", acct.Name)
		return nil
	}
	cur := readLine(filepath.Join(inst, "account"))
	if cur == acct.Name {
		info("This session is already on %s", name(acct.Name))
		return nil
	}
	claudePID, ok := childOfAncestor(instancePID(inst))
	if !ok {
		return errors.New("cannot find this session's Claude process; run `clx use` as a ! command inside a clx session")
	}
	if w := expiryWarning(acct, time.Now()); w != "" {
		warn("%s", w)
	}
	if err := writeLine(filepath.Join(inst, "switch"), acct.Name); err != nil {
		return err
	}
	success("Switching from %s to %s. Claude restarts and resumes this conversation.", name(cur), name(acct.Name))
	return syscall.Kill(claudePID, syscall.SIGTERM)
}

func cmdNext() *cobra.Command {
	return &cobra.Command{
		Use:     "next",
		Short:   "Move this session to the next account",
		GroupID: "session",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			accts, err := loadAccounts()
			if err != nil {
				return err
			}
			if len(accts) < 2 {
				return errors.New("only one account is set up; add another with: clx add <name>")
			}
			cur := defaultAccount()
			if inst := currentInstance(); inst != "" {
				cur = readLine(filepath.Join(inst, "account"))
			}
			i := slices.IndexFunc(accts, func(a account) bool { return a.Name == cur })
			return useAccount(accts[(i+1)%len(accts)].Name)
		},
	}
}

func cmdWhich() *cobra.Command {
	return &cobra.Command{
		Use:     "which",
		Aliases: []string{"current"},
		Short:   "Print this session's account",
		GroupID: "session",
		Args:    cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			if inst := currentInstance(); inst != "" {
				fmt.Println(readLine(filepath.Join(inst, "account")))
				return
			}
			info("Not inside a clx session. New sessions start on:")
			fmt.Println(defaultAccount())
		},
	}
}

// --------------------------------------------------------------- accounts --

func cmdLs() *cobra.Command {
	var cached, legacyRefresh, asJSON bool
	c := &cobra.Command{
		Use:     "ls [account…]",
		Aliases: []string{"list", "usage"},
		Short:   "Accounts and how much usage each has left",
		Long: `List your accounts with how much usage each has left, which accounts are
out of usage and when each is back, and which accounts running sessions use.

Every run checks each account now, in parallel, with one tiny request
(about $0.001 of that plan's usage). --cached skips the checks and shows the
figures from the last check or from running sessions' status lines.`,
		GroupID:           "accounts",
		ValidArgsFunction: accountNames,
		RunE: func(_ *cobra.Command, args []string) error {
			if !cached {
				accts, err := selectAccounts(args)
				if err != nil {
					return err
				}
				if err := withSpinner(fmt.Sprintf("Checking %s…", plural(len(accts), "account")), func() { checkAll(accts) }); err != nil {
					return err
				}
			}
			rows, err := gatherRows()
			if err != nil {
				return err
			}
			if len(args) > 0 {
				rows = slices.DeleteFunc(rows, func(r lsRow) bool { return !slices.Contains(args, r.Account.Name) })
			}
			now := time.Now()
			sortByRoom(rows, now)
			if asJSON {
				out := make([]lsJSON, 0, len(rows))
				for _, r := range rows {
					out = append(out, toJSON(r, now))
				}
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}
			printOut(renderLs(rows, now, terminalWidth()))
			return nil
		},
	}
	c.Flags().BoolVarP(&cached, "cached", "c", false, "show the last known figures; send no requests")
	c.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	// -r used to turn checking on; checking is now the default.
	c.Flags().BoolVarP(&legacyRefresh, "refresh", "r", false, "")
	_ = c.Flags().MarkHidden("refresh")
	return c
}

func selectAccounts(names []string) ([]account, error) {
	accts, err := loadAccounts()
	if err != nil || len(names) == 0 {
		return accts, err
	}
	var out []account
	for _, n := range names {
		a, err := mustAccount(n)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// withSpinner runs fn with a spinner on an interactive terminal, and plainly
// otherwise.
func withSpinner(title string, fn func()) error {
	if !isTerminal(os.Stderr) {
		info("%s", title)
		fn()
		return nil
	}
	return spinner.New().Title(" " + title).WithOutput(os.Stderr).Action(fn).Run()
}

func cmdTest() *cobra.Command {
	return &cobra.Command{
		Use:               "test [account]",
		Short:             "Check an account works, show its usage",
		GroupID:           "accounts",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: accountNames,
		RunE: func(_ *cobra.Command, args []string) error {
			n := defaultAccount()
			if len(args) == 1 {
				n = args[0]
			}
			acct, err := mustAccount(n)
			if err != nil {
				return err
			}
			return testAccount(acct)
		},
	}
}

func testAccount(acct account) error {
	var u usageUpdate
	if err := withSpinner(fmt.Sprintf("Checking %s (one tiny request)…", acct.Name), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		u = checkAccount(ctx, acct)
		_ = saveUsage(acct.Name, u, time.Now())
	}); err != nil {
		return err
	}
	if u.Error != "" {
		return fmt.Errorf("account %s: %s", acct.Name, u.Error)
	}
	// The status line without its leading account name: "55% left · refills in 4h".
	usage := strings.TrimPrefix(statusLine(acct.Name, u.Windows, time.Now(), true), stBold.Render(acct.Name))
	usage = strings.TrimPrefix(usage, stDim.Render(" · "))
	if usage == "" {
		success("%s works", name(acct.Name))
	} else {
		success("%s works: %s", name(acct.Name), usage)
	}
	return nil
}

func cmdAdd() *cobra.Command {
	return &cobra.Command{
		Use:     "add <name>",
		Short:   "Add an account (browser once a year)",
		GroupID: "accounts",
		Args:    cobra.ExactArgs(1),
		RunE:    func(_ *cobra.Command, args []string) error { return addAccount(args[0]) },
	}
}

func addAccount(n string) error {
	if !validName(n) {
		return fmt.Errorf("invalid name %q: use a-z, 0-9, '.', '_' or '-' (at most 32), and not 'main'", n)
	}
	if !isTerminal(os.Stdin) || !isTerminal(os.Stderr) {
		return errors.New("clx add is interactive; run it in a terminal")
	}
	if _, exists := findAccount(n); exists {
		replace := false
		if err := huh.NewConfirm().Title(fmt.Sprintf("%s already exists. Replace its token?", n)).Value(&replace).Run(); err != nil || !replace {
			return err
		}
	}

	info("Step 1 of 2: a browser window opens. Sign in as the account to save as %s, then approve.", name(n))
	hint("If the browser is signed in to a different Claude account, switch accounts there first.")
	bin, err := claudePath()
	if err != nil {
		return err
	}
	if err := attachedCmd(bin, "setup-token").Run(); err != nil {
		return fmt.Errorf("claude setup-token failed: %w", err)
	}

	var tok string
	err = huh.NewInput().
		Title("Step 2 of 2: paste the token it printed").
		Description("It starts with sk-ant-oat01-. What you type is hidden.").
		EchoMode(huh.EchoModePassword).
		Value(&tok).
		Validate(func(s string) error {
			if !tokenRE.MatchString(strings.TrimSpace(s)) {
				return errors.New("that is not a setup-token (sk-ant-oat01-…)")
			}
			return nil
		}).
		Run()
	if err != nil {
		return err
	}
	tok = strings.TrimSpace(tok)
	if err := kcPut(n, tok); err != nil {
		return err
	}
	tok = ""

	now := time.Now()
	accts, err := loadAccounts()
	if err != nil {
		return err
	}
	accts = slices.DeleteFunc(accts, func(a account) bool { return a.Name == n })
	accts = append(accts, account{Name: n, Added: now, Expires: now.Add(tokenLifetime)})
	if err := saveAccounts(accts); err != nil {
		return err
	}

	// setup-token printed the token in this terminal: clear screen and scrollback.
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		fmt.Fprint(tty, "\x1b[H\x1b[2J\x1b[3J")
		tty.Close()
	}
	success("Saved %s. Its token is valid until %s.", name(n), now.Add(tokenLifetime).Format("Jan 2, 2006"))
	hint("The token was printed in this terminal, so the screen and scrollback were cleared.")

	check := true
	if err := huh.NewConfirm().Title("Check it now?").Description("Sends one tiny request on this account and shows its usage.").Value(&check).Run(); err == nil && check {
		a, _ := findAccount(n)
		return testAccount(a)
	}
	return nil
}

func cmdRemove() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:               "remove <account>",
		Aliases:           []string{"rm"},
		Short:             "Delete an account's token",
		GroupID:           "accounts",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: accountNames,
		RunE: func(_ *cobra.Command, args []string) error {
			n := args[0]
			if n == mainAccount {
				return errors.New("main is your normal Claude Code login; use /logout in Claude Code to remove it")
			}
			if _, err := mustAccount(n); err != nil {
				return err
			}
			if !yes {
				if !isTerminal(os.Stdin) {
					return errors.New("add --yes to remove without asking")
				}
				ok := false
				if err := huh.NewConfirm().
					Title(fmt.Sprintf("Remove %s?", n)).
					Description("Its token is deleted from the Keychain. Adding it back needs the browser.").
					Value(&ok).Run(); err != nil || !ok {
					return err
				}
			}
			if err := kcDelete(n); err != nil {
				warn("There was no Keychain item for %s", n)
			}
			accts, err := loadAccounts()
			if err != nil {
				return err
			}
			if err := saveAccounts(slices.DeleteFunc(accts, func(a account) bool { return a.Name == n })); err != nil {
				return err
			}
			if readLine(cfg.DefaultFile()) == n {
				_ = setDefault(mainAccount)
			}
			os.Remove(usagePath(n))
			os.Remove(strings.TrimSuffix(usagePath(n), ".json") + ".raw")
			success("Removed %s", name(n))
			hint("A copy of the token that leaked elsewhere stays valid until it expires; revoke it from that account's claude.ai settings.")
			return nil
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return c
}

func cmdDefault() *cobra.Command {
	return &cobra.Command{
		Use:               "default [account]",
		Short:             "Show or set the default account",
		GroupID:           "accounts",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: accountNames,
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				fmt.Println(defaultAccount())
				return nil
			}
			acct, err := mustAccount(args[0])
			if err != nil {
				return err
			}
			if err := setDefault(acct.Name); err != nil {
				return err
			}
			success("New clx sessions will start on %s", name(acct.Name))
			return nil
		},
	}
}

// attachedCmd runs a program on this terminal with no clx or account
// variables in its environment.
func attachedCmd(bin string, args ...string) *osexec.Cmd {
	cmd := osexec.Command(bin, args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(k, "CLAUDE_CODE_OAUTH_TOKEN") || strings.HasPrefix(k, "CLX_")
	})
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd
}

// terminalWidth is stdout's width in columns, or 0 when it is not a terminal.
func terminalWidth() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		return w
	}
	return 0
}

// printOut writes to stdout, dropping colors when it is not a terminal.
func printOut(s string) { lipgloss.Fprint(os.Stdout, s) }

// ------------------------------------------------------------------ setup --

func cmdCompletion() *cobra.Command {
	return &cobra.Command{
		Use:       "completion <zsh|bash|fish>",
		Short:     "Print a shell completion script",
		Long:      "Print a shell completion script. For zsh:\n\n  clx completion zsh > \"${fpath[1]}/_clx\"",
		GroupID:   "setup",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"zsh", "bash", "fish"},
		RunE: func(c *cobra.Command, args []string) error {
			root := c.Root()
			switch args[0] {
			case "zsh":
				return root.GenZshCompletion(os.Stdout)
			case "bash":
				return root.GenBashCompletionV2(os.Stdout, true)
			case "fish":
				return root.GenFishCompletion(os.Stdout, true)
			}
			return fmt.Errorf("unsupported shell %q: use zsh, bash or fish", args[0])
		},
	}
}

func cmdInstall(use, short string, fn func(force bool) (bool, error)) *cobra.Command {
	var force bool
	c := &cobra.Command{
		Use:     use,
		Short:   short,
		GroupID: "setup",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			changed, err := fn(force)
			if errors.Is(err, errOtherStatusline) {
				return fmt.Errorf("%s already has a status line; run `clx install-statusline --force` to replace it (a backup is kept)", cfg.SettingsFile)
			}
			if err != nil {
				return err
			}
			if changed {
				success("Updated %s (backup saved next to it)", cfg.SettingsFile)
			} else {
				info("Nothing to change in %s", cfg.SettingsFile)
			}
			return nil
		},
	}
	if use == "install-statusline" {
		c.Flags().BoolVar(&force, "force", false, "replace an existing status line")
	}
	return c
}

// ---------------------------------------------------------- hook, status --

// runHook is the SessionStart hook: it records the live session id of the
// clx instance it runs in. It fires on startup, /resume, /clear and
// compaction. It prints nothing: SessionStart output would enter Claude's
// context.
func runHook(args []string) int {
	if len(args) == 0 || args[0] != "session-start" {
		return 0
	}
	inst := os.Getenv("CLX_INSTANCE")
	if !instanceOK(inst) {
		return 0
	}
	input, _ := io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
	sid := gjson.GetBytes(input, "session_id").String()
	if !uuidRE.MatchString(sid) || strings.Contains(gjson.GetBytes(input, "transcript_path").String(), "/subagents/") {
		return 0
	}
	_ = writeLine(filepath.Join(inst, "session"), sid)
	return 0
}

// runStatusline prints the status line and records the usage Claude Code
// reports for this session's account.
func runStatusline() int {
	input, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	acct := statuslineAccount()
	rl := gjson.GetBytes(input, "rate_limits")
	windows := windowsFromStatusline(rl)
	fmt.Println(statusLine(acct, windows, time.Now(), os.Getenv("NO_COLOR") == ""))

	if len(windows) > 0 {
		raw := strings.TrimSuffix(usagePath(acct), ".json") + ".raw"
		if readLine(raw) != rl.Raw { // only write when something changed
			if saveUsage(acct, usageUpdate{Source: "session", Windows: windows}, time.Now()) == nil {
				_ = writeFileAtomic(raw, []byte(rl.Raw+"\n"), 0o600)
			}
		}
	}
	return 0
}

// statuslineAccount is the account of the session the status line belongs
// to. CLX_ACCOUNT alone is not proof: a `claude` started from inside a clx
// session inherits it but runs on main. So the status line must descend from
// the Claude process that clx launched.
func statuslineAccount() string {
	acct := os.Getenv("CLX_ACCOUNT")
	if acct == "" || !knownName(acct) {
		return mainAccount
	}
	launcher, _ := strconv.Atoi(os.Getenv("CLX_LAUNCHER_PID"))
	if launcher == 0 { // sessions started by the earlier shell version of clx
		if inst := os.Getenv("CLX_INSTANCE"); instanceOK(inst) {
			launcher = instancePID(inst)
		}
	}
	if !launchedBy(launcher) {
		return mainAccount
	}
	return acct
}
