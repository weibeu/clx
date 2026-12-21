package clx

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Accounts can be on plans of different sizes, so "61% left" means more on
// a big plan than on a small one. clx compares accounts by capacity left:
// percent left × plan size. Each account can have a plan name (shown as a
// badge: PRO, MAX, ULTRA…) and a size. A size comes from, in order:
//
//  1. what you set for the account: `clx plan work 20` (relative: smallest
//     plan 1), or set for another account on the same plan;
//  2. what clx measured: running sessions report both their estimated cost
//     and the account's weekly percent, so cost per percent gives the size
//     of the weekly limit (in API-price dollars). Accounts on the same plan
//     share their measurements. Converted to the relative scale through an
//     account with a set size, or the smallest of two or more measured;
//  3. otherwise the typical size of the other accounts.

// planInfo is what `clx plan` stores for an account.
type planInfo struct {
	Size  float64 // 0: not set
	Label string  // "": none
}

var labelRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,11}$`)

func plansFile() string { return filepath.Join(cfg.ConfigDir, "plans") }

// loadPlans returns what was set with `clx plan`. The file is
// name<TAB>size[<TAB>label]; size 0 means not set.
func loadPlans() map[string]planInfo {
	out := map[string]planInfo{}
	f, err := os.Open(plansFile())
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		if len(parts) < 2 || !knownName(parts[0]) {
			continue
		}
		var p planInfo
		if v, err := strconv.ParseFloat(parts[1], 64); err == nil && v > 0 && v <= 1000 {
			p.Size = v
		}
		if len(parts) > 2 && labelRE.MatchString(parts[2]) {
			p.Label = parts[2]
		}
		if p.Size > 0 || p.Label != "" {
			out[parts[0]] = p
		}
	}
	return out
}

func savePlans(plans map[string]planInfo) error {
	names := make([]string, 0, len(plans))
	for n, p := range plans {
		if p.Size > 0 || p.Label != "" {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "%s\t%s\t%s\n", n, strconv.FormatFloat(plans[n].Size, 'f', -1, 64), plans[n].Label)
	}
	if err := ensurePrivateDir(cfg.ConfigDir); err != nil {
		return err
	}
	return writeFileAtomic(plansFile(), []byte(b.String()), 0o600)
}

// ------------------------------------------------------------- measuring --

// learning accumulates, per account, estimated session cost against the
// weekly percent it used up, from status line updates.
type learning struct {
	Cost     float64               `json:"cost"` // API-price dollars spent
	Used     float64               `json:"used"` // weekly percent used meanwhile
	Sessions map[string]learnPoint `json:"sessions"`
}

type learnPoint struct {
	Cost  float64 `json:"cost"`
	Used  float64 `json:"used"`
	Reset int64   `json:"reset"`
	At    int64   `json:"at"`
}

// minLearnedPercent is how much of the weekly limit must have been seen
// used before a measurement counts: percents arrive as whole numbers.
const minLearnedPercent = 5

func learnPath(acct string) string { return filepath.Join(cfg.UsageDir(), acct+".learn.json") }

func loadLearning(acct string) learning {
	l := learning{Sessions: map[string]learnPoint{}}
	if b, err := os.ReadFile(learnPath(acct)); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	if l.Sessions == nil {
		l.Sessions = map[string]learnPoint{}
	}
	return l
}

// learn records one status line update: session sid of acct has cost so far
// and the account's weekly window is at used percent, resetting at reset.
// Only the growth since the session's previous update is counted, and only
// while the window stays the same, so a reset or /clear starts over.
func learn(acct, sid string, cost, used float64, reset int64, now time.Time) error {
	if !knownName(acct) || sid == "" {
		return nil
	}
	l := loadLearning(acct)
	prev, seen := l.Sessions[sid]
	if seen && prev.Cost == cost && prev.Used == used && prev.Reset == reset {
		return nil // nothing new; the status line updates often
	}
	if seen && prev.Reset == reset && cost >= prev.Cost && used >= prev.Used {
		l.Cost += cost - prev.Cost
		l.Used += used - prev.Used
	}
	l.Sessions[sid] = learnPoint{Cost: cost, Used: used, Reset: reset, At: now.Unix()}
	for id, p := range l.Sessions { // forget sessions idle for a week
		if now.Sub(time.Unix(p.At, 0)) > 7*24*time.Hour {
			delete(l.Sessions, id)
		}
	}
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	if err := ensurePrivateDir(cfg.UsageDir()); err != nil {
		return err
	}
	return writeFileAtomic(learnPath(acct), b, 0o600)
}

// measuredWeekly is the size of acct's weekly limit in API-price dollars,
// once enough has been seen.
func measuredWeekly(acct string) (float64, bool) {
	l := loadLearning(acct)
	if l.Used < minLearnedPercent || l.Cost <= 0 {
		return 0, false
	}
	return l.Cost / l.Used * 100, true
}

// ------------------------------------------------------------- capacity --

// sizeSource says where an account's size comes from.
type sizeSource int

const (
	sizeAssumed  sizeSource = iota // nothing known: the typical size
	sizeMeasured                   // measured from sessions
	sizeSet                        // set with clx plan
)

type sizeInfo struct {
	Size   float64 // relative: comparable across accounts
	Source sizeSource
	Weekly float64 // measured weekly limit in API-price dollars, if any
	Label  string  // plan name, if set
}

// sizes works out every account's relative size (see the top of this file).
func sizes(names []string, plans map[string]planInfo, measured map[string]float64) map[string]sizeInfo {
	byLabel := func(label string, pick func(n string) (float64, bool)) (float64, bool) {
		var v []float64
		for _, n := range names {
			if plans[n].Label == label {
				if x, ok := pick(n); ok {
					v = append(v, x)
				}
			}
		}
		if label == "" || len(v) == 0 {
			return 0, false
		}
		return median(v), true
	}
	setSize := func(n string) (float64, bool) { return plans[n].Size, plans[n].Size > 0 }
	measuredOf := func(n string) (float64, bool) { return measured[n], measured[n] > 0 }

	explicit, weekly := map[string]float64{}, map[string]float64{}
	for _, n := range names {
		if s, ok := setSize(n); ok {
			explicit[n] = s
		} else if s, ok := byLabel(plans[n].Label, setSize); ok {
			explicit[n] = s
		}
		if m, ok := measuredOf(n); ok {
			weekly[n] = m
		} else if m, ok := byLabel(plans[n].Label, measuredOf); ok {
			weekly[n] = m
		}
	}

	unit := 0.0 // API-price dollars per week for size 1
	var ratios, distinct []float64
	for _, n := range names {
		if m, ok := measured[n]; ok && m > 0 {
			if s, ok := explicit[n]; ok {
				ratios = append(ratios, m/s)
			}
			if !slices.Contains(distinct, m) {
				distinct = append(distinct, m)
			}
		}
	}
	switch {
	case len(ratios) > 0:
		unit = median(ratios)
	case len(explicit) == 0 && len(distinct) >= 2:
		// One measurement alone has nothing to be compared with.
		unit = slices.Min(distinct)
	}

	out := map[string]sizeInfo{}
	var known []float64
	for _, n := range names {
		info := sizeInfo{Weekly: weekly[n], Label: plans[n].Label}
		switch {
		case explicit[n] > 0:
			info.Size, info.Source = explicit[n], sizeSet
		case weekly[n] > 0 && unit > 0:
			info.Size, info.Source = weekly[n]/unit, sizeMeasured
		}
		if info.Source != sizeAssumed {
			known = append(known, info.Size)
		}
		out[n] = info
	}
	typical := 1.0
	if len(known) > 0 {
		typical = median(known)
	}
	for n, info := range out {
		if info.Source == sizeAssumed {
			info.Size = typical
			out[n] = info
		}
	}
	return out
}

func median(v []float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// fmtSize renders a relative size: 1×, 4.8×, 20×.
func fmtSize(s float64) string {
	if s >= 10 || math.Abs(s-math.Round(s)) < 0.05 {
		return fmt.Sprintf("%.0f×", s)
	}
	return fmt.Sprintf("%.1f×", s)
}
