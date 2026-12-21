package main

// LOCA-180 — `agenty builder` (docs/PLAN-workflow-builder.md §3.5, story
// LOCA-177): the standalone builder face. A localhost-first HTTP server over
// the builder core (builder_core.go, LOCA-179): the builder-only UI
// (webui/builder/, Doop canvas ZAHruZdqj0 frame McdMbtEv49) on its own port
// — default 8422, the panel is 8420 and the web UI 8421 — plus a thin JSON
// API over the core: list / save / validate / compile (and new / delete, the
// two remaining core verbs the faces will need).
//
// Lifecycle: the `agenty panel` precedent end to end — bind before
// announcing, signal.NotifyContext on SIGINT/SIGTERM with a 5s graceful
// shutdown, one stop line, exit 0 (main.go's `return` carries the LOCA-35
// lesson: no fall-through into the wrapper path after a clean stop). The
// browser opens on start unless --no-browser; -d/--detach gives the ssh
// use case a background session with the `agenty ui -d` mechanics (own
// marker, own pid record, `agenty builder stop`).
//
// Security posture follows the panel's bind policy: loopback by default,
// a network bind is an explicit opt-in (--bind) and never the default; a
// non-loopback start warns loudly. Mutations require Content-Type:
// application/json (the panel's cross-site-form-post discipline) and bodies
// are capped at 1 MiB. There is no sign-in on this face: the bind IS the
// boundary — the builder edits the operator's own flow catalog on their own
// machine (plan §3.5).
//
// Surface (all JSON except the screen document and its two assets):
//
//	GET  /                          the builder-only screen
//	GET  /builder/app.css, .js      the screen's two assets (embedded)
//	GET  /api/health               liveness, unauthenticated
//	GET  /api/flows                every flow in both scopes (summary)
//	POST /api/flows                new {name, scope?} — the starter skeleton
//	GET  /api/flows/<name>          one flow in full (?scope= optional;
//	                                ?bundle=1 answers the agenty.export/v1
//	                                bundle instead — LOCA-186)
//	PUT  /api/flows/<name>          save the body as the flow (?scope=)
//	DELETE /api/flows/<name>        remove the flow (?scope= optional)
//	POST /api/flows/<name>/validate the graph's findings (?scope=)
//	POST /api/flows/<name>/compile  validate + write the compiled workflow
//	POST /api/flows/<name>/export   the body's document as an
//	                                agenty.export/v1 bundle (LOCA-186)
//
// The screen shows only the builder (command bar with the server state,
// palette, canvas, compile preview) — no framework navigation; the
// interactive editor (drag, inspector, toolbar) lands with LOCA-181 on the
// same assets.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// builderUsage is the help a person reads first — the same shape `agenty
// panel --help` and `agenty ui --help` got (LOCA-99/100): what the command
// does and how to open it, then the flags, then the knob. The internal
// register stays in the code comments and docs, never here.
const builderUsage = `agenty builder — the standalone workflow builder.

Opens http://localhost:8422 in your browser: the builder-only screen over
the flow catalog ` + "`agenty flows`" + ` manages — canvas, palette and the
compiled-workflow preview, no framework navigation.

USAGE

  agenty builder [-h] [--port N] [--bind ADDR] [--no-browser] [-d] [--verbose]
  agenty builder stop

FLAGS

  --port N        port to listen on                 default 8422
  --bind ADDR    bind address (network opt-in)     default 127.0.0.1
  --no-browser  start without opening a browser
  -d, --detach   run as a background session (ssh-safe);
                 "agenty builder stop" stops it
  --verbose      show the start-up detail on the terminal

SETTINGS — in ~/.config/agenty/builder.conf, or the environment

  BUILDER_PORT   port to listen on                 default 8422

The file wins over the environment, exactly like the watcher's own
config; a --port flag wins over both for the run.

The builder is localhost-first: it stays on this machine unless you
deliberately point --bind somewhere else — it then warns loudly on every
start.`

// builderSettings is the resolved startup configuration. The bind is
// resolved here too (always loopback by default); the --bind flag
// overrides it for the run, the way --local/--network override UI_BIND.
type builderSettings struct {
	port   int
	bind   string
	source string // "default" | "env" | "builder.conf" | "cli"
}

// builderCliFlags is one `agenty builder` invocation's parsed surface: the
// run overrides (port, bind), the browser switch, and the detached-launch
// marks — -d/--detach for the launch, the hidden marker for the child it
// spawns (the same shape parseUiFlags gives `agenty ui`).
type builderCliFlags struct {
	port      int // 0 = not given
	bind      string
	noBrowser bool
	detached  bool
	serveBg   bool
}

