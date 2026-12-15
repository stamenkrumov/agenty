package main

// `agenty ui` — the web-UI server: the whole experience (LOCA-87, the first
// outcome of the web-UI story, docs/PLAN-web-ui.md §3).
//
// The same server machinery as `agenty panel` — PAM auth through setuid sudo
// (panel_auth.go, reused verbatim), the in-memory session store, the JSON
// guard and request logging, the embedded shell document and assets — with
// its own config file, its own bind guard and its own cookie name, so a
// panel session never authorizes the UI and vice versa (PLAN-web-ui §3).
//
// The knobs live in ~/.config/agenty/ui.conf with the same precedence the
// watcher gives watch.conf: ui.conf > environment > built-in defaults.
// Unlike the panel (localhost-first, default bind 127.0.0.1) the UI is
// reachable on the network by request (default bind 0.0.0.0), and its bind
// policy is LOCA-96's warn and allow — the operator's ask, replacing the
// LOCA-87 fail-closed refusal: a non-loopback bind STARTS and logs a loud
// warning naming the exposure and how to narrow the scope. The optional
// --local / --network <addr> flags narrow the scope for one run (the CLI
// beats ui.conf and the environment), and a configured-but-broken TLS pair
// is still a refusal — never a silent downgrade to cleartext.
//
// This task lands the server, its access model and its bind policy. The
// monitoring API (LOCA-88), the steering API (LOCA-89) and the new screens
// (LOCA-90) hang on this server's routes; the settings screens of
// `agenty panel` already ride the embedded shell served here.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const uiUsage = `agenty ui — the web-UI server: the whole experience (LOCA-87)

The operational face of the framework over HTTP(S): PAM login (the
machine user + password, verified through the system PAM stack via
setuid sudo — the panel's auth, reused verbatim), an in-memory session
store, and the embedded UI (three static assets, no network fetches).
The monitoring and steering APIs hang on this server in the story's
later outcomes; this command is the server, its access model and its
bind policy.

usage: agenty ui [-h] [--local] [--network <addr>]

  the knobs live in ~/.config/agenty/ui.conf, the environment (same
  names) and the defaults, with the file winning over the environment
  exactly like watch.conf does for the watcher:

  UI_PORT             port to listen on             (default 8421)
  UI_BIND             bind address                  (default 0.0.0.0)
  UI_SESSION_MINUTES  session-token lifetime (min)  (default 480)
  UI_TLS_CERT         TLS certificate file    (a TLS pair is both
  UI_TLS_KEY          TLS key file             files or neither)
  UI_ALLOW_INSECURE   legacy — see the bind policy below

  bind-scope flags (override UI_BIND for this run — the most
  explicit input wins over ui.conf and the environment):

  --local             bind 127.0.0.1 — loopback only; nothing beyond
                      this machine can reach the UI
  --network <addr>    bind one address (an IP or localhost), e.g.
                      --network 192.168.1.50 — the box's LAN address

  the bind policy is warn and allow (LOCA-96; it replaces the LOCA-87
  fail-closed refusal at the operator's ask): the default bind IS
  0.0.0.0, so a plain "agenty ui" on a reachable network STARTS and
  logs a loud warning naming the exposure — cleartext included when no
  TLS pair is configured. Narrow the scope with --local, --network
  <addr> or UI_BIND=127.0.0.1, and keep the box behind a firewall; a
  TLS pair (UI_TLS_CERT + UI_TLS_KEY) is the recommended posture for
  encrypted transport. A half-configured or broken TLS pair is still a
  refusal — never a silent downgrade to cleartext. UI_ALLOW_INSECURE
  is kept only so existing configs and environments keep working; a
  non-loopback bind no longer needs it.

  The systemd unit agenty-ui.service is OFF by default like the
  panel's: AGENTY_ENABLE_UI=1 ./install.sh seeds and enables it.
  "agenty panel" is unchanged — its own localhost face, its own
  sessions (a panel session never authorizes the UI, and vice versa).`

// uiSettings is the resolved startup configuration.
type uiSettings struct {
	port           int
	bind           string
	sessionMinutes int
	tlsCert        string
	tlsKey         string
	allowInsecure  string
	source         string // "default" | "env" | "ui.conf"
}

// uiServer is the server state. The shell (*panel) carries the embedded
// document's rendering fields (user, TTL label, bind/port, conf dir); its
// store IS the server's store — one session store per process, so a panel
// token minted in another process can never validate here.
type uiServer struct {
	shell   *panel
	store   *sessionStore
	ttl     time.Duration
	user    string
	port    int
	bind    string
	started time.Time

	// LOCA-89: the steering API's serialization point — one grace chain /
	// spawn chain / marker write per server at a time (PLAN-web-ui §9). The
	// prompt files resolve once per process (PromptDir is env-stable); a
	// per-request resolve would leak a builtin-prompt temp on every call.
	steerMu        sync.Mutex
	promptOnce     sync.Once
	promptContinue string
	promptPull     string
}

// uiDie is the ui's own fatal-error voice — the same lesson as panelDie
// (LOCA-36): a ui refusal must never read as a watcher failure. Messages
// passed here must NOT carry their own "agenty ui:" prefix.
func uiDie(msg string) {
	fmt.Fprintf(os.Stderr, "agenty ui: error: %s\n", msg)
	os.Exit(1)
}

func uiMain(args []string) {
	for _, a := range args {
		switch a {
		case "-h", "--help", "help":
			fmt.Print(uiUsage)
			os.Exit(0)
		}
	}

	// LOCA-96 bind-scope flags: --local / --network <addr> override the
	// resolved UI_BIND for this run — the most explicit input wins over
	// ui.conf and the environment. An unknown option is refused here with
	// the ui's own wording (the old parse loop's contract, kept).
	bindFlag, err := parseUiBindFlags(args)
	if err != nil {
		uiDie(err.Error())
	}

	confDir := panelConfigDir()
	sett, err := resolveUISettings(confDir)
	if err != nil {
		uiDie(err.Error())
	}
	if bindFlag != "" {
		sett.bind = bindFlag
		sett.source = "cli"
	}

	// The TLS pair is validated BEFORE the bind decision: a half-configured
	// or broken pair is a refusal even on a loopback bind — the operator
	// asked for TLS, so a broken pair must never silently downgrade.
	tlsCert, tlsKey, err := resolveUITLS(sett)
	if err != nil {
		uiDie(err.Error())
	}

	// LOCA-96 bind policy (warn and allow — the operator's ask, replacing
	// the LOCA-87 fail-closed refusal): the default bind IS 0.0.0.0, so a
	// plain `agenty ui` on a reachable network STARTS and logs the loud
	// warning instead of refusing. The warning names the exposure, says
	// when it serves cleartext, and points at the scope-narrowing flags;
	// it runs on the RESOLVED settings (cli flag > ui.conf > env > default)
	// and every restart path — the only way a bind change takes effect —
	// passes through here.
	if warn := uiBindWarning(sett.bind, tlsCert != ""); warn != "" {
		logf("%s", warn)
	}

	user, err := currentUsername()
	if err != nil {
		// A host with no readable passwd entry cannot run the PAM login;
		// fail closed rather than serve an unverifiable UI.
		uiDie("cannot resolve the machine user: " + err.Error())
	}

	// Bind BEFORE announcing anything: a second ui on a taken port must
	// refuse cleanly, and the listener error is the only place that is
	// decided (the panel's precedent).
	addr := net.JoinHostPort(sett.bind, strconv.Itoa(sett.port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		uiDie("bind " + addr + " failed: " + err.Error())
	}

	now := time.Now()
	// LOCA-91: the login card names the bind and the transport before the
	// password is typed (PLAN-web-ui §5) — an operator on the network sees
	// whether this sign-in crosses it encrypted or not.
	transport := "insecure — cleartext on the network"
	if tlsCert != "" {
		transport = "TLS — encrypted"
	} else if isLoopbackBind(sett.bind) {
		transport = "loopback, no TLS"
	}
	sh := &panel{
		confDir:   confDir,
		store:     newSessionStore(),
		ttl:       time.Duration(sett.sessionMinutes) * time.Minute,
		user:      user,
		port:      sett.port,
		bind:      sett.bind,
		started:   now,
		face:      "ui", // the grouped operational nav (LOCA-90); the panel face stays "panel"
		transport: transport,
	}
	s := &uiServer{
		shell:   sh,
		store:   sh.store,
		ttl:     sh.ttl,
		user:    user,
		port:    sett.port,
		bind:    sett.bind,
		started: now,
	}

	sudoPath, sudoErr := exec.LookPath("sudo")
	if sudoErr != nil {
		logf("WARNING: no sudo in PATH — PAM login will answer 503 (fail closed)")
	}

	tlsMode := "no"
	if tlsCert != "" {
		tlsMode = "yes"
	}
	logf("agenty ui listening on %s (settings from %s; session TTL %dm; config dir %s; TLS: %s; PAM oracle: %s)",
		ln.Addr().String(), sett.source, sett.sessionMinutes, confDir, tlsMode, orNone(sudoPath))

	srv := &http.Server{
		Handler:           s.routes(),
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
	var serveErr error
	if tlsCert != "" {
		serveErr = srv.ServeTLS(ln, tlsCert, tlsKey)
	} else {
		serveErr = srv.Serve(ln)
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		uiDie("serve failed: " + serveErr.Error())
	}
	logf("agenty ui stopped")
}

// resolveUISettings applies the documented precedence: built-in defaults,
// then the environment, then ui.conf (the file wins — the same contract
// watch.conf and panel.conf give).
func resolveUISettings(confDir string) (uiSettings, error) {
	s := uiSettings{port: 8421, bind: "0.0.0.0", sessionMinutes: 480, source: "default"}
	apply := func(key, val string) bool {
		switch key {
		case "UI_PORT":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 || n > 65535 {
				logf("WARNING: %s=%q is not a valid port — keeping previous value", key, val)
				return false
			}
			s.port = n
		case "UI_BIND":
			if strings.TrimSpace(val) == "" {
				logf("WARNING: UI_BIND is empty — keeping previous value")
				return false
			}
			s.bind = val
		case "UI_SESSION_MINUTES":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > 43200 {
				logf("WARNING: UI_SESSION_MINUTES=%q outside 1..43200 — keeping previous value", val)
				return false
			}
			s.sessionMinutes = n
		case "UI_TLS_CERT", "UI_TLS_KEY", "UI_ALLOW_INSECURE":
			// Paths and the opt-in flag: any value is representable; the
			// guard and resolveUITLS decide what is usable.
			switch key {
			case "UI_TLS_CERT":
				s.tlsCert = val
			case "UI_TLS_KEY":
				s.tlsKey = val
			default:
				s.allowInsecure = val
			}
		default:
			return false
		}
		return true
	}
	if v, ok := os.LookupEnv("UI_PORT"); ok && v != "" && apply("UI_PORT", v) {
		s.source = "env"
	}
	if v, ok := os.LookupEnv("UI_BIND"); ok && v != "" && apply("UI_BIND", v) {
		s.source = "env"
	}
	if v, ok := os.LookupEnv("UI_SESSION_MINUTES"); ok && v != "" && apply("UI_SESSION_MINUTES", v) {
		s.source = "env"
	}
	if v, ok := os.LookupEnv("UI_TLS_CERT"); ok && v != "" && apply("UI_TLS_CERT", v) {
		s.source = "env"
	}
	if v, ok := os.LookupEnv("UI_TLS_KEY"); ok && v != "" && apply("UI_TLS_KEY", v) {
		s.source = "env"
	}
	if v, ok := os.LookupEnv("UI_ALLOW_INSECURE"); ok && v != "" && apply("UI_ALLOW_INSECURE", v) {
		s.source = "env"
	}
	// ui.conf last → wins (watch.conf precedence mirrored)
	lines, err := readConfLines(filepath.Join(confDir, "ui.conf"))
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
			s.source = "ui.conf"
		}
	}
	return s, nil
}

// resolveUITLS validates the TLS pair: both files configured and usable, or
// neither. It returns ("", "", nil) when no pair is configured and the two
// paths when the pair is complete; otherwise an error naming the problem —
// a half-configured pair names the missing knob, a missing file names the
// path. Fail closed: never a silent downgrade to cleartext.
func resolveUITLS(s uiSettings) (cert, key string, err error) {
	c := strings.TrimSpace(s.tlsCert)
	k := strings.TrimSpace(s.tlsKey)
	switch {
	case c == "" && k == "":
		return "", "", nil
	case c != "" && k == "":
		return "", "", fmt.Errorf("UI_TLS_CERT is set but UI_TLS_KEY is not — a TLS pair is both files or neither")
	case c == "" && k != "":
		return "", "", fmt.Errorf("UI_TLS_KEY is set but UI_TLS_CERT is not — a TLS pair is both files or neither")
	}
	for _, f := range []struct{ knob, path string }{
		{"UI_TLS_CERT", c},
		{"UI_TLS_KEY", k},
	} {
		if _, statErr := os.Stat(f.path); statErr != nil {
			return "", "", fmt.Errorf("%s (%s) is not usable: %v", f.knob, f.path, statErr)
		}
	}
	return c, k, nil
}

// uiBindWarning is the LOCA-96 bind policy's pure decision: a loopback bind
// gets no warning; EVERY non-loopback bind gets the loud one — the old
// fail-closed refusal (LOCA-87) is gone by operator ask, the warning is the
// guard now. It names the bind, the exposure and the ways to narrow the
// scope; the cleartext line appears only when no TLS pair is configured.
func uiBindWarning(bind string, tlsOK bool) string {
	if isLoopbackBind(bind) {
		return ""
	}
	w := "WARNING: binding " + bind +
		" — the web UI is exposed BEYOND this machine: anyone who can reach this address " +
		"can attempt PAM login and reach the framework's operational face."
	if !tlsOK {
		w += " It is serving CLEARTXT — logins and session tokens cross the network unencrypted."
	}
	w += " Narrow the scope: agenty ui --local (loopback only), agenty ui --network <addr> " +
		"(one address), or UI_BIND=127.0.0.1 in ~/.config/agenty/ui.conf — and keep the box " +
		"behind a firewall. (LOCA-96 bind policy: warn and allow.)"
	return w
}

// parseUiBindFlags reads the optional bind-scope flags (LOCA-96): --local
// binds loopback, --network <addr> binds one address; the two are mutually
// exclusive, and the flag's bind overrides UI_BIND (conf and env alike) for
// this run. An unknown option is refused here with the ui's own wording so
// `agenty ui --bogus` keeps failing cleanly (the old parse loop's contract).
func parseUiBindFlags(args []string) (string, error) {
	var bind string
	var setLocal, setNetwork bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--local":
			if setNetwork {
				return "", errors.New("--local and --network cannot be combined — pick one bind scope")
			}
			bind, setLocal = "127.0.0.1", true
		case "--network":
			if setLocal {
				return "", errors.New("--local and --network cannot be combined — pick one bind scope")
			}
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", errors.New("--network wants an address — e.g. --network 192.168.1.50 (see --help)")
			}
			i++
			addr := args[i]
			if net.ParseIP(addr) == nil && !strings.EqualFold(addr, "localhost") {
				return "", errors.New("--network wants an IP address (e.g. 192.168.1.50) or localhost")
			}
			bind, setNetwork = addr, true
		default:
			return "", fmt.Errorf("unknown option '%s' (see --help)", args[i])
		}
	}
	if !setLocal && !setNetwork {
		return "", nil
	}
	return bind, nil
}

// ---------------------------------------------------------------------------
// routing + handlers — the auth/session surface, with the ui's own cookie.
// ---------------------------------------------------------------------------

func (s *uiServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("GET /api/session", s.requireAuth(s.handleSession))
	mux.HandleFunc("POST /api/logout", s.requireAuth(s.handleLogout))
	// LOCA-88 monitoring API — the read-only routes the operational screens
	// render from (docs/PLAN-web-ui.md §4). Handlers in ui_monitor.go: the
	// probe-carrying ones serialize under the panel's status mutex exactly
	// like the panel's /api/status; every route is auth'd.
	mux.HandleFunc("GET /api/ui/sessions", s.requireAuth(s.handleUiSessions))
	mux.HandleFunc("GET /api/ui/trace/{project}", s.requireAuth(s.handleUiTrace))
	mux.HandleFunc("GET /api/ui/queue", s.requireAuth(s.handleUiQueue))
	mux.HandleFunc("GET /api/ui/log", s.requireAuth(s.handleUiLog))
	mux.HandleFunc("GET /api/ui/pane/{project}", s.requireAuth(s.handleUiPane))
	// LOCA-89 steering API — the write routes (docs/PLAN-web-ui.md §4):
	// per-project pause/resume/rotate/stop/spawn and the daemon's own
	// pass/restart. Handlers in ui_steer.go: rotate/stop run the daemon's
	// grace chain synchronously under the steer mutex, spawn runs the
	// daemon's guard chain and refuses gated spawns with its own wording,
	// and every action is audit-logged to watch.log with the acting user.
	mux.HandleFunc("POST /api/ui/steer/{project}", s.requireAuth(s.shell.jsonGuard(s.handleUiSteer)))
	mux.HandleFunc("POST /api/ui/daemon", s.requireAuth(s.shell.jsonGuard(s.handleUiDaemon)))
	// LOCA-91: the access & security card and the signed-in sessions card
	// (doop frame 28) — handlers in ui_settings.go.
	mux.HandleFunc("GET /api/ui/access", s.requireAuth(s.handleUiAccessGet))
	mux.HandleFunc("PUT /api/ui/access", s.requireAuth(s.shell.jsonGuard(s.handleUiAccessPut)))
	mux.HandleFunc("GET /api/ui/auth-sessions", s.requireAuth(s.handleUiAuthSessions))
	// LOCA-91: the panel's settings routes ride the ui server under the UI's
	// sign-in — the Settings screens are those routes' faces, not a parallel
	// implementation (PLAN-web-ui §4). Auth is the UI's own: the panel keeps
	// its requireAuth on its own mux, so the two commands never share a
	// session space (PLAN-web-ui §3). The panel's health/login/session/
	// logout are the ui's own above; everything else mounts here verbatim.
	p := s.shell
	mux.HandleFunc("GET /api/status", s.requireAuth(p.handleStatus))
	mux.HandleFunc("GET /api/config/watch", s.requireAuth(p.handleWatchGet))
	mux.HandleFunc("PUT /api/config/watch", s.requireAuth(p.jsonGuard(p.handleWatchPut)))
	mux.HandleFunc("GET /api/config/prompts", s.requireAuth(p.handlePromptsGet))
	mux.HandleFunc("PUT /api/config/prompts", s.requireAuth(p.jsonGuard(p.handlePromptsPut)))
	mux.HandleFunc("GET /api/config/mcp", s.requireAuth(p.handleMcpGet))
	mux.HandleFunc("PUT /api/config/mcp", s.requireAuth(p.jsonGuard(p.handleMcpPut)))
	mux.HandleFunc("GET /api/config/panel", s.requireAuth(p.handlePanelGet))
	mux.HandleFunc("PUT /api/config/panel", s.requireAuth(p.jsonGuard(p.handlePanelPut)))
	mux.HandleFunc("POST /api/watcher/pause", s.requireAuth(p.jsonGuard(p.handleWatcherPause)))
	mux.HandleFunc("POST /api/watcher/resume", s.requireAuth(p.jsonGuard(p.handleWatcherResume)))
	mux.HandleFunc("POST /api/watcher/register", s.requireAuth(p.jsonGuard(p.handleWatcherRegister)))
	mux.HandleFunc("POST /api/prompts/restore", s.requireAuth(p.jsonGuard(p.handlePromptsRestore)))
	mux.HandleFunc("GET /api/tools", s.requireAuth(p.handleToolsGet))
	mux.HandleFunc("PUT /api/tools", s.requireAuth(p.jsonGuard(p.handleToolsPut)))
	mux.HandleFunc("GET /api/tools/catalog", s.requireAuth(p.handleToolsCatalogGet))
	mux.HandleFunc("POST /api/tools/refresh", s.requireAuth(p.jsonGuard(p.handleToolsRefresh)))
	mux.HandleFunc("GET /api/agents", s.requireAuth(p.handleAgentsGet))
	mux.HandleFunc("POST /api/agents/select", s.requireAuth(p.jsonGuard(p.handleAgentsSelect)))
	mux.HandleFunc("GET /api/endpoints", s.requireAuth(p.handleEndpointsGet))
	mux.HandleFunc("POST /api/endpoints/select", s.requireAuth(p.jsonGuard(p.handleEndpointsSelect)))
	mux.HandleFunc("POST /api/endpoints/add", s.requireAuth(p.jsonGuard(p.handleEndpointsAdd)))
	mux.HandleFunc("GET /api/setup", s.requireAuth(p.handleSetupGet))
	mux.HandleFunc("POST /api/setup/answer", s.requireAuth(p.jsonGuard(p.handleSetupAnswer)))
	mux.HandleFunc("POST /api/setup/skip", s.requireAuth(p.jsonGuard(p.handleSetupSkip)))
	mux.HandleFunc("POST /api/setup/probe", s.requireAuth(p.jsonGuard(p.handleSetupProbe)))
	mux.HandleFunc("GET /api/watchers", s.requireAuth(p.handleCwList))
	mux.HandleFunc("POST /api/watchers", s.requireAuth(p.jsonGuard(p.handleCwCreate)))
	mux.HandleFunc("GET /api/watchers/{name}", s.requireAuth(p.handleCwGet))
	mux.HandleFunc("PUT /api/watchers/{name}", s.requireAuth(p.jsonGuard(p.handleCwPut)))
	mux.HandleFunc("DELETE /api/watchers/{name}", s.requireAuth(p.jsonGuard(p.handleCwDelete)))
	mux.HandleFunc("POST /api/watchers/{name}/run", s.requireAuth(p.jsonGuard(p.handleCwRun)))
	// The embedded shell and its assets — the settings screens of the panel
	// ride here unchanged; the new operational screens land on this mux in
	// LOCA-88..90.
	mux.HandleFunc("/ui/", s.shell.handleUI)
	mux.HandleFunc("/", s.shell.handleRoot)
	return logging(mux)
}

// requireAuth guards an API endpoint: session cookie or bearer token.
func (s *uiServer) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.store.valid(s.sessionToken(r)) {
			jsonError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		next(w, r)
	}
}

// sessionToken pulls the token from the ui's session cookie or the Bearer
// header. The cookie name differs from the panel's on purpose: the two
// commands keep separate session spaces (PLAN-web-ui §3).
func (s *uiServer) sessionToken(r *http.Request) string {
	if c, err := r.Cookie("agenty_ui_session"); err == nil && c.Value != "" {
		return c.Value
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(h[len("Bearer "):])
	}
	return ""
}

func (s *uiServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	jsonOut(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *uiServer) handleLogin(w http.ResponseWriter, r *http.Request) {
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
		tok, exp := s.store.issue(s.ttl)
		if tok == "" {
			jsonError(w, http.StatusInternalServerError, "cannot mint a session token")
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "agenty_ui_session",
			Value:    tok,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   int(s.ttl.Seconds()),
		})
		logf("login ok user=%s", s.user)
		jsonOut(w, http.StatusOK, map[string]any{
			"ok":         true,
			"user":       s.user,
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

func (s *uiServer) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.store.drop(s.sessionToken(r))
	http.SetCookie(w, &http.Cookie{
		Name:     "agenty_ui_session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	jsonOut(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *uiServer) handleSession(w http.ResponseWriter, r *http.Request) {
	tok := s.sessionToken(r)
	exp, _ := s.store.expiry(tok)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":         true,
		"user":       s.user,
		"expires_at": exp.UTC().Format(time.RFC3339),
	})
}
