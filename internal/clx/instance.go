package clx

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// An instance is one running `clx` launcher: a private directory under
// $STATE/run holding
//
//	pid      the launcher's pid
//	account  the account Claude runs on now
//	session  the live session id (written by the SessionStart hook)
//	switch   the account to switch to, while a switch is pending
//
// The format is shared with the earlier shell version of clx, so sessions
// started by either one keep working with the other.

func readLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line)
}

func writeLine(path, value string) error {
	return writeFileAtomic(path, []byte(value+"\n"), 0o600)
}

// instanceOK accepts only an instance directory clx itself could have made:
// directly under the run dir, owned by this user, with a pid file.
func instanceOK(dir string) bool {
	if dir == "" || strings.Contains(dir, "..") {
		return false
	}
	run := filepath.Clean(cfg.RunDir())
	if filepath.Dir(filepath.Clean(dir)) != run {
		return false
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return false
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Getuid() {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "pid"))
	return err == nil
}

func instancePID(dir string) int {
	pid, _ := strconv.Atoi(readLine(filepath.Join(dir, "pid")))
	return pid
}

func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func instanceAlive(dir string) bool { return instanceOK(dir) && alive(instancePID(dir)) }

// currentInstance is the instance this process runs inside, if any: set for
// `! clx …` commands typed in a session that clx started.
func currentInstance() string {
	dir := os.Getenv("CLX_INSTANCE")
	if instanceAlive(dir) {
		return dir
	}
	return ""
}

// liveInstances returns running instances and the account each one is on.
func liveInstances() map[string]string {
	out := map[string]string{}
	entries, _ := os.ReadDir(cfg.RunDir())
	for _, e := range entries {
		dir := filepath.Join(cfg.RunDir(), e.Name())
		if instanceAlive(dir) {
			out[dir] = readLine(filepath.Join(dir, "account"))
		}
	}
	return out
}

func reapStaleInstances() {
	entries, _ := os.ReadDir(cfg.RunDir())
	for _, e := range entries {
		dir := filepath.Join(cfg.RunDir(), e.Name())
		if e.IsDir() && !instanceAlive(dir) {
			os.RemoveAll(dir)
		}
	}
}

func newInstance() (string, error) {
	if err := ensurePrivateDir(cfg.StateDir); err != nil {
		return "", err
	}
	if err := ensurePrivateDir(cfg.RunDir()); err != nil {
		return "", err
	}
	reapStaleInstances()
	dir, err := os.MkdirTemp(cfg.RunDir(), "")
	if err != nil {
		return "", err
	}
	if err := writeLine(filepath.Join(dir, "pid"), strconv.Itoa(os.Getpid())); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func parentPID(pid int) (int, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	return int(kp.Eproc.Ppid), nil
}

// childOfAncestor walks up from this process and returns the ancestor whose
// parent is ancestor. For a `! clx use` typed in a session that is the
// Claude process the launcher started.
func childOfAncestor(ancestor int) (int, bool) {
	pid := os.Getpid()
	for range 64 {
		ppid, err := parentPID(pid)
		if err != nil || ppid <= 1 {
			return 0, false
		}
		if ppid == ancestor {
			return pid, true
		}
		pid = ppid
	}
	return 0, false
}

// launchedBy reports whether this process runs under the Claude process that
// the launcher with pid launcher started (CLX_LAUNCHER_PID). It tells a
// status line apart from one of a `claude` started inside a clx session,
// which inherits CLX_ACCOUNT but runs on main.
func launchedBy(launcher int) bool {
	if launcher <= 1 {
		return false
	}
	_, ok := childOfAncestor(launcher)
	return ok
}
