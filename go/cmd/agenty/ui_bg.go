package main

// LOCA-139 — `agenty ui -d` (the background session) and `agenty ui stop`.
//
// The web ui was a foreground server: it lived and died with the terminal
// that started it, which is not sustainable when the operator starts it over
// ssh from a phone and the connection drops. The background mode gives the
// server its own session — a detached child of this binary, immune to the
// terminal's hangup — with a small on-disk record so the next command can
// find it:
//
//	~/.local/state/agenty/ui/ui.pid   the session's pid (written by the child)
//	~/.local/state/agenty/ui/ui.log   the session's journal — its stdout and
//	                                 stderr: start-up line, bind warning, stop
//
// The contract the task names: `-d` starts the session and confirms; starting
// again while one runs is a NO-OP that confirms the running session;
// `agenty ui stop` stops it, or reports that none is running. A stale record
// — a dead pid, or a pid the kernel reused for another process — never reads
// as a session and is cleaned up on sight: `stop` signals only a process
// whose cmdline carries this binary's background marker, so a reused pid is
// never killed.
//
// The foreground path is untouched: `agenty ui` without -d registers no
// record and stops with Ctrl-C exactly as before.

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// uiServeBgMarker is the hidden argument that marks the child of a detached
// launch. It is the identity the pid record is judged by: a live process
// whose cmdline carries it IS a background ui session; any other process —
// a reused pid, an unrelated server — is not, and must never be signalled.
const uiServeBgMarker = "--__serve-bg"

// uiBgFiles is the on-disk footprint of a background session.
type uiBgFiles struct {
	dir     string
	pidFile string
	logFile string
}

// uiBgState resolves the footprint under the framework's state dir — the
// same $HOME/.local/state/agenty the watcher keeps its state in (the fixed
// location, no env override — the watcher's precedent).
func uiBgState() uiBgFiles {
	dir := filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty", "ui")
	return uiBgFiles{
		dir:     dir,
		pidFile: filepath.Join(dir, "ui.pid"),
		logFile: filepath.Join(dir, "ui.log"),
	}
}

