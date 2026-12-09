package main

// `agenty panel` — the settings-panel backend (LOCA-30).
//
// A localhost-first HTTP server over the framework's config surface: the
// PAM login (panel_auth.go), the config read/write API (panel_config.go) and
// the minimal login screen unauthenticated requests land on. The designed
// six-screen UI (Doop canvas MgQy45lKWS) ships as LOCA-31 against this API;
// the panel keeps its own knobs (port / bind / session TTL) in
// ~/.config/agenty/panel.conf with the same precedence the watcher gives
// watch.conf: panel.conf > environment > built-in defaults.
//
// Surface (all JSON except the two pages):
//
//	GET  /                 login screen (unauthenticated) / status placeholder
//	GET  /api/health        liveness, unauthenticated
//	POST /api/login         {username,password} → {token,expires_at} + cookie
//	POST /api/logout        kills the session token
//	GET  /api/session       who am I
//	GET/PUT /api/config/watch     watch.conf knobs (line-preserving edits)
//	GET/PUT /api/config/prompts  prompt-pull.md / prompt-continue.md
//	GET/PUT /api/config/mcp       mcp-keep.json allowlist (secrets masked)
//	GET/PUT /api/config/panel    the panel's own knobs
//
// Security posture for the backend task (LOCA-32 owns the hardening pass):
// loopback bind by default; mutations require Content-Type: application/json
// (a cross-site form post cannot set it without a CORS preflight, and the
// session cookie is SameSite=Strict + HttpOnly); request bodies capped at
// 1 MiB; error bodies and logs never carry submitted secret material.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const panelUsage = `agenty panel — settings-panel backend (LOCA-30)

Serves the framework's settings over localhost HTTP: PAM login (machine
user + password, verified through the system PAM stack via setuid sudo),
and a read/write API over watch.conf, the two prompt files, the MCP
allowlist and the panel's own knobs. The designed UI ships with LOCA-31.