// builderServer is the server state — there is no session store on this
// face: the bind is the boundary (plan §3.5).
type builderServer struct {
	port    int
	bind    string
	started time.Time
}

// builderDie is the builder's own fatal-error voice — the panelDie shape,
// never the watcher's die() (the LOCA-36 misattribution lesson). Messages
// passed here must NOT carry their own "agenty builder:" prefix.
func builderDie(msg string) {
	fmt.Fprintf(os.Stderr, "agenty builder: error: %s\n", msg)
	os.Exit(1)
}

// builderMain dispatches `agenty builder`: the help, the stop subcommand,
// then the flag parse and the server. The `stop` check runs before the
// flag parse — `stop` is a command, not an option (the ui's precedent).
func builderMain(args []string) {
	for _, a := range args {
		switch a {
		case "-h", "--help", "help":
			fmt.Println(Banner(""))
			fmt.Println()
			fmt.Println(builderUsage)
			os.Exit(0)
		}
	}
	if len(args) > 0 && args[0] == "stop" {
		builderStopMain()
		return
	}

	flags, err := parseBuilderFlags(args)
	if err != nil {
		builderDie(err.Error())
	}

	confDir := panelConfigDir()
	sett, err := resolveBuilderSettings(confDir)
	if err != nil {
		builderDie(err.Error())
	}
	// The CLI beats conf and env for the run (the ui's flags.bind pattern).
	if flags.port > 0 {
		sett.port = flags.port
		sett.source = "cli"
	}
	if flags.bind != "" {
		sett.bind = flags.bind
	}

	// The bind guard in the panel's shape: loopback by default, a network
	// bind is the explicit --bind opt-in and warns loudly. The warning is
	// the JOURNAL copy on a pipe; on a terminal the person gets the card
	// below (the LOCA-99/100 split).
	tty := cliuiStdoutTTY()
	if !isLoopbackBind(sett.bind) && !tty {
		logf("WARNING: binding %s — the builder is exposed BEYOND this machine: anyone who can reach this address can edit the flow catalog. (--bind is an explicit opt-in — keep it behind TLS/firewall.)", sett.bind)
	}

	// -d parent side: spawn the detached session, wait until it listens and
	// confirm. The child re-resolves the same settings and binds the same
	// scope (the ui's precedent).
	if flags.detached && !flags.serveBg {
		builderStartDetached(args, sett)
		return
	}

	// Child side: this process IS the background session. The pid record
	// goes down before the bind so `agenty builder stop` (and the next -d)
	// can find it; the defer removes it on every normal exit, and the
	// refusals below remove it explicitly (builderDie exits past defers).
	bgFiles := builderBgFiles{}
	if flags.serveBg {
		bgFiles = builderBgState()
		if err := os.MkdirAll(bgFiles.dir, 0o755); err != nil {
			builderDie("cannot create " + bgFiles.dir + ": " + err.Error())
		}
		if err := os.WriteFile(bgFiles.pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
			builderDie("cannot write " + bgFiles.pidFile + ": " + err.Error())
		}
		defer os.Remove(bgFiles.pidFile)
	}

	// Bind BEFORE announcing anything: a second builder on a taken port must
	// refuse cleanly, and the listener error is the only place that is
	// decided (the panel's precedent).
	addr := net.JoinHostPort(sett.bind, strconv.Itoa(sett.port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if flags.serveBg {
			os.Remove(bgFiles.pidFile)
		}
		builderDie("bind " + addr + " failed: " + err.Error())
	}

	b := &builderServer{port: sett.port, bind: sett.bind, started: time.Now()}

	// The person's start-up on a terminal, the journal's line in a pipe —
	// the same split the panel and the ui keep.
	if tty {
		fmt.Println(builderStartupCard(sett.bind, sett.port, []string{
			"listening on " + ln.Addr().String(),
			fmt.Sprintf("settings from %s", sett.source),
			fmt.Sprintf("config dir %s", confDir),
		}))
	} else {
		logf("agenty builder listening on %s (settings from %s; config dir %s)",
			ln.Addr().String(), sett.source, confDir)
	}

	// The browser opens on a foreground start unless --no-browser; the
	// background child never opens one (its launcher already confirmed on
	// the person's terminal). A missing opener is a hint, never a failure
	// (the setup wizard's precedent).
	if !flags.noBrowser && !flags.serveBg {
		url := builderOpenURL(sett.bind, sett.port)
		if berr := openBrowser(url); berr != nil {
			fmt.Printf("No browser opener (%v) — open it by hand: %s\n", berr, url)
		}
	}

	srv := &http.Server{
		Handler:           b.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          nil, // net/http's own log stays out; the stop line is the journal
	}

	// The panel's lifecycle, verbatim: SIGINT/SIGTERM trigger a 5s graceful
	// shutdown, the serve loop returns ErrServerClosed on it, and the stop
	// line is the last thing this process says.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		builderDie("serve failed: " + err.Error())
	}
	logf("agenty builder stopped")
}

