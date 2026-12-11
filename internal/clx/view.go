package clx

import (
	"fmt"
	"math"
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

// usageCell renders one window for `clx ls`: "61%  ▰▰▰▰▱▱  Tue 17:30", or
// without the bar ("61%  Tue 17:30") when the terminal is narrow.
func usageCell(w *window, now time.Time, bars bool) string {
	st := stateOf(w, now)
	bar := func(left float64) string {
		if bars {
			return "  " + meter(left, 6)
		}
		return ""
	}
	switch {
	case !st.Known:
		return stDim.Render("—")
	case st.Reset:
		return stGreen.Render("100%") + bar(100) + "  " + stDim.Render("reset")
	case st.Limited:
		return stRed.Render("limit") + stDim.Render(" until "+fmtWhen(st.ResetsAt, now))
	}
	cell := leftStyle(st.Left).Render(fmt.Sprintf("%3.0f%%", st.Left)) + bar(st.Left)
	if !st.ResetsAt.IsZero() {
		cell += "  " + stDim.Render(fmtWhen(st.ResetsAt, now))
	}
	return cell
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

func notesFor(r lsRow, now time.Time) string {
	var tags []string
	// A reached limit already shows in its column.
	if r.Usage != nil && r.Usage.Error != "" && r.Usage.Error != errLimitReached {
		tags = append(tags, stRed.Render("✗ "+r.Usage.Error))
	}
	if r.Usage != nil && r.Usage.Overage == "allowed" {
		tags = append(tags, stYellow.Render("extra usage on (billed at API rates)"))
	}
	switch {
	case r.Sessions == 1:
		tags = append(tags, stCyan.Render("● 1 session"))
	case r.Sessions > 1:
		tags = append(tags, stCyan.Render(fmt.Sprintf("● %d sessions", r.Sessions)))
	}
	if r.Default {
		tags = append(tags, "default")
	}
	if !r.Account.isMain() {
		days := int(r.Account.Expires.Sub(now).Hours() / 24)
		switch {
		case r.Account.Expires.Before(now):
			tags = append(tags, stRed.Render("token expired"))
		case days <= 14:
			tags = append(tags, stYellow.Render(fmt.Sprintf("token expires in %s", plural(days, "day"))))
		}
	}
	return strings.Join(tags, stDim.Render(" · "))
}

// renderLs renders the `clx ls` table for a terminal width columns wide (0:
// no limit). Narrow terminals lose the bars, and long notes wrap inside
// their column instead of breaking the table.
func renderLs(rows []lsRow, now time.Time, width int) string {
	bars := width == 0 || width >= 120
	t := table.New().
		Border(lipgloss.NormalBorder()).
		BorderTop(false).BorderBottom(false).BorderLeft(false).BorderRight(false).
		BorderColumn(false).BorderHeader(true).
		BorderStyle(stDim).
		Headers("ACCOUNT", "5-HOUR LEFT", "WEEKLY LEFT", "UPDATED", "NOTES").
		StyleFunc(func(row, col int) lipgloss.Style {
			s := lipgloss.NewStyle().PaddingRight(3)
			if row == table.HeaderRow {
				return s.Inherit(stHeader)
			}
			return s
		})

	var stale, current bool
	for _, r := range rows {
		label := "  " + name(r.Account.Name)
		if r.Current {
			label = stAccent.Render("▸ ") + name(r.Account.Name)
			current = true
		}
		updated := stDim.Render("never")
		if r.Usage != nil {
			at := time.Unix(r.Usage.At, 0)
			updated = fmtAgo(at, now)
			if now.Sub(at) > time.Hour {
				updated = stDim.Render(updated)
				stale = true
			}
		} else {
			stale = true
		}
		t.Row(label, usageCell(r.Usage.window("five_hour"), now, bars), usageCell(r.Usage.window("seven_day"), now, bars), updated, notesFor(r, now))
	}

	if width > 0 && lipgloss.Width(t.Render()) > width {
		t.Width(width).Wrap(true)
	}
	var b strings.Builder
	b.WriteString(t.Render())
	b.WriteString("\n\n")
	var foot []string
	if current {
		foot = append(foot, stAccent.Render("▸")+stDim.Render(" this session"))
	}
	if email := mainEmail(); email != "" {
		foot = append(foot, stDim.Render("main is your /login ("+email+")"))
	}
	b.WriteString("  " + strings.Join(foot, stDim.Render(" · ")) + "\n")
	if best, ok := bestRow(rows, now); ok {
		if best.Current {
			b.WriteString("  " + stDim.Render("This session's account has the most room left.") + "\n")
		} else {
			b.WriteString("  " + stDim.Render("Most room left: ") + name(best.Account.Name) + stDim.Render(". Switch a session with ") + code("! clx use "+best.Account.Name) + "\n")
		}
	}
	if stale {
		b.WriteString("  " + stDim.Render("Running sessions keep this current. To check every account now, run ") + code("clx ls -r") + "\n")
	}
	return b.String()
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

// statusLine renders the status line text, e.g.
//
//	sateesh │ 5h 76% left · 14:30 │ 7d 61% left · Sun 01:30
func statusLine(acct string, windows map[string]window, now time.Time, color bool) string {
	paint := func(st lipgloss.Style, s string) string {
		if color {
			return st.Render(s)
		}
		return s
	}
	parts := []string{paint(stBold, acct)}
	for _, k := range []struct{ key, label string }{{"five_hour", "5h"}, {"seven_day", "7d"}} {
		w, ok := windows[k.key]
		if !ok {
			continue
		}
		st := stateOf(&w, now)
		switch {
		case !st.Known:
			continue
		case st.Reset:
			parts = append(parts, k.label+" "+paint(stGreen, "100% left"))
		case st.Limited:
			parts = append(parts, k.label+" "+paint(stRed, "limit reached")+paint(stDim, ", back "+fmtWhen(st.ResetsAt, now)))
		default:
			p := k.label + " " + paint(leftStyle(st.Left), fmt.Sprintf("%.0f%% left", st.Left))
			if !st.ResetsAt.IsZero() {
				p += paint(stDim, " · "+fmtWhen(st.ResetsAt, now))
			}
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, paint(stDim, " │ "))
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