usage: agenty panel [-h]

  no flags beyond help — the knobs are configured through
  ~/.config/agenty/panel.conf (PANEL_PORT / PANEL_BIND /
  PANEL_SESSION_MINUTES), the environment (same names) or the defaults
  (port 8420, bind 127.0.0.1, session TTL 480 minutes), with the file
  winning over the environment exactly like watch.conf does for the
  watcher.

  panel.conf is written by the panel itself: sign in, then
  PUT /api/config/panel (or the LOCA-31 General screen).`

// panelSettings is the resolved startup configuration.
type panelSettings struct {
	port           int
	bind           string
	sessionMinutes int
	source         string // "default" | "env" | "panel.conf"
}

// panel is the server state.
type panel struct {
	confDir string
	store   *sessionStore
	ttl     time.Duration
	user    string     // the machine user (login prefill + verification target)
	port    int        // the resolved effective settings — GET /api/config/panel reports these
	bind    string     // (the file may have been edited since; those changes need a restart)
	wmu     sync.Mutex // serializes config writes (one operator, cheap insurance)
}

func panelMain(args []string) {
	for _, a := range args {
		switch a {
		case "-h", "--help", "help":
			fmt.Print(panelUsage)
			os.Exit(0)
		default:
			die("agenty panel: unknown option '" + a + "' (see --help)")
		}
	}

	confDir := panelConfigDir()
	sett, err := resolvePanelSettings(confDir)
	if err != nil {
		die("agenty panel: " + err.Error())
	}

	user, err := currentUsername()
	if err != nil {
		// A host with no readable passwd entry cannot run the PAM login;
		// fail closed rather than serve an unverifiable panel.
		die("agenty panel: cannot resolve the machine user: " + err.Error())
	}

	// Bind BEFORE announcing anything: a second panel on a taken port must
	// refuse cleanly (acceptance criterion), and the listener error is the
	// only place that is decided.
	addr := net.JoinHostPort(sett.bind, strconv.Itoa(sett.port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agenty panel: bind %s failed: %v\n", addr, err)
		os.Exit(1)
	}

	p := &panel{
		confDir: confDir,
		store:   newSessionStore(),
		ttl:     time.Duration(sett.sessionMinutes) * time.Minute,
		user:    user,
		port:    sett.port,
		bind:    sett.bind,
	}

	sudoPath, sudoErr := exec.LookPath("sudo")
	if sudoErr != nil {
		logf("WARNING: no sudo in PATH — PAM login will answer 503 (fail closed)")
	}

	logf("agenty panel listening on %s (settings from %s; session TTL %dm; config dir %s; PAM oracle: %s)",
		ln.Addr().String(), sett.source, sett.sessionMinutes, confDir,
		orNone(sudoPath))

	srv := &http.Server{
		Handler:           p.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0), // request lines are logged by the middleware; net/http's own log stays out
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "agenty panel: serve failed: %v\n", err)
		os.Exit(1)
	}
	logf("agenty panel stopped")
}

func orNone(s string) string {
	if s == "" {
		return "NOT FOUND"
	}
	return s
}

// resolvePanelSettings applies the documented precedence: built-in defaults,
// then the environment, then panel.conf (the file wins — same contract
// watch.conf gives the watcher).
func resolvePanelSettings(confDir string) (panelSettings, error) {
	s := panelSettings{port: 8420, bind: "127.0.0.1", sessionMinutes: 480, source: "default"}
	apply := func(key, val string) bool {
		switch key {
		case "PANEL_PORT":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 || n > 65535 {
				logf("WARNING: %s=%q is not a valid port — keeping previous value", key, val)
				return false
			}
			s.port = n
		case "PANEL_BIND":
			if strings.TrimSpace(val) == "" {
				logf("WARNING: PANEL_BIND is empty — keeping previous value")
				return false
			}
			s.bind = val
		case "PANEL_SESSION_MINUTES":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > 43200 {
				logf("WARNING: PANEL_SESSION_MINUTES=%q outside 1..43200 — keeping previous value", val)
				return false
			}
			s.sessionMinutes = n
		default:
			return false
		}
		return true
	}
	if v, ok := os.LookupEnv("PANEL_PORT"); ok && v != "" && apply("PANEL_PORT", v) {
		s.source = "env"
	}
	if v, ok := os.LookupEnv("PANEL_BIND"); ok && v != "" && apply("PANEL_BIND", v) {
		s.source = "env"
	}
	if v, ok := os.LookupEnv("PANEL_SESSION_MINUTES"); ok && v != "" && apply("PANEL_SESSION_MINUTES", v) {
		s.source = "env"
	}
	// panel.conf last → wins (watch.conf precedence mirrored)
	lines, err := readConfLines(filepath.Join(confDir, "panel.conf"))
	if err != nil {
		return s, err
	}
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		eq := strings.Index(t, "=")
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(t[:eq])
		if !isIdent(key) {
			continue
		}
		rest := strings.TrimLeft(t[eq+1:], " \t")
		tok, _ := splitConfValue(rest)
		if apply(key, confValue(tok)) {
			s.source = "panel.conf"
		}
	}
	return s, nil
}

// ---------------------------------------------------------------------------
// logging — method, path, status. Never bodies, never credential material.
// ---------------------------------------------------------------------------

func logf(format string, args ...any) {
	fmt.Printf("%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(sw, r)
		logf("%s %s -> %d", r.Method, r.URL.Path, sw.code)
	})
}

// ---------------------------------------------------------------------------
// routing + shared helpers
// ---------------------------------------------------------------------------

func (p *panel) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", p.handleHealth)
	mux.HandleFunc("POST /api/login", p.handleLogin)
	mux.HandleFunc("GET /api/session", p.requireAuth(p.handleSession))
	mux.HandleFunc("POST /api/logout", p.requireAuth(p.handleLogout))
	mux.HandleFunc("GET /api/config/watch", p.requireAuth(p.handleWatchGet))
	mux.HandleFunc("PUT /api/config/watch", p.requireAuth(p.jsonGuard(p.handleWatchPut)))
	mux.HandleFunc("GET /api/config/prompts", p.requireAuth(p.handlePromptsGet))
	mux.HandleFunc("PUT /api/config/prompts", p.requireAuth(p.jsonGuard(p.handlePromptsPut)))
	mux.HandleFunc("GET /api/config/mcp", p.requireAuth(p.handleMcpGet))
	mux.HandleFunc("PUT /api/config/mcp", p.requireAuth(p.jsonGuard(p.handleMcpPut)))
	mux.HandleFunc("GET /api/config/panel", p.requireAuth(p.handlePanelGet))
	mux.HandleFunc("PUT /api/config/panel", p.requireAuth(p.jsonGuard(p.handlePanelPut)))
	mux.HandleFunc("/", p.handleRoot)
	return logging(mux)
}

func jsonOut(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	jsonOut(w, code, map[string]any{"ok": false, "error": msg})
}

// decodeJSON reads a capped JSON body; on failure it has already answered.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		jsonError(w, http.StatusBadRequest, "malformed or oversized JSON body")
		return false
	}
	return true
}

// requireAuth guards an API endpoint: session cookie or bearer token.
func (p *panel) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !p.store.valid(p.sessionToken(r)) {
			jsonError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		next(w, r)
	}
}

// sessionToken pulls the token from the session cookie or the Bearer header.
func (p *panel) sessionToken(r *http.Request) string {
	if c, err := r.Cookie("agenty_panel_session"); err == nil && c.Value != "" {
		return c.Value
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(h[len("Bearer "):])
	}
	return ""
}

// jsonGuard refuses mutations whose body is not JSON — a cross-site form
// post cannot set Content-Type: application/json without a CORS preflight,
// which this server never answers with CORS headers.
func (p *panel) jsonGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			jsonError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return
		}
		next(w, r)
	}
}

func (p *panel) handleHealth(w http.ResponseWriter, r *http.Request) {
	jsonOut(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------------------
// login / session
// ---------------------------------------------------------------------------

func (p *panel) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	err := pamAuthenticate(body.Username, body.Password)
	switch {
	case err == nil:
		tok, exp := p.store.issue(p.ttl)
		if tok == "" {
			jsonError(w, http.StatusInternalServerError, "cannot mint a session token")
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "agenty_panel_session",
			Value:    tok,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   int(p.ttl.Seconds()),
		})
		logf("login ok user=%s", p.user)
		jsonOut(w, http.StatusOK, map[string]any{
			"ok":         true,
			"user":       p.user,
			"token":      tok,
			"expires_at": exp.UTC().Format(time.RFC3339),
		})
	case errors.Is(err, errNoAuthenticator):
		logf("login FAIL: no authenticator available")
		jsonError(w, http.StatusServiceUnavailable, "no PAM authenticator available on this system")
	default:
		// one generic 401 for every failure — no enumeration, no detail
		logf("login FAIL user=%s", body.Username)
		jsonError(w, http.StatusUnauthorized, "invalid credentials")
	}
}

func (p *panel) handleLogout(w http.ResponseWriter, r *http.Request) {
	p.store.drop(p.sessionToken(r))
	http.SetCookie(w, &http.Cookie{
		Name:     "agenty_panel_session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	jsonOut(w, http.StatusOK, map[string]any{"ok": true})
}

func (p *panel) handleSession(w http.ResponseWriter, r *http.Request) {
	tok := p.sessionToken(r)
	exp, _ := p.store.expiry(tok)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":         true,
		"user":       p.user,
		"expires_at": exp.UTC().Format(time.RFC3339),
	})
}

// ---------------------------------------------------------------------------
// pages
// ---------------------------------------------------------------------------

func (p *panel) handleRoot(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		jsonError(w, http.StatusNotFound, "no such endpoint")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if p.store.valid(p.sessionToken(r)) {
		fmt.Fprint(w, p.placeholderPage())
		return
	}
	fmt.Fprint(w, p.loginPage())
}

var loginPageTmpl = template.Must(template.New("login").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>agenty panel — sign in</title>
<style>
  :root { color-scheme: dark; }
  * { box-sizing: border-box; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center;
         background: #0b0e14; color: #d7dde8;
         font: 14px/1.5 "IBM Plex Mono", ui-monospace, monospace; }
  .card { width: min(26rem, 92vw); background: #11151f; border: 1px solid #232a38;
          border-radius: 8px; padding: 1.75rem 1.75rem 1.5rem; }
  h1 { margin: 0 0 .25rem; font-size: 1rem; letter-spacing: .02em; color: #e8edf5; }
  .sub { margin: 0 0 1.25rem; color: #8492a6; font-size: .8rem; }
  label { display: block; margin: .75rem 0 .3rem; color: #9aa7b8; font-size: .78rem; }
  input { width: 100%; padding: .5rem .6rem; background: #0b0e14; color: #e8edf5;
          border: 1px solid #2a3242; border-radius: 5px; font: inherit; }
  input:focus { outline: 1px solid #4c8dff; border-color: #4c8dff; }
  button { margin-top: 1.25rem; width: 100%; padding: .55rem; cursor: pointer;
           background: #1d4ed8; color: #fff; border: 0; border-radius: 5px;
           font: 600 .85rem "IBM Plex Mono", ui-monospace, monospace; }
  button:hover { background: #2563eb; }
  .err { margin-top: .9rem; color: #f87171; font-size: .8rem; min-height: 1.2em; }
  .footnote { margin-top: 1.1rem; color: #64748b; font-size: .72rem; }
</style>
</head>
<body>
<form class="card" id="f" autocomplete="off">
  <h1>agenty panel</h1>
  <p class="sub">settings for the agenty framework on this machine</p>
  <label for="u">username</label>
  <input id="u" name="username" value="{{.User}}" autocomplete="username">
  <label for="p">password</label>
  <input id="p" name="password" type="password" autocomplete="current-password">
  <button type="submit">Sign in</button>
  <div class="err" id="e"></div>
  <p class="footnote">Signed in via PAM — the machine account and its password;
  the panel never stores them.</p>
</form>
<script>
document.getElementById('f').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const e = document.getElementById('e');
  e.textContent = '';
  try {
    const res = await fetch('/api/login', {
      method: 'POST',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({
        username: document.getElementById('u').value,
        password: document.getElementById('p').value
      })
    });
    const body = await res.json();
    if (res.ok && body.ok) { location.reload(); return; }
    e.textContent = body.error || ('sign-in failed (' + res.status + ')');
  } catch (err) {
    e.textContent = 'sign-in failed: ' + err;
  }
});
</script>
</body>
</html>
`))