// parseBuilderFlags reads the optional flags: --port N and --bind ADDR are
// the run's overrides, --no-browser suppresses the browser open, -d/--detach
// marks a background launch and the hidden marker marks the child of one.
// --verbose records the start-up detail's escape hatch in cliui and binds
// nothing. An unknown option is refused with the builder's own wording.
func parseBuilderFlags(args []string) (builderCliFlags, error) {
	var f builderCliFlags
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--verbose":
			SetVerbose(true)
		case args[i] == "-d" || args[i] == "--detach":
			f.detached = true
		case args[i] == builderServeBgMarker:
			f.serveBg = true
		case args[i] == "--no-browser":
			f.noBrowser = true
		case args[i] == "--port":
			if i+1 >= len(args) {
				return builderCliFlags{}, errors.New("--port wants a number — e.g. --port 8422 (see --help)")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || n > 65535 {
				return builderCliFlags{}, fmt.Errorf("--port wants a number 1..65535, got %q", args[i])
			}
			f.port = n
		case args[i] == "--bind":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return builderCliFlags{}, errors.New("--bind wants an address — e.g. --bind 192.168.1.50 (see --help)")
			}
			i++
			addr := args[i]
			if net.ParseIP(addr) == nil && !strings.EqualFold(addr, "localhost") {
				return builderCliFlags{}, errors.New("--bind wants an IP address (e.g. 192.168.1.50) or localhost")
			}
			f.bind = addr
		default:
			return builderCliFlags{}, fmt.Errorf("unknown option '%s' (see --help)", args[i])
		}
	}
	return f, nil
}

// resolveBuilderSettings applies the documented precedence: built-in
// defaults (8422 on loopback), then the environment, then builder.conf (the
// file wins — the watch.conf/panel.conf contract). The bind is NOT a knob
// here: loopback is the default and --bind is the only way off it (plan
// §3.5: a network bind is an explicit opt-in flag, never the default).
func resolveBuilderSettings(confDir string) (builderSettings, error) {
	s := builderSettings{port: 8422, bind: "127.0.0.1", source: "default"}
	apply := func(key, val string) bool {
		switch key {
		case "BUILDER_PORT":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > 65535 {
				logf("WARNING: %s=%q is not a valid port — keeping previous value", key, val)
				return false
			}
			s.port = n
		default:
			return false
		}
		return true
	}
	if v, ok := os.LookupEnv("BUILDER_PORT"); ok && v != "" && apply("BUILDER_PORT", v) {
		s.source = "env"
	}
	// builder.conf last → wins (the panel.conf precedence mirrored)
	lines, err := readConfLines(filepath.Join(confDir, "builder.conf"))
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
			s.source = "builder.conf"
		}
	}
	return s, nil
}

// builderOpenURL is the builder face of uiOpenURL: the URL a person opens —
// http, localhost for a loopback or wildcard bind, the named address as
// itself (the panel face's helper, reused).
func builderOpenURL(bind string, port int) string {
	return uiOpenURL(bind, port, false)
}

// builderBindWarningCard is the bind warning in the person's voice (the
// panelBindWarningCard shape): what is exposed — the flow catalog, on the
// port and the interface wording — and the one way back to this machine.
func builderBindWarningCard(bind string, port int) string {
	if isLoopbackBind(bind) {
		return ""
	}
	body := fmt.Sprintf("It listens on port %d on every network interface, "+
		"so anyone who can reach this machine can edit the flow catalog.", port)
	if bind != "0.0.0.0" && bind != "::" {
		body = fmt.Sprintf("It listens on port %d on %s, "+
			"so anyone who can reach that address can edit the flow catalog.", port, bind)
	}
	return strings.Join([]string{
		red("! This builder is reachable from other machines."),
		body,
		"To keep it on this machine:",
		Guide([]string{
			amber("--bind 127.0.0.1") + dim(" — or drop --bind; the default is this machine only"),
		}),
	}, "\n")
}

