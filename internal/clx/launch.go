package clx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// runOpts controls one run of Claude Code.
type runOpts struct {
	instance string    // the launcher instance, or "" outside the launch loop
	dir      string    // working directory, or "" for the current one
	stdin    io.Reader // nil: inherit
	stdout   io.Writer // nil: inherit
	stderr   io.Writer // nil: inherit
}

// claudePath finds the real Claude Code binary and refuses clx itself, which
// would happen if `claude` were made a link to clx.
func claudePath() (string, error) {
	p, err := exec.LookPath(cfg.ClaudeBin)
	if err != nil {
		return "", fmt.Errorf("cannot find Claude Code (%s) on PATH", cfg.ClaudeBin)
	}
	self, _ := os.Executable()
	if a, b := realpath(p), realpath(self); a != "" && a == b {
		return "", errors.New("`claude` points at clx itself; it must be the real Claude Code binary")
	}
	return p, nil
}

func realpath(p string) string {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	return r
}

// claudeEnv builds the environment for one Claude run on acct. For a token
// account it sets CLAUDE_CODE_OAUTH_TOKEN, which outranks the Keychain login,
// so only this process uses that account. Claude Code keeps the variable
// out of the commands it runs.
//
// CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR is deliberately not used: when a
// Keychain login exists, Claude Code may prefer that login for inference.
func claudeEnv(acct account, instance string) ([]string, error) {
	drop := []string{"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR", "CLX_ACCOUNT", "CLX_INSTANCE", "CLX_LAUNCHER_PID"}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(drop, k)
	})
	env = append(env, "CLX_ACCOUNT="+acct.Name, "CLX_LAUNCHER_PID="+strconv.Itoa(os.Getpid()))
	if instance != "" {
		env = append(env, "CLX_INSTANCE="+instance)
	}
	if !acct.isMain() {
		tok, err := kcGet(acct.Name)
		if err != nil {
			return nil, err
		}
		env = append(env, "CLAUDE_CODE_OAUTH_TOKEN="+tok)
	}
	return env, nil
}

func claudeCmd(ctx context.Context, acct account, args []string, o runOpts) (*exec.Cmd, error) {
	bin, err := claudePath()
	if err != nil {
		return nil, err
	}
	env, err := claudeEnv(acct, o.instance)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.Dir = o.dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if o.stdin != nil {
		cmd.Stdin = o.stdin
	}
	if o.stdout != nil {
		cmd.Stdout = o.stdout
	}
	if o.stderr != nil {
		cmd.Stderr = o.stderr
	}
	return cmd, nil
}

// runInteractive runs Claude attached to the terminal and returns its exit
// code. While it runs, clx stays out of the way: Ctrl-C and Ctrl-\ reach
// Claude from the terminal, and TERM/HUP sent to clx are passed on.
func runInteractive(acct account, args []string, instance string) (int, error) {
	cmd, err := claudeCmd(context.Background(), acct, args, runOpts{instance: instance})
	if err != nil {
		return 1, err
	}
	sigs := make(chan os.Signal, 4)
	// Notify, not Ignore: an ignored signal would stay ignored in Claude.
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		return 1, err
	}
	go func() {
		for s := range sigs {
			if s == syscall.SIGTERM || s == syscall.SIGHUP {
				cmd.Process.Signal(s)
			}
		}
	}()
	err = cmd.Wait()
	return exitCode(err), nil
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	return 1
}

// launch is `clx [-A account] [claude args…]`.
func launch(args []string) int {
	acctName := defaultAccount()
	for len(args) > 0 {
		switch a := args[0]; {
		case a == "-A" || a == "--account":
			if len(args) < 2 {
				fail("%s needs an account name", a)
				return 2
			}
			acctName, args = args[1], args[2:]
			continue
		case strings.HasPrefix(a, "--account="):
			acctName, args = strings.TrimPrefix(a, "--account="), args[1:]
			continue
		case a == "--":
			args = args[1:]
		}
		break
	}
	if acctName == bestKeyword {
		best, err := pickBest("", false)
		if err != nil {
			fail("%v", err)
			return 1
		}
		acctName = best
	}
	acct, err := mustAccount(acctName)
	if err != nil {
		fail("%v", err)
		return 2
	}
	if w := expiryWarning(acct, time.Now()); w != "" {
		warn("%s", w)
	}

	if isPassthrough(args) {
		rc, err := runInteractive(acct, args, "")
		if err != nil {
			fail("%v", err)
		}
		return rc
	}

	inst, err := newInstance()
	if err != nil {
		fail("cannot create the session state directory: %v", err)
		return 1
	}
	defer os.RemoveAll(inst)

	orig, current := args, args
	for {
		os.Remove(filepath.Join(inst, "switch"))
		if err := writeLine(filepath.Join(inst, "account"), acct.Name); err != nil {
			fail("%v", err)
			return 1
		}
		rc, err := runInteractive(acct, current, inst)
		if err != nil {
			fail("%v", err)
			return rc
		}
		next := readLine(filepath.Join(inst, "switch"))
		if next == "" {
			return rc
		}
		if acct, err = mustAccount(next); err != nil {
			fail("%v", err)
			return 1
		}
		restoreTerminal()
		current = relaunchArgs(helpSpec(), orig)
		auto := readLine(filepath.Join(inst, "continue"))
		os.Remove(filepath.Join(inst, "continue"))
		if sid := readLine(filepath.Join(inst, "session")); uuidRE.MatchString(sid) {
			current = append(current, "--resume", sid)
			if auto != "" { // switched by itself: tell the user, and Claude to go on
				warn("Auto-switch: %s", auto)
				current = append(current, continuePrompt)
			} else {
				success("Now on %s, resuming the same conversation", name(acct.Name))
			}
		} else {
			current = append(current, "--continue")
			warn("Now on %s, but the session id is unknown, so continuing the latest session here", name(acct.Name))
			hint("Is the hook installed? Run: clx install-hook")
		}
		if w := expiryWarning(acct, time.Now()); w != "" {
			warn("%s", w)
		}
	}
}

