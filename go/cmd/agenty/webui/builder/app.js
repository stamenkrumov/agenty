// agenty builder — the standalone builder face's logic (Doop canvas
// ZAHruZdqj0, frame McdMbtEv49). Vanilla JS, no external dependencies — the
// same constraint the panel's three-asset UI keeps: the builder renders on
// a machine that may have no internet at all.
//
// This face serves the screen's shell: the command bar with the server
// state, the palette, the canvas (a read-only render of the open flow —
// blocks, labelled directed edges) and the compile preview. The interactive
// editor (drag, inspector, toolbar) lands with LOCA-181 on these same
// assets, so the web UI's Builder section renders identically.

(function () {
  "use strict";

  var $ = function (id) { return document.getElementById(id); };
  var led = $("led"), serving = $("serving");
  var flowNameEl = $("flowName"), flowScopeEl = $("flowScope");
  var board = $("board"), edgesSvg = $("edges"), blocksEl = $("blocks"), canvasNote = $("canvasNote");
  var codeEl = $("code"), compileBtn = $("compileBtn"), cNote = $("cNote");

  // Block geometry: the edge anchor sits this far below the block's top
  // (the FlowBlock component's size lives in the CSS).
  var ANCHOR_H = 40;

  var state = { flow: null, name: "", scope: "" };

  // ---------------------------------------------------------------- helpers

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) { n.className = cls; }
    if (text !== undefined && text !== null) { n.textContent = String(text); }
    return n;
  }

  function note(text, isErr) {
    canvasNote.hidden = false;
    canvasNote.className = "canvas-note" + (isErr ? " err" : "");
    canvasNote.textContent = "";
    if (isErr) {
      var t = el("span", "t", "The flow does not load. ");
      canvasNote.appendChild(t);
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

  // ------------------------------------------------------------- server state

  function serverState(ok) {
    led.className = "led" + (ok ? " ok" : " bad");
    led.title = ok ? "server ok" : "server unreachable";
    serving.textContent = ok
      ? "serving on " + window.location.origin
      : "server unreachable";
  }

  // ------------------------------------------------------------------ canvas

  function renderFlow(flow) {
    blocksEl.textContent = "";
    edgesSvg.textContent = "";
    board.querySelectorAll(".elabel").forEach(function (n) { n.remove(); });

    // Blocks at their layout coordinates.
    var rects = {};
    flow.nodes.forEach(function (nd) {
      var b = el("div", "fb");
      b.setAttribute("data-kind", nd.type);
      b.style.left = (nd.x || 0) + "px";
      b.style.top = (nd.y || 0) + "px";
      b.appendChild(el("span", "fb-kind", nd.type));
      b.appendChild(el("span", "fb-title", nd.title || nd.id));
      var d = blockDetail(nd);
      if (d) { b.appendChild(el("span", "fb-detail", d)); }
      blocksEl.appendChild(b);
      rects[nd.id] = b;
    });

    // Edges: directed lines between the block anchors, arrowheads in one
    // marker, branch labels as pills on the labelled edges (the design's
    // .elabel). Anchors are measured from the laid-out blocks so the render
    // survives any detail-line height.
    var ns = "http://www.w3.org/2000/svg";
    var defs = document.createElementNS(ns, "defs");
    var marker = document.createElementNS(ns, "marker");
    marker.setAttribute("id", "b-ink");
    marker.setAttribute("viewBox", "0 0 8 8");
    marker.setAttribute("refX", "7");
    marker.setAttribute("refY", "4");
    marker.setAttribute("markerWidth", "7");
    marker.setAttribute("markerHeight", "7");
    marker.setAttribute("orient", "auto");
    var mp = document.createElementNS(ns, "path");
    mp.setAttribute("d", "M0 0 L8 4 L0 8 Z");
    mp.setAttribute("fill", "#6f6a5e");
    marker.appendChild(mp);
    defs.appendChild(marker);
    edgesSvg.appendChild(defs);

    var boardRect = board.getBoundingClientRect();
    var maxX = 0, maxY = 0;
    (flow.edges || []).forEach(function (e) {
      var from = rects[e.from], to = rects[e.to];
      if (!from || !to) { return; }
      var fr = from.getBoundingClientRect(), tr = to.getBoundingClientRect();
      var x1 = fr.right - boardRect.left + board.scrollLeft;
      var y1 = fr.top - boardRect.top + board.scrollTop + ANCHOR_H;
      var x2 = tr.left - boardRect.left + board.scrollLeft;
      var y2 = tr.top - boardRect.top + board.scrollTop + ANCHOR_H;
      var line = document.createElementNS(ns, "path");
      line.setAttribute("d", "M" + x1 + " " + y1 + " L" + x2 + " " + y2);
      line.setAttribute("stroke", "#6f6a5e");
      line.setAttribute("stroke-width", "1.5");
      line.setAttribute("marker-end", "url(#b-ink)");
      edgesSvg.appendChild(line);
      if (e.branch) {
        var pill = el("span", "elabel", e.branch);
        pill.style.left = ((x1 + x2) / 2 - 20) + "px";
        pill.style.top = ((y1 + y2) / 2 - 22) + "px";
        board.appendChild(pill);
      }
      maxX = Math.max(maxX, x1, x2);
      maxY = Math.max(maxY, y1, y2);
    });

    // The SVG covers the content extent so every edge lands in place.
    blocksEl.querySelectorAll(".fb").forEach(function (b) {
      var r = b.getBoundingClientRect();
      maxX = Math.max(maxX, r.right - boardRect.left + board.scrollLeft);
      maxY = Math.max(maxY, r.bottom - boardRect.top + board.scrollTop);
    });
    edgesSvg.setAttribute("width", String(maxX + 60));
    edgesSvg.setAttribute("height", String(maxY + 60));
    edgesSvg.setAttribute("viewBox", "0 0 " + (maxX + 60) + " " + (maxY + 60));
  }

  // ------------------------------------------------------------------ compile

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
    // The mutation discipline: every mutating route requires the JSON content
    // type (a cross-site form post cannot set it), the compile route included
    // even though it carries no body — the header is what says "this page
    // sent it", not a form on someone else's page.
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

  // -------------------------------------------------------------------- boot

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
        flowNameEl.textContent = r.body.name;
        flowScopeEl.hidden = false;
        flowScopeEl.textContent = r.body.scope;
        clearNote();
        renderFlow(r.body.flow);
        compileBtn.disabled = false;
        codeEl.textContent = "Press Compile to write and preview the compiled workflow.";
        cNote.className = "c-note";
        cNote.textContent = "Compile validates the graph, writes the workflow to ~/.config/agenty/workflows/ and shows it here; compose, attach/detach and the workflows screen keep working on it.";
      })
      .catch(function () {
        note("the server did not answer — is it still running?", true);
      });
  }

  function boot() {
    fetch("/api/health")
      .then(function (res) { serverState(res.ok); })
      .catch(function () { serverState(false); });

    compileBtn.addEventListener("click", doCompile);

    var params = new URLSearchParams(window.location.search);
    var wantName = params.get("flow") || "";
    var wantScope = params.get("scope") || "";

    fetch("/api/flows")
      .then(function (res) { return res.json(); })
      .then(function (body) {
        var flows = body.flows || [];
        if (!wantName && flows.length) {
          wantName = flows[0].name;
          wantScope = flows[0].scope;
        }
        if (!wantName) {
          note("No flows yet — create one with 'agenty flows new <name>' (project scope), or open one with ?flow=<name>.");
          compileBtn.disabled = true;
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