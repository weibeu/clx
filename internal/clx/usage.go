package clx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

// Usage comes from what Claude Code itself reports for the credential a
// session runs on: the status line receives it on every update, and a
// one-off `claude -p` emits it as a rate_limit_event. Claude's usage API
// is no option for token accounts: setup-tokens lack the user:profile
// scope it requires.
//
// One snapshot per account lives in $STATE/usage/<account>.json.

// window is one rate-limit window, e.g. five_hour or seven_day.
type window struct {
	Used     *float64 `json:"used,omitempty"`      // percent used, 0–100
	ResetsAt int64    `json:"resets_at,omitempty"` // unix seconds
	Status   string   `json:"status,omitempty"`    // allowed | allowed_warning | rejected
	At       int64    `json:"at"`                  // when this window was last seen
}

type snapshot struct {
	Account string            `json:"account"`
	At      int64             `json:"at"`     // last update of any kind
	Source  string            `json:"source"` // session | check
	Status  string            `json:"status,omitempty"`
	Overage string            `json:"overage,omitempty"` // extra usage: allowed | rejected
	Error   string            `json:"error,omitempty"`   // last check failed with this
	Windows map[string]window `json:"windows,omitempty"`
}

type usageUpdate struct {
	Source  string
	Status  string
	Overage string
	Error   string
	Windows map[string]window
}

func usagePath(acct string) string { return filepath.Join(cfg.UsageDir(), acct+".json") }

func loadSnapshot(acct string) *snapshot {
	if !knownName(acct) {
		return nil
	}
	b, err := os.ReadFile(usagePath(acct))
	if err != nil {
		return nil
	}
	var s snapshot
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	return &s
}

// saveUsage merges an update into the account's snapshot. Windows the
// update does not mention are kept: each carries its own reset time.
func saveUsage(acct string, u usageUpdate, now time.Time) error {
	if !knownName(acct) {
		return errors.New("bad account name")
	}
	if err := ensurePrivateDir(cfg.StateDir); err != nil {
		return err
	}
	if err := ensurePrivateDir(cfg.UsageDir()); err != nil {
		return err
	}
	s := loadSnapshot(acct)
	if s == nil {
		s = &snapshot{Account: acct}
	}
	if s.Windows == nil {
		s.Windows = map[string]window{}
	}
	ts := now.Unix()
	for k, w := range u.Windows {
		w.At = ts
		s.Windows[k] = w
	}
	s.At, s.Source, s.Error = ts, u.Source, u.Error
	if u.Status != "" || u.Error == "" {
		s.Status = u.Status
	}
	if u.Overage != "" {
		s.Overage = u.Overage
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(usagePath(acct), append(b, '\n'), 0o600)
}

// windowsFromStatusline reads the rate_limits object Claude Code passes to
// a status line command.
func windowsFromStatusline(rl gjson.Result) map[string]window {
	out := map[string]window{}
	rl.ForEach(func(k, v gjson.Result) bool {
		if !v.IsObject() || !v.Get("used_percentage").Exists() {
			return true
		}
		used := v.Get("used_percentage").Float()
		out[k.String()] = window{Used: &used, ResetsAt: v.Get("resets_at").Int()}
		return true
	})
	return out
}

// updateFromRateLimitInfo reads the rate_limit_info of a rate_limit_event
// from `claude -p --output-format stream-json`.
func updateFromRateLimitInfo(info gjson.Result) usageUpdate {
	u := usageUpdate{
		Source:  "check",
		Status:  info.Get("status").String(),
		Overage: info.Get("overageStatus").String(),
		Windows: map[string]window{},
	}
	info.Get("unifiedWindows").ForEach(func(k, v gjson.Result) bool {
		w := window{ResetsAt: v.Get("resetsAt").Int(), Status: v.Get("status").String()}
		if ut := v.Get("utilization"); ut.Exists() {
			used := ut.Float() * 100
			w.Used = &used
		}
		u.Windows[k.String()] = w
		return true
	})
	// Older shape: only the window that the status is about.
	if len(u.Windows) == 0 && info.Get("rateLimitType").Exists() {
		w := window{ResetsAt: info.Get("resetsAt").Int(), Status: u.Status}
		if ut := info.Get("utilization"); ut.Exists() {
			used := ut.Float() * 100
			w.Used = &used
		}
		u.Windows[info.Get("rateLimitType").String()] = w
	}
	return u
}

const errLimitReached = "usage limit reached"

// friendlyError turns what a failed check said into one short line.
func friendlyError(code, text, acct string) string {
	switch code {
	case "oauth_org_not_allowed":
		return "subscription unavailable (payment past due?)"
	case "authentication_failed", "invalid_token", "oauth_token_invalid":
		return "token rejected; run: clx add " + acct
	case "rate_limit":
		return errLimitReached
	case "billing_error":
		return "billing problem on this account"
	}
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "payment") || strings.Contains(low, "subscription"):
		return "subscription unavailable (payment past due?)"
	case strings.Contains(low, "401") || strings.Contains(low, "invalid") && strings.Contains(low, "token"):
		return "token rejected; run: clx add " + acct
	case strings.Contains(low, "limit"):
		return errLimitReached
	}
	text = strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
	if len(text) > 70 {
		text = text[:67] + "…"
	}
	if text == "" {
		text = "check failed"
	}
	return text
}

