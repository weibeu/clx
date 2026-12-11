package clx

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// Tokens are stored as generic passwords through /usr/bin/security rather
// than the Security framework: items it creates trust /usr/bin/security, so
// reading them never prompts, even after clx is rebuilt.

var tokenRE = regexp.MustCompile(`^sk-ant-oat01-[A-Za-z0-9_-]{20,}$`)

func kcGet(name string) (string, error) {
	out, err := exec.Command(cfg.SecurityBin, "find-generic-password", "-s", cfg.KCService, "-a", name, "-w").Output()
	if err != nil {
		return "", fmt.Errorf("no token for '%s' in the Keychain; run: clx add %s", name, name)
	}
	tok := strings.TrimSpace(string(out))
	if !tokenRE.MatchString(tok) {
		return "", fmt.Errorf("the Keychain item for '%s' does not hold a setup-token; run: clx add %s", name, name)
	}
	return tok, nil
}

// kcPut stores a token. The command goes to `security -i` on stdin so the
// token never appears in any process's arguments.
func kcPut(name, tok string) error {
	if !validName(name) || !tokenRE.MatchString(tok) {
		return errors.New("refusing to store an invalid name or token")
	}
	cmd := exec.Command(cfg.SecurityBin, "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %s -a %s -l clx-%s -w %s\n", cfg.KCService, name, name, tok))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run() // security -i exits 0 even when a command fails; verify instead
	got, err := kcGet(name)
	if err != nil || got != tok {
		return errors.New("could not save the token to the Keychain")
	}
	return nil
}

func kcDelete(name string) error {
	return exec.Command(cfg.SecurityBin, "delete-generic-password", "-s", cfg.KCService, "-a", name).Run()
}