// builderStartupCard is the terminal-side start-up (the panelStartupCard
// shape): the banner, the status line, the exposure warning when the bind is
// not loopback, the guidance block — the openable URL and how to stop —
// and either the --verbose start-up detail or the hint that it exists.
func builderStartupCard(bind string, port int, detail []string) string {
	blocks := []string{
		Banner(""),
		sage("●") + " agenty builder is up.",
	}
	if w := builderBindWarningCard(bind, port); w != "" {
		blocks = append(blocks, w)
	}
	blocks = append(blocks, Guide([]string{
		"Open the builder: " + amber(builderOpenURL(bind, port)),
		"Press Ctrl-C to stop.",
	}))
	if d := Detail(detail); d != "" {
		blocks = append(blocks, d)
	} else {
		blocks = append(blocks,
			dim("run with --verbose for the start-up detail (settings source, config path)"))
	}
	return strings.Join(blocks, "\n\n")
}

// ---------------------------------------------------------------------------
// routing + handlers — the screen, its two assets, and the thin API over the
// builder core. No sign-in on this face: the localhost bind is the boundary.
// ---------------------------------------------------------------------------

func (b *builderServer) routes() http.Handler {
	mux := http.NewServeMux()
	// The screen and its assets — static, embedded, no template injection:
	// the server state (the serving URL, the LED) comes from /api/health so
	// the same assets serve the web UI's Builder section unchanged
	// (LOCA-182 mounts them from the ui server).
	mux.HandleFunc("GET /{$}", b.handleScreen)
	mux.HandleFunc("GET /builder/app.css", func(w http.ResponseWriter, r *http.Request) {
		b.serveAsset(w, "webui/builder/app.css", "text/css; charset=utf-8")
	})
	mux.HandleFunc("GET /builder/app.js", func(w http.ResponseWriter, r *http.Request) {
		b.serveAsset(w, "webui/builder/app.js", "application/javascript; charset=utf-8")
	})
	// The API — every route thin over the core (builder_core.go).
	mux.HandleFunc("GET /api/health", b.handleHealth)
	mux.HandleFunc("GET /api/flows", b.handleFlowsList)
	mux.HandleFunc("GET /api/skills", b.handleSkillsList)
	mux.HandleFunc("POST /api/flows", b.jsonGuard(b.handleFlowsNew))
	mux.HandleFunc("GET /api/flows/{name}", b.handleFlowGet)
	mux.HandleFunc("PUT /api/flows/{name}", b.jsonGuard(b.handleFlowPut))
	mux.HandleFunc("DELETE /api/flows/{name}", b.handleFlowDelete)
	mux.HandleFunc("POST /api/flows/{name}/validate", b.jsonGuard(b.handleFlowValidate))
	mux.HandleFunc("POST /api/flows/{name}/compile", b.jsonGuard(b.handleFlowCompile))
	mux.HandleFunc("POST /api/flows/{name}/export", b.jsonGuard(b.handleFlowExport))
	return mux
}

// jsonGuard is the panel's mutation discipline: a cross-site form post
// cannot set Content-Type: application/json without a CORS preflight, so
// requiring it keeps a malicious page from writing to this face.
func (b *builderServer) jsonGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			builderJSONError(w, http.StatusUnsupportedMediaType,
				"Content-Type must be application/json")
			return
		}
		next(w, r)
	}
}

func (b *builderServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	builderJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"port":    b.port,
		"bind":    b.bind,
		"version": frameworkVersion,
	})
}

func (b *builderServer) handleScreen(w http.ResponseWriter, r *http.Request) {
	b.serveAsset(w, "webui/builder/index.html", "text/html; charset=utf-8")
}

func (b *builderServer) serveAsset(w http.ResponseWriter, fsPath, ctype string) {
	data, err := webUI.ReadFile(fsPath)
	if err != nil {
		// unreachable: //go:embed fails the build when an asset is missing
		http.Error(w, "asset not embedded", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-store") // the screen is always current
	_, _ = w.Write(data)
}

// builderBody reads a request body with the panel's 1 MiB cap.
func builderBody(r *http.Request) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r.Body, 1<<20))
}

// builderScope pulls the ?scope= query param; "" defaults to the verb's own
// default (the CLI's contract: show resolves project-first, new/delete
// default to project). An unknown scope is a 400.
func builderScope(r *http.Request) (string, error) {
	s := r.URL.Query().Get("scope")
	if s == "" {
		return "", nil
	}
	if s != FlowScopeProject && s != FlowScopeGlobal {
		return "", fmt.Errorf("invalid scope %q (want %q or %q)", s, FlowScopeProject, FlowScopeGlobal)
	}
	return s, nil
}