// probeArgs is the smallest useful request: Haiku, no MCP servers, no user
// settings or plugins, nothing saved. It costs about $0.001 of plan usage.
var probeArgs = []string{
	"-p", "Reply with exactly: OK", "--model", "haiku",
	"--no-session-persistence", "--output-format", "stream-json", "--verbose",
	"--strict-mcp-config", "--setting-sources", "project", "--disable-slash-commands",
}

// checkAccount sends one tiny request on acct and records the limits that
// come back, or the error.
func checkAccount(ctx context.Context, acct account) usageUpdate {
	u := usageUpdate{Source: "check"}
	dir, err := os.MkdirTemp("", "clx-check-")
	if err != nil {
		u.Error = err.Error()
		return u
	}
	defer os.RemoveAll(dir)
	var stdout, stderr bytes.Buffer
	cmd, err := claudeCmd(ctx, acct, probeArgs, runOpts{dir: dir, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr})
	if err != nil {
		u.Error = err.Error()
		return u
	}
	runErr := cmd.Run()

	var info gjson.Result
	var errCode, errText string
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 0, 1<<20), 8<<20)
	for sc.Scan() {
		ev := gjson.ParseBytes(sc.Bytes())
		switch ev.Get("type").String() {
		case "rate_limit_event":
			info = ev.Get("rate_limit_info")
		case "assistant":
			if c := ev.Get("error").String(); c != "" {
				errCode = c
			}
		case "result":
			if ev.Get("is_error").Bool() {
				errText = ev.Get("result").String()
			}
		}
	}
	if info.Exists() {
		got := updateFromRateLimitInfo(info)
		u.Status, u.Overage, u.Windows = got.Status, got.Overage, got.Windows
	}
	switch {
	case errCode != "" || errText != "":
		u.Error = friendlyError(errCode, errText, acct.Name)
	case ctx.Err() != nil:
		u.Error = "timed out"
	case runErr != nil && !info.Exists():
		u.Error = friendlyError("", strings.TrimSpace(stderr.String()), acct.Name)
	}
	return u
}

// checkAll checks the given accounts in parallel and saves the results.
func checkAll(accts []account) map[string]usageUpdate {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	results := map[string]usageUpdate{}
	for _, a := range accts {
		wg.Go(func() {
			u := checkAccount(ctx, a)
			_ = saveUsage(a.Name, u, time.Now())
			mu.Lock()
			results[a.Name] = u
			mu.Unlock()
		})
	}
	wg.Wait()
	return results
}
