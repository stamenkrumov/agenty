package main

// LOCA-192 — the daemon lock keep-alive. The flock guarding "another
// watcher is already running" must stay held for the daemon's whole life.
// Go's os.File finalizer closes the descriptor when the object becomes
// unreachable, and the acquisition local goes dead right after the flock —
// so before the keep-alive field the GC closed the fd within seconds of
// every start and the guard was silently inert (measured live 2026-12-21:
// the fd existed at t=0, gone by t=12s, the daemon still running). The
// test replays the daemon's acquisition, forces the collection cycle that
// would reclaim an unreachable descriptor, and pins that the lock is still
// held afterwards.

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestDaemonLockSurvivesGC(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "watch.lock.gen2")
	w := &watcher{cfg: cfg{LockFile: lockPath}}

	lockWatcherDaemon(w)

	// Force the cycle that would collect an unreachable descriptor, then
	// give the finalizer goroutine the moment it needs (a close takes
	// milliseconds; this window is generous).
	runtime.GC()
	time.Sleep(250 * time.Millisecond)

	// The branch below is the liveness anchor: a real conditional read keeps
	// w (and through it the descriptor) live across the GC above. A bare
	// `_ = w.lockFH` does not — the compiler may drop the discarded load,
	// leaving w dead at the collection, so the test would measure its own
	// liveness artifact instead of the fix. (The live daemon never has this
	// problem: its watcher is used every pass.) The branch also pins that
	// the acquisition parked the descriptor at all.
	if w.lockFH == nil {
		t.Fatal("lockWatcherDaemon did not park the descriptor in w.lockFH — the keep-alive is missing")
	}

	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("cannot open the lock file: %v", err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("the daemon lock was released — the GC finalizer closed the descriptor (the keep-alive field is missing or dead)")
	}
}
