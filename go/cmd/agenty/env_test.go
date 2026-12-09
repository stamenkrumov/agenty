package main

// Unit tests for the watcher's startup PATH block (LOCA-24 Phase 3):
// watch.sh lines 62–70 run at SOURCE time — they prepend ~/.local/bin and
// the NEWEST nvm node dir to PATH before any flag parsing, in every mode.
// The daemon's PATH flows into the tmux server and the panes it spawns, so
// the port must mirror the oracle's order, single-candidate rule and
// no-fallback behavior exactly.

import (
	"os"
	"path/filepath"
	"testing"
)

func mkNodeDir(t *testing.T, home, version string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".nvm", "versions", "node", version, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestInitDaemonEnvPrependsLocalBinAndNewestNvm(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/orig/bin")
	if err := os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	mkNodeDir(t, home, "v20.1.1")
	mkNodeDir(t, home, "v24.15.0")
	mkNodeDir(t, home, "v9.0.0")
	initDaemonEnv()
	want := filepath.Join(home, ".nvm", "versions", "node", "v24.15.0", "bin") + ":" +
		filepath.Join(home, ".local", "bin") + ":/orig/bin"
	if got := os.Getenv("PATH"); got != want {
		t.Errorf("PATH = %q, want %q (newest nvm first, then ~/.local/bin, then original)", got, want)
	}
}

func TestInitDaemonEnvWithoutNvm(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/orig/bin")
	initDaemonEnv()
	want := filepath.Join(home, ".local", "bin") + ":/orig/bin"
	if got := os.Getenv("PATH"); got != want {
		t.Errorf("PATH = %q, want %q (only ~/.local/bin prepended when no nvm dir exists)", got, want)
	}
}

func TestInitDaemonEnvNewestCandidateFailsNoFallback(t *testing.T) {
	// The oracle takes ONE candidate — the sort -V tail of ALL entries,
	// files included — and uses it only when its bin/ is a directory. A
	// newest entry without a usable bin means NO nvm prepend; the oracle
	// never falls back to the next-newest version, and neither does this.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/orig/bin")
	mkNodeDir(t, home, "v24.15.0")
	if err := os.WriteFile(filepath.Join(home, ".nvm", "versions", "node", "v30.0.0"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	initDaemonEnv()
	want := filepath.Join(home, ".local", "bin") + ":/orig/bin"
	if got := os.Getenv("PATH"); got != want {
		t.Errorf("PATH = %q, want %q (broken newest candidate must not prepend nor fall back)", got, want)
	}
}

func TestInitDaemonEnvEmptyPathFallsBack(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "")
	initDaemonEnv()
	want := filepath.Join(home, ".local", "bin") + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	if got := os.Getenv("PATH"); got != want {
		t.Errorf("PATH = %q, want %q (${PATH:-default} fallback for an empty PATH)", got, want)
	}
}