// uiReadPid reads the pid record: (pid, true) when the file holds a usable
// positive pid, (0, false) when there is no file or no usable content — a
// missing or garbage record reads as "no session", never as an error.
func uiReadPid(pidFile string) (int, bool) {
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// uiProcAlive is the liveness gate: signal 0 reaches the process or not.
func uiProcAlive(pid int) bool {
	p, err := os.FindProcess(pid) // unix: always nil error; the signal decides
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// uiProcIsUiServer is the identity gate: the process's cmdline carries the
// background marker, so the pid record points at a real ui session and not
// at whatever the kernel reused the pid for.
func uiProcIsUiServer(pid int) bool {
	cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	return strings.Contains(string(cl), uiServeBgMarker)
}

// uiRunningSession reports the live background session's pid (0 = none),
// cleaning a stale record on the way — dead pid, foreign pid or unreadable
// content all read as "no session" and leave the state dir clean.
func uiRunningSession(files uiBgFiles) int {
	pid, ok := uiReadPid(files.pidFile)
	if !ok {
		return 0
	}
	if !uiProcAlive(pid) || !uiProcIsUiServer(pid) {
		os.Remove(files.pidFile)
		return 0
	}
	return pid
}

// uiDialHost maps a bind address onto the address the -d launcher probes:
// the wildcard binds (0.0.0.0, ::) answer on loopback, every named bind is
// probed as itself.
func uiDialHost(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// uiStartDetached is the parent side of `-d`: confirm a running session
// (the no-op), refuse a taken port up front, spawn the detached child, wait
// until the port really answers and confirm. Every failure exits through
// uiDie with the log path — never a false success.
func uiStartDetached(args []string, sett uiSettings, tlsOK bool) {
	files := uiBgState()

	// A session already running → the no-op the task names: confirm it and
	// start nothing (a stale record was already cleaned by the gate).
	if pid := uiRunningSession(files); pid > 0 {
		fmt.Println(uiAlreadyRunningText(pid, uiOpenURL(sett.bind, sett.port, tlsOK)))
		return
	}

	addr := net.JoinHostPort(sett.bind, strconv.Itoa(sett.port))
	// Port pre-check: a better message than a child that dies on the bind —
	// whatever holds the port (a foreground `agenty ui`, any other listener)
	// keeps it; the operator frees the port or picks another one.
	if c, err := net.DialTimeout("tcp", uiDialHost(addr), 500*time.Millisecond); err == nil {
		c.Close()
		uiDie(addr + " is already in use — another server holds it (a foreground " +
			"`agenty ui` keeps running until its terminal closes). Free the port, " +
			"or pick another one (UI_PORT in ~/.config/agenty/ui.conf).")
	}

	// Everything except the detached markers rides to the child, which
	// re-resolves the same settings (same env, same ui.conf) and binds the
	// same scope.
	rest := make([]string, 0, len(args))
	for _, a := range args {
		if a == "-d" || a == "--detach" || a == uiServeBgMarker {
			continue
		}
		rest = append(rest, a)
	}

	exe, err := os.Executable()
	if err != nil {
		uiDie("cannot resolve this binary: " + err.Error())
	}
	if err := os.MkdirAll(files.dir, 0o755); err != nil {
		uiDie("cannot create " + files.dir + ": " + err.Error())
	}
	logFile, err := os.OpenFile(files.logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		uiDie("cannot open " + files.logFile + ": " + err.Error())
	}
	// The child is its own session leader: no controlling terminal, no signal
	// from the launcher's tty — a dropped ssh connection takes nothing down.
	cmd := exec.Command(exe, append([]string{"ui", uiServeBgMarker}, rest...)...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		logFile.Close()
		uiDie("cannot start the background server: " + err.Error())
	}
	pid := cmd.Process.Pid
	logFile.Close() // the child holds its own copy of the fd

	// Wait until the port answers — the confirmation names a session that is
	// really up. A child that dies on the way (a refused bind, a broken
	// config) is caught by the liveness check instead of burning the budget.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if c, err := net.DialTimeout("tcp", uiDialHost(addr), 250*time.Millisecond); err == nil {
			c.Close()
			uiConfirmStarted(sett, tlsOK, pid, files)
			return
		}
		if time.Now().After(deadline) {
			uiDie("the background server did not start listening on " + addr +
				" within 10s — see " + files.logFile)
		}
		if !uiProcAlive(pid) {
			uiDie("the background server exited before listening — see " + files.logFile)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// uiConfirmStarted is the `-d` launch's confirmation: on a terminal the
// start-up card in the background's shape; in a pipe the journal line — the
// same terminal/journal split the foreground start-up keeps (LOCA-99).
func uiConfirmStarted(sett uiSettings, tlsOK bool, pid int, files uiBgFiles) {
	if cliuiStdoutTTY() {
		fmt.Println(uiBackgroundCard(sett.bind, sett.port, tlsOK, pid, files))
	} else {
		logf("agenty ui started in background (pid %d; log %s)", pid, files.logFile)
	}
}

// uiAlreadyRunningText is the no-op's confirmation: a session is up, this
// launch started nothing, and here is how to reach and stop it.
func uiAlreadyRunningText(pid int, url string) string {
	return fmt.Sprintf("%s\n%s",
		sage(fmt.Sprintf("● agenty ui is already running (pid %d) — this launch started nothing.", pid)),
		Guide([]string{
			"Open the UI: " + amber(url),
			"Stop it with: " + amber("agenty ui stop"),
		}))
}

// uiBackgroundCard is the background session's start-up card: the banner,
// the running line with the pid, the exposure warning when the bind is not
// loopback (the LOCA-96 policy warns on EVERY start path), and the guidance
// block — the openable URL, the sign-in model, how to stop, where the log
// lives.
func uiBackgroundCard(bind string, port int, tlsOK bool, pid int, files uiBgFiles) string {
	blocks := []string{
		Banner(""),
		sage(fmt.Sprintf("● agenty ui is running in the background (pid %d).", pid)),
	}
	if w := uiBindWarningCard(bind, port, tlsOK); w != "" {
		blocks = append(blocks, w)
	}
	blocks = append(blocks, Guide([]string{
		"Open the UI: " + amber(uiOpenURL(bind, port, tlsOK)),
		"Sign in with your machine account — the user you log in with on this machine.",
		"Stop it with: " + amber("agenty ui stop"),
		"Log: " + dim(files.logFile),
	}))
	return strings.Join(blocks, "\n\n")
}

// uiStopMain is `agenty ui stop`: signal the background session and wait for
// its graceful shutdown, or report that none is running. The identity gate
// did its work already (uiRunningSession): only a process carrying the
// background marker is ever signalled here.
func uiStopMain() {
	files := uiBgState()
	pid := uiRunningSession(files) // cleans a stale record on the way
	if pid == 0 {
		fmt.Println("agenty ui: no running session")
		return
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		uiDie("cannot stop the background session (pid " + strconv.Itoa(pid) + "): " + err.Error())
	}
	// The server's own graceful budget is 5s (uiMain's shutdown); the wait
	// here is a little longer so a busy server is never called a failure
	// early.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !uiProcAlive(pid) {
			os.Remove(files.pidFile) // the child removes its own record on the graceful path — this is the belt
			fmt.Println(sage(fmt.Sprintf("agenty ui: stopped the background session (pid %d).", pid)))
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	uiDie("the background session (pid " + strconv.Itoa(pid) + ") did not stop within 10s — see " +
		files.logFile + "; if needed: kill " + strconv.Itoa(pid))
}
