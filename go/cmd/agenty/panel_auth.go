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
	"encoding/hex"
	"errors"
	"io"
	"os/exec"
	"os/user"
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

// sessionStore holds live session tokens and their expiry. Tokens live only
// in the panel process: a restart signs everyone out (deliberate — the panel
// never stores credentials or derivable state on disk).
type sessionStore struct {
	mu   sync.Mutex
	toks map[string]time.Time // token -> expiry
}

func newSessionStore() *sessionStore {
	return &sessionStore{toks: map[string]time.Time{}}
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
	exp := time.Now().Add(ttl)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	s.toks[tok] = exp
	return tok, exp
}

// valid reports whether the token is present and unexpired.
func (s *sessionStore) valid(tok string) bool {
	if tok == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.toks[tok]
	if !ok {
		return false
	}
	if expiredAt(exp, time.Now()) {
		delete(s.toks, tok)
		return false
	}
	return true
}

// drop removes a token (logout).
func (s *sessionStore) drop(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.toks, tok)
}

// expiry returns the stored expiry of a token (for the session endpoint).
func (s *sessionStore) expiry(tok string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.toks[tok]
	return exp, ok
}

// expiredAt is the pure expiry test (unit-tested without sleeping).
func expiredAt(exp, now time.Time) bool {
	return !now.Before(exp)
}

// sweepLocked drops expired tokens; callers must hold s.mu.
func (s *sessionStore) sweepLocked() {
	now := time.Now()
	for tok, exp := range s.toks {
		if expiredAt(exp, now) {
			delete(s.toks, tok)
		}
	}
}
