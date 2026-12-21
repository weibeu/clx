package clx

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/tidwall/gjson"
)

func setup(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLX_CONFIG_DIR", filepath.Join(dir, "config"))
	t.Setenv("CLX_STATE_DIR", filepath.Join(dir, "state"))
	t.Setenv("CLX_SETTINGS_FILE", filepath.Join(dir, "claude", "settings.json"))
	t.Setenv("CLX_CLAUDE_JSON", filepath.Join(dir, "claude.json"))
	t.Setenv("CLX_HOOK_BIN", "$HOME/.local/bin/clx")
	loadConfig()
	return dir
}

const helpText = `Usage: claude [options] [command] [prompt]

Options:
  --add-dir <directories...>            More directories
  --allowedTools, --allowed-tools <tools...>
  -c, --continue                        Continue the most recent conversation
                                        --resume <session-id>, continues that
  -d, --debug [filter]                  Enable debug mode
  --dangerously-skip-permissions        Bypass all permission checks
  --fork-session                        When resuming, create a new session ID
  --model <model>                       Model for the current session
  -p, --print                           Print response and exit
  -r, --resume [value]                  Resume a conversation
  --session-id <uuid>                   Use a specific session ID

Commands:
  auth                                  Manage authentication
  plugin|plugins                        Manage plugins
`

func TestParseHelpSpec(t *testing.T) {
	spec := parseHelpSpec(helpText)
	want := map[string]argKind{
		"--add-dir": kindVar, "--allowedTools": kindVar, "--allowed-tools": kindVar,
		"-c": kindNone, "--continue": kindNone, "-d": kindOpt, "--debug": kindOpt,
		"--dangerously-skip-permissions": kindNone, "--model": kindReq,
		"-r": kindOpt, "--resume": kindOpt, "--session-id": kindReq,
	}
	for f, k := range want {
		if spec[f] != k {
			t.Errorf("%s: got kind %d, want %d", f, spec[f], k)
		}
	}
	if _, ok := spec["--resume <session-id>,"]; ok {
		t.Error("a wrapped description line was parsed as an option")
	}
}