func (p *panel) loginPage() string {
	var sb strings.Builder
	if err := loginPageTmpl.Execute(&sb, map[string]string{"User": html.EscapeString(p.user)}); err != nil {
		return "<h1>agenty panel</h1><p>template error</p>"
	}
	return sb.String()
}

func (p *panel) placeholderPage() string {
	return `<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><title>agenty panel</title>
<style>
  body { margin: 0; min-height: 100vh; display: grid; place-items: center;
         background: #0b0e14; color: #d7dde8;
         font: 14px/1.6 "IBM Plex Mono", ui-monospace, monospace; }
  .card { width: min(34rem, 92vw); background: #11151f; border: 1px solid #232a38;
          border-radius: 8px; padding: 1.5rem; }
  code { color: #7dd3a0; }
  a { color: #6ea8fe; }
  button { margin-top: 1rem; padding: .4rem .8rem; cursor: pointer; background: #1f2937;
           color: #e8edf5; border: 1px solid #2a3242; border-radius: 5px; font: inherit; }
</style></head>
<body>
<div class="card">
  <h1 style="font-size:1rem;margin:0 0 .5rem">agenty panel — backend running</h1>
  <p style="color:#8492a6">Signed in as <code>` + html.EscapeString(p.user) + `</code>.
  The six designed screens ship with LOCA-31 against this API.</p>
  <p>Config surface: <a href="/api/config/watch">watch</a> ·
  <a href="/api/config/prompts">prompts</a> ·
  <a href="/api/config/mcp">mcp</a> ·
  <a href="/api/config/panel">panel</a></p>
  <button onclick="fetch('/api/logout',{method:'POST'}).then(()=>location.reload())">Sign out</button>
</div>
</body>
</html>`
}

