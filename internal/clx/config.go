package clx

import (
	"os"
	"path/filepath"
)

// config holds every path and external program clx uses. Each one can be
// overridden through an environment variable, which the tests rely on.
type config struct {
	ConfigDir    string // account list and default account
	StateDir     string // running instances and usage snapshots
	ClaudeBin    string
	SecurityBin  string
	SettingsFile string // Claude Code user settings.json
	ClaudeJSON   string // Claude Code ~/.claude.json (main account profile)
	HookBin      string // path written into the hook and status line commands
	KCService    string // Keychain service name for saved tokens
}

func (c config) AccountsFile() string { return filepath.Join(c.ConfigDir, "accounts") }
func (c config) DefaultFile() string  { return filepath.Join(c.ConfigDir, "default") }
func (c config) RunDir() string       { return filepath.Join(c.StateDir, "run") }
func (c config) UsageDir() string     { return filepath.Join(c.StateDir, "usage") }

var cfg config

func loadConfig() {
	home, _ := os.UserHomeDir()
	xdg := func(name, fallback string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		return filepath.Join(home, fallback)
	}
	claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	settings := filepath.Join(home, ".claude", "settings.json")
	claudeJSON := filepath.Join(home, ".claude.json")
	if claudeDir != "" {
		settings = filepath.Join(claudeDir, "settings.json")
		claudeJSON = filepath.Join(claudeDir, ".claude.json")
	}
	cfg = config{
		ConfigDir:    envOr("CLX_CONFIG_DIR", filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "clx")),
		StateDir:     envOr("CLX_STATE_DIR", filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "clx")),
		ClaudeBin:    envOr("CLX_CLAUDE_BIN", "claude"),
		SecurityBin:  envOr("CLX_SECURITY_BIN", "/usr/bin/security"),
		SettingsFile: envOr("CLX_SETTINGS_FILE", settings),
		ClaudeJSON:   envOr("CLX_CLAUDE_JSON", claudeJSON),
		// A literal $HOME: the hook shell expands it, so settings.json stays portable.
		HookBin:   envOr("CLX_HOOK_BIN", "$HOME/.local/bin/clx"),
		KCService: envOr("CLX_KEYCHAIN_SERVICE", "clx-account"),
	}
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
