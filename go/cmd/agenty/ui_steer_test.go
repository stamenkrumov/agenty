package main

// Go unit tests for the steering API's pure decisions (LOCA-89): the action
// whitelists and the spawn guard chain's refusal wording. The grace chain and
// the HTTP handlers themselves are exercised by tests/ui.sh against the fake
// tmux / engine stub / wrapper fixtures — the shell suite is this repo's gate.
// Run with `go test -run Ui` (tests/ui.sh runs them as part of the suite).

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestUiSteerActionValidation(t *testing.T) {
	for _, a := range []string{"pause", "resume", "rotate", "stop", "spawn"} {
		if !uiSteerActionOK(a) {
			t.Errorf("steer action %q must be valid", a)
		}
	}
	// The validator is strict — the handler trims before calling it, so
	// whitespace and case variants never reach a valid verdict.
	for _, a := range []string{"", "bogus", "Pause", "kill", "restart", "pass", " pause"} {
		if uiSteerActionOK(a) {
			t.Errorf("steer action %q must be refused", a)
		}
	}
	for _, a := range []string{"pass", "restart"} {
		if !uiDaemonActionOK(a) {
			t.Errorf("daemon action %q must be valid", a)
		}
	}
	for _, a := range []string{"", "pause", "rotate", "bogus"} {
		if uiDaemonActionOK(a) {
			t.Errorf("daemon action %q must be refused (a steer action is not a daemon action)", a)
		}
	}
}

func TestUiSpawnGuard(t *testing.T) {
	dir := t.TempDir()
	cfg := cfg{
		WatchStateDir: dir,
		SpawnCooldown: 300,
		MinFreeMemKB:  1, // the real /proc/meminfo always clears 1 KB
		VLLMURL:       "http://127.0.0.1:9",
		LogFile:       filepath.Join(dir, "watch.log"),
	}
	sf := filepath.Join(dir, "state.json")
	write := func(body string) {
		if err := os.WriteFile(sf, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w := newWatcher(cfg)
	w.engine.metrics = "/metrics"
	w.vllmUp = 1
	w.vllmBusy = 0
	w.sessCap = 2
	w.freeSlot = 1

	// (a) every guard open → no refusal
	write(`{"project": "/x", "last_spawn_at": "1", "backoff_until": "0"}`)
	if r := uiSpawnGuard(w, sf); r != "" {
		t.Errorf("open guards must not refuse, got %q", r)
	}

	// (b) the slot gate: busy at the cap refuses in the daemon's wording
	w.freeSlot = 0
	w.vllmBusy = 2
	if r := uiSpawnGuard(w, sf); r != "no free slot (busy 2/2)" {
		t.Errorf("slot refusal wording drifted: %q", r)
	}
	// no metrics → reachability wording, never a fabricated busy count
	w.engine.metrics = ""
	w.freeSlot = 0
	if r := uiSpawnGuard(w, sf); !strings.Contains(r, "no free slot") || !strings.Contains(r, "unreachable") {
		t.Errorf("metrics-less refusal must name the endpoint's unreachability, got %q", r)
	}
	w.engine.metrics = "/metrics"
	w.freeSlot = 1

	// (c) the spawn cooldown paces a retry
	now := nowEpoch()
	write(`{"last_spawn_at": ` + strconv.FormatInt(now, 10) + `}`)
	if r := uiSpawnGuard(w, sf); !strings.HasPrefix(r, "spawn cooldown") {
		t.Errorf("recent spawn must refuse with the cooldown, got %q", r)
	}

	// (d) the backoff window holds the spawn too
	write(`{"last_spawn_at": "1", "backoff_until": ` + strconv.FormatInt(now+600, 10) + `}`)
	if r := uiSpawnGuard(w, sf); !strings.HasPrefix(r, "backoff") {
		t.Errorf("live backoff must refuse, got %q", r)
	}

	// (e) the mem guard refuses on a threshold beyond any MemAvailable
	w.cfg.MinFreeMemKB = 1 << 62
	write(`{"last_spawn_at": "1", "backoff_until": "0"}`)
	if r := uiSpawnGuard(w, sf); !strings.Contains(r, "mem guard") {
		t.Errorf("impossible mem threshold must refuse, got %q", r)
	}
}
