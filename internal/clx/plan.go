package clx

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Accounts can be on plans of different sizes, so "61% left" means more on
// a big plan than on a small one. clx compares accounts by capacity left:
// percent left × plan size. A size comes from, in order:
//
//  1. what you set with `clx plan <account> <size>` (relative: 1, 5, 20…);
//  2. what clx measured: running sessions report both their estimated cost
//     and the account's weekly percent, so cost per percent gives the size
//     of the weekly limit (as API-price dollars), converted to the same
//     relative scale;
//  3. otherwise the typical size of the other accounts.

func plansFile() string { return filepath.Join(cfg.ConfigDir, "plans") }

// loadPlans returns the sizes set with `clx plan`.
func loadPlans() map[string]float64 {
	out := map[string]float64{}
	f, err := os.Open(plansFile())
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, size, ok := strings.Cut(sc.Text(), "\t")
		if v, err := strconv.ParseFloat(size, 64); ok && err == nil && v > 0 && knownName(name) {
			out[name] = v
		}
	}
	return out
}

func savePlans(plans map[string]float64) error {
	names := make([]string, 0, len(plans))
	for n := range plans {
		names = append(names, n)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "%s\t%s\n", n, strconv.FormatFloat(plans[n], 'f', -1, 64))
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
}

// sizes works out every account's relative size. Measured dollars are put
// on the scale of the sizes you set, using accounts that have both; with no
// sizes set, the smallest measured account counts as 1.
func sizes(names []string, set map[string]float64, measured map[string]float64) map[string]sizeInfo {
	out := map[string]sizeInfo{}
	var ratios, measuredVals []float64
	for _, n := range names {
		if m, ok := measured[n]; ok {
			measuredVals = append(measuredVals, m)
			if s, ok := set[n]; ok {
				ratios = append(ratios, m/s)
			}
		}
	}
	unit := 0.0 // API-price dollars per week for size 1
	switch {
	case len(ratios) > 0:
		unit = median(ratios)
	case len(set) == 0 && len(measuredVals) >= 2:
		// One measured account alone has nothing to be compared with.
		unit = slices.Min(measuredVals)
	}
	var known []float64
	for _, n := range names {
		info := sizeInfo{Weekly: measured[n]}
		switch s, isSet := set[n]; {
		case isSet:
			info.Size, info.Source = s, sizeSet
		case measured[n] > 0 && unit > 0:
			info.Size, info.Source = measured[n]/unit, sizeMeasured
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
