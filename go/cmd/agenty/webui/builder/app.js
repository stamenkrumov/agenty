// agenty builder — the standalone builder face's logic (Doop canvas
// ZAHruZdqj0, frames McdMbtEv49 + Qp3gy0u8rv + 2Gf_Mc1tmq). Vanilla JS, no
// external dependencies — the same constraint the panel's three-asset UI
// keeps: the builder renders on a machine that may have no internet at all.
//
// LOCA-181 turned the read-only shell into the interactive editor on these
// same assets: drag-and-drop plus a keyboard-only core loop (create →
// connect → save), blocks on a snap grid, pan/zoom, directed SVG edges with
// arrowheads, condition blocks with one labelled handle per branch, the
// inspector (title, body, criteria, branch labels, max iterations, skill
// attachments from the catalog) and the toolbar (new/open over the
// project⇄global scope switch, validate with the findings banner, save,
// export, unsaved indicator). The web UI's Builder section (LOCA-182) mounts
// this identical asset set, so both faces render the same editor.

(function () {
  "use strict";

  var $ = function (id) { return document.getElementById(id); };
  var NS = "http://www.w3.org/2000/svg";

  // The snap grid (the board's dot grid) and the block width the CSS pins;
  // the edge anchor sits at the block's vertical middle.
  var GRID = 24;
  var BLOCK_W = 210;
  var FALLBACK_H = 96;

  // The edge ink colours — the design's four markers.
  var INK = "#6f6a5e", OK = "#8fb573", DANGER = "#e0705f", MUT = "#a09a8b";

  var led = $("led"), serving = $("serving");
  var flowNameEl = $("flowName"), flowScopeEl = $("flowScope");
  var board = $("board"), boardSizer = $("boardSizer"), boardInner = $("boardInner");
  var edgesSvg = $("edges"), blocksEl = $("blocks"), canvasNote = $("canvasNote");
  var zoomPct = $("zoomPct");
  var connectHint = $("connectHint"), live = $("live");
  var inspector = $("inspector");
  var toolbar = {
    new: $("newBtn"), open: $("openBtn"),
    validate: $("validateBtn"), export: $("exportBtn"), save: $("saveBtn"),
    unsaved: $("unsaved"), banner: $("banner"),
    scopeProject: $("scopeProject"), scopeGlobal: $("scopeGlobal")
  };
  var codeEl = $("code"), compileBtn = $("compileBtn"), cNote = $("cNote");

  var state = {
    flow: null,          // the open flow document (the editor's model)
    name: "", scope: "", // the open flow's identity
    dirty: false,
    selected: null,      // selected node id
    selEdge: -1,         // selected edge index (-1 = none)
    connect: null,       // {from, branch} while an edge is being drawn
    zoom: 1,
    scopeCtx: "project", // the toolbar's scope for new/open
    skills: [],          // the catalog for the step inspector
    flows: []            // the flows list cache for the Open popover
  };

  var popEl = null; // the open New/Open popover (one at a time)

  // ---------------------------------------------------------------- helpers

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) { n.className = cls; }
    if (text !== undefined && text !== null) { n.textContent = String(text); }
    return n;
  }

  function snap(v) { return Math.round(v / GRID) * GRID; }

  function say(text) { live.textContent = text; }

  function nodeById(id) {
    if (!state.flow) { return null; }
    for (var i = 0; i < state.flow.nodes.length; i++) {
      if (state.flow.nodes[i].id === id) { return state.flow.nodes[i]; }
    }
    return null;
  }

  function blockEl(id) {
    return blocksEl.querySelector('.fb[data-id="' + id + '"]');
  }

  function kindTitle(kind) {
    return kind.charAt(0).toUpperCase() + kind.slice(1);
  }

  function titleOf(nd) {
    if (!nd) { return "?"; }
    return nd.title || nd.id;
  }

  function isSingletonUsed(kind) {
    if (kind !== "start" && kind !== "end") { return false; }
    return state.flow.nodes.some(function (nd) { return nd.type === kind; });
  }

  function nextId() {
    var used = {};
    state.flow.nodes.forEach(function (nd) { used[nd.id] = 1; });
    var i = 1;
    while (used["n" + i]) { i++; }
    return "n" + i;
  }

  function markDirty() {
    state.dirty = true;
    updateToolbar();
  }

  function note(text, isErr) {
    canvasNote.hidden = false;
    canvasNote.className = "canvas-note" + (isErr ? " err" : "");
    canvasNote.textContent = "";
    if (isErr) {
      canvasNote.appendChild(el("span", "t", "The flow does not load. "));
    }
    canvasNote.appendChild(document.createTextNode(text));
  }

  function clearNote() {
    canvasNote.hidden = true;
    canvasNote.textContent = "";
  }

  // The detail line under a block's title: the step's body (or its skills),
  // the condition's criteria, the loop's cap + criteria.
  function blockDetail(nd) {
    if (nd.type === "step") {
      if (nd.body) { return nd.body; }
      if (nd.skills && nd.skills.length) { return "skills: " + nd.skills.join(", "); }
      return "";
    }
    if (nd.type === "condition") { return nd.criteria || ""; }
    if (nd.type === "loop") {
      var parts = [];
      if (nd.maxIterations) { parts.push("Max " + nd.maxIterations + " passes"); }
      if (nd.criteria) { parts.push(nd.criteria); }
      return parts.join(" · ");
    }
    return "";
  }

  // Coordinates the document may omit (x/y are omitempty on the wire): a
  // node with neither lands on a vertical stack, the other field defaults 0.
  function normalizeFlow(f) {
    f.nodes.forEach(function (nd, i) {
      var hasX = typeof nd.x === "number", hasY = typeof nd.y === "number";
      if (!hasX && !hasY) { nd.x = 0; nd.y = i * 120; return; }
      if (!hasX) { nd.x = 0; }
      if (!hasY) { nd.y = 0; }
    });
  }

  // ------------------------------------------------------------- server state

  function serverState(ok) {
    led.className = "led" + (ok ? " ok" : " bad");
    led.title = ok ? "server ok" : "server unreachable";
    serving.textContent = ok
      ? "serving on " + window.location.origin
      : "server unreachable";
  }

  // --------------------------------------------------------------- toolbar

  function updateToolbar() {
    toolbar.unsaved.hidden = !state.dirty;
    var open = !!state.name;
    toolbar.save.disabled = !open;
    toolbar.validate.disabled = !open;
    toolbar.export.disabled = !open;
    toolbar.scopeProject.setAttribute("aria-pressed", state.scopeCtx === "project" ? "true" : "false");
    toolbar.scopeGlobal.setAttribute("aria-pressed", state.scopeCtx === "global" ? "true" : "false");
  }

  function showBanner(kind, headText, lines) {
    var b = toolbar.banner;
    b.className = "banner " + kind;
    b.textContent = "";
    var head = el("div", "b-head", headText);
    var close = el("button", "b-close", "close");
    close.type = "button";
    close.addEventListener("click", hideBanner);
    head.appendChild(close);
    b.appendChild(head);
    (lines || []).forEach(function (line) { b.appendChild(el("div", "b-line", line)); });
    b.hidden = false;
  }

  function hideBanner() {
    toolbar.banner.hidden = true;
    toolbar.banner.textContent = "";
  }

  function save() {
    if (!state.name || !state.flow) { say("Open or create a flow first."); return; }
    toolbar.save.disabled = true;
    // The mutation discipline: every mutating route requires the JSON content
    // type (a cross-site form post cannot set it).
    fetch("/api/flows/" + encodeURIComponent(state.name) +
        "?scope=" + encodeURIComponent(state.scope), {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(state.flow)
    })
      .then(function (res) {
        return res.json().then(function (body) { return { res: res, body: body }; });
      })
      .then(function (r) {
        updateToolbar();
        if (!r.res.ok) {
          showBanner("err", "save failed", [r.body.error || "the server refused the save"]);
          say("Save failed.");
          return;
        }
        state.dirty = false;
        updateToolbar();
        say("Flow saved to the " + state.scope + " scope.");
      })
      .catch(function () {
        updateToolbar();
        showBanner("err", "save failed", ["the server did not answer — is it still running?"]);
        say("Save failed — the server did not answer.");
      });
  }

  function validate() {
    if (!state.name) { return; }
    toolbar.validate.disabled = true;
    fetch("/api/flows/" + encodeURIComponent(state.name) + "/validate", {
      method: "POST",
      headers: { "Content-Type": "application/json" }
    })
      .then(function (res) {
        return res.json().then(function (body) { return { res: res, body: body }; });
      })
      .then(function (r) {
        updateToolbar();
        if (!r.res.ok) {
          showBanner("err", "validate failed", [r.body.error || "the server refused the check"]);
          return;
        }
        var findings = r.body.findings || [];
        if (!findings.length) {
          showBanner("clean", "graph clean — no findings", []);
          say("No findings — the graph is valid.");
          return;
        }
        showBanner("err", findings.length + (findings.length === 1 ? " finding" : " findings"),
          findings.map(function (f) {
            return "[" + f.code + "] " + f.path + " — " + f.reason;
          }));
        say(findings.length + " findings — see the banner.");
      })
      .catch(function () {
        updateToolbar();
        showBanner("err", "validate failed", ["the server did not answer — is it still running?"]);
      });
  }

  function exportFlow() {
    if (!state.flow || !state.name) { return; }
    toolbar.export.disabled = true;
    // LOCA-186: the bundle face. The graph goes to the server as it stands
    // (unsaved edits included — the export is of the document, not of the
    // disk), and the server answers the agenty.export/v1 bundle of it: the
    // one portable file shape `agenty flows import` accepts. The envelope
    // is the server's (export_cli.go), so this face never re-defines the
    // bundle shape.
    fetch("/api/flows/" + encodeURIComponent(state.name) + "/export", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(state.flow)
    })
      .then(function (res) {
        return res.text().then(function (text) { return { res: res, text: text }; });
      })
      .then(function (r) {
        updateToolbar();
        if (!r.res.ok) {
          var msg = "";
          try { msg = JSON.parse(r.text).error || ""; } catch (e) { msg = ""; }
          showBanner("err", "export failed", [msg || "the server refused the export"]);
          say("Export failed.");
          return;
        }
        var blob = new Blob([r.text], { type: "application/json" });
        var url = URL.createObjectURL(blob);
        var a = document.createElement("a");
        a.href = url;
        a.download = state.name + ".json";
        document.body.appendChild(a);
        a.click();
        a.remove();
        setTimeout(function () { URL.revokeObjectURL(url); }, 4000);
        say("Exported " + state.name + ".json — an agenty.export/v1 bundle; `agenty flows import` accepts it.");
      })
      .catch(function () {
        updateToolbar();
        showBanner("err", "export failed", ["the server did not answer — is it still running?"]);
        say("Export failed — the server did not answer.");
      });
  }

  function setScope(scope) {
    state.scopeCtx = scope;
    updateToolbar();
    say("Scope: " + scope + " — new flows land in the " + scope + " catalog.");
  }

  // ------------------------------------------------------------ popovers

  function closePop() {
    if (popEl) { popEl.remove(); popEl = null; }
  }

  function placePop(anchor) {
    var r = anchor.getBoundingClientRect();
    popEl.style.left = Math.max(8, r.left) + "px";
    popEl.style.top = (r.bottom + 6) + "px";
  }

  function newPop(anchor) {
    closePop();
    popEl = el("div", "pop");
    popEl.setAttribute("role", "dialog");
    popEl.setAttribute("aria-label", "New flow");
    popEl.appendChild(el("div", "p-label2", "New flow — " + state.scopeCtx + " scope"));
    var input = el("input");
    input.type = "text";
    input.placeholder = "flow name";
    input.setAttribute("aria-label", "Flow name");
    var err = el("div", "pop-err");
    err.hidden = true;
    var go = el("button", "tb-btn primary", "Create");
    go.type = "button";
    function create() {
      var name = input.value.trim();
      if (!name) { err.textContent = "Give the flow a name."; err.hidden = false; return; }
      go.disabled = true;
      fetch("/api/flows", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name: name, scope: state.scopeCtx })
      })
        .then(function (res) {
          return res.json().then(function (body) { return { res: res, body: body }; });
        })
        .then(function (r) {
          go.disabled = false;
          if (!r.res.ok) {
            err.textContent = r.body.error || "the server refused the new flow";
            err.hidden = false;
            return;
          }
          closePop();
          openFlow(r.body.name || name, r.body.scope || state.scopeCtx);
        })
        .catch(function () {
          go.disabled = false;
          err.textContent = "the server did not answer — is it still running?";
          err.hidden = false;
        });
    }
    go.addEventListener("click", create);
    input.addEventListener("keydown", function (e) {
      if (e.key === "Enter") { e.preventDefault(); create(); }
    });
    popEl.appendChild(input);
    popEl.appendChild(go);
    popEl.appendChild(err);
    document.body.appendChild(popEl);
    placePop(anchor);
    input.focus();
  }

  function openPop(anchor) {
    closePop();
    popEl = el("div", "pop");
    popEl.setAttribute("role", "dialog");
    popEl.setAttribute("aria-label", "Open a flow");
    popEl.appendChild(el("div", "p-label2", "Open a flow"));
    document.body.appendChild(popEl);
    placePop(anchor);
    fetch("/api/flows")
      .then(function (res) { return res.json(); })
      .then(function (body) {
        state.flows = body.flows || [];
        if (!popEl) { return; } // closed while the fetch was in flight
        popEl.textContent = "";
        popEl.appendChild(el("div", "p-label2", "Open a flow"));
        if (!state.flows.length) {
          popEl.appendChild(el("div", "pop-empty", "No flows yet — create one with New."));
          return;
        }
        state.flows.forEach(function (f) {
          var row = el("button", "pop-row");
          row.type = "button";
          row.appendChild(el("span", "nm", f.name));
          row.appendChild(el("span", "sc", f.scope));
          if (typeof f.blocks === "number") {
            row.appendChild(el("span", "bk", f.blocks + (f.blocks === 1 ? " block" : " blocks")));
          }
          row.addEventListener("click", function () {
            closePop();
            openFlow(f.name, f.scope);
          });
          popEl.appendChild(row);
        });
      })
      .catch(function () {
        if (!popEl) { return; }
        popEl.appendChild(el("div", "pop-empty", "the server did not answer — is it still running?"));
      });
  }

  // ---------------------------------------------------------------- canvas

  function contentExtent() {
    var w = 640, h = 420;
    if (!state.flow) { return { w: w, h: h }; }
    state.flow.nodes.forEach(function (nd) {
      var b = blockEl(nd.id);
      var hh = b ? b.offsetHeight : FALLBACK_H;
      w = Math.max(w, nd.x + BLOCK_W + 140);
      h = Math.max(h, nd.y + hh + 120);
    });
    return { w: w, h: h };
  }

  function applyZoom() {
    boardInner.style.transform = "scale(" + state.zoom + ")";
    zoomPct.textContent = Math.round(state.zoom * 100) + "%";
    // The dot grid scales with the canvas so the snap grid stays visible.
    board.style.backgroundSize = (GRID * state.zoom) + "px " + (GRID * state.zoom) + "px";
    var ext = contentExtent();
    boardSizer.style.width = ext.w * state.zoom + "px";
    boardSizer.style.height = ext.h * state.zoom + "px";
  }

  function setZoom(z) {
    state.zoom = Math.min(2, Math.max(0.4, z));
    applyZoom();
  }

  // --------------------------------------------------------------- blocks

  function ariaFor(nd) {
    return titleOf(nd) + " — " + nd.type + " block. Enter selects, C connects, " +
      "arrow keys move, Delete removes.";
  }

  function renderBlocks() {
    blocksEl.textContent = "";
    if (!state.flow) { return; }
    state.flow.nodes.forEach(function (nd) {
      var b = el("div", "fb" + (state.selected === nd.id ? " sel" : ""));
      b.setAttribute("data-kind", nd.type);
      b.setAttribute("data-id", nd.id);
      b.tabIndex = 0;
      b.setAttribute("role", "button");
      b.setAttribute("aria-pressed", state.selected === nd.id ? "true" : "false");
      b.setAttribute("aria-label", ariaFor(nd));
      b.style.left = nd.x + "px";
      b.style.top = nd.y + "px";
      b.appendChild(el("span", "fb-kind", nd.type));
      b.appendChild(el("span", "fb-title", titleOf(nd)));
      var d = blockDetail(nd);
      if (d) { b.appendChild(el("span", "fb-detail", d)); }

      // The handles (plan §3.6): every block has one output; a condition
      // swaps it for one labelled pill per declared branch — the first
      // carries the failure-target tint.
      if (nd.type === "condition" && nd.branches && nd.branches.length) {
        nd.branches.forEach(function (br, j) {
          var h = el("button", "handle branch", br.label);
          h.type = "button";
          h.tabIndex = -1;
          h.setAttribute("data-branch", br.label);
          if (j === 0) { h.setAttribute("data-fail", "1"); }
          h.style.top = (6 + j * 22) + "px";
          h.title = "Connect from the " + br.label + " branch";
          h.addEventListener("click", function (e) {
            e.stopPropagation();
            startConnect(nd.id, br.label);
          });
          b.appendChild(h);
        });
      } else {
        var h = el("button", "handle");
        h.type = "button";
        h.tabIndex = -1;
        h.title = "Connect from this block";
        h.addEventListener("click", function (e) {
          e.stopPropagation();
          startConnect(nd.id, null);
        });
        b.appendChild(h);
      }

      wireBlock(b, nd);
      blocksEl.appendChild(b);
    });
  }

  function wireBlock(b, nd) {
    var id = nd.id;

    // Drag: pointer capture, snap to the grid, edges follow live.
    b.addEventListener("pointerdown", function (e) {
      if (e.button !== 0 || state.connect) { return; }
      if (e.target.closest(".handle")) { return; }
      e.preventDefault();
      var startX = e.clientX, startY = e.clientY, ox = nd.x, oy = nd.y;
      b._moved = false;
      b.classList.add("dragging");
      b.setPointerCapture(e.pointerId);
      function move(ev) {
        if (Math.abs(ev.clientX - startX) + Math.abs(ev.clientY - startY) > 3) { b._moved = true; }
        if (!b._moved) { return; }
        nd.x = snap(ox + (ev.clientX - startX) / state.zoom);
        nd.y = snap(oy + (ev.clientY - startY) / state.zoom);
        b.style.left = nd.x + "px";
        b.style.top = nd.y + "px";
        renderEdges();
      }
      function up() {
        b.classList.remove("dragging");
        b.removeEventListener("pointermove", move);
        b.removeEventListener("pointerup", up);
        if (b._moved) { markDirty(); }
      }
      b.addEventListener("pointermove", move);
      b.addEventListener("pointerup", up);
    });

    // Click: in connect mode it completes the edge; otherwise it selects.
    b.addEventListener("click", function (e) {
      e.stopPropagation();
      if (b._moved) { b._moved = false; return; }
      if (state.connect) { completeConnect(id); return; }
      selectNode(id);
    });

    // The keyboard half of the core loop: select, connect, move, delete.
    b.addEventListener("keydown", function (e) {
      if (state.connect) {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault(); e.stopPropagation();
          completeConnect(id);
        } else if (e.key === "Escape") {
          e.stopPropagation();
          cancelConnect();
        }
        return;
      }
      var moved = false, dx = 0, dy = 0;
      switch (e.key) {
        case "Enter": case " ":
          e.preventDefault(); selectNode(id); return;
        case "c": case "C":
          e.preventDefault(); startConnect(id, null); return;
        case "ArrowUp": dy = -GRID; moved = true; break;
        case "ArrowDown": dy = GRID; moved = true; break;
        case "ArrowLeft": dx = -GRID; moved = true; break;
        case "ArrowRight": dx = GRID; moved = true; break;
        case "Delete": case "Backspace":
          e.preventDefault(); deleteNode(id); return;
        default: return;
      }
      if (moved) {
        e.preventDefault();
        if (e.shiftKey) { dx *= 5; dy *= 5; }
        nd.x = Math.max(0, snap(nd.x + dx));
        nd.y = Math.max(0, snap(nd.y + dy));
        b.style.left = nd.x + "px";
        b.style.top = nd.y + "px";
        renderEdges();
        markDirty();
      }
    });
  }

  function selectNode(id) {
    state.selected = id;
    state.selEdge = -1;
    blocksEl.querySelectorAll(".fb").forEach(function (b) {
      var on = b.getAttribute("data-id") === id;
      b.classList.toggle("sel", on);
      b.setAttribute("aria-pressed", on ? "true" : "false");
    });
    renderEdges();
    renderInspector();
  }

  function addBlock(kind, x, y) {
    if (!state.flow) { say("Open or create a flow first."); return; }
    if (isSingletonUsed(kind)) {
      say("The flow already has a " + kind + " block — " + kind + " is a singleton.");
      return;
    }
    var nd = { id: nextId(), type: kind, title: kindTitle(kind), x: snap(Math.max(0, x)), y: snap(Math.max(0, y)) };
    if (kind === "condition") {
      // The schema's first branch is the failure target (plan §3.3) — the
      // defaults follow the design's vocabulary, failure first.
      nd.branches = [{ label: "not met" }, { label: "met" }];
    }
    state.flow.nodes.push(nd);
    markDirty();
    renderBlocks();
    updatePalette();
    var b = blockEl(nd.id);
    if (b) { b.focus(); }
    selectNode(nd.id);
    say("Added a " + kind + " block: " + nd.title + ".");
  }

  function freeSlot() {
    for (var y = 0; y < 2400; y += 120) {
      for (var x = 0; x < 2400; x += 240) {
        var clash = state.flow.nodes.some(function (nd) {
          return Math.abs(nd.x - x) < BLOCK_W + GRID && Math.abs(nd.y - y) < FALLBACK_H + GRID;
        });
        if (!clash) { return { x: x, y: y }; }
      }
    }
    return { x: 0, y: (state.flow.nodes.length || 1) * 120 };
  }

  function deleteNode(id) {
    if (!state.flow) { return; }
    var nd = nodeById(id);
    if (!nd) { return; }
    state.flow.nodes = state.flow.nodes.filter(function (n) { return n.id !== id; });
    state.flow.edges = state.flow.edges.filter(function (e) { return e.from !== id && e.to !== id; });
    state.selected = null;
    state.selEdge = -1;
    markDirty();
    renderBlocks();
    renderEdges();
    renderInspector();
    updatePalette();
    say("Deleted the " + nd.type + " block " + titleOf(nd) + " and its edges.");
  }

  function duplicateNode(id) {
    var nd = nodeById(id);
    if (!nd || !state.flow) { return; }
    var copy = JSON.parse(JSON.stringify(nd));
    copy.id = nextId();
    copy.x = snap(nd.x + GRID * 2);
    copy.y = snap(nd.y + GRID * 2);
    if (copy.title) { copy.title = copy.title + " copy"; }
    state.flow.nodes.push(copy);
    markDirty();
    renderBlocks();
    var b = blockEl(copy.id);
    if (b) { b.focus(); }
    selectNode(copy.id);
    say("Duplicated as " + titleOf(copy) + ".");
  }

  function updatePalette() {
    document.querySelectorAll(".p-item").forEach(function (p) {
      var kind = p.getAttribute("data-kind");
      var used = state.flow ? isSingletonUsed(kind) : false;
      if (used) { p.setAttribute("aria-disabled", "true"); }
      else { p.removeAttribute("aria-disabled"); }
    });
  }

  // ---------------------------------------------------------------- edges

  function branchIndex(nd, label) {
    if (!nd || !nd.branches) { return -1; }
    for (var i = 0; i < nd.branches.length; i++) {
      if (nd.branches[i].label === label) { return i; }
    }
    return -1;
  }

  function markerFor(color) {
    if (color === OK) { return "url(#b-ok)"; }
    if (color === DANGER) { return "url(#b-no)"; }
    if (color === MUT) { return "url(#b-mut)"; }
    return "url(#b-ink)";
  }

  function renderEdges() {
    edgesSvg.textContent = "";
    boardInner.querySelectorAll(".elabel").forEach(function (n) { n.remove(); });
    if (!state.flow) { return; }

    var defs = document.createElementNS(NS, "defs");
    [["b-ink", INK], ["b-ok", OK], ["b-no", DANGER], ["b-mut", MUT]].forEach(function (pair) {
      var marker = document.createElementNS(NS, "marker");
      marker.setAttribute("id", pair[0]);
      marker.setAttribute("viewBox", "0 0 8 8");
      marker.setAttribute("refX", "7");
      marker.setAttribute("refY", "4");
      marker.setAttribute("markerWidth", "7");
      marker.setAttribute("markerHeight", "7");
      marker.setAttribute("orient", "auto");
      var mp = document.createElementNS(NS, "path");
      mp.setAttribute("d", "M0 0 L8 4 L0 8 Z");
      mp.setAttribute("fill", pair[1]);
      marker.appendChild(mp);
      defs.appendChild(marker);
    });
    edgesSvg.appendChild(defs);

    state.flow.edges.forEach(function (e, j) {
      var from = nodeById(e.from), to = nodeById(e.to);
      if (!from || !to) { return; }
      var fb = blockEl(e.from), tb = blockEl(e.to);
      var fh = fb ? fb.offsetHeight : FALLBACK_H;
      var th = tb ? tb.offsetHeight : FALLBACK_H;
      var x1 = from.x + BLOCK_W, y1 = from.y + fh / 2;
      var x2 = to.x, y2 = to.y + th / 2;
      // A backward edge is the design's feedback edge: dashed, muted.
      var backward = to.x < from.x;
      var bi = e.branch ? branchIndex(from, e.branch) : -1;
      var color = backward ? MUT : (bi === 0 ? DANGER : bi > 0 ? OK : INK);
      var d = "M" + x1 + " " + y1 +
        " C" + (x1 + 48) + " " + y1 + ", " + (x2 - 48) + " " + y2 + ", " + x2 + " " + y2;
      var path = document.createElementNS(NS, "path");
      path.setAttribute("d", d);
      path.setAttribute("stroke", color);
      path.setAttribute("stroke-width", "1.5");
      path.setAttribute("marker-end", markerFor(color));
      path.setAttribute("class", "edge" + (state.selEdge === j ? " sel" : ""));
      if (backward) { path.setAttribute("stroke-dasharray", "5 4"); }
      edgesSvg.appendChild(path);

      // The hit path: a wide transparent twin that takes the click.
      var hit = document.createElementNS(NS, "path");
      hit.setAttribute("d", d);
      hit.setAttribute("class", "edge-hit");
      hit.addEventListener("click", function (ev) {
        ev.stopPropagation();
        selectEdge(j);
      });
      edgesSvg.appendChild(hit);

      if (e.branch) {
        var pill = el("span", "elabel" + (bi === 0 ? " no" : bi > 0 ? " ok" : ""), e.branch);
        pill.style.left = ((x1 + x2) / 2) + "px";
        pill.style.top = ((y1 + y2) / 2 - 14) + "px";
        pill.style.transform = "translate(-50%, -50%)";
        boardInner.appendChild(pill);
      }
    });

    var ext = contentExtent();
    edgesSvg.setAttribute("width", String(ext.w));
    edgesSvg.setAttribute("height", String(ext.h));
    edgesSvg.setAttribute("viewBox", "0 0 " + ext.w + " " + ext.h);
  }

  function selectEdge(j) {
    state.selEdge = j;
    state.selected = null;
    blocksEl.querySelectorAll(".fb").forEach(function (b) {
      b.classList.remove("sel");
      b.setAttribute("aria-pressed", "false");
    });
    renderEdges();
    renderInspector();
  }

  function deleteEdge(j) {
    if (!state.flow || j < 0 || j >= state.flow.edges.length) { return; }
    state.flow.edges.splice(j, 1);
    state.selEdge = -1;
    markDirty();
    renderEdges();
    renderInspector();
    say("Edge deleted.");
  }

  // ------------------------------------------------------- connect mode

  function startConnect(fromId, branch) {
    var nd = nodeById(fromId);
    if (!nd || !state.flow) { return; }
    state.connect = { from: fromId, branch: branch || null };
    board.classList.add("connecting");
    blocksEl.querySelectorAll(".fb").forEach(function (b) {
      var id = b.getAttribute("data-id");
      b.classList.toggle("connect-src", id === fromId);
      b.classList.toggle("connect-target", id !== fromId);
    });
    var hint = "Connecting from " + titleOf(nd) +
      (branch ? " [" + branch + "]" : "") +
      " — choose a target block and press Enter, or Escape to cancel.";
    connectHint.hidden = false;
    connectHint.textContent = hint;
    say(hint);
  }

  function cancelConnect() {
    var from = state.connect ? state.connect.from : null;
    state.connect = null;
    board.classList.remove("connecting");
    connectHint.hidden = true;
    blocksEl.querySelectorAll(".fb").forEach(function (b) {
      b.classList.remove("connect-src", "connect-target");
    });
    var b = from ? blockEl(from) : null;
    if (b) { b.focus(); }
    say("Connect cancelled.");
  }

  function pickBranchWhileConnecting(i) {
    var c = state.connect;
    if (!c) { return; }
    var nd = nodeById(c.from);
    if (!nd || !nd.branches || i >= nd.branches.length) { return; }
    c.branch = nd.branches[i].label;
    var hint = "Connecting from " + titleOf(nd) + " [" + c.branch + "]" +
      " — choose a target block and press Enter, or Escape to cancel.";
    connectHint.textContent = hint;
    say("Branch " + c.branch + " picked.");
  }

  function completeConnect(toId) {
    var c = state.connect;
    if (!c || !state.flow) { return; }
    var from = nodeById(c.from), to = nodeById(toId);
    if (!from || !to) { cancelConnect(); return; }
    var dup = state.flow.edges.some(function (e) {
      return e.from === c.from && e.to === toId && (e.branch || "") === (c.branch || "");
    });
    if (dup) {
      say("Those blocks are already connected.");
      cancelConnect();
      return;
    }
    var e = { from: c.from, to: toId };
    // The branch label rides only on condition edges — the validator refuses
    // it on any other source (a loop's continue/stop is internal to its
    // compiled protocol, not a graph label).
    if (c.branch && from.type === "condition") { e.branch = c.branch; }
    state.flow.edges.push(e);
    cancelConnect();
    markDirty();
    renderEdges();
    say("Connected " + titleOf(from) + " → " + titleOf(to) +
      (e.branch ? " (" + e.branch + ")" : "") + ".");
  }

  // ------------------------------------------------------------ inspector

  function field(labelText, forId) {
    var f = el("div", "i-field");
    var l = el("label", "f-label", labelText);
    l.setAttribute("for", forId);
    f.appendChild(l);
    return f;
  }

  function renderInspector() {
    inspector.textContent = "";
    if (!state.flow) {
      inspector.appendChild(inspectorEmpty("Open a flow to inspect its blocks."));
      return;
    }
    if (state.selEdge >= 0 && state.selEdge < state.flow.edges.length) {
      renderEdgeInspector(state.flow.edges[state.selEdge]);
      return;
    }
    var nd = state.selected ? nodeById(state.selected) : null;
    if (!nd) {
      inspector.appendChild(inspectorEmpty(
        "Nothing selected. Click a block — or Tab to one and press Enter — to edit it here. " +
        "Drag blocks in from the palette, connect with C, save with Ctrl+S."));
      return;
    }

    var head = el("div", "i-head");
    var kind = el("span", "i-kind", nd.type);
    kind.setAttribute("data-kind", nd.type);
    head.appendChild(kind);
    head.appendChild(el("span", "i-title", titleOf(nd)));
    inspector.appendChild(head);

    // Title — every kind carries one.
    var tf = field("Title", "inspTitle");
    var title = el("input");
    title.type = "text";
    title.id = "inspTitle";
    title.value = nd.title || "";
    title.addEventListener("input", function () {
      nd.title = title.value;
      var b = blockEl(nd.id);
      if (b) {
        var t = b.querySelector(".fb-title");
        if (t) { t.textContent = titleOf(nd); }
        b.setAttribute("aria-label", ariaFor(nd));
      }
      markDirty();
    });
    tf.appendChild(title);
    inspector.appendChild(tf);

    if (nd.type === "step") {
      var bf = field("Body — what the step does", "inspBody");
      var body = el("textarea");
      body.id = "inspBody";
      body.rows = 4;
      body.value = nd.body || "";
      body.addEventListener("input", function () {
        nd.body = body.value;
        patchDetail(nd);
        markDirty();
      });
      bf.appendChild(body);
      inspector.appendChild(bf);
      inspector.appendChild(skillsField(nd));
    }

    if (nd.type === "condition") {
      var cf = field("Criteria — free text, judged each pass", "inspCriteria");
      var crit = el("textarea");
      crit.id = "inspCriteria";
      crit.rows = 4;
      crit.value = nd.criteria || "";
      crit.addEventListener("input", function () {
        nd.criteria = crit.value;
        patchDetail(nd);
        markDirty();
      });
      cf.appendChild(crit);
      inspector.appendChild(cf);
      inspector.appendChild(branchesField(nd));
      var vf = field("Verdict contract — one line per evaluation", "inspVerdict");
      var first = (nd.branches && nd.branches.length) ? nd.branches[0].label : "met";
      vf.appendChild(el("pre", "verdict", '{"verdict":"' + first + '","reason":"<one short sentence>"}'));
      vf.appendChild(el("p", "i-note",
        "Exactly one line per evaluation — machine-parseable, so the flow's next block is deterministic."));
      inspector.appendChild(vf);
    }

    if (nd.type === "loop") {
      var lb = field("Body — what each pass does", "inspLoopBody");
      var lbody = el("textarea");
      lbody.id = "inspLoopBody";
      lbody.rows = 3;
      lbody.value = nd.body || "";
      lbody.addEventListener("input", function () {
        nd.body = lbody.value;
        patchDetail(nd);
        markDirty();
      });
      lb.appendChild(lbody);
      inspector.appendChild(lb);

      var lf = field("Stop when — free text", "inspLoopStop");
      var lcrit = el("textarea");
      lcrit.id = "inspLoopStop";
      lcrit.rows = 2;
      lcrit.value = nd.criteria || "";
      lcrit.addEventListener("input", function () {
        nd.criteria = lcrit.value;
        patchDetail(nd);
        markDirty();
      });
      lf.appendChild(lcrit);
      inspector.appendChild(lf);

      var mf = field("Max iterations", "inspMaxIt");
      var maxIt = el("input");
      maxIt.type = "number";
      maxIt.id = "inspMaxIt";
      maxIt.min = "1";
      maxIt.value = nd.maxIterations || "";
      maxIt.addEventListener("input", function () {
        var v = parseInt(maxIt.value, 10);
        nd.maxIterations = isNaN(v) ? 0 : v;
        patchDetail(nd);
        markDirty();
      });
      mf.appendChild(maxIt);
      inspector.appendChild(mf);

      var lv = field("Verdict contract — one line per pass", "inspLoopVerdict");
      lv.appendChild(el("pre", "verdict", '{"verdict":"continue","reason":"<one short sentence>"}'));
      lv.appendChild(el("p", "i-note", ""));
      var noteEl = lv.lastChild;
      noteEl.appendChild(document.createTextNode("Branches: continue / stop. "));
      noteEl.appendChild(el("b", null, "The failure target is stop"));
      noteEl.appendChild(document.createTextNode(
        " — a confused judge can never spin the loop forever, and the cap ends it regardless."));
      inspector.appendChild(lv);
    }

    var actions = el("div", "i-actions");
    var dup = el("button", "ib-btn", "Duplicate");
    dup.type = "button";
    dup.addEventListener("click", function () { duplicateNode(nd.id); });
    var del = el("button", "ib-btn danger", "Delete");
    del.type = "button";
    del.addEventListener("click", function () { deleteNode(nd.id); });
    actions.appendChild(dup);
    actions.appendChild(del);
    inspector.appendChild(actions);
  }

  function inspectorEmpty(text) {
    var d = el("div", "inspector-empty", text);
    return d;
  }

  function renderEdgeInspector(e) {
    var from = nodeById(e.from), to = nodeById(e.to);
    var head = el("div", "i-head");
    head.appendChild(el("span", "i-kind", "edge"));
    head.appendChild(el("span", "i-title", titleOf(from) + " → " + titleOf(to)));
    inspector.appendChild(head);
    if (e.branch) {
      inspector.appendChild(el("p", "i-note", "Branch: " + e.branch));
    }
    inspector.appendChild(el("p", "i-note",
      "Delete removes this connection; the blocks themselves stay."));
    var actions = el("div", "i-actions");
    var del = el("button", "ib-btn danger", "Delete edge");
    del.type = "button";
    del.addEventListener("click", function () { deleteEdge(state.selEdge); });
    actions.appendChild(del);
    inspector.appendChild(actions);
  }

  function skillsField(nd) {
    var f = el("div", "i-field");
    var l = el("span", "f-label", "Skills — attached to the compiled workflow");
    f.appendChild(l);
    if (!state.skills.length) {
      f.appendChild(el("p", "i-note", "The catalog is empty — nothing to attach yet."));
      return f;
    }
    var box = el("div", "skills-box");
    state.skills.forEach(function (sk) {
      var row = el("label", "skill-row");
      var cb = el("input");
      cb.type = "checkbox";
      cb.checked = !!(nd.skills && nd.skills.indexOf(sk.name) >= 0);
      cb.addEventListener("change", function () {
        nd.skills = nd.skills || [];
        var i = nd.skills.indexOf(sk.name);
        if (cb.checked && i < 0) { nd.skills.push(sk.name); }
        if (!cb.checked && i >= 0) { nd.skills.splice(i, 1); }
        patchDetail(nd);
        markDirty();
      });
      row.appendChild(cb);
      row.appendChild(el("span", "sk-name", sk.name));
      if (sk.description) { row.appendChild(el("span", "sk-desc", sk.description)); }
      box.appendChild(row);
    });
    f.appendChild(box);
    return f;
  }

  function branchesField(nd) {
    var f = el("div", "i-field");
    var l = el("span", "f-label", "Branches — the first is the failure target");
    f.appendChild(l);
    (nd.branches || []).forEach(function (br, j) {
      var row = el("div", "brrow");
      var input = el("input");
      input.type = "text";
      input.value = br.label;
      input.id = "inspBranch" + j;
      input.setAttribute("aria-label", "Branch " + (j + 1) + " label");
      input.addEventListener("change", function () {
        var old = br.label;
        var next = input.value.trim();
        if (!next) { input.value = old; return; }
        br.label = next;
        // Edges carrying the old label follow the rename, so the graph
        // stays consistent with the validator's declared-labels rule.
        state.flow.edges.forEach(function (e) {
          if (e.from === nd.id && e.branch === old) { e.branch = next; }
        });
        renderBlocks();
        renderEdges();
        renderInspector();
        markDirty();
      });
      row.appendChild(input);
      if (j === 0) { row.appendChild(el("span", "fail", "failure target")); }
      row.appendChild(el("span", "arr", "→"));
      var tgt = el("span", "tgt", "—");
      var edge = state.flow.edges.filter(function (e) {
        return e.from === nd.id && (e.branch || "") === (br.label || "");
      })[0];
      if (edge) {
        var t = nodeById(edge.to);
        if (t) { tgt.textContent = titleOf(t); }
      }
      row.appendChild(tgt);
      f.appendChild(row);
    });
    f.appendChild(el("p", "i-note",
      "An unparseable or off-label verdict follows the first branch."));
    return f;
  }

  function patchDetail(nd) {
    var b = blockEl(nd.id);
    if (!b) { return; }
    var d = blockDetail(nd);
    var existing = b.querySelector(".fb-detail");
    if (d && !existing) {
      b.appendChild(el("span", "fb-detail", d));
    } else if (d) {
      existing.textContent = d;
    } else if (existing) {
      existing.remove();
    }
  }

  // ------------------------------------------------------------ pan & drop

  function wireBoard() {
    // Pan: drag the empty board (blocks and edges keep their own gestures).
    board.addEventListener("pointerdown", function (e) {
      if (e.target.closest(".fb") || e.target.closest(".handle")) { return; }
      if (e.target.classList && e.target.classList.contains("edge-hit")) { return; }
      if (e.button !== 0 && e.button !== 1) { return; }
      var sx = e.clientX, sy = e.clientY, sl = board.scrollLeft, st = board.scrollTop;
      var moved = false;
      board.setPointerCapture(e.pointerId);
      function move(ev) {
        if (Math.abs(ev.clientX - sx) + Math.abs(ev.clientY - sy) > 3) { moved = true; }
        board.scrollLeft = sl - (ev.clientX - sx);
        board.scrollTop = st - (ev.clientY - sy);
      }
      function up() {
        board.removeEventListener("pointermove", move);
        board.removeEventListener("pointerup", up);
        if (!moved) {
          // A click on empty canvas: cancel a connect, or clear selection.
          if (state.connect) { cancelConnect(); }
          else if (state.selected !== null || state.selEdge >= 0) { selectNode(null); }
        }
      }
      board.addEventListener("pointermove", move);
      board.addEventListener("pointerup", up);
    });

    // Zoom: ctrl/meta + wheel, and the control's buttons.
    board.addEventListener("wheel", function (e) {
      if (!e.ctrlKey && !e.metaKey) { return; }
      e.preventDefault();
      setZoom(state.zoom * (e.deltaY < 0 ? 1.1 : 1 / 1.1));
    }, { passive: false });
    $("zoomIn").addEventListener("click", function () { setZoom(state.zoom * 1.25); });
    $("zoomOut").addEventListener("click", function () { setZoom(state.zoom / 1.25); });

    // Drag-in from the palette.
    board.addEventListener("dragover", function (e) {
      e.preventDefault();
      e.dataTransfer.dropEffect = "copy";
    });
    board.addEventListener("drop", function (e) {
      e.preventDefault();
      var kind = e.dataTransfer.getData("text/plain");
      if (["start", "step", "condition", "loop", "end"].indexOf(kind) < 0) { return; }
      var r = board.getBoundingClientRect();
      var x = (e.clientX - r.left + board.scrollLeft) / state.zoom - BLOCK_W / 2;
      var y = (e.clientY - r.top + board.scrollTop) / state.zoom - FALLBACK_H / 2;
      addBlock(kind, x, y);
    });
  }

  function wirePalette() {
    document.querySelectorAll(".p-item").forEach(function (p) {
      var kind = p.getAttribute("data-kind");
      p.addEventListener("dragstart", function (e) {
        if (p.getAttribute("aria-disabled") === "true") { e.preventDefault(); return; }
        e.dataTransfer.setData("text/plain", kind);
        e.dataTransfer.effectAllowed = "copy";
      });
      p.addEventListener("keydown", function (e) {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          if (p.getAttribute("aria-disabled") === "true") {
            say("The flow already has a " + kind + " block — it is a singleton.");
            return;
          }
          var slot = state.flow ? freeSlot() : { x: 0, y: 0 };
          addBlock(kind, slot.x, slot.y);
        }
      });
      p.addEventListener("click", function () {
        if (p.getAttribute("aria-disabled") === "true") {
          say("The flow already has a " + kind + " block — it is a singleton.");
          return;
        }
        var slot = state.flow ? freeSlot() : { x: 0, y: 0 };
        addBlock(kind, slot.x, slot.y);
      });
    });
  }

  // ------------------------------------------------------------- keyboard

  function wireKeys() {
    document.addEventListener("keydown", function (e) {
      if ((e.ctrlKey || e.metaKey) && (e.key === "s" || e.key === "S")) {
        e.preventDefault();
        save();
        return;
      }
      if (e.key === "Escape") {
        if (popEl) { closePop(); return; }
        if (state.connect) { cancelConnect(); }
        return;
      }
      if (state.connect && /^[1-9]$/.test(e.key)) {
        pickBranchWhileConnecting(Number(e.key) - 1);
      }
      if ((e.key === "Delete" || e.key === "Backspace") && state.selEdge >= 0) {
        var tag = (e.target.tagName || "").toLowerCase();
        if (tag !== "input" && tag !== "textarea") {
          e.preventDefault();
          deleteEdge(state.selEdge);
        }
      }
    });
  }

  // ---------------------------------------------------------------- compile

  function compileShown(text, path) {
    // Light highlighting, DOM-built (no innerHTML): frontmatter delimiters
    // and markdown headings take the accent, the rest is muted mono.
    codeEl.textContent = "";
    text.split("\n").forEach(function (line, i) {
      if (i > 0) { codeEl.appendChild(document.createTextNode("\n")); }
      if (line === "---" || /^#{1,3} /.test(line)) {
        codeEl.appendChild(el("span", "h", line));
      } else {
        codeEl.appendChild(document.createTextNode(line));
      }
    });
    cNote.className = "c-note";
    cNote.textContent = "Compiled to " + path + " — a normal catalog workflow; compose and the watcher's spawn path consume it.";
  }

  function compileFailed(msg) {
    cNote.className = "c-note err";
    cNote.textContent = msg;
  }

  function doCompile() {
    if (!state.name) { return; }
    compileBtn.disabled = true;
    fetch("/api/flows/" + encodeURIComponent(state.name) + "/compile", {
      method: "POST",
      headers: { "Content-Type": "application/json" }
    })
      .then(function (res) {
        return res.json().then(function (body) { return { res: res, body: body }; });
      })
      .then(function (r) {
        compileBtn.disabled = false;
        if (!r.res.ok) {
          compileFailed(r.body.error || "compile failed");
          return;
        }
        compileShown(r.body.text, r.body.path);
      })
      .catch(function () {
        compileBtn.disabled = false;
        compileFailed("the server did not answer — is it still running?");
      });
  }

  // ------------------------------------------------------------------ open

  function renderAll() {
    renderBlocks();
    renderEdges();
    renderInspector();
    updateToolbar();
    updatePalette();
    applyZoom();
  }

  function openFlow(name, scope) {
    return fetch("/api/flows/" + encodeURIComponent(name) +
        (scope ? "?scope=" + encodeURIComponent(scope) : ""))
      .then(function (res) {
        return res.json().then(function (body) { return { res: res, body: body }; });
      })
      .then(function (r) {
        if (!r.res.ok) {
          note(r.body.error || ("flow '" + name + "' could not be loaded"), true);
          return;
        }
        state.flow = r.body.flow;
        state.name = r.body.name;
        state.scope = r.body.scope;
        state.dirty = false;
        state.selected = null;
        state.selEdge = -1;
        state.connect = null;
        normalizeFlow(state.flow);
        flowNameEl.textContent = r.body.name;
        flowScopeEl.hidden = false;
        flowScopeEl.textContent = r.body.scope;
        clearNote();
        renderAll();
        compileBtn.disabled = false;
        codeEl.textContent = "Press Compile to write and preview the compiled workflow.";
        cNote.className = "c-note";
        cNote.textContent = "Compile validates the graph, writes the workflow to ~/.config/agenty/workflows/ and shows it here; compose, attach/detach and the workflows screen keep working on it.";
        say("Opened " + r.body.name + " (" + r.body.scope + " scope).");
      })
      .catch(function () {
        note("the server did not answer — is it still running?", true);
      });
  }

  // ------------------------------------------------------------------- boot

  function boot() {
    fetch("/api/health")
      .then(function (res) { serverState(res.ok); })
      .catch(function () { serverState(false); });

    // The skills catalog for the step inspector's attachments.
    fetch("/api/skills")
      .then(function (res) { return res.json(); })
      .then(function (body) { state.skills = body.skills || []; })
      .catch(function () { state.skills = []; });

    compileBtn.addEventListener("click", doCompile);
    toolbar.new.addEventListener("click", function () { newPop(toolbar.new); });
    toolbar.open.addEventListener("click", function () { openPop(toolbar.open); });
    toolbar.validate.addEventListener("click", validate);
    toolbar.export.addEventListener("click", exportFlow);
    toolbar.save.addEventListener("click", save);
    toolbar.scopeProject.addEventListener("click", function () { setScope("project"); });
    toolbar.scopeGlobal.addEventListener("click", function () { setScope("global"); });

    wireBoard();
    wirePalette();
    wireKeys();

    var params = new URLSearchParams(window.location.search);
    var wantName = params.get("flow") || "";
    var wantScope = params.get("scope") || "";

    fetch("/api/flows")
      .then(function (res) { return res.json(); })
      .then(function (body) {
        state.flows = body.flows || [];
        if (!wantName && state.flows.length) {
          wantName = state.flows[0].name;
          wantScope = state.flows[0].scope;
        }
        if (!wantName) {
          note("No flows yet — create one with New, or open one with ?flow=<name>.");
          return null;
        }
        return openFlow(wantName, wantScope);
      })
      .catch(function () {
        serverState(false);
        note("the server did not answer — is it still running?", true);
      });
  }

  boot();
})();