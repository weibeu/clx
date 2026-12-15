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

// windowLabels names the limits as people say them.
var windowLabels = map[string]string{"five_hour": "5-hour", "seven_day": "weekly"}

// nextRefill is when an account's LEFT figure goes up: the reset of the
// limit with the least left (the one holding it back), the sooner one on a
// tie.
func nextRefill(s *snapshot, now time.Time) (time.Time, string, bool) {
	var at time.Time
	var label string
	least := 101.0
	for _, k := range []string{"five_hour", "seven_day"} {
		st := stateOf(s.window(k), now)
		if !st.Known || st.ResetsAt.IsZero() {
			continue
		}
		if st.Left < least || (st.Left == least && st.ResetsAt.Before(at)) {
			at, label, least = st.ResetsAt, windowLabels[k], st.Left
		}
	}
	return at, label, !at.IsZero()
}

// backAt is when a limited account is usable again: once every limit it
// has hit resets. limits names them ("weekly", "5-hour + weekly").
func backAt(s *snapshot, now time.Time) (time.Time, string) {
	var at time.Time
	var hit []string
	for _, k := range []string{"five_hour", "seven_day"} {
		if st := stateOf(s.window(k), now); st.Limited {
			hit = append(hit, windowLabels[k])
			if st.ResetsAt.After(at) {
				at = st.ResetsAt
			}
		}
	}
	return at, strings.Join(hit, " + ")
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

// lsRow is everything `clx ls` knows about one account.
type lsRow struct {
	Account  account
	Usage    *snapshot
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
	rows := make([]lsRow, 0, len(accts))
	for _, a := range accts {
		rows = append(rows, lsRow{
			Account:  a,
			Usage:    loadSnapshot(a.Name),
			Current:  a.Name == cur,
			Default:  a.Name == def,
			Sessions: counts[a.Name],
		})
	}
	return rows, nil
}

// notesFor lists what else is worth knowing about an account.
func notesFor(r lsRow, now time.Time) string {
	var tags []string
	others := r.Sessions
	if r.Current {
		tags = append(tags, stAccent.Render("this session"))
		others--
	}
	switch {
	case others == 1 && r.Current:
		tags = append(tags, stCyan.Render("1 other"))
	case others > 1 && r.Current:
		tags = append(tags, stCyan.Render(fmt.Sprintf("%d others", others)))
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
				s = s.PaddingRight(3)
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

// renderLs renders `clx ls`: one short row per account, in availability
// order (see sortByRoom), and a two-line summary. It fits 80 columns; long
// notes wrap inside their column on narrower terminals.
func renderLs(rows []lsRow, now time.Time, width int) string {
	const bar = 10
	t := lsTable("ACCOUNT", "LEFT", "NEXT", "NOTES")
	var best, firstBack *lsRow
	for i := range rows {
		r := rows[i]
		var left, next string
		switch g, _ := availability(r, now); g {
		case 0: // usable: how much is left, when it goes up
			l, _ := room(r, now)
			if best == nil {
				best = &rows[i]
			}
			left = meter(l, bar) + "  " + leftStyle(l).Render(fmt.Sprintf("%3.0f%%", l))
			next = stDim.Render("—")
			if at, _, ok := nextRefill(r.Usage, now); ok {
				next = stDim.Render("refills in " + fmtIn(at.Sub(now)))
			}
		case 2: // used up: when it is back
			if firstBack == nil {
				firstBack = &rows[i]
			}
			at, _ := backAt(r.Usage, now)
			left = stDim.Render(strings.Repeat(barEmpty, bar)) + "  " + stRed.Render(" out")
			next = stYellow.Render("back in " + fmtIn(at.Sub(now)))
		case 1: // no usage data yet
			left = stDim.Render(strings.Repeat(" ", bar) + "     —")
			next = stDim.Render("not checked yet")
		default: // the last check failed
			left = strings.Repeat(" ", bar) + "  " + stRed.Render("   ✗")
			next = stRed.Render(r.Usage.Error)
		}
		t.Row(name(r.Account.Name), left, next, notesFor(r, now))
	}

	var b strings.Builder
	b.WriteString(fit(t, width) + "\n\n")
	if best != nil {
		l, _ := room(*best, now)
		line := stDim.Render("Best now: ") + name(best.Account.Name) + stDim.Render(fmt.Sprintf(" (%.0f%% left)", l))
		if !best.Current {
			line += stDim.Render(" · ") + code("! clx use "+best.Account.Name)
		}
		b.WriteString(line + "\n")
	}
	if firstBack != nil {
		at, _ := backAt(firstBack.Usage, now)
		b.WriteString(stDim.Render("First back: ") + name(firstBack.Account.Name) + stDim.Render(", in "+fmtIn(at.Sub(now))+" ("+fmtWhen(at, now)+")") + "\n")
	}
	unchecked := !slices.ContainsFunc(rows, func(r lsRow) bool { return r.Usage != nil })
	if unchecked && len(rows) > 0 {
		b.WriteString(stDim.Render("No usage figures yet. Run ") + code("clx ls") + stDim.Render(" without --cached to check every account.") + "\n")
	}
	return b.String()
}

// availability sorts accounts into groups: 0 usable (key: how much is left,
// most first), 2 used up (key: when back, soonest first), 1 no usage data
// yet, 3 failing. Groups sort 0, 2, 1, 3: what you can use, then what comes
// back, then the rest.
func availability(r lsRow, now time.Time) (group int, key float64) {
	if r.Usage != nil && r.Usage.Error != "" && r.Usage.Error != errLimitReached {
		return 3, 0
	}
	if left, ok := room(r, now); ok {
		return 0, -left
	}
	if r.Usage != nil {
		if at, _ := backAt(r.Usage, now); !at.IsZero() {
			return 2, float64(at.Unix())
		}
	}
	return 1, 0
}

var groupOrder = map[int]int{0: 0, 2: 1, 1: 2, 3: 3}

// sortByRoom sorts rows by availability, keeping list order for ties.
func sortByRoom(rows []lsRow, now time.Time) {
	slices.SortStableFunc(rows, func(a, b lsRow) int {
		ga, ka := availability(a, now)
		gb, kb := availability(b, now)
		if ga != gb {
			return cmp.Compare(groupOrder[ga], groupOrder[gb])
		}
		return cmp.Compare(ka, kb)
	})
}

// room is how much an account can still do: the smaller of what is left in
// its 5-hour and weekly windows. ok is false when it cannot be used now.
func room(r lsRow, now time.Time) (float64, bool) {
	if r.Usage == nil || (r.Usage.Error != "" && r.Usage.Error != errLimitReached) {
		return 0, false
	}
	least, known := 100.0, false
	for _, k := range []string{"five_hour", "seven_day"} {
		st := stateOf(r.Usage.window(k), now)
		if !st.Known {
			continue
		}
		if st.Limited {
			return 0, false
		}
		known = true
		least = math.Min(least, st.Left)
	}
	return least, known
}

// bestRow is the usable account with the most room left.
func bestRow(rows []lsRow, now time.Time) (lsRow, bool) {
	var best lsRow
	bestRoom, found := -1.0, false
	for _, r := range rows {
		if left, ok := room(r, now); ok && left > bestRoom {
			best, bestRoom, found = r, left, true
		}
	}
	return best, found
}

// statusLine renders the status line text, in the same terms as `clx ls`:
//
//	work · 55% left · refills in 1h 49m
//	side · out · back in 1h 19m
func statusLine(acct string, windows map[string]window, now time.Time, color bool) string {
	paint := func(st lipgloss.Style, s string) string {
		if color {
			return st.Render(s)
		}
		return s
	}
	parts := []string{paint(stBold, acct)}
	r := lsRow{Usage: &snapshot{Windows: windows}}
	switch g, _ := availability(r, now); g {
	case 0:
		l, _ := room(r, now)
		parts = append(parts, paint(leftStyle(l), fmt.Sprintf("%.0f%% left", l)))
		if at, _, ok := nextRefill(r.Usage, now); ok {
			parts = append(parts, paint(stDim, "refills in "+fmtIn(at.Sub(now))))
		}
	case 2:
		at, _ := backAt(r.Usage, now)
		parts = append(parts, paint(stRed, "out"), paint(stYellow, "back in "+fmtIn(at.Sub(now))))
	}
	return strings.Join(parts, paint(stDim, " · "))
}

// lsJSON is the machine-readable form of one `clx ls` row.
type lsJSON struct {
	Account      string             `json:"account"`
	Kind         string             `json:"kind"` // login | token
	Email        string             `json:"email,omitempty"`
	TokenExpires *time.Time         `json:"token_expires,omitempty"`
	Default      bool               `json:"default"`
	Current      bool               `json:"current"`
	Sessions     int                `json:"sessions"`
	Updated      *time.Time         `json:"updated,omitempty"`
	Error        string             `json:"error,omitempty"`
	ExtraUsage   bool               `json:"extra_usage"`
	Windows      map[string]winJSON `json:"windows"`
}

type winJSON struct {
	LeftPercent *float64   `json:"left_percent,omitempty"`
	Limited     bool       `json:"limited"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	SeenAt      time.Time  `json:"seen_at"`
}

func toJSON(r lsRow, now time.Time) lsJSON {
	j := lsJSON{Account: r.Account.Name, Kind: "token", Default: r.Default, Current: r.Current, Sessions: r.Sessions, Windows: map[string]winJSON{}}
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
			st := stateOf(&w, now)
			wj := winJSON{Limited: st.Limited, SeenAt: time.Unix(w.At, 0)}
			if st.Known && (w.Used != nil || st.Reset) {
				left := st.Left
				wj.LeftPercent = &left
			}
			if !st.ResetsAt.IsZero() {
				ra := st.ResetsAt
				wj.ResetsAt = &ra
			}
			j.Windows[k] = wj
		}
	}
	return j
}
