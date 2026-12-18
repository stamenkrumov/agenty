package main

// Go unit tests for LOCA-139's background-session record: the pid file
// contract, the liveness + identity gates that decide what counts as "a
// running session", and the dial-host mapping the -d launcher uses to probe
// the port. Run with `go test -run Ui` (tests/ui.sh runs them as part of the
// suite — every name here carries the Ui prefix).

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// deadPid returns a pid that is guaranteed not to exist: the kernel never
// assigns a pid at or above pid_max, so pid_max+1000 is dead on any Linux —
// and the loop re-checks through /proc anyway, so a exotic kernel still
// yields a provably dead candidate.
func deadPid(t *testing.T) int {
	t.Helper()
	n := 4194304 + 1000
	if b, err := os.ReadFile("/proc/sys/kernel/pid_max"); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && v > 1 {
			n = v + 1000
		}
	}
	for uiProcAlive(n) {
		n++
	}
	return n
}

func TestUiBgPidRecord(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "ui.pid")

	// A missing file reads as "no session", not an error.
	if _, ok := uiReadPid(pidFile); ok {
		t.Error("a missing pid file must read as no session")
	}

	// Our own pid: readable and alive — but the identity gate must reject it
	// (the test binary's cmdline carries no background marker), so a record
	// left by anything but a detached ui server never counts as a session.
	self := os.Getpid()
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(self)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pid, ok := uiReadPid(pidFile)
	if !ok || pid != self {
		t.Errorf("uiReadPid = (%d, %v), want (%d, true)", pid, ok, self)
	}
	if !uiProcAlive(pid) {
		t.Error("our own pid must read as alive")
	}
	if uiProcIsUiServer(pid) {
		t.Error("the test binary is not a background ui server — the identity gate must reject it")
	}

	// Garbage content reads as "no session".
	if err := os.WriteFile(pidFile, []byte("not-a-pid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := uiReadPid(pidFile); ok {
		t.Error("a garbage pid file must read as no session")
	}
}

func TestUiRunningSession(t *testing.T) {
	dir := t.TempDir()
	files := uiBgFiles{
		dir:     dir,
		pidFile: filepath.Join(dir, "ui.pid"),
		logFile: filepath.Join(dir, "ui.log"),
	}

	// No file → no session.
	if got := uiRunningSession(files); got != 0 {
		t.Errorf("uiRunningSession with no pid file = %d, want 0", got)
	}

	// A dead pid is a stale record: the session reads as none AND the file is
	// cleaned up, so the next -d / stop starts from a clean slate.
	dead := deadPid(t)
	if err := os.WriteFile(files.pidFile, []byte(strconv.Itoa(dead)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := uiRunningSession(files); got != 0 {
		t.Errorf("uiRunningSession with a dead pid = %d, want 0", got)
	}
	if _, err := os.Stat(files.pidFile); !os.IsNotExist(err) {
		t.Error("a stale pid record must be removed")
	}

	// A live pid that is not ours (kernel reuse) must never read as a session
	// — and the record is cleaned, so `stop` never signals the foreign process.
	self := os.Getpid()
	if err := os.WriteFile(files.pidFile, []byte(strconv.Itoa(self)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := uiRunningSession(files); got != 0 {
		t.Errorf("uiRunningSession with a foreign live pid = %d, want 0", got)
	}
	if _, err := os.Stat(files.pidFile); !os.IsNotExist(err) {
		t.Error("a reused-pid record must be removed")
	}
}

func TestUiDialHost(t *testing.T) {
	cases := []struct{ in, want string }{
		{"0.0.0.0:8421", "127.0.0.1:8421"},
		{"[::]:8421", "127.0.0.1:8421"},
		{"127.0.0.1:8421", "127.0.0.1:8421"},
		{"192.168.1.50:9000", "192.168.1.50:9000"},
		{"localhost:8421", "localhost:8421"},
	}
	for _, tc := range cases {
		if got := uiDialHost(tc.in); got != tc.want {
			t.Errorf("uiDialHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
