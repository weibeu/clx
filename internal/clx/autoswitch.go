package clx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tidwall/gjson"
)

// Switching accounts mid-session is not free: the prompt cache belongs to
// the old account, so the first request on the new one re-reads the whole
// conversation at full price. So a switch should go to an account with
// enough room that another switch is far off.
const (
	switchMinLeft  = 25 // weekly percent a switch target should have left
	switchMinShort = 30 // and 5-hour percent, if the account has that limit
)

// worthSwitching: usable now, with room for a long stretch of work.
func worthSwitching(st standing) bool {
	return st.Group == groupUsable && st.Left >= switchMinLeft && (!st.Short.Known || st.Short.Left >= switchMinShort)
}

// roomy: the account the session is on has enough left to stay.
func roomy(st standing) bool { return worthSwitching(st) }

// switchTarget picks the account to move a session to from current. With a
// queue, accounts are tried in its order, starting after current; without
// one, best ranked first. It takes the first with enough room, or failing
// that the usable account with the most capacity left.
func switchTarget(rows []lsRow, now time.Time, current string, queue []string) (lsRow, bool) {
	var order []lsRow
	if len(queue) > 0 {
		byName := map[string]lsRow{}
		for _, r := range rows {
			byName[r.Account.Name] = r
		}
		start := slices.Index(queue, current) + 1 // 0 when current is not queued
		for k := range queue {
			if r, ok := byName[queue[(start+k)%len(queue)]]; ok {
				order = append(order, r)
			}
		}
	} else {
		order = slices.Clone(rows)
		sortByStanding(order, now)
	}
	for _, r := range order {
		if r.Account.Name != current && worthSwitching(standingOf(r, now)) {
			return r, true
		}
	}
	var best lsRow
	most, found := 0.0, false
	for _, r := range order {
		st := standingOf(r, now)
		if room := st.Left * max(r.Size.Size, 1); r.Account.Name != current && st.Group == groupUsable && room > most {
			best, most, found = r, room, true
		}
	}
	return best, found
}

// --------------------------------------------------------------- queue ----

func queueFile() string { return filepath.Join(cfg.ConfigDir, "queue") }

// loadQueue is the auto-switch order; empty means auto-switch is off.
func loadQueue() []string {
	b, err := os.ReadFile(queueFile())
	if err != nil {
		return nil
	}
	var q []string
	for _, n := range strings.Fields(string(b)) {
		if _, ok := findAccount(n); ok && !slices.Contains(q, n) {
			q = append(q, n)
		}
	}
	return q
}

func saveQueue(q []string) error {
	if len(q) == 0 {
		err := os.Remove(queueFile())
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := ensurePrivateDir(cfg.ConfigDir); err != nil {
		return err
	}
	return writeFileAtomic(queueFile(), []byte(strings.Join(q, "\n")+"\n"), 0o600)
}

// ---------------------------------------------------------- auto-switch ---

// continuePrompt is sent after an automatic switch, so a long task goes on
// without anyone typing.
const continuePrompt = "The previous account hit a usage limit, so this session moved to another account. Continue the task where you left off."

const (
	autoSwitchWindow = 10 * time.Minute
	autoSwitchMax    = 3 // switches per window, so a bad run cannot ping-pong
)

func autoLogPath() string { return filepath.Join(cfg.StateDir, "autoswitch.log") }

func autoLog(format string, a ...any) {
	if ensurePrivateDir(cfg.StateDir) != nil {
		return
	}
	f, err := os.OpenFile(autoLogPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, a...))
}

// runStopFailure is the StopFailure hook: a turn just ended on an API
// error. With a queue set and the error being about this account (a usage
// limit, billing, a rejected token), it starts a worker in the background to
// move the session on, and returns at once.
func runStopFailure() int {
	inst := os.Getenv("CLX_INSTANCE")
	if !instanceOK(inst) || len(loadQueue()) == 0 {
		return 0
	}
	input, _ := io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
	errType := gjson.GetBytes(input, "error").String()
	if !slices.Contains(strings.Split(quotaErrors, "|"), errType) {
		return 0
	}
	claudePID, ok := childOfAncestor(instancePID(inst))
	if !ok {
		return 0
	}
	self, err := os.Executable()
	if err != nil {
		return 0
	}
	// Detached, in its own session: the worker outlives this hook and is
	// not stopped along with Claude.
	cmd := exec.Command(self, "hook", "auto-switch", inst, strconv.Itoa(claudePID), errType)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
	return 0
}