// builderResolveScoped finds one flow: with a scope it must be there;
// without, project scope first (flowsResolve — the nearer scope overrides,
// the catalog's identity rule).
func builderResolveScoped(name, scope string) (*FlowEntry, error) {
	if err := flowsCheckName(name); err != nil {
		return nil, err
	}
	if scope == "" {
		return flowsResolve(name)
	}
	dir, err := flowsScopeDir(scope)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, fmt.Errorf("no %s flows directory configured", scope)
	}
	path := filepath.Join(dir, name+".json")
	if !isRegularFile(path) {
		return nil, fmt.Errorf("no %s flow %q at %s", scope, name, path)
	}
	e := &FlowEntry{Name: name, Scope: scope, Path: path}
	f, err := LoadFlow(path)
	if err != nil {
		e.Err = err.Error()
	} else {
		e.Flow = f
	}
	return e, nil
}

// handleSkillsList answers GET /api/skills: the skills catalog read-only,
// the source of the step inspector's skill attachments (LOCA-181). The
// same engine lookup the panel's Skills screen rides — names in order with
// each entry's one-line description; a missing or empty catalog is an empty
// list, not an error (the inspector degrades to a note). No writes, no
// auth beyond the face's own localhost-first posture: the editor only ever
// needs the names to offer as attachments.
func (b *builderServer) handleSkillsList(w http.ResponseWriter, r *http.Request) {
	cat := skillsCatalogFromEnv()
	problems := []string{}
	entries := cat.skillsListEntries(skillKindSkill, &problems)
	list := []map[string]any{}
	for _, name := range skillsSortedNames(entries) {
		doc := entries[name]
		list = append(list, map[string]any{"name": doc.Name, "description": doc.Description})
	}
	builderJSON(w, http.StatusOK, map[string]any{"ok": true, "skills": list})
}

// handleFlowsList answers GET /api/flows: every flow in both scopes, project
// first, with the list summary the faces render (name, origin, block counts,
// description — or the parse error; a broken entry is listed, not hidden).
func (b *builderServer) handleFlowsList(w http.ResponseWriter, r *http.Request) {
	entries := flowsList()
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		row := map[string]any{"name": e.Name, "scope": e.Scope}
		if e.Err != "" {
			row["error"] = e.Err
			out = append(out, row)
			continue
		}
		counts := map[string]int{}
		for _, nd := range e.Flow.Nodes {
			counts[nd.Type]++
		}
		row["blocks"] = len(e.Flow.Nodes)
		row["kinds"] = counts
		row["description"] = e.Flow.Description
		out = append(out, row)
	}
	builderJSON(w, http.StatusOK, map[string]any{"flows": out})
}

// handleFlowsNew answers POST /api/flows {name, scope?}: the starter
// skeleton (start → end, zero findings) via flowsNew. An existing file in
// the target scope is a 409 (delete first — the core's rule).
func (b *builderServer) handleFlowsNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	raw, err := builderBody(r)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, "cannot read the body: "+err.Error())
		return
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		builderJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	scope := body.Scope
	if scope == "" {
		scope = FlowScopeProject
	}
	if scope != FlowScopeProject && scope != FlowScopeGlobal {
		builderJSONError(w, http.StatusBadRequest,
			fmt.Sprintf("invalid scope %q (want %q or %q)", scope, FlowScopeProject, FlowScopeGlobal))
		return
	}
	path, err := flowsNew(body.Name, scope)
	if err != nil {
		if strings.Contains(err.Error(), "already exists") {
			builderJSONError(w, http.StatusConflict, err.Error())
			return
		}
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	builderJSON(w, http.StatusCreated, map[string]any{
		"name": body.Name, "scope": scope, "path": path,
	})
}

