package clx

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/pretty"
	"github.com/tidwall/sjson"
)

// settings.json is edited in place: only the changed key is touched, key
// order is kept, and the file is re-indented the way Claude Code writes it.

// managedHook is one hook entry clx keeps in settings.json. Commands match
// the shell version of clx, so installing again is a no-op.
type managedHook struct {
	Event   string
	Matcher string
	Arg     string // what `clx hook` is called with
	Timeout int
}

// quotaErrors are the StopFailure errors after which another account helps.
const quotaErrors = "rate_limit|oauth_org_not_allowed|account_on_hold|billing_error|authentication_failed"

var managedHooks = []managedHook{
	{Event: "SessionStart", Arg: "session-start", Timeout: 5},
	{Event: "StopFailure", Matcher: quotaErrors, Arg: "stop-failure", Timeout: 10},
}

func (h managedHook) command() string {
	return fmt.Sprintf(`[ -n "${CLX_INSTANCE:-}" ] && "%s" hook %s 2>/dev/null; exit 0`, cfg.HookBin, h.Arg)
}

func (h managedHook) owns(cmd string) bool {
	return strings.Contains(cmd, "clx") && strings.Contains(cmd, "hook "+h.Arg)
}

func statuslineCommand() string {
	return fmt.Sprintf(`"%s" statusline 2>/dev/null`, cfg.HookBin)
}

func isOurStatusline(cmd string) bool {
	return strings.Contains(cmd, "clx") && strings.Contains(cmd, "statusline")
}

func readSettings() ([]byte, error) {
	b, err := os.ReadFile(cfg.SettingsFile)
	if os.IsNotExist(err) {
		return []byte("{}"), nil
	}
	if err != nil {
		return nil, err
	}
	if !gjson.ValidBytes(b) {
		return nil, fmt.Errorf("%s is not valid JSON; not touching it", cfg.SettingsFile)
	}
	return b, nil
}

func formatSettings(b []byte) []byte {
	return pretty.PrettyOptions(b, &pretty.Options{Width: 1, Indent: "  "})
}

// writeSettings backs up the current file (keeping the newest three
// backups), then replaces it atomically with mode 0600.
func writeSettings(b []byte) error {
	if err := os.MkdirAll(filepath.Dir(cfg.SettingsFile), 0o700); err != nil {
		return err
	}
	if old, err := os.ReadFile(cfg.SettingsFile); err == nil {
		backup := cfg.SettingsFile + ".clx-backup-" + time.Now().Format("20060102150405")
		if err := os.WriteFile(backup, old, 0o600); err != nil {
			return err
		}
		pruneBackups(3)
	}
	return writeFileAtomic(cfg.SettingsFile, formatSettings(b), 0o600)
}

func pruneBackups(keep int) {
	matches, _ := filepath.Glob(cfg.SettingsFile + ".clx-backup-*")
	slices.Sort(matches) // timestamps sort chronologically
	for len(matches) > keep {
		os.Remove(matches[0])
		matches = matches[1:]
	}
}

// groupsWithout returns hooks.<event> minus clx's own entries for it,
// keeping every other group byte for byte.
func groupsWithout(b []byte, h managedHook) (groups []string) {
	gjson.GetBytes(b, "hooks."+h.Event).ForEach(func(_, group gjson.Result) bool {
		var kept []string
		removed := false
		group.Get("hooks").ForEach(func(_, hk gjson.Result) bool {
			if h.owns(hk.Get("command").String()) {
				removed = true
			} else {
				kept = append(kept, hk.Raw)
			}
			return true
		})
		switch {
		case !removed:
			groups = append(groups, group.Raw)
		case len(kept) > 0:
			g, _ := sjson.SetRaw(group.Raw, "hooks", "["+strings.Join(kept, ",")+"]")
			groups = append(groups, g)
		}
		return true
	})
	return groups
}

// hookState reports whether h is installed exactly as clx wants it, and
// whether any entry of clx's for it is there at all.
func hookState(b []byte, h managedHook) (exact, any bool) {
	gjson.GetBytes(b, "hooks."+h.Event).ForEach(func(_, group gjson.Result) bool {
		group.Get("hooks").ForEach(func(_, hk gjson.Result) bool {
			cmd := hk.Get("command").String()
			if h.owns(cmd) {
				any = true
				exact = exact || (cmd == h.command() && group.Get("matcher").String() == h.Matcher)
			}
			return true
		})
		return true
	})
	return exact, any
}

// installHook adds clx's hooks. It reports whether it changed anything.
func installHook() (bool, error) {
	b, err := readSettings()
	if err != nil {
		return false, err
	}
	changed := false
	for _, h := range managedHooks {
		if exact, _ := hookState(b, h); exact {
			continue
		}
		cmd, _ := json.Marshal(h.command())
		entry := fmt.Sprintf(`{"hooks":[{"type":"command","command":%s,"timeout":%d}]}`, cmd, h.Timeout)
		if h.Matcher != "" {
			m, _ := json.Marshal(h.Matcher)
			entry = fmt.Sprintf(`{"matcher":%s,"hooks":[{"type":"command","command":%s,"timeout":%d}]}`, m, cmd, h.Timeout)
		}
		groups := append(groupsWithout(b, h), entry)
		if b, err = sjson.SetRawBytes(b, "hooks."+h.Event, []byte("["+strings.Join(groups, ",")+"]")); err != nil {
			return false, err
		}
		changed = true
	}
	if !changed {
		return false, nil
	}
	return true, writeSettings(b)
}

func uninstallHook() (bool, error) {
	b, err := readSettings()
	if err != nil {
		return false, err
	}
	changed := false
	for _, h := range managedHooks {
		if _, any := hookState(b, h); !any {
			continue
		}
		groups := groupsWithout(b, h)
		if len(groups) == 0 {
			b, err = sjson.DeleteBytes(b, "hooks."+h.Event)
		} else {
			b, err = sjson.SetRawBytes(b, "hooks."+h.Event, []byte("["+strings.Join(groups, ",")+"]"))
		}
		if err != nil {
			return false, err
		}
		changed = true
	}
	if !changed {
		return false, nil
	}
	if h := gjson.GetBytes(b, "hooks"); h.IsObject() && len(h.Map()) == 0 {
		if b, err = sjson.DeleteBytes(b, "hooks"); err != nil {
			return false, err
		}
	}
	return true, writeSettings(b)
}

var errOtherStatusline = errors.New("settings.json already has a status line")

func installStatusline(force bool) (bool, error) {
	b, err := readSettings()
	if err != nil {
		return false, err
	}
	want := statuslineCommand()
	cur := gjson.GetBytes(b, "statusLine")
	if cur.Get("command").String() == want {
		return false, nil
	}
	if cur.Exists() && !isOurStatusline(cur.Get("command").String()) && !force {
		return false, errOtherStatusline
	}
	cmd, _ := json.Marshal(want)
	out, err := sjson.SetRawBytes(b, "statusLine", fmt.Appendf(nil, `{"type":"command","command":%s}`, cmd))
	if err != nil {
		return false, err
	}
	return true, writeSettings(out)
}

func uninstallStatusline() (bool, error) {
	b, err := readSettings()
	if err != nil {
		return false, err
	}
	if !isOurStatusline(gjson.GetBytes(b, "statusLine.command").String()) {
		return false, nil
	}
	out, err := sjson.DeleteBytes(b, "statusLine")
	if err != nil {
		return false, err
	}
	return true, writeSettings(out)
}
