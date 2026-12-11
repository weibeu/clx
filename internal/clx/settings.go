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

// hookCommand and statuslineCommand are the exact entries clx manages. They
// match the shell version of clx, so installing again is a no-op.
func hookCommand() string {
	return fmt.Sprintf(`[ -n "${CLX_INSTANCE:-}" ] && "%s" hook session-start 2>/dev/null; exit 0`, cfg.HookBin)
}

func statuslineCommand() string {
	return fmt.Sprintf(`"%s" statusline 2>/dev/null`, cfg.HookBin)
}

func isOurHook(cmd string) bool {
	return strings.Contains(cmd, "hook session-start") && strings.Contains(cmd, "clx")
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

// sessionStartWithout returns hooks.SessionStart minus clx's own entries,
// keeping every other group byte for byte.
func sessionStartWithout(b []byte) (groups []string) {
	gjson.GetBytes(b, "hooks.SessionStart").ForEach(func(_, group gjson.Result) bool {
		var kept []string
		removed := false
		group.Get("hooks").ForEach(func(_, h gjson.Result) bool {
			if isOurHook(h.Get("command").String()) {
				removed = true
			} else {
				kept = append(kept, h.Raw)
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

// installHook adds the SessionStart hook. It reports whether it changed
// anything.
func installHook() (bool, error) {
	b, err := readSettings()
	if err != nil {
		return false, err
	}
	want := hookCommand()
	present := false
	gjson.GetBytes(b, "hooks.SessionStart.#.hooks.#.command").ForEach(func(_, cmds gjson.Result) bool {
		cmds.ForEach(func(_, c gjson.Result) bool {
			present = present || c.String() == want
			return true
		})
		return true
	})
	if present {
		return false, nil
	}
	cmd, _ := json.Marshal(want)
	groups := append(sessionStartWithout(b), fmt.Sprintf(`{"hooks":[{"type":"command","command":%s,"timeout":5}]}`, cmd))
	out, err := sjson.SetRawBytes(b, "hooks.SessionStart", []byte("["+strings.Join(groups, ",")+"]"))
	if err != nil {
		return false, err
	}
	return true, writeSettings(out)
}

func uninstallHook() (bool, error) {
	b, err := readSettings()
	if err != nil {
		return false, err
	}
	found := false
	gjson.GetBytes(b, "hooks.SessionStart.#.hooks.#.command").ForEach(func(_, cmds gjson.Result) bool {
		cmds.ForEach(func(_, c gjson.Result) bool {
			found = found || isOurHook(c.String())
			return true
		})
		return true
	})
	if !found {
		return false, nil
	}
	groups := sessionStartWithout(b)
	var out []byte
	if len(groups) == 0 {
		out, err = sjson.DeleteBytes(b, "hooks.SessionStart")
		if err == nil && strings.TrimSpace(gjson.GetBytes(out, "hooks").Raw) == "{}" {
			out, err = sjson.DeleteBytes(out, "hooks")
		}
	} else {
		out, err = sjson.SetRawBytes(b, "hooks.SessionStart", []byte("["+strings.Join(groups, ",")+"]"))
	}
	if err != nil {
		return false, err
	}
	return true, writeSettings(out)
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