// restoreTerminal undoes whatever terminal modes Claude left behind when it
// was stopped for a switch.
func restoreTerminal() {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer tty.Close()
	cmd := exec.Command("stty", "sane")
	cmd.Stdin = tty
	_ = cmd.Run()
	// Leave the alternate screen, show the cursor, stop mouse/paste modes.
	fmt.Fprint(tty, "\x1b[?1049l\x1b[?25h\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?2004l")
}

// isPassthrough: one-shot uses of Claude that need no switching loop.
func isPassthrough(args []string) bool {
	for _, a := range args {
		switch a {
		case "-p", "--print", "-h", "--help", "-v", "--version":
			return true
		}
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return false
	}
	return slices.Contains(claudeSubcommands(), args[0])
}

func claudeHelp() string {
	bin, err := claudePath()
	if err != nil {
		return ""
	}
	out, _ := exec.Command(bin, "--help").Output()
	return string(out)
}

func claudeSubcommands() []string {
	var subs []string
	inCommands := false
	sc := bufio.NewScanner(strings.NewReader(claudeHelp()))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "Commands:") {
			inCommands = true
			continue
		}
		if inCommands && strings.HasPrefix(line, "  ") && len(line) > 2 && line[2] >= 'a' && line[2] <= 'z' {
			first := strings.Fields(line)[0]
			subs = append(subs, strings.Split(first, "|")...)
		}
	}
	return subs
}

// argKind says how many values an option takes.
type argKind int

const (
	kindNone   argKind = iota
	kindReq            // <value>
	kindOpt            // [value]
	kindVar            // <values...>
	kindOptVar         // [values...]
)

// helpSpec maps every option in `claude --help` to the values it takes.
func helpSpec() map[string]argKind {
	return parseHelpSpec(claudeHelp())
}

func parseHelpSpec(help string) map[string]argKind {
	spec := map[string]argKind{}
	inOptions := false
	sc := bufio.NewScanner(strings.NewReader(help))
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "Options:"):
			inOptions = true
			continue
		case strings.HasPrefix(line, "Commands:"):
			inOptions = false
		}
		// Option lines have exactly two spaces of indent; wrapped
		// description lines have many more.
		if !inOptions || !strings.HasPrefix(line, "  -") {
			continue
		}
		var flags []string
		kind := kindNone
	tokens:
		for tok := range strings.FieldsSeq(line) {
			tok = strings.TrimSuffix(tok, ",")
			if strings.HasPrefix(tok, "-") {
				flags = append(flags, tok)
				continue
			}
			switch {
			case strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, "...>"):
				kind = kindVar
			case strings.HasPrefix(tok, "<"):
				kind = kindReq
			case strings.HasPrefix(tok, "[") && strings.HasSuffix(tok, "...]"):
				kind = kindOptVar
			case strings.HasPrefix(tok, "["):
				kind = kindOpt
			}
			break tokens // the first non-flag word ends the option names
		}
		for _, f := range flags {
			spec[f] = kind
		}
	}
	return spec
}

// resumeFlags pick or create a conversation. They are dropped on relaunch,
// where clx adds its own --resume <session id>.
var resumeFlags = []string{"-c", "--continue", "-r", "--resume", "--session-id", "--fork-session", "--from-pr"}

// relaunchArgs returns args minus the initial prompt and minus the options
// that pick a conversation, so a relaunch keeps flags such as --model or
// --dangerously-skip-permissions.
func relaunchArgs(spec map[string]argKind, args []string) []string {
	out := []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return out // the rest is positional
		case strings.HasPrefix(a, "--") && strings.Contains(a, "="):
			flag, _, _ := strings.Cut(a, "=")
			if !slices.Contains(resumeFlags, flag) {
				out = append(out, a)
			}
			continue
		case len(a) < 2 || !strings.HasPrefix(a, "-"):
			continue // positional: the initial prompt
		}
		drop := slices.Contains(resumeFlags, a)
		keep := func(v string) {
			if !drop {
				out = append(out, v)
			}
		}
		keep(a)
		next := func() (string, bool) {
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
		switch spec[a] {
		case kindReq:
			if v, ok := next(); ok {
				keep(v)
				i++
			}
		case kindOpt:
			if v, ok := next(); ok && !strings.HasPrefix(v, "-") {
				keep(v)
				i++
			}
		case kindVar, kindOptVar:
			for {
				v, ok := next()
				if !ok || strings.HasPrefix(v, "-") {
					break
				}
				keep(v)
				i++
			}
		}
	}
	return out
}
