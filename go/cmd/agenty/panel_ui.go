package main

// LOCA-31 — the designed UI, embedded.
//
// The six screens (Doop canvas MgQy45lKWS) ship as three static assets in
// the binary: one shell document — served for `/` and every `/ui/<screen>`
// route through html/template, which injects the machine user, session
// TTL label, listen address and build revision — plus app.css and app.js
// from the same embed FS. There are no network fetches beyond these three
// files: the panel must render on a machine that may have no internet at
// all, and the login card never changes with the screens behind it.
//
// The shell is served to ANYONE (the login form is always in the
// document); the JS decides between the login card and the app scaffold
// by probing /api/session, which the server answers 401 to. That keeps
// the unauthenticated `GET /` contract — 200 with the login form —
// stable, and deep links work: an unauthenticated visit to /ui/watcher
// stashes the target and returns there after sign-in. Screens are
// server-marked via <body data-screen="…"> so a route is auditable from
// the served HTML alone (the smoke suite pins exactly that).

import (
	"embed"
	"html/template"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
)

//go:embed webui
var webUI embed.FS

// shellTmpl parses the embedded shell into the ROOT template. (Deliberately
// not ParseFS: Template.ParseFS files the content under an associated
// template named after the file base and leaves a New("shell") root empty —
// a trap that compiles, starts and then serves nothing.) Built in init():
// a var initializer that calls a function does not order webUI first, and
// init() runs after every package var exists.
var shellTmpl *template.Template

func init() {
	shellTmpl = template.Must(template.New("shell").Parse(mustWebAsset("webui/index.html")))
}

// mustWebAsset reads one embedded asset; //go:embed fails the build when the
// directory is missing, so a read failure here means an impossible state —
// panic at init beats serving a half-built UI.
func mustWebAsset(path string) string {
	b, err := webUI.ReadFile(path)
	if err != nil {
		panic("agenty panel: web asset missing: " + path)
	}
	return string(b)
}

// uiScreens is the route allowlist — anything else under /ui/ is a 404.
var uiScreens = map[string]bool{
	"overview": true,
	"general":  true,
	"setup":    true, // LOCA-51: the setup wizard's browser face
	"watcher":  true,
	// LOCA-56: custom watchers — the browser face over the watchers.d
	// engine (doop canvas MgQy45lKWS, frame 13)
	"custom-watchers": true,
	"mcp":             true,
	"tools":           true,
	"agents":          true, // LOCA-69: the agents face (doop frame 16)
	"endpoints":       true, // LOCA-76: the endpoints face (doop frame 20)
	// LOCA-90: the operational screens (doop frames 24/25/26). They ride the
	// same embedded shell; their nav entries live on the ui face only (the
	// panel face keeps its flat settings nav), and their APIs are the ui
	// server's monitoring + steering routes.
	"dashboard": true,
	"sessions":  true,
	"activity":  true,
	// LOCA-94 (doop frame 27): the Watcher & daemon screen — the Operate
	// group's entry; the daemon's pass/restart route and the cadence knobs.
	"daemon": true,
	// LOCA-91 (doop frame 28): the settings hub — the access & security
	// card, the signed-in sessions list and the deep links to the ten panel
	// screens, folded into the ui under one sign-in. The panel face keeps
	// its flat nav and never links here; the route answers under both
	// commands like every other screen.
	"settings": true,
	// LOCA-125 (doop frame 40): the notifications settings screen — the
	// browser and email channels and their shared filter, reading and
	// writing notify.conf through the panel's config API.
	"notifications": true,
	// LOCA-154 (doop frames 47/48): the skills & workflows catalog screens —
	// the Configure group's Workflows and Skills, reading and writing the
	// user catalog through the panel's catalog API (panel_catalog.go).
	"workflows": true,
	"skills":    true,
	// LOCA-251 (doop frames 57–59): the audit screen — the findings store,
	// the apply flow and the schedule card, over the panel's audit API.
	"audit": true,
	// LOCA-182 (doop frame drLBP4nMzr): the Builder section — the flows list
	// over both scopes and the flow editor embedded as a screen from the same
	// assets `agenty builder` serves (panel_builder.go mounts the editor
	// document, its two assets and the flows API behind this sign-in).
	"builder": true,
}

