package main

// PAM-backed login for the settings panel (LOCA-30).
//
// The build rule is stdlib-only with CGO_ENABLED=0, so the binary cannot
// link libpam directly. Verification instead goes through the system's own
// PAM stack the one way an unprivileged local tool can reach it: setuid sudo
// authenticates the invoking machine user against the PAM stack
// (common-auth → pam_unix, run as root by the setuid binary) and then runs
// `true` — nothing else. The password travels only through the stdin pipe:
// it is never stored, never logged, never an argument, and the panel keeps
// no copy of it beyond the single authentication call.
//
// Fail-closed by construction:
//   - the submitted username must equal the invoking OS user (the oracle can
//     only verify the invoker's own password);
//   - a host without a usable sudo answers 503 "no authenticator", never an
//     implicit pass;
//   - every failure path (bad password, oracle error, timeout) is one
//     generic 401 — no detail that could aid enumeration or probing.
//
// Hermetic testing: tests/panel.sh puts a fake `sudo` first on PATH that
// verifies against a fixture password. The binary carries NO test backdoor —
// between suite and production only PATH differs.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"os/exec"
	"os/user"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	errBadCredentials  = errors.New("invalid credentials")
	errNoAuthenticator = errors.New("no PAM authenticator available on this system (sudo not found in PATH)")
)

// currentUsername is the machine user the panel signs in as.
func currentUsername() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

// pamAuthenticate verifies the machine user's password through the system
// PAM stack via setuid sudo (see the file header). It returns nil only on a
// verified password.
func pamAuthenticate(username, password string) error {
	who, err := currentUsername()
	if err != nil {
		return errBadCredentials
	}
	if username == "" || username != who {
		return errBadCredentials
	}
	if password == "" || strings.ContainsAny(password, "\n\r") {
		return errBadCredentials
	}
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		return errNoAuthenticator
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// -S: read the password from stdin (no tty needed); -k: invalidate any
	// cached sudo credentials first, so EVERY login is a real verification;
	// the command run after authentication is `true` — no side effects.
	cmd := exec.CommandContext(ctx, sudo, "-S", "-k", "true")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard // sudo's prompts never carry the password; discard keeps it out of logs
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return errNoAuthenticator
	}
	if err := cmd.Start(); err != nil {
		return errNoAuthenticator
	}
	// a write error here only means sudo died first (e.g. it refused the
	// invocation); cmd.Wait below decides the outcome either way.
	_, _ = io.WriteString(stdin, password+"\n")
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		return errBadCredentials
	}
	return nil
}

// ---------------------------------------------------------------------------
// session store — in-memory tokens, never persisted
// ---------------------------------------------------------------------------

// sessionStore holds live session tokens, when each was issued and when it
// expires. Tokens live only in the panel process: a restart signs everyone
// out (deliberate — the panel never stores credentials or derivable state on
// disk).
type sessionStore struct {
	mu   sync.Mutex
	toks map[string]sessionEntry // token -> issue + expiry
}

// sessionEntry is what the store remembers about one live token.
type sessionEntry struct {
	issued time.Time
	exp    time.Time
}

// sessionRow is one live session as the store sees it. The token travels
// with the row INSIDE the process only: the signed-in sessions card (LOCA-91,
// doop frame 28) flags the caller's own row by comparing in constant time
// and answers without it, so no endpoint ever echoes token material.
type sessionRow struct {
	tok    string
	issued time.Time
	exp    time.Time
}

func newSessionStore() *sessionStore {
	return &sessionStore{toks: map[string]sessionEntry{}}
}

// issue mints a fresh token valid for ttl.
func (s *sessionStore) issue(ttl time.Duration) (string, time.Time) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failing means a broken system; refuse rather than
		// mint a guessable token.
		return "", time.Time{}
	}
	tok := hex.EncodeToString(b)
	now := time.Now()
	exp := now.Add(ttl)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	s.toks[tok] = sessionEntry{issued: now, exp: exp}
	return tok, exp
}

// lookupLocked finds tok among the live tokens in constant time (LOCA-32
// hardening): every live token is compared with subtle.ConstantTimeCompare
// and the scan never exits early on a match, so neither the work nor the
// timing of the lookup depends on which token matched — or whether one did.
// A map lookup would early-exit on the first hash probe; sessions are few by
// design (one operator, one browser), so the O(n) scan is free. Callers must
// hold s.mu.
func (s *sessionStore) lookupLocked(tok string) (sessionEntry, bool) {
	var found sessionEntry
	var hit bool
	want := []byte(tok)
	for k, e := range s.toks {
		if subtle.ConstantTimeCompare(want, []byte(k)) == 1 {
			found, hit = e, true
		}
	}
	return found, hit
}

// valid reports whether the token is present and unexpired.
func (s *sessionStore) valid(tok string) bool {
	if tok == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	e, ok := s.lookupLocked(tok)
	if !ok {
		return false
	}
	if expiredAt(e.exp, time.Now()) {
		delete(s.toks, tok)
		return false
	}
	return true
}

// drop removes a token (logout). The key is located by the same constant-time
// scan, so logout leaks nothing about which token was live either.
func (s *sessionStore) drop(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.lookupLocked(tok); ok {
		delete(s.toks, tok)
	}
}

// expiry returns the stored expiry of a token (for the session endpoint).
func (s *sessionStore) expiry(tok string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.lookupLocked(tok)
	return e.exp, ok
}

// rows returns the live sessions oldest-first, for the signed-in sessions
// card. The tokens stay inside the process: the HTTP handler masks them
// before answering (LOCA-91).
func (s *sessionStore) rows() []sessionRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	now := time.Now()
	out := make([]sessionRow, 0, len(s.toks))
	for tok, e := range s.toks {
		if expiredAt(e.exp, now) {
			delete(s.toks, tok)
			continue
		}
		out = append(out, sessionRow{tok: tok, issued: e.issued, exp: e.exp})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].issued.Before(out[j].issued) })
	return out
}

// expiredAt is the pure expiry test (unit-tested without sleeping).
func expiredAt(exp, now time.Time) bool {
	return !now.Before(exp)
}

// sweepLocked drops expired tokens; callers must hold s.mu.
func (s *sessionStore) sweepLocked() {
	now := time.Now()
	for tok, e := range s.toks {
		if expiredAt(e.exp, now) {
			delete(s.toks, tok)
		}
	}
}
