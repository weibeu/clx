package clx

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// mainAccount is the normal Claude Code login (/login, Keychain
// "Claude Code-credentials"). clx never reads or writes that credential.
const mainAccount = "main"

// tokenLifetime is how long a `claude setup-token` token lasts.
const tokenLifetime = 365 * 24 * time.Hour

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

type account struct {
	Name    string
	Added   time.Time
	Expires time.Time // zero for main
}

func (a account) isMain() bool { return a.Name == mainAccount }

func validName(name string) bool {
	return name != mainAccount && name != bestKeyword && nameRE.MatchString(name)
}

// knownName reports whether name could be an account name at all; used before
// a name is turned into a file path.
func knownName(name string) bool { return name == mainAccount || nameRE.MatchString(name) }

// loadAccounts returns main followed by the saved token accounts, in the
// order they were added. The file is name<TAB>added<TAB>expires (epochs).
func loadAccounts() ([]account, error) {
	accts := []account{{Name: mainAccount}}
	f, err := os.Open(cfg.AccountsFile())
	if os.IsNotExist(err) {
		return accts, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		if len(parts) < 3 || !validName(parts[0]) {
			continue
		}
		added, _ := strconv.ParseInt(parts[1], 10, 64)
		exp, _ := strconv.ParseInt(parts[2], 10, 64)
		accts = append(accts, account{Name: parts[0], Added: time.Unix(added, 0), Expires: time.Unix(exp, 0)})
	}
	return accts, sc.Err()
}

func findAccount(name string) (account, bool) {
	accts, err := loadAccounts()
	if err != nil {
		return account{}, false
	}
	for _, a := range accts {
		if a.Name == name {
			return a, true
		}
	}
	return account{}, false
}

func mustAccount(name string) (account, error) {
	if a, ok := findAccount(name); ok {
		return a, nil
	}
	return account{}, fmt.Errorf("unknown account %q (see: clx ls)", name)
}

// saveAccounts rewrites the token-account list (main is implicit).
func saveAccounts(accts []account) error {
	var b strings.Builder
	for _, a := range accts {
		if a.isMain() {
			continue
		}
		fmt.Fprintf(&b, "%s\t%d\t%d\n", a.Name, a.Added.Unix(), a.Expires.Unix())
	}
	if err := ensurePrivateDir(cfg.ConfigDir); err != nil {
		return err
	}
	return writeFileAtomic(cfg.AccountsFile(), []byte(b.String()), 0o600)
}

func defaultAccount() string {
	b, err := os.ReadFile(cfg.DefaultFile())
	if err != nil {
		return mainAccount
	}
	name := strings.TrimSpace(string(b))
	if _, ok := findAccount(name); !ok {
		return mainAccount
	}
	return name
}

func setDefault(name string) error {
	if err := ensurePrivateDir(cfg.ConfigDir); err != nil {
		return err
	}
	return writeFileAtomic(cfg.DefaultFile(), []byte(name+"\n"), 0o600)
}

// mainEmail is the email Claude Code shows for the main login.
func mainEmail() string {
	b, err := os.ReadFile(cfg.ClaudeJSON)
	if err != nil {
		return ""
	}
	return gjson.GetBytes(b, "oauthAccount.emailAddress").String()
}

// expiryWarning returns a warning for a token that is expired or close to it.
func expiryWarning(a account, now time.Time) string {
	if a.isMain() || a.Expires.IsZero() {
		return ""
	}
	days := int(a.Expires.Sub(now).Hours() / 24)
	switch {
	case a.Expires.Before(now):
		return fmt.Sprintf("the token for '%s' expired on %s; renew it with: clx add %s", a.Name, a.Expires.Format("Jan 2, 2006"), a.Name)
	case days <= 14:
		return fmt.Sprintf("the token for '%s' expires in %s; renew it with: clx add %s", a.Name, plural(days, "day"), a.Name)
	}
	return ""
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