// frameworkVersion is the agenty framework version — the VERSION file, the
// single source of truth CHANGELOG.md and the deploy version-check read. The
// runtime cannot discover it (debug.ReadBuildInfo carries only vcs.revision),
// so install.sh stamps it in at build time with
// `-ldflags -X main.frameworkVersion=$(cat VERSION)`. A build made outside that
// path — a plain `go build`, the test suites — carries no stamp and keeps the
// "dev" fallback, the same honesty buildRevision applies to the git SHA.
// LOCA-34.
var frameworkVersion = "dev"

// buildRevision is the stamped git short SHA (install.sh builds from a
// checkout, so vcs.revision is there); "dev" for any other build.
func buildRevision() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && s.Value != "" {
			if len(s.Value) > 8 {
				return s.Value[:8]
			}
			return s.Value
		}
	}
	return "dev"
}

// ttlLabel renders the session lifetime the way the login card reads it.
func (p *panel) ttlLabel() string {
	min := int(p.ttl.Minutes())
	switch {
	case min%60 == 0 && min/60 == 1:
		return "1 hour"
	case min%60 == 0:
		return strconv.Itoa(min/60) + " hours"
	case min == 1:
		return "1 minute"
	default:
		return strconv.Itoa(min) + " minutes"
	}
}

// handleSW serves the service worker at /sw.js — root scope, so the worker
// can show a notification for every screen, `/` included (a worker served
// under /ui/ would not control the root shell). Public like the shell
// document: the worker script carries no secrets, and a service-worker
// registration must not bounce off an auth wall — the worker itself never
// reads the API; the signed-in page messages it (LOCA-126).
func (p *panel) handleSW(w http.ResponseWriter, r *http.Request) {
	p.serveAsset(w, "webui/sw.js", "application/javascript; charset=utf-8")
}

// handleUI serves the embedded assets and the screens.
func (p *panel) handleUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/ui/"), "/")
	switch name {
	case "app.css":
		p.serveAsset(w, "webui/app.css", "text/css; charset=utf-8")
	case "app.js":
		p.serveAsset(w, "webui/app.js", "application/javascript; charset=utf-8")
	case "brand.svg":
		// LOCA-200: the Facet mark (doop frame 54) — brand mark, favicon and
		// anything else that needs the logo inside the shell. Public like the
		// shell document: the mark carries no secrets.
		p.serveAsset(w, "webui/brand.svg", "image/svg+xml")
	default:
		if uiScreens[name] {
			p.renderShell(w, name)
			return
		}
		jsonError(w, http.StatusNotFound, "no such screen")
	}
}

func (p *panel) serveAsset(w http.ResponseWriter, fsPath, ctype string) {
	b, err := webUI.ReadFile(fsPath)
	if err != nil {
		// unreachable: //go:embed fails the build when an asset is missing
		http.Error(w, "asset not embedded", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-store") // settings UI: always current
	_, _ = w.Write(b)
}

// renderShell executes the single shell document for a route. screen is
// "" on `/` and one of the uiScreens names on /ui/<screen>; the JS reads it
// back from <body data-screen>.
func (p *panel) renderShell(w http.ResponseWriter, screen string) {
	host, _ := os.Hostname()
	// LOCA-137: the shell never carries the machine username — not as a
	// login-form prefill and not in the hidden scaffold either; the served
	// document reaches unauthenticated visitors. The signed-in sidebar
	// takes the name from the /api/session probe (app.js).
	data := map[string]string{
		"Hostname":  host,
		"TTLLabel":  p.ttlLabel(),
		"Bind":      p.bind,
		"Port":      strconv.Itoa(p.port),
		"BuildRev":  buildRevision(),
		"FwVersion": frameworkVersion,
		"GoVersion": runtime.Version(),
		"ConfDir":   p.confDir,
		"Screen":    screen,
		"Face":      orDefault(p.face, "panel"),
		// LOCA-91: the ui face's login card names the bind and transport
		// (PLAN-web-ui §5); the panel face leaves it empty and shows none.
		"Transport": p.transport,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := shellTmpl.Execute(w, data); err != nil {
		logf("ERROR: shell template: %v", err)
	}
}