// ---------------------------------------------------------------------------
// config endpoints — watch.conf
// ---------------------------------------------------------------------------

func (p *panel) watchPath() string { return filepath.Join(p.confDir, "watch.conf") }
func (p *panel) panelPath() string { return filepath.Join(p.confDir, "panel.conf") }
func (p *panel) pullPath() string {
	return filepath.Join(p.confDir, "prompt-pull.md")
}
func (p *panel) continuePath() string {
	return filepath.Join(p.confDir, "prompt-continue.md")
}
func (p *panel) mcpPath() string { return filepath.Join(p.confDir, "mcp-keep.json") }

func (p *panel) handleWatchGet(w http.ResponseWriter, r *http.Request) {
	keys, _, err := confKeys(p.watchPath(), watchKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "path": p.watchPath(), "keys": keys})
}

func (p *panel) handleWatchPut(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	if !decodeJSON(w, r, &body) {
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	keys, lines, err := confKeys(p.watchPath(), watchKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	changed := []string{}
	for _, key := range sortedKeys(body) {
		val := body[key]
		// editable when catalogued or already present in the file
		spec, known := watchKnobs[key]
		inFile := false
		for _, raw := range lines {
			if confLineKey(raw) == key {
				inFile = true
				break
			}
		}
		if !known && !inFile {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("%s: not a known watch.conf knob", key))
			return
		}
		typ := "raw"
		if known {
			typ = spec.typ
		} else if v, ok := keys[key]; ok {
			typ = v.Type
		}
		if err := validateKnobValue(key, typ, val); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		next, ch, err := setConfValue(lines, key, val)
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		lines = next
		if ch {
			changed = append(changed, key)
		}
	}
	backup := ""
	if len(changed) > 0 {
		backup, err = writeAtomic(p.watchPath(), renderConfLines(lines))
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		logf("config write %s changed=%v backup=%s", p.watchPath(), strings.Join(changed, ","), orNone(backup))
	}
	newKeys := confKeysFromLines(lines, watchKnobs)
	resp := map[string]any{"ok": true, "changed": changed, "keys": newKeys}
	if backup != "" {
		resp["backup"] = backup
	} else {
		resp["backup"] = nil
	}
	jsonOut(w, http.StatusOK, resp)
}

// confLineKey extracts the key of a conf line ("", when not an assignment).
func confLineKey(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" || strings.HasPrefix(t, "#") {
		return ""
	}
	eq := strings.Index(t, "=")
	if eq <= 0 {
		return ""
	}
	key := strings.TrimSpace(t[:eq])
	if !isIdent(key) {
		return ""
	}
	return key
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// config endpoints — prompts
// ---------------------------------------------------------------------------

func (p *panel) handlePromptsGet(w http.ResponseWriter, r *http.Request) {
	read := func(path string) map[string]any {
		b, err := os.ReadFile(path)
		return map[string]any{
			"path":    path,
			"content": string(b),
			"exists":  err == nil,
		}
	}
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":       true,
		"pull":     read(p.pullPath()),
		"continue": read(p.continuePath()),
	})
}

