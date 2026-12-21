package clx

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
)

// windowState is what a rate-limit window means right now.
type windowState struct {
	Known    bool
	Left     float64 // percent left, 0–100
	Limited  bool    // the limit is hit until ResetsAt
	Reset    bool    // the window has reset since it was last seen
	ResetsAt time.Time
}

func stateOf(w *window, now time.Time) windowState {
	if w == nil || (w.Used == nil && w.ResetsAt == 0) {
		return windowState{}
	}
	st := windowState{Known: true}
	if w.ResetsAt > 0 {
		st.ResetsAt = time.Unix(w.ResetsAt, 0)
		if !st.ResetsAt.After(now) {
			return windowState{Known: true, Left: 100, Reset: true}
		}
	}
	if w.Used != nil {
		st.Left = math.Max(0, math.Min(100, math.Floor(100-*w.Used)))
	}
	st.Limited = w.Status == "rejected" || (w.Used != nil && st.Left <= 0)
	return st
}

func (s *snapshot) window(name string) *window {
	if s == nil {
		return nil
	}
	if w, ok := s.Windows[name]; ok {
		return &w
	}
	return nil
}

// fmtIn formats a time to come as a countdown: 35m, 4h 10m, 2d 3h.
func fmtIn(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours()/24), int(d.Hours())%24)
	}
}

// ---------------------------------------------------------------- ranking --

// Ranking tuning. The weekly limit is the budget; the 5-hour limit only
// paces it.
const (
	urgentWithin   = 24 * time.Hour // a weekly reset this close…
	urgentLeft     = 20             // …with at least this much left: use first
	minHorizon     = 12             // hours: below this, sooner resets stop counting more
	sessionPenalty = 0.8            // per other session already on the account
	shortLowLeft   = 15             // 5-hour percent left below which an account is held back
	shortLowFactor = 0.3
)

// group says how usable an account is now; rows sort by group first.
type group int

const (
	groupUsable  group = iota
	groupOut           // a limit is hit; back at a known time
	groupUnknown       // not checked yet
	groupFailing       // the last check failed
)

// standing is how an account stands for picking the next one to use.
type standing struct {
	Group    group
	Left     float64     // weekly percent left
	ResetsAt time.Time   // usable: weekly reset; out: when it is back
	Short    windowState // the 5-hour limit, if the account has one
	BackFor  string      // out: the limits that are hit
	Fix      string      // failing: what to do about it
	Score    float64     // usable: higher means use it sooner
	Urgent   bool        // usable, plenty left, weekly reset within a day
}