// runAutoSwitch is the worker: confirm the account is really out (a
// "rate_limit" can also be a brief throttle), pick the next queued account
// with enough room, and switch, asking Claude to continue.
func runAutoSwitch(args []string) int {
	if len(args) != 3 || !instanceAlive(args[0]) {
		return 0
	}
	inst, errType := args[0], args[2]
	claudePID, err := strconv.Atoi(args[1])
	if err != nil || claudePID <= 1 {
		return 0
	}
	if err := autoSwitch(inst, claudePID, errType); err != nil {
		autoLog("not switching: %v", err)
	}
	return 0
}

func autoSwitch(inst string, claudePID int, errType string) error {
	cur := readLine(filepath.Join(inst, "account"))
	queue := loadQueue()
	if len(queue) == 0 {
		return errors.New("auto-switch is off")
	}
	if recentAutoSwitches(inst) >= autoSwitchMax {
		return fmt.Errorf("already switched %d times in %s", autoSwitchMax, autoSwitchWindow)
	}
	accts, err := loadAccounts()
	if err != nil {
		return err
	}
	if errType == "rate_limit" { // confirm with a check: is the limit really hit?
		if a, ok := findAccount(cur); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			u := checkAccount(ctx, a)
			cancel()
			_ = saveUsage(a.Name, u, time.Now())
			st := standingOf(lsRow{Account: a, Usage: loadSnapshot(a.Name)}, time.Now())
			if st.Group == groupUsable && u.Error == "" {
				return fmt.Errorf("%s still has usage (%.0f%% left): the error was a brief rate limit", cur, st.Left)
			}
		}
	}
	var check []account
	for _, a := range accts {
		if a.Name != cur && slices.Contains(queue, a.Name) {
			check = append(check, a)
		}
	}
	checkAll(check)
	rows, err := gatherRows()
	if err != nil {
		return err
	}
	now := time.Now()
	target, ok := switchTarget(rows, now, cur, queue)
	if !ok {
		return fmt.Errorf("no queued account has usage left (queue: %s)", strings.Join(queue, " → "))
	}
	st := standingOf(target, now)
	reason := map[string]string{
		"rate_limit": "hit a usage limit", "oauth_org_not_allowed": "lost its subscription",
		"account_on_hold": "is on hold", "billing_error": "has a billing problem", "authentication_failed": "had its token rejected",
	}[errType]
	note := fmt.Sprintf("%s %s; switched to %s (%.0f%% left)", cur, reason, target.Account.Name, st.Left)
	if err := writeLine(filepath.Join(inst, "continue"), note); err != nil {
		return err
	}
	if err := writeLine(filepath.Join(inst, "switch"), target.Account.Name); err != nil {
		return err
	}
	recordAutoSwitch(inst)
	autoLog("%s", note)
	return syscall.Kill(claudePID, syscall.SIGTERM)
}

func recentAutoSwitches(inst string) int {
	n := 0
	for _, line := range strings.Split(readAll(filepath.Join(inst, "autoswitched")), "\n") {
		if t, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64); err == nil && time.Since(time.Unix(t, 0)) < autoSwitchWindow {
			n++
		}
	}
	return n
}

func recordAutoSwitch(inst string) {
	f, err := os.OpenFile(filepath.Join(inst, "autoswitched"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, time.Now().Unix())
}

func readAll(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// lastAutoSwitch is the newest line of the auto-switch log.
func lastAutoSwitch() string {
	lines := strings.Split(strings.TrimSpace(readAll(autoLogPath())), "\n")
	return lines[len(lines)-1]
}