func (p *panel) handlePromptsPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pull     *string `json:"pull"`
		Continue *string `json:"continue"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	changed := []string{}
	backup := ""
	for _, item := range []struct {
		name string
		path string
		val  *string
	}{{"pull", p.pullPath(), body.Pull}, {"continue", p.continuePath(), body.Continue}} {
		if item.val == nil {
			continue
		}
		if strings.ContainsRune(*item.val, 0) {
			jsonError(w, http.StatusBadRequest, item.name+": NUL bytes are not allowed")
			return
		}
		cur, err := os.ReadFile(item.path)
		if err != nil && !os.IsNotExist(err) {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err == nil && string(cur) == *item.val {
			continue // unchanged → no write, no backup
		}
		b, err := writeAtomic(item.path, *item.val)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if b != "" {
			backup = b
		}
		changed = append(changed, item.name)
	}
	if len(changed) > 0 {
		logf("config write prompts changed=%v backup=%s", strings.Join(changed, ","), orNone(backup))
	}
	resp := map[string]any{"ok": true, "changed": changed}
	if backup != "" {
		resp["backup"] = backup
	} else {
		resp["backup"] = nil
	}
	jsonOut(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// config endpoints — MCP allowlist
// ---------------------------------------------------------------------------

func (p *panel) readMCPDoc() (map[string]any, error) {
	doc := map[string]any{"mcpServers": map[string]any{}}
	b, err := os.ReadFile(p.mcpPath())
	if err != nil {
		if os.IsNotExist(err) {
			return doc, nil // fresh host: the panel serves an empty allowlist
		}
		return nil, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(b, &parsed); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", p.mcpPath(), err)
	}
	if parsed == nil {
		parsed = map[string]any{}
	}
	if _, ok := parsed["mcpServers"].(map[string]any); !ok {
		parsed["mcpServers"] = map[string]any{}
	}
	return parsed, nil
}

func (p *panel) handleMcpGet(w http.ResponseWriter, r *http.Request) {
	doc, err := p.readMCPDoc()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	masked, paths := maskMCP(doc)
	servers, _ := masked["mcpServers"].(map[string]any)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":           true,
		"path":         p.mcpPath(),
		"mask":         secretMask,
		"servers":      servers,
		"masked_paths": paths,
	})
}

func (p *panel) handleMcpPut(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if !decodeJSON(w, r, &body) {
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	existing, err := p.readMCPDoc()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	merged, changed, err := mergeMCP(existing, body)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	backup := ""
	if changed {
		content, err := marshalMCP(merged)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		// secrets land in this file: when creating it fresh use 0600; when
		// replacing, writeAtomicMode keeps the existing file's mode.
		backup, err = writeAtomicMode(p.mcpPath(), content, 0o600)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		logf("config write %s changed=true backup=%s", p.mcpPath(), orNone(backup))
	}
	masked, paths := maskMCP(merged)
	servers, _ := masked["mcpServers"].(map[string]any)
	resp := map[string]any{"ok": true, "changed": changed, "servers": servers, "masked_paths": paths}
	if backup != "" {
		resp["backup"] = backup
	} else {
		resp["backup"] = nil
	}
	jsonOut(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// config endpoints — the panel's own knobs
// ---------------------------------------------------------------------------

func (p *panel) handlePanelGet(w http.ResponseWriter, r *http.Request) {
	keys, _, err := confKeys(p.panelPath(), panelKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Report the EFFECTIVE values — what the running server resolved from
	// panel.conf > env > defaults — not just the file's state: that is what
	// the operator is asking about. File edits made after the start show up
	// here only after the restart the PUT response announces.
	set := func(key, val string) {
		if v, ok := keys[key]; ok {
			v.Value = val
			keys[key] = v
		}
	}
	set("PANEL_PORT", strconv.Itoa(p.port))
	set("PANEL_BIND", p.bind)
	set("PANEL_SESSION_MINUTES", strconv.Itoa(int(p.ttl.Minutes())))
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":     true,
		"path":   p.panelPath(),
		"keys":   keys,
		"listen": net.JoinHostPort(p.bind, strconv.Itoa(p.port)),
		"note":   "changes to these knobs apply on the next panel start",
	})
}

func (p *panel) handlePanelPut(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	if !decodeJSON(w, r, &body) {
		return
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, lines, err := confKeys(p.panelPath(), panelKnobs)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	fresh := len(lines) == 0 // panel.conf absent → the file gets a header comment
	changed := []string{}
	restart := false
	for _, key := range sortedKeys(body) {
		spec, known := panelKnobs[key]
		if !known {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("%s: not a panel knob", key))
			return
		}
		if err := validateKnobValue(key, spec.typ, body[key]); err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		next, ch, err := setConfValue(lines, key, body[key])
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		lines = next
		if ch {
			changed = append(changed, key)
			if key == "PANEL_PORT" || key == "PANEL_BIND" {
				restart = true
			}
		}
	}
	backup := ""
	if len(changed) > 0 {
		content := renderConfLines(lines)
		if fresh {
			content = "# agenty panel settings — written by `agenty panel` (LOCA-30).\n" +
				"# Precedence: this file > environment > built-in defaults (watch.conf's contract).\n" + content
		}
		backup, err = writeAtomic(p.panelPath(), content)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		logf("config write %s changed=%v backup=%s", p.panelPath(), strings.Join(changed, ","), orNone(backup))
	}
	newKeys := confKeysFromLines(lines, panelKnobs)
	resp := map[string]any{"ok": true, "changed": changed, "keys": newKeys, "restart_required": restart}
	if backup != "" {
		resp["backup"] = backup
	} else {
		resp["backup"] = nil
	}
	jsonOut(w, http.StatusOK, resp)
}