// handleFlowGet answers GET /api/flows/<name>: one flow in full (the graph
// as the schema marshals it). A file that does not parse is a 400 naming the
// path; a missing flow is a 404.
func (b *builderServer) handleFlowGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	scope, err := builderScope(r)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The name check comes first — a name the core refuses is a 400, the
	// same mapping DELETE and the validate/compile routes keep (a bad name
	// is never reported as a missing flow).
	if err := flowsCheckName(name); err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	e, err := builderResolveScoped(name, scope)
	if err != nil {
		builderJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	if e.Err != "" {
		builderJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s does not parse: %s", e.Path, e.Err))
		return
	}
	// LOCA-186: ?bundle=1 answers with the agenty.export/v1 bundle — the
	// file the web UI's export button downloads and `agenty flows import`
	// accepts. Without the flag the response is the raw document, unchanged
	// (the editor's load path).
	if r.URL.Query().Get("bundle") == "1" {
		bundle, err := flowsBundleForEntry(e)
		if err != nil {
			builderJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeFlowBundle(w, bundle)
		return
	}
	builderJSON(w, http.StatusOK, map[string]any{
		"name":  e.Name,
		"scope": e.Scope,
		"path":  e.Path,
		"flow":  e.Flow,
	})
}

// handleFlowExport answers POST /api/flows/<name>/export: the body is the
// flow document — the editor's in-memory state, unsaved edits included —
// and the response is the agenty.export/v1 bundle of that document,
// byte-faithful under "item" (LOCA-186). The envelope is the server's
// (exportBundleJSON), so the web UI never re-defines the bundle shape. A
// document that does not parse, or whose name does not match the route's,
// is a 400 — the export never ships a broken or mislabelled bundle.
func (b *builderServer) handleFlowExport(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := flowsCheckName(name); err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	raw, err := builderBody(r)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, "cannot read the body: "+err.Error())
		return
	}
	f, err := ParseFlow(raw)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, "invalid flow document: "+err.Error())
		return
	}
	if f.Name != "" && f.Name != name {
		builderJSONError(w, http.StatusBadRequest,
			fmt.Sprintf("document name %q does not match the route's %q", f.Name, name))
		return
	}
	bundle, err := exportBundleJSON(exportKindFlow, name, json.RawMessage(raw))
	if err != nil {
		builderJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeFlowBundle(w, bundle)
}