// standingOf ranks an account by capacity it would otherwise lose: what it
// has left, scaled by its plan size, spread over the time until its weekly
// limit resets (unused capacity is gone at the reset). So an account with a
// lot left that resets soon comes first. Accounts that other sessions
// already use count a little less, and ones whose 5-hour limit is nearly
// used up much less, since they will stop soon.
func standingOf(r lsRow, now time.Time) standing {
	if r.Usage != nil && r.Usage.Error != "" && r.Usage.Error != errLimitReached {
		return standing{Group: groupFailing}
	}
	week := stateOf(r.Usage.window("seven_day"), now)
	short := stateOf(r.Usage.window("five_hour"), now)
	if !week.Known {
		return standing{Group: groupUnknown}
	}
	if week.Limited || short.Limited {
		var hit []string
		var back time.Time
		for _, l := range []struct {
			st    windowState
			label string
		}{{short, "5-hour"}, {week, "weekly"}} {
			if l.st.Limited {
				hit = append(hit, l.label)
				back = maxTime(back, l.st.ResetsAt)
			}
		}
		return standing{Group: groupOut, Left: week.Left, ResetsAt: back, Short: short, BackFor: strings.Join(hit, " + ")}
	}

	s := standing{Group: groupUsable, Left: week.Left, ResetsAt: week.ResetsAt, Short: short}
	hours := 7 * 24.0
	if !week.ResetsAt.IsZero() {
		hours = week.ResetsAt.Sub(now).Hours()
	}
	size := r.Size.Size
	if size <= 0 {
		size = 1
	}
	s.Score = size * week.Left / 100 / math.Max(hours, minHorizon)
	others := r.Sessions
	if r.Current {
		others--
	}
	s.Score *= math.Pow(sessionPenalty, float64(max(0, others)))
	if short.Known && short.Left < shortLowLeft {
		s.Score *= shortLowFactor
	}
	s.Urgent = week.Left >= urgentLeft && !week.ResetsAt.IsZero() && week.ResetsAt.Sub(now) <= urgentWithin
	return s
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// sortByStanding puts usable accounts first (best score first), then those
// that are out (soonest back first), then unchecked, then failing ones.
func sortByStanding(rows []lsRow, now time.Time) {
	slices.SortStableFunc(rows, func(a, b lsRow) int {
		sa, sb := standingOf(a, now), standingOf(b, now)
		if sa.Group != sb.Group {
			return cmp.Compare(sa.Group, sb.Group)
		}
		switch sa.Group {
		case groupUsable:
			return cmp.Compare(sb.Score, sa.Score)
		case groupOut:
			return sa.ResetsAt.Compare(sb.ResetsAt)
		}
		return 0
	})
}

// bestRow is the account to use next, skipping skip (the current one).
func bestRow(rows []lsRow, now time.Time, skip string) (lsRow, bool) {
	sorted := slices.Clone(rows)
	sortByStanding(sorted, now)
	for _, r := range sorted {
		if r.Account.Name != skip && standingOf(r, now).Group == groupUsable {
			return r, true
		}
	}
	return lsRow{}, false
}

// ------------------------------------------------------------------- rows --

// lsRow is everything `clx ls` knows about one account.
type lsRow struct {
	Account  account
	Usage    *snapshot
	Size     sizeInfo
	Current  bool // the session this command runs in
	Default  bool
	Sessions int // running clx sessions on this account
}

func gatherRows() ([]lsRow, error) {
	accts, err := loadAccounts()
	if err != nil {
		return nil, err
	}
	def := defaultAccount()
	cur := ""
	if inst := currentInstance(); inst != "" {
		cur = readLine(inst + "/account")
	}
	counts := map[string]int{}
	for _, a := range liveInstances() {
		counts[a]++
	}
	names := make([]string, 0, len(accts))
	measured := map[string]float64{}
	for _, a := range accts {
		names = append(names, a.Name)
		if m, ok := measuredWeekly(a.Name); ok {
			measured[a.Name] = m
		}
	}
	sz := sizes(names, loadPlans(), measured)
	rows := make([]lsRow, 0, len(accts))
	for _, a := range accts {
		rows = append(rows, lsRow{
			Account:  a,
			Usage:    loadSnapshot(a.Name),
			Size:     sz[a.Name],
			Current:  a.Name == cur,
			Default:  a.Name == def,
			Sessions: counts[a.Name],
		})
	}
	return rows, nil
}

// ---------------------------------------------------------------- display --

// notesFor lists what else is worth knowing about an account.
func notesFor(r lsRow, st standing, now time.Time) string {
	var tags []string
	if st.Fix != "" {
		tags = append(tags, stYellow.Render(st.Fix))
	}
	switch {
	case st.Urgent:
		tags = append(tags, stYellow.Bold(true).Render("use first"))
	case st.Group == groupOut && st.BackFor == "5-hour":
		tags = append(tags, stYellow.Render("5-hour limit"))
	}
	if st.Group == groupUsable && st.Short.Known && st.Short.Left < shortLowLeft {
		tags = append(tags, stYellow.Render(fmt.Sprintf("5h %0.f%% left", st.Short.Left)))
	}
	others := r.Sessions
	if r.Current {
		tags = append(tags, stAccent.Render("this session"))
		others--
	}
	switch {
	case others > 0 && r.Current:
		tags[len(tags)-1] += stCyan.Render(fmt.Sprintf(" +%d", others))
	case others == 1:
		tags = append(tags, stCyan.Render("1 session"))
	case others > 1:
		tags = append(tags, stCyan.Render(fmt.Sprintf("%d sessions", others)))
	}
	if r.Default {
		tags = append(tags, stDim.Render("default"))
	}
	if r.Usage != nil && r.Usage.Overage == "allowed" {
		tags = append(tags, stYellow.Render("extra usage on"))
	}
	if r.Usage != nil && now.Sub(time.Unix(r.Usage.At, 0)) > time.Hour {
		tags = append(tags, stDim.Render("as of "+fmtAgo(time.Unix(r.Usage.At, 0), now)))
	}
	if !r.Account.isMain() {
		days := int(r.Account.Expires.Sub(now).Hours() / 24)
		switch {
		case r.Account.Expires.Before(now):
			tags = append(tags, stRed.Render("token expired"))
		case days <= 14:
			tags = append(tags, stYellow.Render(fmt.Sprintf("token expires in %dd", days)))
		}
	}
	return strings.Join(tags, stDim.Render(" · "))
}

// lsTable is a borderless table with an underlined header.
func lsTable(headers ...string) *table.Table {
	last := len(headers) - 1
	return table.New().
		Border(lipgloss.NormalBorder()).
		BorderTop(false).BorderBottom(false).BorderLeft(false).BorderRight(false).
		BorderColumn(false).BorderHeader(true).
		BorderStyle(stDim).
		Headers(headers...).
		StyleFunc(func(row, col int) lipgloss.Style {
			s := lipgloss.NewStyle()
			if col != last {
				s = s.PaddingRight(2)
			}
			if row == table.HeaderRow {
				return s.Inherit(stHeader)
			}
			return s
		})
}

// fit renders t, wrapping cells only if it would be wider than the terminal.
func fit(t *table.Table, width int) string {
	if width > 0 && lipgloss.Width(t.Render()) > width {
		t.Width(width).Wrap(true)
	}
	return t.Render()
}

const barWidth = 8

// planCell is the plan's badge, or else its size when known.
func planCell(sz sizeInfo) string {
	switch {
	case sz.Label != "":
		return badge(sz.Label)
	case sz.Source == sizeSet:
		return stDim.Render(fmtSize(sz.Size))
	case sz.Source == sizeMeasured:
		return stDim.Render("~" + fmtSize(sz.Size))
	}
	return ""
}

// leftCell renders the weekly budget left: a bar and a percent.
func leftCell(left float64, dim bool) string {
	pct := fmt.Sprintf("%3.0f%%", left)
	if dim {
		return stDim.Render(strings.Repeat(barEmpty, barWidth) + "  " + pct)
	}
	return meter(left, barWidth) + "  " + leftStyle(left).Render(pct)
}

// renderLs renders `clx ls`: one short row per account, best to use first
// (see standingOf), and a few summary lines. It fits 80 columns; long notes
// wrap inside their column on narrower terminals.
func renderLs(rows []lsRow, now time.Time, width int) string {
	t := lsTable("ACCOUNT", "PLAN", "LEFT", "NEXT", "NOTES")
	var urgent []lsRow
	var firstBack *lsRow
	for i, r := range rows {
		st := standingOf(r, now)
		var left, next string
		switch st.Group {
		case groupUsable:
			left = leftCell(st.Left, false)
			next = stDim.Render("—")
			if !st.ResetsAt.IsZero() {
				next = stDim.Render("resets in " + fmtIn(st.ResetsAt.Sub(now)))
			}
			if st.Urgent {
				next = stYellow.Bold(true).Render("resets in " + fmtIn(st.ResetsAt.Sub(now)))
				urgent = append(urgent, r)
			}
		case groupOut:
			if firstBack == nil {
				firstBack = &rows[i]
			}
			back := "back in " + fmtIn(st.ResetsAt.Sub(now))
			if st.BackFor == "5-hour" { // weekly budget left, just paused
				left = leftCell(st.Left, true)
				next = stYellow.Render(back)
			} else {
				left = stDim.Render(strings.Repeat(barEmpty, barWidth)) + "  " + stRed.Render(" out")
				next = stYellow.Render(back)
			}
		case groupUnknown:
			left = stDim.Render(strings.Repeat(" ", barWidth) + "     —")
			next = stDim.Render("not checked yet")
		default:
			// "problem; what to do": the problem here, the fix in the notes.
			problem, fix, _ := strings.Cut(r.Usage.Error, "; ")
			left = strings.Repeat(" ", barWidth) + "  " + stRed.Render("   ✗")
			next = stRed.Render(problem)
			if fix != "" {
				st.Fix = fix
			}
		}
		t.Row(name(r.Account.Name), planCell(r.Size), left, next, notesFor(r, st, now))
	}

	var b strings.Builder
	b.WriteString(fit(t, width) + "\n\n")
	var cur *lsRow
	for i := range rows {
		if rows[i].Current {
			cur = &rows[i]
		}
	}
	curName := ""
	if cur != nil {
		curName = cur.Account.Name
	}
	// Moving a running session costs a cold start, so it needs an account
	// with room; a new session can start wherever usage would be lost.
	best, haveBest := bestRow(rows, now, "")
	if cur != nil {
		best, haveBest = switchTarget(rows, now, curName, nil)
	}
	why := func(r lsRow) string {
		st := standingOf(r, now)
		w := fmt.Sprintf("%.0f%% left", st.Left)
		if r.Size.Label != "" {
			w = fmt.Sprintf("%.0f%% of %s left", st.Left, strings.ToUpper(r.Size.Label))
		} else if r.Size.Source != sizeAssumed {
			w = fmt.Sprintf("%.0f%% of a %s plan left", st.Left, fmtSize(r.Size.Size))
		}
		if !st.ResetsAt.IsZero() {
			w += ", resets in " + fmtIn(st.ResetsAt.Sub(now))
		}
		return w
	}
	switch {
	case cur != nil && roomy(standingOf(*cur, now)):
		// Switching costs a cold start: stay while there is room.
		b.WriteString(stDim.Render("This session can stay on ") + name(curName) + stDim.Render(": "+why(*cur)+".") + "\n")
		if nb, ok := bestRow(rows, now, ""); ok && nb.Account.Name != curName {
			b.WriteString(stDim.Render("Best for a new session: ") + name(nb.Account.Name) + stDim.Render(" · ") + code("clx -A "+nb.Account.Name) + "\n")
		}
	case haveBest:
		cmd := "clx -A " + best.Account.Name
		if cur != nil {
			cmd = "! clx use " + best.Account.Name
		}
		b.WriteString(stDim.Render("Best now: ") + name(best.Account.Name) + stDim.Render(" ("+why(best)+") · ") + code(cmd) + "\n")
	}
	var also []string
	for _, u := range urgent {
		if !haveBest || u.Account.Name != best.Account.Name {
			ust := standingOf(u, now)
			also = append(also, fmt.Sprintf("%s (%.0f%%, %s)", u.Account.Name, ust.Left, fmtIn(ust.ResetsAt.Sub(now))))
		}
	}
	if len(also) > 0 {
		b.WriteString(stYellow.Render("Resets within a day with plenty left: ") + strings.Join(also, ", ") + "\n")
	}
	if firstBack != nil {
		st := standingOf(*firstBack, now)
		b.WriteString(stDim.Render("First back: ") + name(firstBack.Account.Name) + stDim.Render(", in "+fmtIn(st.ResetsAt.Sub(now))+" ("+fmtWhen(st.ResetsAt, now)+")") + "\n")
	}
	if q := loadQueue(); len(q) > 0 {
		b.WriteString(stDim.Render("Auto-switch on a limit: "+strings.Join(q, " → ")) + "\n")
	}
	if !slices.ContainsFunc(rows, func(r lsRow) bool { return r.Usage != nil }) && len(rows) > 0 {
		b.WriteString(stDim.Render("No usage figures yet. Run ") + code("clx ls") + stDim.Render(" without --cached to check every account.") + "\n")
	}
	return b.String()
}

// statusLine renders the status line text, in the same terms as `clx ls`:
//
//	work · 55% left · resets in 3d 4h
//	work · 55% left · resets in 18h · use first
//	work · 5-hour limit · back in 40m
//	side · out · back in 1d 2h
func statusLine(acct string, windows map[string]window, now time.Time, color bool) string {
	paint := func(st lipgloss.Style, s string) string {
		if color {
			return st.Render(s)
		}
		return s
	}
	parts := []string{paint(stBold, acct)}
	st := standingOf(lsRow{Usage: &snapshot{Windows: windows}}, now)
	switch st.Group {
	case groupUsable:
		parts = append(parts, paint(leftStyle(st.Left), fmt.Sprintf("%.0f%% left", st.Left)))
		if !st.ResetsAt.IsZero() {
			reset := "resets in " + fmtIn(st.ResetsAt.Sub(now))
			if st.Urgent {
				parts = append(parts, paint(stYellow, reset+" · use first"))
			} else {
				parts = append(parts, paint(stDim, reset))
			}
		}
		if st.Short.Known && st.Short.Left < shortLowLeft {
			parts = append(parts, paint(stYellow, fmt.Sprintf("5h %.0f%% left", st.Short.Left)))
		}
	case groupOut:
		what := "out"
		if st.BackFor == "5-hour" {
			what = "5-hour limit"
		}
		parts = append(parts, paint(stRed, what), paint(stYellow, "back in "+fmtIn(st.ResetsAt.Sub(now))))
	}
	return strings.Join(parts, paint(stDim, " · "))
}

// ------------------------------------------------------------------- json --

// lsJSON is the machine-readable form of one `clx ls` row.
type lsJSON struct {
	Account        string             `json:"account"`
	Kind           string             `json:"kind"` // login | token
	Email          string             `json:"email,omitempty"`
	TokenExpires   *time.Time         `json:"token_expires,omitempty"`
	Default        bool               `json:"default"`
	Current        bool               `json:"current"`
	Sessions       int                `json:"sessions"`
	Status         string             `json:"status"` // usable | out | unknown | failing
	LeftPercent    *float64           `json:"left_percent,omitempty"`
	NextAt         *time.Time         `json:"next_at,omitempty"` // weekly reset, or when back
	UseFirst       bool               `json:"use_first"`
	Score          float64            `json:"score"`
	Plan           string             `json:"plan,omitempty"`
	PlanSize       float64            `json:"plan_size"`
	PlanSizeFrom   string             `json:"plan_size_from"` // set | measured | assumed
	MeasuredWeekly float64            `json:"measured_weekly_usd,omitempty"`
	Updated        *time.Time         `json:"updated,omitempty"`
	Error          string             `json:"error,omitempty"`
	ExtraUsage     bool               `json:"extra_usage"`
	Windows        map[string]winJSON `json:"windows"`
}

type winJSON struct {
	LeftPercent *float64   `json:"left_percent,omitempty"`
	Limited     bool       `json:"limited"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	SeenAt      time.Time  `json:"seen_at"`
}

func toJSON(r lsRow, now time.Time) lsJSON {
	st := standingOf(r, now)
	j := lsJSON{
		Account: r.Account.Name, Kind: "token", Default: r.Default, Current: r.Current, Sessions: r.Sessions,
		Status:   [...]string{"usable", "out", "unknown", "failing"}[st.Group],
		UseFirst: st.Urgent, Score: math.Round(st.Score*1e4) / 1e4,
		Plan: r.Size.Label, PlanSize: math.Round(r.Size.Size*10) / 10, PlanSizeFrom: [...]string{"assumed", "measured", "set"}[r.Size.Source],
		MeasuredWeekly: math.Round(r.Size.Weekly*100) / 100,
		Windows:        map[string]winJSON{},
	}
	if st.Group == groupUsable || st.Group == groupOut {
		left := st.Left
		j.LeftPercent = &left
		if !st.ResetsAt.IsZero() {
			at := st.ResetsAt
			j.NextAt = &at
		}
	}
	if r.Account.isMain() {
		j.Kind, j.Email = "login", mainEmail()
	} else {
		exp := r.Account.Expires
		j.TokenExpires = &exp
	}
	if r.Usage != nil {
		at := time.Unix(r.Usage.At, 0)
		j.Updated, j.Error, j.ExtraUsage = &at, r.Usage.Error, r.Usage.Overage == "allowed"
		for k, w := range r.Usage.Windows {
			ws := stateOf(&w, now)
			wj := winJSON{Limited: ws.Limited, SeenAt: time.Unix(w.At, 0)}
			if ws.Known && (w.Used != nil || ws.Reset) {
				left := ws.Left
				wj.LeftPercent = &left
			}
			if !ws.ResetsAt.IsZero() {
				ra := ws.ResetsAt
				wj.ResetsAt = &ra
			}
			j.Windows[k] = wj
		}
	}
	return j
}
