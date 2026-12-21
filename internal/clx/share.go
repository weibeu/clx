package clx

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
)

// Sharing an account between two machines, end to end encrypted with age
// (post-quantum hybrid keys):
//
//  1. receiver: clx receive            makes a one-time key pair; the
//     private half stays in its Keychain, the public half is printed
//  2. sender:   clx send work --to …   encrypts work's token to it
//  3. receiver: clx receive clx1.…     decrypts, saves, deletes the key
//
// Everything printed is safe to send over any channel. The token never
// appears on screen, and once received the key is gone, so the message
// cannot be opened again.

const (
	shareService = "clx-receive" // Keychain item holding the pending key
	shareKeyName = "pending"
	shareTTL     = time.Hour
	sharePrefix  = "clx1."
	maxShareLen  = 64 << 10
)

var shareKeyRE = regexp.MustCompile(`^[0-9]+:AGE-SECRET-KEY-PQ-1[0-9A-Z]+$`)

// sharePayload is what travels, encrypted.
type sharePayload struct {
	V       int     `json:"v"`
	Account string  `json:"account"`
	Token   string  `json:"token"`
	Expires int64   `json:"expires"`
	Plan    float64 `json:"plan,omitempty"`
	Label   string  `json:"label,omitempty"`
}

// checkCode is a short fingerprint of a receive code. Both machines show
// it; if they match, nobody swapped the code on the way.
func checkCode(recipient string) string {
	sum := sha256.Sum256([]byte(recipient))
	h := strings.ToUpper(fmt.Sprintf("%x", sum[:6])) // 48 bits: too many to forge a match
	return h[:4] + "-" + h[4:8] + "-" + h[8:]
}

// storeShareKey keeps the private key in the Keychain, fed to `security -i`
// on stdin so it never appears in any process's arguments.
func storeShareKey(id *age.HybridIdentity, now time.Time) error {
	value := strconv.FormatInt(now.Unix(), 10) + ":" + id.String()
	if !shareKeyRE.MatchString(value) {
		return errors.New("unexpected key format")
	}
	cmd := exec.Command(cfg.SecurityBin, "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %s -a %s -l clx-receive -w %s\n", shareService, shareKeyName, value))
	_ = cmd.Run()
	if got, _, err := loadShareKey(now); err != nil || got.String() != id.String() {
		return errors.New("could not save the receive key to the Keychain")
	}
	return nil
}

// loadShareKey returns the pending key and when it was made.
func loadShareKey(now time.Time) (*age.HybridIdentity, time.Time, error) {
	out, err := exec.Command(cfg.SecurityBin, "find-generic-password", "-s", shareService, "-a", shareKeyName, "-w").Output()
	if err != nil {
		return nil, time.Time{}, errors.New("no receive is pending here; start with: clx receive")
	}
	value := strings.TrimSpace(string(out))
	if !shareKeyRE.MatchString(value) {
		return nil, time.Time{}, errors.New("the pending receive key is damaged; start again with: clx receive")
	}
	ts, key, _ := strings.Cut(value, ":")
	secs, _ := strconv.ParseInt(ts, 10, 64)
	made := time.Unix(secs, 0)
	id, err := age.ParseHybridIdentity(key)
	if err != nil {
		return nil, time.Time{}, errors.New("the pending receive key is damaged; start again with: clx receive")
	}
	return id, made, nil
}

func deleteShareKey() {
	_ = exec.Command(cfg.SecurityBin, "delete-generic-password", "-s", shareService, "-a", shareKeyName).Run()
}

// startReceive makes a new one-time key and returns its public half.
func startReceive(now time.Time) (string, error) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return "", err
	}
	deleteShareKey() // a new receive replaces one still pending
	if err := storeShareKey(id, now); err != nil {
		return "", err
	}
	return id.Recipient().String(), nil
}

// sealShare encrypts acct's token to the receive code.
func sealShare(acct account, code string) (string, error) {
	if acct.isMain() {
		return "", errors.New("main is this Mac's own Claude Code login and cannot be sent; on the other Mac, add the account with clx add")
	}
	rcpt, err := age.ParseHybridRecipient(strings.TrimSpace(code))
	if err != nil {
		return "", errors.New("that is not a clx receive code (it starts with age1pq1); copy the whole code `clx receive` printed")
	}
	tok, err := kcGet(acct.Name)
	if err != nil {
		return "", err
	}
	plan := loadPlans()[acct.Name]
	payload, err := json.Marshal(sharePayload{V: 1, Account: acct.Name, Token: tok, Expires: acct.Expires.Unix(), Plan: plan.Size, Label: plan.Label})
	tok = ""
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, rcpt)
	if err != nil {
		return "", err
	}
	if _, err := w.Write(payload); err != nil {
		return "", err
	}
	clear(payload)
	if err := w.Close(); err != nil {
		return "", err
	}
	return sharePrefix + base64.RawURLEncoding.EncodeToString(buf.Bytes()), nil
}

// openShare decrypts a message with the pending key.
func openShare(msg string, now time.Time) (sharePayload, error) {
	var p sharePayload
	msg = strings.Join(strings.Fields(msg), "") // chat apps wrap long lines
	if len(msg) > maxShareLen || !strings.HasPrefix(msg, sharePrefix) {
		return p, errors.New("that is not a clx message (it starts with clx1.); copy the whole text `clx send` printed")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(msg, sharePrefix))
	if err != nil {
		return p, errors.New("the message is damaged; copy the whole text `clx send` printed")
	}
	id, made, err := loadShareKey(now)
	if err != nil {
		return p, err
	}
	if now.Sub(made) > shareTTL {
		deleteShareKey()
		return p, errors.New("the receive code expired (they last an hour); start again with: clx receive")
	}
	r, err := age.Decrypt(bytes.NewReader(raw), id)
	if err != nil {
		return p, errors.New("this message was not made for this Mac's current receive code; ask for it to be sent again to the code `clx receive` printed here")
	}
	plain, err := io.ReadAll(io.LimitReader(r, maxShareLen))
	if err != nil {
		return p, errors.New("the message is damaged; ask for it to be sent again")
	}
	defer clear(plain)
	if json.Unmarshal(plain, &p) != nil || p.V != 1 || !validName(p.Account) || !tokenRE.MatchString(p.Token) || p.Plan < 0 || p.Plan > 1000 || (p.Label != "" && !labelRE.MatchString(p.Label)) {
		return sharePayload{}, errors.New("the message does not hold a clx account")
	}
	return p, nil
}