// handleFlowPut answers PUT /api/flows/<name> (?scope=): the body is the
// flow document; it is schema-parsed (ParseFlow), its name must match the
// route's, and it is written to the target scope. The graph is saved as
// given — mid-edit states are fine; the validator's findings surface through
// /validate and the compile refuses them (the editor's contract).
func (b *builderServer) handleFlowPut(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	scope, err := builderScope(r)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if scope == "" {
		scope = FlowScopeProject // the editor's default scope (the CLI's)
	}
	raw, err := builderBody(r)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, "cannot read the body: "+err.Error())
		return
	}
	f, err := ParseFlow(raw)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, "invalid flow document: "+err.Error())
		return
	}
	if f.Name != "" && f.Name != name {
		builderJSONError(w, http.StatusBadRequest,
			fmt.Sprintf("document name %q does not match the route's %q", f.Name, name))
		return
	}
	if err := flowsCheckName(name); err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	dir, err := flowsScopeDir(scope)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if dir == "" {
		builderJSONError(w, http.StatusBadRequest,
			fmt.Sprintf("no %s flows directory configured — nothing to write to", scope))
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		builderJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	f.Name = name
	path := filepath.Join(dir, name+".json")
	if err := f.Save(path); err != nil {
		builderJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	builderJSON(w, http.StatusOK, map[string]any{
		"name": name, "scope": scope, "path": path, "saved": true,
	})
}

// handleFlowDelete answers DELETE /api/flows/<name> (?scope=): the core's
// delete — with a scope it must be there, without, project scope first.
func (b *builderServer) handleFlowDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	scope, err := builderScope(r)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := flowsCheckName(name); err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := builderResolveScoped(name, scope); err != nil {
		builderJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	report, err := flowsDelete(name, scope)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	builderJSON(w, http.StatusOK, map[string]any{"deleted": report})
}

// handleFlowValidate answers POST /api/flows/<name>/validate: the
// validator's findings — an empty list is clean.
func (b *builderServer) handleFlowValidate(w http.ResponseWriter, r *http.Request) {
	e, code, msg := b.resolveForWrite(r)
	if code != 0 {
		builderJSONError(w, code, msg)
		return
	}
	findings := e.Flow.Validate()
	if findings == nil {
		findings = []FlowFinding{}
	}
	builderJSON(w, http.StatusOK, map[string]any{"findings": findings, "clean": len(findings) == 0})
}

// handleFlowCompile answers POST /api/flows/<name>/compile: validate the
// graph, write the compiled workflow to the USER workflows catalog and
// return its text and path. A graph with findings is a 400 (the compile's
// own refusal — the core never compiles an invalid graph).
func (b *builderServer) handleFlowCompile(w http.ResponseWriter, r *http.Request) {
	e, code, msg := b.resolveForWrite(r)
	if code != 0 {
		builderJSONError(w, code, msg)
		return
	}
	text, path, err := flowsCompileTo(e.Flow, e.Name)
	if err != nil {
		builderJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	builderJSON(w, http.StatusOK, map[string]any{
		"name": e.Name, "text": text, "path": path,
	})
}

// resolveForWrite is the shared resolve of the name-routed POST routes: the
// scope param, the name check, the resolve and the parse-error gate — the
// 404/400 mapping in one place. (code 0 = ok.)
func (b *builderServer) resolveForWrite(r *http.Request) (*FlowEntry, int, string) {
	name := r.PathValue("name")
	scope, err := builderScope(r)
	if err != nil {
		return nil, http.StatusBadRequest, err.Error()
	}
	if err := flowsCheckName(name); err != nil {
		return nil, http.StatusBadRequest, err.Error()
	}
	e, err := builderResolveScoped(name, scope)
	if err != nil {
		return nil, http.StatusNotFound, err.Error()
	}
	if e.Err != "" {
		return nil, http.StatusBadRequest, fmt.Sprintf("%s does not parse: %s", e.Path, e.Err)
	}
	return e, 0, ""
}

// builderJSON writes one JSON body; builderJSONError is the error shape the
// panel's jsonError gives ({"error": "..."}).
func builderJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func builderJSONError(w http.ResponseWriter, code int, msg string) {
	builderJSON(w, code, map[string]string{"error": msg})
}

// writeFlowBundle answers a request with the bundle bytes as-is (LOCA-186):
// the download IS the bundle file `agenty flows import` accepts, so no
// envelope wraps it and no face re-stamps it — both export faces write
// through here over the one bundle writer (export_cli.go).
func writeFlowBundle(w http.ResponseWriter, bundle []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(bundle)
}

// ---------------------------------------------------------------------------
// background mode — the `agenty ui -d` mechanics (LOCA-139) mirrored for the
// builder: an own session leader, an own pid record judged by an own marker,
// `agenty builder stop` as the stopping face. The marker is the builder's
// own (--__serve-bg-builder), so `agenty ui stop` can never signal it and
// the two families never share a state dir.
// ---------------------------------------------------------------------------

// builderServeBgMarker is the hidden argument that marks the child of a
// detached launch — the identity the pid record is judged by (the
// uiServeBgMarker contract, builder-private).
const builderServeBgMarker = "--__serve-bg-builder"

// builderBgFiles is the on-disk footprint of a background session — the
// same fixed state location the ui's record uses, one level down.
type builderBgFiles struct {
	dir     string
	pidFile string
	logFile string
}

func builderBgState() builderBgFiles {
	dir := filepath.Join(os.Getenv("HOME"), ".local", "state", "agenty", "builder")
	return builderBgFiles{
		dir:     dir,
		pidFile: filepath.Join(dir, "builder.pid"),
		logFile: filepath.Join(dir, "builder.log"),
	}
}

// builderProcIsBuilderServer is the identity gate: the process's cmdline
// carries the BUILDER's background marker, so the pid record points at a
// real builder session and not at whatever the kernel reused the pid for.
func builderProcIsBuilderServer(pid int) bool {
	cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	return strings.Contains(string(cl), builderServeBgMarker)
}

// builderRunningSession reports the live background session's pid (0 =
// none), cleaning a stale record on the way — dead pid, foreign pid or
// unreadable content all read as "no session" (uiRunningSession's contract).
func builderRunningSession(files builderBgFiles) int {
	pid, ok := uiReadPid(files.pidFile)
	if !ok {
		return 0
	}
	if !uiProcAlive(pid) || !builderProcIsBuilderServer(pid) {
		os.Remove(files.pidFile)
		return 0
	}
	return pid
}

// builderStartDetached is the parent side of `-d`: confirm a running session
// (the no-op), refuse a taken port up front, spawn the detached child, wait
// until the port really answers and confirm (uiStartDetached's contract).
func builderStartDetached(args []string, sett builderSettings) {
	files := builderBgState()

	if pid := builderRunningSession(files); pid > 0 {
		fmt.Println(builderAlreadyRunningText(pid, builderOpenURL(sett.bind, sett.port)))
		return
	}

	addr := net.JoinHostPort(sett.bind, strconv.Itoa(sett.port))
	// Port pre-check: a better message than a child that dies on the bind.
	if c, err := net.DialTimeout("tcp", uiDialHost(addr), 500*time.Millisecond); err == nil {
		c.Close()
		builderDie(addr + " is already in use — another server holds it (a foreground " +
			"`agenty builder` keeps running until its terminal closes). Free the port, " +
			"or pick another one (--port, or BUILDER_PORT in ~/.config/agenty/builder.conf).")
	}

	// Everything except the detached markers rides to the child, which
	// re-resolves the same settings and binds the same scope.
	rest := make([]string, 0, len(args))
	for _, a := range args {
		if a == "-d" || a == "--detach" || a == builderServeBgMarker {
			continue
		}
		rest = append(rest, a)
	}

	exe, err := os.Executable()
	if err != nil {
		builderDie("cannot resolve this binary: " + err.Error())
	}
	if err := os.MkdirAll(files.dir, 0o755); err != nil {
		builderDie("cannot create " + files.dir + ": " + err.Error())
	}
	logFile, err := os.OpenFile(files.logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		builderDie("cannot open " + files.logFile + ": " + err.Error())
	}
	// The child is its own session leader: no controlling terminal, no
	// signal from the launcher's tty — a dropped ssh connection takes
	// nothing down (the ui's precedent).
	cmd := exec.Command(exe, append([]string{"builder", builderServeBgMarker}, rest...)...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		logFile.Close()
		builderDie("cannot start the background server: " + err.Error())
	}
	pid := cmd.Process.Pid
	logFile.Close() // the child holds its own copy of the fd

	// Wait until the port answers — the confirmation names a session that is
	// really up; a child that dies on the way is caught by the liveness
	// check instead of burning the budget.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if c, err := net.DialTimeout("tcp", uiDialHost(addr), 250*time.Millisecond); err == nil {
			c.Close()
			builderConfirmStarted(sett, pid, files)
			// The person's browser opens here — the launcher is the one with
			// their terminal (unless they asked for no browser).
			return
		}
		if time.Now().After(deadline) {
			builderDie("the background server did not start listening on " + addr +
				" within 10s — see " + files.logFile)
		}
		if !uiProcAlive(pid) {
			builderDie("the background server exited before listening — see " + files.logFile)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// builderConfirmStarted is the `-d` launch's confirmation: on a terminal the
// start-up card in the background's shape; in a pipe the journal line — the
// same terminal/journal split the foreground start-up keeps.
func builderConfirmStarted(sett builderSettings, pid int, files builderBgFiles) {
	if cliuiStdoutTTY() {
		fmt.Println(builderBackgroundCard(sett.bind, sett.port, pid, files))
	} else {
		logf("agenty builder started in background (pid %d; log %s)", pid, files.logFile)
	}
}

// builderAlreadyRunningText is the no-op's confirmation: a session is up,
// this launch started nothing, and here is how to reach and stop it.
func builderAlreadyRunningText(pid int, url string) string {
	return fmt.Sprintf("%s\n%s",
		sage(fmt.Sprintf("● agenty builder is already running (pid %d) — this launch started nothing.", pid)),
		Guide([]string{
			"Open the builder: " + amber(url),
			"Stop it with: " + amber("agenty builder stop"),
		}))
}

// builderBackgroundCard is the background session's start-up card: the
// banner, the running line with the pid, the exposure warning when the bind
// is not loopback, and the guidance block.
func builderBackgroundCard(bind string, port int, pid int, files builderBgFiles) string {
	blocks := []string{
		Banner(""),
		sage(fmt.Sprintf("● agenty builder is running in the background (pid %d).", pid)),
	}
	if w := builderBindWarningCard(bind, port); w != "" {
		blocks = append(blocks, w)
	}
	blocks = append(blocks, Guide([]string{
		"Open the builder: " + amber(builderOpenURL(bind, port)),
		"Stop it with: " + amber("agenty builder stop"),
		"Log: " + dim(files.logFile),
	}))
	return strings.Join(blocks, "\n\n")
}

// builderStopMain is `agenty builder stop`: signal the background session
// and wait for its graceful shutdown, or report that none is running
// (uiStopMain's contract). The identity gate did its work already: only a
// process carrying the builder's background marker is ever signalled here.
func builderStopMain() {
	files := builderBgState()
	pid := builderRunningSession(files) // cleans a stale record on the way
	if pid == 0 {
		fmt.Println("agenty builder: no running session")
		return
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		builderDie("cannot stop the background session (pid " + strconv.Itoa(pid) + "): " + err.Error())
	}
	// The server's own graceful budget is 5s; the wait here is a little
	// longer so a busy server is never called a failure early.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !uiProcAlive(pid) {
			os.Remove(files.pidFile) // the child removes its own record — this is the belt
			fmt.Println(sage(fmt.Sprintf("agenty builder: stopped the background session (pid %d).", pid)))
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	builderDie("the background session (pid " + strconv.Itoa(pid) + ") did not stop within 10s — see " +
		files.logFile + "; if needed: kill " + strconv.Itoa(pid))
}