func TestRelaunchArgs(t *testing.T) {
	spec := parseHelpSpec(helpText)
	cases := []struct{ in, want []string }{
		{[]string{"--dangerously-skip-permissions"}, []string{"--dangerously-skip-permissions"}},
		{[]string{"--model", "opus", "fix the bug"}, []string{"--model", "opus"}},
		{[]string{"-c", "--model=opus"}, []string{"--model=opus"}},
		{[]string{"--resume", "abc", "--model", "opus"}, []string{"--model", "opus"}},
		{[]string{"-r", "--model", "opus"}, []string{"--model", "opus"}},
		{[]string{"--session-id", "1111", "--fork-session", "--debug"}, []string{"--debug"}},
		{[]string{"--allowedTools", "Bash", "Read", "--model", "opus", "-c", "hi"}, []string{"--allowedTools", "Bash", "Read", "--model", "opus"}},
		{[]string{"--model", "opus", "--", "-not-a-flag"}, []string{"--model", "opus"}},
	}
	for _, c := range cases {
		if got := relaunchArgs(spec, c.in); !slices.Equal(got, c.want) {
			t.Errorf("relaunchArgs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func f(v float64) *float64 { return &v }

func TestStateOf(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	later := now.Add(2 * time.Hour).Unix()
	cases := []struct {
		name string
		w    *window
		want windowState
	}{
		{"missing", nil, windowState{}},
		{"used", &window{Used: f(23.5), ResetsAt: later}, windowState{Known: true, Left: 76, ResetsAt: time.Unix(later, 0)}},
		{"rejected", &window{Used: f(40), ResetsAt: later, Status: "rejected"}, windowState{Known: true, Left: 60, Limited: true, ResetsAt: time.Unix(later, 0)}},
		{"full", &window{Used: f(100), ResetsAt: later}, windowState{Known: true, Left: 0, Limited: true, ResetsAt: time.Unix(later, 0)}},
		{"reset since", &window{Used: f(90), ResetsAt: now.Add(-time.Minute).Unix()}, windowState{Known: true, Left: 100, Reset: true}},
	}
	for _, c := range cases {
		if got := stateOf(c.w, now); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestStatusLine(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.Local)
	usable := map[string]window{
		"five_hour": {Used: f(23.4), ResetsAt: now.Add(3 * time.Hour).Unix()},
		"seven_day": {Used: f(45), ResetsAt: now.Add(3 * 24 * time.Hour).Unix()},
	}
	cases := []struct {
		name    string
		windows map[string]window
		want    string
	}{
		{"weekly is the budget", usable, "work · 55% left · resets in 3d 0h"},
		{"resets soon with plenty left", map[string]window{"seven_day": {Used: f(40), ResetsAt: now.Add(10 * time.Hour).Unix()}}, "work · 60% left · resets in 10h 0m · use first"},
		{"5-hour nearly used up", map[string]window{
			"five_hour": {Used: f(92), ResetsAt: now.Add(time.Hour).Unix()},
			"seven_day": {Used: f(45), ResetsAt: now.Add(3 * 24 * time.Hour).Unix()},
		}, "work · 55% left · resets in 3d 0h · 5h 8% left"},
		{"5-hour limit hit", map[string]window{
			"five_hour": {Used: f(100), ResetsAt: now.Add(80 * time.Minute).Unix(), Status: "rejected"},
			"seven_day": {Used: f(45), ResetsAt: now.Add(3 * 24 * time.Hour).Unix()},
		}, "work · 5-hour limit · back in 1h 20m"},
		{"weekly limit hit", map[string]window{"seven_day": {Used: f(100), ResetsAt: now.Add(26 * time.Hour).Unix(), Status: "rejected"}}, "work · out · back in 1d 2h"},
		{"no usage", nil, "work"},
	}
	for _, c := range cases {
		if got := statusLine("work", c.windows, now, false); got != c.want {
			t.Errorf("%s:\n got  %q\n want %q", c.name, got, c.want)
		}
	}
}

func TestUpdateFromRateLimitInfo(t *testing.T) {
	ev := gjson.Parse(`{"status":"allowed","resetsAt":1797336000,"rateLimitType":"seven_day","overageStatus":"rejected","isUsingOverage":false,
		"unifiedWindows":{"seven_day":{"utilization":0.39,"resetsAt":1797336000,"status":"allowed"},"five_hour":{"utilization":1,"resetsAt":1797000000,"status":"rejected"}}}`)
	u := updateFromRateLimitInfo(ev)
	if u.Status != "allowed" || u.Overage != "rejected" {
		t.Errorf("status/overage: %+v", u)
	}
	sd := u.Windows["seven_day"]
	if sd.Used == nil || *sd.Used < 38.99 || *sd.Used > 39.01 || sd.ResetsAt != 1797336000 {
		t.Errorf("seven_day: %+v", sd)
	}
	if u.Windows["five_hour"].Status != "rejected" {
		t.Errorf("five_hour: %+v", u.Windows["five_hour"])
	}
	old := updateFromRateLimitInfo(gjson.Parse(`{"status":"rejected","resetsAt":1797000000,"rateLimitType":"five_hour"}`))
	if w := old.Windows["five_hour"]; w.Status != "rejected" || w.ResetsAt != 1797000000 {
		t.Errorf("older shape: %+v", old.Windows)
	}
}

func TestWindowsFromStatusline(t *testing.T) {
	w := windowsFromStatusline(gjson.Parse(`{"five_hour":{"used_percentage":23.5,"resets_at":1797000000},"seven_day":{"used_percentage":41},"spend_limit":{"x":1}}`))
	if len(w) != 2 || *w["five_hour"].Used != 23.5 || w["five_hour"].ResetsAt != 1797000000 || *w["seven_day"].Used != 41 {
		t.Errorf("got %+v", w)
	}
}

func TestSaveUsageMerges(t *testing.T) {
	setup(t)
	now := time.Unix(1_800_000_000, 0)
	must(t, saveUsage("work2", usageUpdate{Source: "check", Overage: "allowed", Windows: map[string]window{"seven_day": {Used: f(40)}}}, now))
	must(t, saveUsage("work2", usageUpdate{Source: "session", Windows: map[string]window{"five_hour": {Used: f(10)}}}, now.Add(time.Minute)))
	s := loadSnapshot("work2")
	if s == nil || len(s.Windows) != 2 || s.Source != "session" || s.Overage != "allowed" || s.At != now.Add(time.Minute).Unix() {
		t.Fatalf("merge: %+v", s)
	}
	if s.Windows["seven_day"].At != now.Unix() {
		t.Errorf("kept window should keep its own time: %+v", s.Windows["seven_day"])
	}
	must(t, saveUsage("work2", usageUpdate{Source: "check", Error: "timed out"}, now.Add(2*time.Minute)))
	if s = loadSnapshot("work2"); s.Error != "timed out" || len(s.Windows) != 2 {
		t.Errorf("error update should keep windows: %+v", s)
	}
	if err := saveUsage("../evil", usageUpdate{}, now); err == nil {
		t.Error("path-like account name was accepted")
	}
}

func TestFriendlyError(t *testing.T) {
	cases := map[[2]string]string{
		{"oauth_org_not_allowed", ""}:                         "no subscription; check billing",
		{"", "API Error: 401 OAuth access token is invalid."}: "token rejected; clx add w",
		{"rate_limit", ""}:                                    errLimitReached,
		{"", "something odd happened\nmore"}:                  "something odd happened",
	}
	for in, want := range cases {
		if got := friendlyError(in[0], in[1], "w"); got != want {
			t.Errorf("friendlyError(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRanking(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	in := func(d time.Duration) int64 { return now.Add(d).Unix() }
	week := func(used float64, resetIn time.Duration) map[string]window {
		return map[string]window{"seven_day": {Used: f(used), ResetsAt: in(resetIn)}}
	}
	row := func(n string, w map[string]window, size float64) lsRow {
		return lsRow{Account: account{Name: n}, Usage: &snapshot{Windows: w}, Size: sizeInfo{Size: size, Source: sizeSet}}
	}
	first := func(rows ...lsRow) string {
		sortByStanding(rows, now)
		return rows[0].Account.Name
	}

	// The weekly limit is the budget, even when a 5-hour limit is reported.
	pro := row("pro", map[string]window{"five_hour": {Used: f(8), ResetsAt: in(time.Hour)}, "seven_day": {Used: f(2), ResetsAt: in(120 * time.Hour)}}, 1)
	if st := standingOf(pro, now); st.Left != 98 || st.Group != groupUsable {
		t.Errorf("pro account: left %v group %v, want weekly 98 usable", st.Left, st.Group)
	}

	if got := first(row("small", week(20, 144*time.Hour), 1), row("big", week(70, 144*time.Hour), 20)); got != "big" {
		t.Errorf("plan size: %s first, want big (30%% of 20× beats 80%% of 1×)", got)
	}
	soon := row("soon", week(60, 10*time.Hour), 1)
	if got := first(row("later", week(40, 120*time.Hour), 1), soon); got != "soon" {
		t.Errorf("use it or lose it: %s first, want soon", got)
	}
	if !standingOf(soon, now).Urgent {
		t.Error("40% left resetting in 10h should be flagged use first")
	}
	if standingOf(row("little", week(90, 10*time.Hour), 1), now).Urgent {
		t.Error("10% left is not worth flagging")
	}
	busy := row("busy", week(40, 100*time.Hour), 1)
	busy.Sessions = 2
	if got := first(busy, row("idle", week(40, 100*time.Hour), 1)); got != "idle" {
		t.Errorf("sessions: %s first, want idle", got)
	}
	cur := row("cur", week(40, 100*time.Hour), 1)
	cur.Sessions, cur.Current = 1, true
	if s1, s2 := standingOf(cur, now).Score, standingOf(row("x", week(40, 100*time.Hour), 1), now).Score; s1 != s2 {
		t.Errorf("this session should not count against its own account: %v vs %v", s1, s2)
	}
	throttled := row("throttled", map[string]window{"five_hour": {Used: f(95), ResetsAt: in(time.Hour)}, "seven_day": {Used: f(10), ResetsAt: in(100 * time.Hour)}}, 1)
	if got := first(throttled, row("fresh", week(50, 100*time.Hour), 1)); got != "fresh" {
		t.Errorf("5-hour nearly used up: %s first, want fresh", got)
	}
	paused := row("paused", map[string]window{"five_hour": {Used: f(100), ResetsAt: in(time.Hour), Status: "rejected"}, "seven_day": {Used: f(10), ResetsAt: in(100 * time.Hour)}}, 1)
	if st := standingOf(paused, now); st.Group != groupOut || st.BackFor != "5-hour" || st.Left != 90 {
		t.Errorf("5-hour limit hit: %+v", st)
	}

	rows := []lsRow{busy, row("idle", week(40, 100*time.Hour), 1)}
	if best, ok := bestRow(rows, now, "idle"); !ok || best.Account.Name != "busy" {
		t.Errorf("bestRow skipping idle = %q, %v", best.Account.Name, ok)
	}
}

func TestSizes(t *testing.T) {
	names := []string{"a", "b", "c", "d"}
	sz := func(v float64) planInfo { return planInfo{Size: v} }
	// a is set to 1 and measured at $100/week, so $100 is size 1: c measured
	// at $500 is ~5. d is unknown: the typical (median) size.
	got := sizes(names, map[string]planInfo{"a": sz(1), "b": sz(20)}, map[string]float64{"a": 100, "c": 500})
	if got["a"].Size != 1 || got["b"].Size != 20 || got["c"].Size != 5 || got["c"].Source != sizeMeasured {
		t.Errorf("sizes = %+v", got)
	}
	if got["d"].Source != sizeAssumed || got["d"].Size != 5 {
		t.Errorf("unknown account should get the typical size 5: %+v", got["d"])
	}
	// Nothing set: the smallest measured account is 1.
	got = sizes(names, nil, map[string]float64{"a": 100, "c": 400})
	if got["a"].Size != 1 || got["c"].Size != 4 {
		t.Errorf("relative to smallest: %+v", got)
	}
	if got := sizes(names, nil, nil); got["a"].Size != 1 || got["a"].Source != sizeAssumed {
		t.Errorf("nothing known: %+v", got["a"])
	}
	// One measured account and nothing set: nothing to compare it with.
	if got := sizes(names, nil, map[string]float64{"a": 2200}); got["a"].Source != sizeAssumed || got["a"].Weekly != 2200 {
		t.Errorf("a lone measurement is no size: %+v", got["a"])
	}

	// Accounts on the same plan share a size, set or measured.
	plans := map[string]planInfo{
		"a": {Label: "pro", Size: 1}, "b": {Label: "pro"},
		"c": {Label: "ultra"}, "d": {Label: "ultra"},
	}
	got = sizes(names, plans, map[string]float64{"a": 100, "c": 2000})
	if got["b"].Size != 1 || got["b"].Source != sizeSet {
		t.Errorf("b shares pro's set size 1: %+v", got["b"])
	}
	if got["d"].Size != 20 || got["d"].Source != sizeMeasured || got["d"].Label != "ultra" {
		t.Errorf("d shares ultra's measured $2000 = 20×: %+v", got["d"])
	}
}

func TestSetPlan(t *testing.T) {
	setup(t)
	must(t, saveAccounts([]account{{Name: "work", Expires: time.Now().Add(time.Hour)}}))
	must(t, setPlan("work", []string{"Ultra", "20"}))
	if p := loadPlans()["work"]; p.Label != "ultra" || p.Size != 20 {
		t.Errorf("after ultra 20: %+v", p)
	}
	must(t, setPlan("work", []string{"auto"}))
	if p := loadPlans()["work"]; p.Label != "ultra" || p.Size != 0 {
		t.Errorf("auto keeps the plan, drops the size: %+v", p)
	}
	must(t, setPlan("work", []string{"none"}))
	if _, ok := loadPlans()["work"]; ok {
		t.Error("none forgets everything")
	}
	if err := setPlan("work", []string{"-1"}); err == nil {
		t.Error("accepted a nonsense size")
	}
}

func TestLearn(t *testing.T) {
	setup(t)
	now := time.Unix(1_800_000_000, 0)
	reset := now.Add(100 * time.Hour).Unix()
	steps := []struct {
		sid        string
		cost, used float64
		reset      int64
	}{
		{"s1", 0, 10, reset},         // baseline
		{"s1", 2, 12, reset},         // +$2, +2%
		{"s1", 2, 12, reset},         // no change
		{"s1", 5, 14, reset},         // +$3, +2%
		{"s1", 1, 14, reset},         // /clear: cost dropped, rebaseline
		{"s1", 2, 15, reset},         // +$1, +1%
		{"s2", 9, 30, reset + 99999}, // new session: baseline only
	}
	for _, st := range steps {
		must(t, learn("work", st.sid, st.cost, st.used, st.reset, now))
	}
	l := loadLearning("work")
	if l.Cost != 6 || l.Used != 5 {
		t.Fatalf("learned $%v over %v%%, want $6 over 5%%", l.Cost, l.Used)
	}
	if w, ok := measuredWeekly("work"); !ok || w != 120 {
		t.Errorf("measured weekly = %v, %v; want $120", w, ok)
	}
	must(t, learn("other", "x", 0, 0, reset, now))
	must(t, learn("other", "x", 1, 2, reset, now))
	if _, ok := measuredWeekly("other"); ok {
		t.Error("2% seen is too little to measure")
	}
}

func TestInstanceOK(t *testing.T) {
	dir := setup(t)
	run := cfg.RunDir()
	good := filepath.Join(run, "abc")
	must(t, os.MkdirAll(good, 0o700))
	must(t, os.WriteFile(filepath.Join(good, "pid"), []byte("1\n"), 0o600))
	outside := filepath.Join(dir, "elsewhere")
	must(t, os.MkdirAll(outside, 0o700))
	must(t, os.WriteFile(filepath.Join(outside, "pid"), []byte("1\n"), 0o600))
	for path, want := range map[string]bool{
		good:    true,
		outside: false,
		filepath.Join(run, "..", "..", "elsewhere"): false,
		run: false,
		"":  false,
	} {
		if got := instanceOK(path); got != want {
			t.Errorf("instanceOK(%q) = %v, want %v", path, got, want)
		}
	}
}

const settingsBefore = `{
  "model": "opus",
  "hooks": {
    "SessionStart": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "rex session-start"
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "x"
          }
        ]
      }
    ]
  },
  "permissions": {
    "allow": [
      "Bash(ls)"
    ]
  }
}
`

func TestSettingsHookAndStatusline(t *testing.T) {
	setup(t)
	must(t, os.MkdirAll(filepath.Dir(cfg.SettingsFile), 0o700))
	must(t, os.WriteFile(cfg.SettingsFile, []byte(settingsBefore), 0o600))

	changed, err := installHook()
	must(t, err)
	if !changed {
		t.Fatal("first install reported no change")
	}
	if changed, _ := installHook(); changed {
		t.Error("second install changed the file")
	}
	b, _ := os.ReadFile(cfg.SettingsFile)
	cmds := gjson.GetBytes(b, "hooks.SessionStart.#.hooks.#.command").Raw
	if !strings.Contains(cmds, "rex session-start") || strings.Count(string(b), "hook session-start") != 1 {
		t.Errorf("hooks after install: %s", cmds)
	}
	if gjson.GetBytes(b, "model").String() != "opus" || gjson.GetBytes(b, "hooks.Stop.0.hooks.0.command").String() != "x" {
		t.Error("install touched other settings")
	}
	if st, _ := os.Stat(cfg.SettingsFile); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}

	_, err = installStatusline(false)
	must(t, err)
	_, err = uninstallStatusline()
	must(t, err)
	_, err = uninstallHook()
	must(t, err)
	after, _ := os.ReadFile(cfg.SettingsFile)
	if string(after) != settingsBefore {
		t.Errorf("install + uninstall should restore the file byte for byte:\n%s", after)
	}

	must(t, os.WriteFile(cfg.SettingsFile, []byte(`{"statusLine":{"type":"command","command":"mine"}}`), 0o600))
	if _, err := installStatusline(false); err != errOtherStatusline {
		t.Errorf("replaced someone else's status line without --force: %v", err)
	}
	if changed, _ := uninstallStatusline(); changed {
		t.Error("removed someone else's status line")
	}
	_, err = installStatusline(true)
	must(t, err)

	must(t, os.WriteFile(cfg.SettingsFile, []byte(`{not json`), 0o600))
	if _, err := installHook(); err == nil {
		t.Error("edited invalid JSON")
	}

	backups, _ := filepath.Glob(cfg.SettingsFile + ".clx-backup-*")
	if len(backups) > 3 {
		t.Errorf("%d backups kept, want at most 3", len(backups))
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestLsSectionsAndOrder(t *testing.T) {
	setup(t)
	now := time.Now()
	in := func(d time.Duration) int64 { return now.Add(d).Unix() }
	row := func(n string, u *snapshot) lsRow {
		return lsRow{Account: account{Name: n, Expires: now.Add(300 * 24 * time.Hour)}, Usage: u}
	}
	rows := []lsRow{
		row("broken", &snapshot{At: now.Unix(), Error: "token rejected; clx add broken"}),
		row("later", &snapshot{At: now.Unix(), Windows: map[string]window{"seven_day": {Used: f(100), ResetsAt: in(72 * time.Hour), Status: "rejected"}}}),
		row("low", &snapshot{At: now.Unix(), Windows: map[string]window{"seven_day": {Used: f(80), ResetsAt: in(10 * time.Hour)}}}),
		row("unknown", nil),
		row("sooner", &snapshot{At: now.Unix(), Windows: map[string]window{"five_hour": {Used: f(100), ResetsAt: in(2 * time.Hour), Status: "rejected"}, "seven_day": {Used: f(50), ResetsAt: in(100 * time.Hour)}}}),
		row("high", &snapshot{At: now.Unix(), Windows: map[string]window{"five_hour": {Used: f(10), ResetsAt: in(3 * time.Hour)}, "seven_day": {Used: f(30), ResetsAt: in(90 * time.Hour)}}}),
	}
	sortByStanding(rows, now)
	var order []string
	for _, r := range rows {
		order = append(order, r.Account.Name)
	}
	// low has less left than high but resets in 10h: use it first.
	if want := []string{"low", "high", "sooner", "later", "unknown", "broken"}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}

	for _, width := range []int{0, 80, 140} {
		out := renderLs(rows, now, width)
		plain := ansiRE.ReplaceAllString(out, "")
		for _, want := range []string{"back in 1h 59m", "5-hour limit", "not checked yet", "token rejected", "Best now: low (20% left, resets in 9h 59m)", "use first", "First back: sooner, in 1h 59m"} {
			if !strings.Contains(plain, want) {
				t.Errorf("width %d: missing %q in\n%s", width, want, plain)
			}
		}
		var seen []string
		for _, line := range strings.Split(plain, "\n") {
			for _, n := range []string{"high", "low", "unknown", "sooner", "later", "broken"} {
				if f := strings.Fields(line); len(f) > 0 && f[0] == n {
					seen = append(seen, n)
				}
			}
		}
		if want := []string{"low", "high", "sooner", "later", "unknown", "broken"}; !slices.Equal(seen, want) {
			t.Errorf("width %d: rows %v, want %v", width, seen, want)
		}
		if width > 0 {
			for _, line := range strings.Split(plain, "\n") {
				if w := lipglossWidth(line); w > width {
					t.Errorf("width %d: line is %d wide: %q", width, w, line)
				}
			}
		}
		if strings.Contains(plain, "…") {
			t.Errorf("width %d: something was truncated:\n%s", width, plain)
		}
	}
}

func TestFmtIn(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second: "now", 35 * time.Minute: "35m", 4*time.Hour + 10*time.Minute: "4h 10m", 51 * time.Hour: "2d 3h",
	} {
		if got := fmtIn(d); got != want {
			t.Errorf("fmtIn(%v) = %q, want %q", d, got, want)
		}
	}
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func lipglossWidth(s string) int { return lipgloss.Width(s) }

func TestSwitchTarget(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	in := func(d time.Duration) int64 { return now.Add(d).Unix() }
	row := func(n string, weekUsed, shortUsed float64) lsRow {
		w := map[string]window{"seven_day": {Used: f(weekUsed), ResetsAt: in(100 * time.Hour)}}
		if shortUsed >= 0 {
			w["five_hour"] = window{Used: f(shortUsed), ResetsAt: in(2 * time.Hour)}
		}
		return lsRow{Account: account{Name: n}, Usage: &snapshot{Windows: w}, Size: sizeInfo{Size: 1}}
	}
	out := row("cur", 100, -1)
	out.Usage.Windows["seven_day"] = window{Used: f(100), ResetsAt: in(10 * time.Hour), Status: "rejected"}
	rows := []lsRow{out, row("thin", 78, -1), row("roomy", 40, -1), row("paced", 30, 80)}

	if got, ok := switchTarget(rows, now, "cur", nil); !ok || got.Account.Name != "roomy" {
		t.Errorf("no queue: %q, want roomy (thin has 22%% < %d%%, paced's 5-hour is low)", got.Account.Name, switchMinLeft)
	}
	if got, _ := switchTarget(rows, now, "cur", []string{"paced", "thin", "roomy"}); got.Account.Name != "roomy" {
		t.Errorf("queue skips accounts without room: got %q", got.Account.Name)
	}
	if got, _ := switchTarget(rows, now, "thin", []string{"cur", "thin", "paced", "roomy"}); got.Account.Name != "roomy" {
		t.Errorf("queue starts after the current account: got %q", got.Account.Name)
	}
	if got, ok := switchTarget(rows, now, "cur", []string{"thin"}); !ok || got.Account.Name != "thin" {
		t.Errorf("with nothing roomy, the one with most left: %q %v", got.Account.Name, ok)
	}
	if _, ok := switchTarget([]lsRow{out}, now, "cur", nil); ok {
		t.Error("nothing usable: no target")
	}
}

func TestStopFailureHookInstalled(t *testing.T) {
	setup(t)
	_, err := installHook()
	must(t, err)
	b, _ := os.ReadFile(cfg.SettingsFile)
	g := gjson.GetBytes(b, "hooks.StopFailure.0")
	if g.Get("matcher").String() != quotaErrors || !strings.Contains(g.Get("hooks.0.command").String(), "hook stop-failure") {
		t.Errorf("StopFailure hook: %s", g.Raw)
	}
	if changed, _ := installHook(); changed {
		t.Error("second install changed the file")
	}
	_, err = uninstallHook()
	must(t, err)
	if b, _ = os.ReadFile(cfg.SettingsFile); gjson.GetBytes(b, "hooks").Exists() {
		t.Errorf("uninstall left hooks behind: %s", b)
	}
}
