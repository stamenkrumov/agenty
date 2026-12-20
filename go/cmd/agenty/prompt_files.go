package main

// LOCA-175 — self-heal the per-restart prompt-file residue (LOCA-172's
// bounded tail). The daemon resolves its two spawn prompt files once per
// process start (catalog_prompt.go, via main()); before this fix nothing
// ever removed them, so every watcher restart orphaned the previous run's
// two files (~2 per restart; deploys restart the daemon several times a
// day).
//
// The fix (LOCA-175's option 2): this run records its two prompt paths in
// the state dir at startup, and the NEXT startup — after runDaemon's flock
// proves the previous run is gone — removes the recorded files if they
// still exist. Unlike deletion on graceful shutdown (option 1) this heals
// ANY termination mode: crash, SIGKILL, power loss. Unlike a periodic /tmp
// sweep (option 3) it only ever touches the daemon's own recorded files —
// never another program's temp files.
//
// Ordering inside runDaemon matters: sweep FIRST (the record still holds
// the previous run's paths), then record this run's — the reverse order
// would let the sweep delete the daemon's own live prompt files.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// promptFilesRecordName is the state-dir file carrying the last run's
// prompt paths — one absolute path per line.
const promptFilesRecordName = "prompt-files.txt"

// sweepAndRecordPromptFiles removes the previous run's recorded prompt
// files, then records this run's two prompt paths for the next startup.
// daemonStart upholds the "never remove files newer than the current
// daemon's start" constraint; the /proc scan upholds the "never remove a
// file any running process has open or as cwd" one. Best-effort by design:
// a file that cannot be checked is left alone, and a record that cannot be
// written only means the next restart has nothing to sweep — warned, so
// the defect stays visible.
func sweepAndRecordPromptFiles(w *watcher, daemonStart time.Time) {
	record := filepath.Join(w.cfg.WatchStateDir, promptFilesRecordName)
	held := procHeldPaths()
	if b, err := os.ReadFile(record); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			p := strings.TrimSpace(line)
			if p == "" {
				continue
			}
			st, err := os.Stat(p)
			if err != nil || !st.Mode().IsRegular() {
				continue // gone already (or not a plain file) — nothing to heal
			}
			if st.ModTime().After(daemonStart) {
				continue // newer than this daemon's start — not ours to remove
			}
			if held[p] || held[realPath(p)] {
				continue // a running process holds it open or as cwd — leave it
			}
			os.Remove(p)
		}
	}
	var paths []string
	for _, p := range []string{w.cfg.PromptContinueFile, w.cfg.PromptPullFile} {
		if p != "" {
			paths = append(paths, p) // a resolution failure can leave one empty
		}
	}
	if len(paths) > 0 {
		if err := os.WriteFile(record, []byte(strings.Join(paths, "\n")+"\n"), 0o644); err != nil {
			w.log("*", fmt.Sprintf("prompt-file record write failed: %v — the next restart cannot sweep this run's prompt files", err))
		}
	}
}

// procHeldPaths returns the set of paths that are the cwd or an open fd
// of any process visible from here (best effort: entries this user cannot
// read are skipped — the watcher runs as a single user, and the LOCA-172
// one-off purge used the same guard).
func procHeldPaths() map[string]bool {
	held := map[string]bool{}
	pids, _ := filepath.Glob("/proc/[0-9]*")
	for _, pid := range pids {
		if tgt, err := os.Readlink(filepath.Join(pid, "cwd")); err == nil {
			held[tgt] = true
		}
		fds, err := os.ReadDir(filepath.Join(pid, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if tgt, err := os.Readlink(filepath.Join(pid, "fd", fd.Name())); err == nil {
				held[tgt] = true
			}
		}
	}
	return held
}

// realPath resolves symlinks so a recorded path compares against /proc's
// kernel-resolved fd/cwd targets; the path itself when resolution fails.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}
