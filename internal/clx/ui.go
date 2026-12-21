package clx

import (
	"fmt"
	"image/color"
	"math"
	"os"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"golang.org/x/term"
)

// The palette is the terminal's own 16 ANSI colors, so clx follows the
// user's theme. lipgloss.Fprint* drops colors when the output is not a
// terminal or NO_COLOR is set.
var (
	stGreen  = lipgloss.NewStyle().Foreground(lipgloss.Green)
	stYellow = lipgloss.NewStyle().Foreground(lipgloss.Yellow)
	stRed    = lipgloss.NewStyle().Foreground(lipgloss.Red)
	stCyan   = lipgloss.NewStyle().Foreground(lipgloss.Cyan)
	stAccent = lipgloss.NewStyle().Foreground(lipgloss.Magenta).Bold(true)
	stBold   = lipgloss.NewStyle().Bold(true)
	stDim    = lipgloss.NewStyle().Faint(true)
	stHeader = lipgloss.NewStyle().Bold(true).Faint(true)
)

func success(format string, a ...any) { note(stGreen.Render("✓"), format, a...) }
func info(format string, a ...any)    { note(stCyan.Render("›"), format, a...) }
func warn(format string, a ...any)    { note(stYellow.Render("!"), format, a...) }
func fail(format string, a ...any)    { note(stRed.Render("✗"), format, a...) }

// Messages go to stderr; stdout is kept for data (ls, which, default, json).
func note(icon, format string, a ...any) {
	lipgloss.Fprintln(os.Stderr, icon+" "+fmt.Sprintf(format, a...))
}

// hint is a dimmed follow-up line under a message.
func hint(format string, a ...any) {
	lipgloss.Fprintln(os.Stderr, "  "+stDim.Render(fmt.Sprintf(format, a...)))
}

func name(s string) string { return stBold.Render(s) }

func code(s string) string { return stCyan.Render(s) }

// badgeColors gives well-known plans their own badge color.
var badgeColors = map[string]color.Color{
	"pro": lipgloss.Blue, "max": lipgloss.Magenta, "ultra": lipgloss.Yellow,
	"team": lipgloss.Green, "enterprise": lipgloss.Cyan,
}

// badge renders a plan name as a bold colored label: ULTRA. Foreground
// only: backgrounds do not show in every terminal theme or screenshot.
func badge(label string) string {
	if label == "" {
		return ""
	}
	c, ok := badgeColors[label]
	if !ok {
		c = lipgloss.White
	}
	return lipgloss.NewStyle().Foreground(c).Bold(true).Render(strings.ToUpper(label))
}

// leftStyle colors a "percent left" figure: plenty, getting low, almost out.
func leftStyle(left float64) lipgloss.Style {
	switch {
	case left >= 50:
		return stGreen
	case left >= 20:
		return stYellow
	default:
		return stRed
	}
}

// Bar glyphs are box-drawing characters, which every monospace font has, so
// bars keep their width in any terminal.
const (
	barFull  = "━"
	barEmpty = "─"
)

// meter draws a small bar of how much is left, e.g. ━━━━━━────.
func meter(left float64, width int) string {
	filled := int(math.Round(left / 100 * float64(width)))
	filled = max(0, min(width, filled))
	return leftStyle(left).Render(strings.Repeat(barFull, filled)) + stDim.Render(strings.Repeat(barEmpty, width-filled))
}

// fmtWhen formats a coming reset time as briefly as is unambiguous:
// 14:30 today/tonight, Tue 17:30 this week, Dec 15 later.
func fmtWhen(t, now time.Time) string {
	d := t.Sub(now)
	switch {
	case d < 20*time.Hour:
		return t.Local().Format("15:04")
	case d < 6*24*time.Hour:
		return t.Local().Format("Mon 15:04")
	default:
		return t.Local().Format("Jan 2")
	}
}

// fmtAgo formats how long ago something happened.
func fmtAgo(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// isTerminal reports whether f is an interactive terminal. (A character
// device is not enough: /dev/null is one too.)
func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }
