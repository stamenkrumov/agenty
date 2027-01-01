package main

// `agenty panel` — the settings-panel backend (LOCA-30) + the designed UI
// (LOCA-31).
//
// A localhost-first HTTP server over the framework's config surface: the
// PAM login (panel_auth.go), the config read/write API (panel_config.go),
// the read-only status surface and watcher registry ops (panel_status.go)
// and the embedded six-screen UI (panel_ui.go + webui/, Doop canvas
// MgQy45lKWS). The panel keeps its own knobs (port / bind / session TTL)
// in ~/.config/agenty/panel.conf with the same precedence the watcher gives
// watch.conf: panel.conf > environment > built-in defaults.
//
// Surface (all JSON except the shell document and its two assets):
//
//	GET  /                 the shell (login card until /api/session says yes)
//	GET  /ui/<screen>      overview | general | setup | prompts | watcher | custom-watchers | mcp | tools
//	GET  /ui/app.css, .js   the embedded design system + app logic
//	GET  /api/health        liveness, unauthenticated
//	POST /api/login         {username,password} → {token,expires_at} + cookie
//	POST /api/logout        kills the session token
//	GET  /api/session       who am I
//	GET  /api/status        the read-only --status pass, serialized (LOCA-31)
//	POST /api/watcher/pause|resume|register   {folder} (LOCA-31)
//	GET/PUT /api/config/watch     watch.conf knobs (line-preserving edits)
//	GET/PUT /api/config/mcp       mcp-keep.json allowlist (secrets masked)
//	GET/PUT /api/config/panel    the panel's own knobs
//	GET  /api/tools              tool categories (LOCA-43)
//	PUT  /api/tools              {category, tools[], force?} — one ordered list
//	GET  /api/tools/catalog      the committed catalog + local overlay (browse)
//	POST /api/tools/refresh      {category?} — re-collect into the overlay
//	GET    /api/watchers             custom watcher definitions + stats (LOCA-56)
//	POST   /api/watchers             create {name, schedule, dir, prompt, …}
//	GET    /api/watchers/<name>       one definition + its prompt text
//	PUT    /api/watchers/<name>       edit keys in place (revalidated)
//	DELETE /api/watchers/<name>       remove the definition (state kept)
//	POST   /api/watchers/<name>/run   run now; {dry_run} decides
//	GET    /api/workflows             the workflow catalog: seeds + user entries (LOCA-154)
//	GET    /api/workflows/<name>      one entry in full, body included
//	PUT    /api/workflows/<name>      create, or overlay a seed (the seed stays byte-identical)
//	DELETE /api/workflows/<name>      remove the user entry; a shipped-only name refuses
//	GET    /api/workflows/<name>/compose   the composed text, sections labelled as the CLI shows them
//	POST   /api/workflows/<name>/attach|detach   {skill} — copy-on-write overlay edits
//	GET/PUT/DELETE /api/skills[/<name>]   the same shape for the skill catalog
//	GET  /api/audit/findings      the findings store (?mark=seen lists-and-marks)
//	POST /api/audit/scan          start one pass now (background; GET = state)
//	GET  /api/audit/scan           the pass state the screen polls
//	POST /api/audit/apply         git apply --check then apply, then record
//	POST /api/audit/dismiss       record a finding dismissed
//	GET/PUT /api/config/audit     the schedule knobs (line-preserving writer)
//
// Security posture (LOCA-30/31, hardened by LOCA-32): loopback bind by
// default — a non-loopback bind is REFUSED unless PANEL_ALLOW_NON_LOOPBACK=1
// is set in the environment, and even then starts behind a loud warning;
// mutations require Content-Type: application/json (a cross-site form post
// cannot set it without a CORS preflight, and the session cookie is
// SameSite=Strict + HttpOnly); request bodies capped at 1 MiB; session tokens
// are looked up in constant time (panel_auth.go); error bodies and logs
// never carry submitted secret material.

import (
	"context"
	"encoding/json"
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// panelUsage is the help a person reads first (LOCA-100, frame 29's
// treatment on the panel's localhost face): what the command does and how
// to open it, then the flags, then the knobs — the same shape `agenty ui
// --help` got in LOCA-99. The internal register — policy names, story
// history, task references — lives in the code comments and docs, never
// here; panelMain prints the brand banner above this text.
const panelUsage = `agenty panel — the settings panel for agenty.

Open http://localhost:8420 in your browser and sign in with your
machine account — the user you log in with on this machine.

USAGE

  agenty panel [-h] [--verbose]

FLAGS

  --verbose   show the start-up detail on the terminal

SETTINGS — in ~/.config/agenty/panel.conf, or the environment

  PANEL_PORT              port to listen on               default 8420
  PANEL_BIND               bind address                   default 127.0.0.1
  PANEL_SESSION_MINUTES   session lifetime, in minutes    default 480

The file wins over the environment, exactly like the watcher's own
config.

The panel is localhost-first: it stays on this machine unless you
deliberately point PANEL_BIND somewhere else and set
PANEL_ALLOW_NON_LOOPBACK=1 — it then warns loudly on every start. The
panel writes its own settings: sign in and edit them on the General
screen.`

// panelSettings is the resolved startup configuration.
type panelSettings struct {
	port           int
	bind           string
	sessionMinutes int
	source         string // "default" | "env" | "panel.conf"
}

// panel is the server state.
type panel struct {
	confDir  string
	store    *sessionStore
	ttl      time.Duration
	user     string     // the machine user (login verification target; never server-rendered — LOCA-137)
	port     int        // the resolved effective settings — GET /api/config/panel reports these
	bind     string     // (the file may have been edited since; those changes need a restart)
	started  time.Time  // process start — the About card and /api/status report it
	wmu      sync.Mutex // serializes config writes (one operator, cheap insurance)
	statusMu sync.Mutex // serializes status passes (one probe burst at a time)
	// face is which command's shell this process serves: "panel" (the
	// default — the flat settings nav) or "ui" (the grouped operational
	// nav of LOCA-90). The shell document is one template; the face picks
	// its nav and labels (PLAN-web-ui §2: the panel stays unchanged).
	face string
	// transport names the bind's transport for the ui face's login card
	// (LOCA-91, PLAN-web-ui §5): "TLS — encrypted", "loopback, no TLS" or
	// "insecure — cleartext on the network". Empty on the panel face, which
	// never shows the line.
	transport string
}

// panelDie is the panel's own fatal-error voice. die() in main.go hardcodes
// the WATCHER's prefix ("agenty watch: error:") for the watcher CLI; panelMain
// used to route its fatals through it, so a panel refusal read
// `agenty watch: error: agenty panel: refusing to bind ...` — a panel failure
// misattributed as a watcher failure (LOCA-36). Messages passed here must NOT
// carry their own "agenty panel:" prefix: the helper adds it. The watcher's
// output stays byte-identical — die() is untouched and the parity harnesses
// (tests/go-status-parity.sh) compare watcher log lines.
func panelDie(msg string) {
	fmt.Fprintf(os.Stderr, "agenty panel: error: %s\n", msg)
	os.Exit(1)
}

func panelMain(args []string) {
	for _, a := range args {
		switch a {
		case "-h", "--help", "help":
			// LOCA-100 (frame 29's treatment): the help opens with the
			// framework's brand mark, then what the command does and how
			// to open it — the same shape `agenty ui --help` got in
			// LOCA-99.
			fmt.Println(Banner(""))
			fmt.Println()
			fmt.Println(panelUsage)
			os.Exit(0)
		case "--verbose":
			// LOCA-100: the internal start-up detail's escape hatch — the
			// same flag `agenty ui` carries (LOCA-99). It binds nothing;
			// it only records the flag for cliui's Detail().
			SetVerbose(true)
		default:
			panelDie("unknown option '" + a + "' (see --help)")
		}
	}

	confDir := panelConfigDir()
	sett, err := resolvePanelSettings(confDir)
	if err != nil {
		panelDie(err.Error())
	}

	// LOCA-100 (docs/PLAN-cli-ux-guidance.md §2): the terminal is for the
	// person, the journal is for the machine — the split LOCA-99 gave
	// `agenty ui`. `tty` gates the two copies below; piped output (the
	// journal, the suites' logs) keeps today's lines byte-identical.
	tty := cliuiStdoutTTY()

	// LOCA-32 bind guard: the panel is localhost-first. A non-loopback bind
	// exposes the PAM login and the whole config API to the network, so it is
	// refused unless the operator opts in with PANEL_ALLOW_NON_LOOPBACK=1 —
	// and even then it starts behind a loud warning. The check runs on the
	// RESOLVED bind, so panel.conf and env alike are covered, and every
	// restart path (the only way a bind change takes effect) passes through
	// here. Fail closed: only "1"/"true" count as the opt-in.
	if !isLoopbackBind(sett.bind) {
		if !nonLoopbackOptIn(os.Getenv("PANEL_ALLOW_NON_LOOPBACK")) {
			panelDie("refusing to bind " + sett.bind +
				" — the panel is localhost-first. Set PANEL_ALLOW_NON_LOOPBACK=1 to expose it deliberately, and put it behind TLS and a firewall first.")
		}
		// LOCA-100: the technical warning is the JOURNAL copy — it goes to
		// the log only when stdout is not a terminal, byte-identical to
		// today's line. On a terminal the person gets panelBindWarningCard
		// inside the start-up card below; a launch never shows both.
		if !tty {
			logf("WARNING: binding %s — the panel is exposed BEYOND this machine: anyone who can reach this address can attempt PAM login and edit the framework's config. (LOCA-32 guard — keep it behind TLS/firewall.)", sett.bind)
		}
	}

	user, err := currentUsername()
	if err != nil {
		// A host with no readable passwd entry cannot run the PAM login;
		// fail closed rather than serve an unverifiable panel.
		panelDie("cannot resolve the machine user: " + err.Error())
	}

	// Bind BEFORE announcing anything: a second panel on a taken port must
	// refuse cleanly (acceptance criterion), and the listener error is the
	// only place that is decided.
	addr := net.JoinHostPort(sett.bind, strconv.Itoa(sett.port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		panelDie("bind " + addr + " failed: " + err.Error())
	}

	p := &panel{
		confDir: confDir,
		store:   newSessionStore(),
		ttl:     time.Duration(sett.sessionMinutes) * time.Minute,
		user:    user,
		port:    sett.port,
		bind:    sett.bind,
		started: time.Now(),
	}

	sudoPath, sudoErr := exec.LookPath("sudo")
	if sudoErr != nil {
		logf("WARNING: no sudo in PATH — PAM login will answer 503 (fail closed)")
	}

	// LOCA-100 (frame 29's treatment): on a TTY the start-up is the brand
	// banner + the guidance card (the openable URL with its port, the
	// sign-in model, how to stop), and the internal start-up detail is one
	// --verbose flag away. Piped output — the journal, a log file, the
	// suites' logs — keeps today's lines byte-for-byte.
	if tty {
		fmt.Println(panelStartupCard(sett.bind, sett.port, []string{
			"listening on " + ln.Addr().String(),
			fmt.Sprintf("settings from %s; session TTL %dm", sett.source, sett.sessionMinutes),
			fmt.Sprintf("config dir %s; PAM oracle: %s", confDir, orNone(sudoPath)),
		}))
	} else {
		logf("agenty panel listening on %s (settings from %s; session TTL %dm; config dir %s; PAM oracle: %s)",
			ln.Addr().String(), sett.source, sett.sessionMinutes, confDir,
			orNone(sudoPath))
	}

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
		panelDie("serve failed: " + err.Error())
	}
	logf("agenty panel stopped")
}

func orNone(s string) string {
	if s == "" {
		return "NOT FOUND"
	}
	return s
}

// panelOpenURL is the panel face of uiOpenURL (LOCA-100, frame 29's
// treatment): the guidance line a person acts on — the URL with its port.
// The panel face has no TLS pair, so the scheme is always http; a wildcard
// or loopback bind hands back localhost (the machine the person is sitting
// at); a named address appears as itself.
func panelOpenURL(bind string, port int) string {
	return uiOpenURL(bind, port, false)
}

// panelBindWarningCard is the bind warning in the person's voice (LOCA-100):
// what is exposed — the port and the interface wording, in plain language —
// and the config-level ways to narrow it. The panel has no --local/--network
// flags, so its narrowing story is its own knobs: PANEL_BIND=127.0.0.1 keeps
// it on this machine, and dropping PANEL_ALLOW_NON_LOOPBACK makes it refuse
// to listen anywhere else again. No policy names, no mechanism history, no
// task references; the journal keeps the technical WARNING line (panelMain's
// non-TTY path) byte-identical.
func panelBindWarningCard(bind string, port int) string {
	if isLoopbackBind(bind) {
		return ""
	}
	body := fmt.Sprintf("It listens on port %d on every network interface, "+
		"so anyone who can reach this machine can try to sign in and change the framework's settings.", port)
	if bind != "0.0.0.0" && bind != "::" {
		body = fmt.Sprintf("It listens on port %d on %s, "+
			"so anyone who can reach that address can try to sign in and change the framework's settings.", port, bind)
	}
	return strings.Join([]string{
		red("! This panel is reachable from other machines."),
		body,
		"To keep it on this machine:",
		Guide([]string{
			amber("PANEL_BIND=127.0.0.1") + dim(" — in ~/.config/agenty/panel.conf, this machine only"),
			amber("unset PANEL_ALLOW_NON_LOOPBACK") + dim(" — the panel then refuses to listen anywhere else"),
		}),
	}, "\n")
}

// panelStartupCard is the terminal-side start-up (LOCA-100, frame 29's
// treatment on the panel's localhost face): the banner, the status line,
// the exposure warning when the bind is not loopback, the guidance block —
// the openable URL with its port, the sign-in model, how to stop — and
// either the --verbose start-up detail or the hint that it exists.
// Everything internal stays out of it: the journal keeps the technical line
// (panelMain's non-TTY path), and this card is the person's.
func panelStartupCard(bind string, port int, detail []string) string {
	blocks := []string{
		Banner(""),
		sage("●") + " agenty panel is up.",
	}
	if w := panelBindWarningCard(bind, port); w != "" {
		blocks = append(blocks, w)
	}
	blocks = append(blocks, Guide([]string{
		"Open the panel: " + amber(panelOpenURL(bind, port)),
		"Sign in with your machine account — the user you log in with on this machine.",
		"Press Ctrl-C to stop.",
	}))
	if d := Detail(detail); d != "" {
		blocks = append(blocks, d)
	} else {
		blocks = append(blocks,
			dim("run with --verbose for the start-up detail (settings source, session TTL, config path)"))
	}
	return strings.Join(blocks, "\n\n")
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

// isLoopbackBind reports whether host is a loopback bind address: the
// localhost name (any case) or a 127.0.0.0/8 / ::1 IP. Everything else —
// wildcards (0.0.0.0, ::), other IPs, unparseable names — counts as
// non-loopback and is guarded by the LOCA-32 bind guard (fail closed).
func isLoopbackBind(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// nonLoopbackOptIn parses the PANEL_ALLOW_NON_LOOPBACK opt-in: only "1" or
// "true" (case-insensitive, trimmed) count. Anything else — including "0",
// "yes" or an empty value — is treated as unset: the guard fails closed.
func nonLoopbackOptIn(val string) bool {
	v := strings.ToLower(strings.TrimSpace(val))
	return v == "1" || v == "true"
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
	mux.HandleFunc("GET /api/config/mcp", p.requireAuth(p.handleMcpGet))
	mux.HandleFunc("PUT /api/config/mcp", p.requireAuth(p.jsonGuard(p.handleMcpPut)))
	mux.HandleFunc("GET /api/config/panel", p.requireAuth(p.handlePanelGet))
	mux.HandleFunc("PUT /api/config/panel", p.requireAuth(p.jsonGuard(p.handlePanelPut)))
	// LOCA-124: the notification stream and its config — the events tail and
	// the notify.conf face (panel_notify.go), same auth as everything else.
	// LOCA-126 adds the browser channel's permission face (supported on this
	// origin? enabled? which kinds?).
	mux.HandleFunc("GET /api/notify/events", p.requireAuth(p.handleNotifyEventsGet))
	mux.HandleFunc("GET /api/notify/browser", p.requireAuth(p.handleNotifyBrowserGet))
	mux.HandleFunc("GET /api/config/notify", p.requireAuth(p.handleNotifyConfigGet))
	mux.HandleFunc("PUT /api/config/notify", p.requireAuth(p.jsonGuard(p.handleNotifyConfigPut)))
	// LOCA-127: the email channel's test face — one sample mail to the
	// configured recipients, audited to watch.log like every send.
	mux.HandleFunc("POST /api/notify/test", p.requireAuth(p.jsonGuard(p.handleNotifyTest)))
	mux.HandleFunc("GET /api/status", p.requireAuth(p.handleStatus))
	mux.HandleFunc("POST /api/watcher/pause", p.requireAuth(p.jsonGuard(p.handleWatcherPause)))
	mux.HandleFunc("POST /api/watcher/resume", p.requireAuth(p.jsonGuard(p.handleWatcherResume)))
	mux.HandleFunc("POST /api/watcher/register", p.requireAuth(p.jsonGuard(p.handleWatcherRegister)))
	mux.HandleFunc("GET /api/tools", p.requireAuth(p.handleToolsGet))
	mux.HandleFunc("PUT /api/tools", p.requireAuth(p.jsonGuard(p.handleToolsPut)))
	mux.HandleFunc("GET /api/tools/catalog", p.requireAuth(p.handleToolsCatalogGet))
	mux.HandleFunc("POST /api/tools/refresh", p.requireAuth(p.jsonGuard(p.handleToolsRefresh)))
	// LOCA-69: the agents face — the catalog and the pin through the CLI's
	// own write path (panel_agents.go; doop frame 16).
	mux.HandleFunc("GET /api/agents", p.requireAuth(p.handleAgentsGet))
	mux.HandleFunc("POST /api/agents/select", p.requireAuth(p.jsonGuard(p.handleAgentsSelect)))
	// LOCA-76: the endpoints face — the catalog and the pin through the CLI's
	// own write path (panel_endpoints.go; doop frame 20).
	mux.HandleFunc("GET /api/endpoints", p.requireAuth(p.handleEndpointsGet))
	mux.HandleFunc("POST /api/endpoints/select", p.requireAuth(p.jsonGuard(p.handleEndpointsSelect)))
	mux.HandleFunc("POST /api/endpoints/add", p.requireAuth(p.jsonGuard(p.handleEndpointsAdd)))
	// LOCA-111: the instance-source switch — the mode both browser faces
	// write through the shared writer and re-render from.
	mux.HandleFunc("POST /api/endpoints/instance", p.requireAuth(p.jsonGuard(p.handleEndpointsInstance)))
	// LOCA-51: the setup wizard's face — same lock and refusal rules as
	// the CLI, serialized for the browser (panel_setup.go).
	mux.HandleFunc("GET /api/setup", p.requireAuth(p.handleSetupGet))
	mux.HandleFunc("POST /api/setup/answer", p.requireAuth(p.jsonGuard(p.handleSetupAnswer)))
	mux.HandleFunc("POST /api/setup/skip", p.requireAuth(p.jsonGuard(p.handleSetupSkip)))
	mux.HandleFunc("POST /api/setup/probe", p.requireAuth(p.jsonGuard(p.handleSetupProbe)))
	// LOCA-56: the custom watchers face — the engine's store and the one
	// validator (cwValidateVals), serialized for the browser
	// (panel_watchers.go). DELETE carries no body, so it rides requireAuth
	// alone; jsonGuard exists for mutations that do.
	mux.HandleFunc("GET /api/watchers", p.requireAuth(p.handleCwList))
	mux.HandleFunc("POST /api/watchers", p.requireAuth(p.jsonGuard(p.handleCwCreate)))
	mux.HandleFunc("GET /api/watchers/{name}", p.requireAuth(p.handleCwGet))
	mux.HandleFunc("PUT /api/watchers/{name}", p.requireAuth(p.jsonGuard(p.handleCwPut)))
	mux.HandleFunc("DELETE /api/watchers/{name}", p.requireAuth(p.handleCwDelete))
	mux.HandleFunc("POST /api/watchers/{name}/run", p.requireAuth(p.jsonGuard(p.handleCwRun)))
	// LOCA-154: the skills & workflows catalog faces (doop frames 47/48) —
	// the Workflows and Skills screens' API (panel_catalog.go). Writes land
	// in the user catalog only: a PUT to a shipped name creates the user
	// overlay and leaves the seed byte-identical, the same copy-on-write rule
	// the CLI's attach/detach use. DELETE carries no body, so it rides
	// requireAuth alone like the watchers' does.
	mux.HandleFunc("GET /api/workflows", p.requireAuth(p.handleWorkflowsGet))
	mux.HandleFunc("GET /api/workflows/{name}", p.requireAuth(p.handleWorkflowGet))
	mux.HandleFunc("PUT /api/workflows/{name}", p.requireAuth(p.jsonGuard(p.handleWorkflowPut)))
	mux.HandleFunc("DELETE /api/workflows/{name}", p.requireAuth(p.handleWorkflowDelete))
	mux.HandleFunc("GET /api/workflows/{name}/compose", p.requireAuth(p.handleWorkflowCompose))
	mux.HandleFunc("POST /api/workflows/{name}/attach", p.requireAuth(p.jsonGuard(p.handleWorkflowAttach)))
	mux.HandleFunc("POST /api/workflows/{name}/detach", p.requireAuth(p.jsonGuard(p.handleWorkflowDetach)))
	mux.HandleFunc("GET /api/skills", p.requireAuth(p.handleSkillsGet))
	mux.HandleFunc("GET /api/skills/{name}", p.requireAuth(p.handleSkillGet))
	mux.HandleFunc("PUT /api/skills/{name}", p.requireAuth(p.jsonGuard(p.handleSkillPut)))
	mux.HandleFunc("DELETE /api/skills/{name}", p.requireAuth(p.handleSkillDelete))
	// LOCA-217 (doop frame 56): the worker-type registry's panel face —
	// read-only, so requireAuth alone like the catalog reads.
	mux.HandleFunc("GET /api/workers", p.requireAuth(p.handleWorkersGet))
	// LOCA-251 (doop frames 57–59): the audit face — the findings store and
	// the schedule card over the same store the CLI owns (panel_audit.go).
	// Reads ride requireAuth alone; every mutation carries the json guard
	// like the rest of the panel's writes. The scan is a background pass, so
	// POST starts it and GET reports its state — neither blocks a request.
	mux.HandleFunc("GET /api/audit/findings", p.requireAuth(p.handleAuditFindingsGet))
	mux.HandleFunc("POST /api/audit/scan", p.requireAuth(p.jsonGuard(p.handleAuditScanPost)))
	mux.HandleFunc("GET /api/audit/scan", p.requireAuth(p.handleAuditScanGet))
	mux.HandleFunc("POST /api/audit/apply", p.requireAuth(p.jsonGuard(p.handleAuditApply)))
	mux.HandleFunc("POST /api/audit/dismiss", p.requireAuth(p.jsonGuard(p.handleAuditDismiss)))
	mux.HandleFunc("GET /api/config/audit", p.requireAuth(p.handleAuditConfigGet))
	mux.HandleFunc("PUT /api/config/audit", p.requireAuth(p.jsonGuard(p.handleAuditConfigPut)))
	// LOCA-280 (doop frame 64): the dashboard's baseline card reads the
	// bootstrap state store through this read-only endpoint (panel_bootstrap
	// .go) — the one new face of the bootstrap autosetup story.
	mux.HandleFunc("GET /api/bootstrap/status", p.requireAuth(p.handleBootstrapStatusGet))
	// LOCA-182 (doop frame drLBP4nMzr): the Builder section's flows API —
	// the standalone builder face's routes over the same core (builder_core
	// .go), behind this face's sign-in. The editor document and its two
	// assets ride at the absolute paths the document references, so the same
	// embedded assets serve unchanged under both faces (panel_builder.go).
	mux.HandleFunc("GET /builder/", p.handleBuilderEditor)
	mux.HandleFunc("GET /builder/app.css", p.handleBuilderAsset("webui/builder/app.css"))
	mux.HandleFunc("GET /builder/app.js", p.handleBuilderAsset("webui/builder/app.js"))
	mux.HandleFunc("GET /api/flows", p.requireAuth(p.handleBuilderFlowsList))
	mux.HandleFunc("POST /api/flows", p.requireAuth(p.jsonGuard(p.handleBuilderFlowsNew)))
	mux.HandleFunc("GET /api/flows/{name}", p.requireAuth(p.handleBuilderFlowGet))
	mux.HandleFunc("PUT /api/flows/{name}", p.requireAuth(p.jsonGuard(p.handleBuilderFlowPut)))
	mux.HandleFunc("DELETE /api/flows/{name}", p.requireAuth(p.handleBuilderFlowDelete))
	mux.HandleFunc("POST /api/flows/{name}/validate", p.requireAuth(p.jsonGuard(p.handleBuilderFlowValidate)))
	mux.HandleFunc("POST /api/flows/{name}/compile", p.requireAuth(p.jsonGuard(p.handleBuilderFlowCompile)))
	mux.HandleFunc("POST /api/flows/{name}/export", p.requireAuth(p.jsonGuard(p.handleBuilderFlowExport)))
	// LOCA-126: the service worker at root scope, before the `/` catch-all
	// that would otherwise answer /sw.js with the shell (same route as the
	// ui server's — both commands serve the same app.js).
	mux.HandleFunc("GET /sw.js", p.handleSW)
	mux.HandleFunc("/ui/", p.handleUI)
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

// handleRoot serves the shell document for `/`. The shell is the same for
// authenticated and unauthenticated visitors — its JS probes /api/session
// and shows the login card or the app scaffold accordingly (see the
// contract note in panel_ui.go). The login form is always in the served
// HTML, which is what the hermetic suite pins for `GET /`.
func (p *panel) handleRoot(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		jsonError(w, http.StatusNotFound, "no such endpoint")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p.renderShell(w, "")
}

// ---------------------------------------------------------------------------
// config endpoints — watch.conf
// ---------------------------------------------------------------------------

func (p *panel) watchPath() string { return filepath.Join(p.confDir, "watch.conf") }
func (p *panel) panelPath() string { return filepath.Join(p.confDir, "panel.conf") }
func (p *panel) mcpPath() string   { return filepath.Join(p.confDir, "mcp-keep.json") }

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
