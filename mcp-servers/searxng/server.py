#!/usr/bin/env python3
"""Minimal MCP server (stdio) exposing the host's SearXNG instance as tools.

Shipped with the agenty framework (LOCA-256): install.sh seeds this into the
deployed share tree (~/.local/share/agenty/mcp/searxng/server.py) and the
wrapper's mandatory MCP core set injects it into every agenty-managed session
as the `websearch` server (tools websearch + fetch_url). It wraps the same
SearXNG backend that OpenWebUI's web search uses (docker-compose service
`searxng`), so sessions get the same custom websearch — including
Bulgarian-language coverage — without the public search engines blocking it.

Tools:
  websearch  — query SearXNG (?format=json), return ranked title/url/snippet results
  fetch_url  — fetch a page and return readable text (HTML stripped)

Stdlib only, no dependencies. Configure the backend via env SEARXNG_URL
(default http://127.0.0.1:8081). When the backend is unreachable the tools
return a readable error naming it — the session continues, never a spawn
failure (LOCA-256: honest degradation).
"""

import gzip
import html
import json
import os
import re
import sys
import urllib.parse
import urllib.request

SEARXNG_URL = os.environ.get("SEARXNG_URL", "http://127.0.0.1:8081").rstrip("/")
UA = ("Mozilla/5.0 (X11; Linux aarch64) AppleWebKit/537.36 "
      "(KHTML, like Gecko) Chrome/126.0 Safari/537.36")

SERVER_INFO = {"name": "websearch", "version": "1.0.0"}

TOOLS = [
    {
        "name": "websearch",
        "description": ("Search the web via the local SearXNG instance (the same engine "
                        "OpenWebUI's web search uses). Returns ranked results with title, "
                        "URL and snippet. Good for finding products, shops, prices, docs."),
        "inputSchema": {
            "type": "object",
            "properties": {
                "query": {"type": "string", "description": "The search query."},
                "categories": {"type": "string", "description": ("Optional: general, images, news, "
                        "videos, science, it, shopping, ... (comma-separated).")},
                "language": {"type": "string", "description": ("Optional language code, e.g. 'bg' "
                        "for Bulgarian, 'en', or 'all' (default).")},
                "max_results": {"type": "integer", "description": "Optional, default 12."},
            },
            "required": ["query"],
        },
    },
    {
        "name": "fetch_url",
        "description": ("Fetch a web page and return its readable text content (scripts/styles/"
                        "tags stripped). Use after websearch to read a product page or shop details."),
        "inputSchema": {
            "type": "object",
            "properties": {
                "url": {"type": "string", "description": "The page URL to fetch."},
                "max_chars": {"type": "integer", "description": "Optional cap on returned text, default 20000."},
            },
            "required": ["url"],
        },
    },
]


def http_get(url: str, timeout: int = 25):
    req = urllib.request.Request(url, headers={
        "User-Agent": UA,
        "Accept": "text/html,application/json;q=0.9,*/*;q=0.8",
        "Accept-Encoding": "gzip",
        "Accept-Language": "en,bg;q=0.8",
    })
    with urllib.request.urlopen(req, timeout=timeout) as r:
        data = r.read()
        if r.headers.get("Content-Encoding") == "gzip":
            data = gzip.decompress(data)
        return data, r.headers.get("Content-Type", "")


def _as_text(v):
    # SearXNG engines metadata can be a string or a dict depending on version.
    if isinstance(v, dict):
        return v.get("name") or v.get("engine") or ""
    return str(v or "")


def tool_websearch(args: dict) -> str:
    q = (args.get("query") or "").strip()
    if not q:
        raise ValueError("query is required")
    params = {
        "q": q,
        "format": "json",
        "language": str(args.get("language") or "all"),
        "pageno": int(args.get("page") or 1),
    }
    if args.get("categories"):
        params["categories"] = str(args["categories"])
    url = SEARXNG_URL + "/search?" + urllib.parse.urlencode(params)
    try:
        data, _ = http_get(url)
    except Exception as e:  # noqa: BLE001 — LOCA-256: name the backend, never a bare urlopen error
        raise RuntimeError(
            f"SearXNG backend unreachable at {SEARXNG_URL} ({e}) — web search is unavailable on this host"
        ) from e
    j = json.loads(data.decode("utf-8", "replace"))

    lines = []
    for a in (j.get("answers") or []):
        ans = (a.get("answer") or "").strip()
        if ans:
            lines.append("ANSWER: " + ans[:300])
    results = (j.get("results") or [])[: int(args.get("max_results") or 12)]
    if not results and not lines:
        return "No results."
    for i, r in enumerate(results, 1):
        lines.append(f"{i}. {r.get('title', '')}".rstrip())
        lines.append(f"   {r.get('url', '')}")
        snippet = (r.get("content") or "").strip()
        if snippet:
            lines.append(f"   {snippet[:400]}")
        eng = _as_text(r.get("engine"))
        if eng:
            lines.append(f"   [engine: {eng}]")
    return "\n".join(lines)


_BLOCK_RE = re.compile(r"<(script|style|noscript|head)[^>]*>.*?</\1>", re.S | re.I)
_TAG_RE = re.compile(r"<[^>]+>")


def _strip_html(t: str) -> str:
    t = _BLOCK_RE.sub(" ", t)
    t = _TAG_RE.sub(" ", t)
    t = html.unescape(t)
    t = re.sub(r"[ \t\r\f\v]+", " ", t)
    t = re.sub(r" ?\n ?", "\n", t)
    t = re.sub(r"\n\s*\n+", "\n\n", t)
    return t.strip()


def tool_fetch_url(args: dict) -> str:
    url = (args.get("url") or "").strip()
    if not url:
        raise ValueError("url is required")
    if not re.match(r"^https?://", url):
        raise ValueError("url must start with http:// or https://")
    try:
        data, ctype = http_get(url)
    except Exception as e:  # noqa: BLE001 — LOCA-256: name the target, never a bare urlopen error
        raise RuntimeError(f"cannot fetch {url} ({e})") from e
    text = data.decode("utf-8", "replace")
    if "html" in ctype or "<html" in text[:2000].lower():
        text = _strip_html(text)
    maxc = int(args.get("max_chars") or 20000)
    if len(text) > maxc:
        text = text[:maxc] + "\n...[truncated]"
    return text or "(empty page)"


def handle(msg: dict):
    method = msg.get("method")
    params = msg.get("params") or {}
    if method == "initialize":
        return {
            "protocolVersion": params.get("protocolVersion") or "2024-11-05",
            "capabilities": {"tools": {}},
            "serverInfo": SERVER_INFO,
        }
    if method == "tools/list":
        return {"tools": TOOLS}
    if method == "tools/call":
        name = params.get("name")
        args = params.get("arguments") or {}
        try:
            if name == "websearch":
                text = tool_websearch(args)
            elif name == "fetch_url":
                text = tool_fetch_url(args)
            else:
                return {"content": [{"type": "text", "text": f"Unknown tool: {name}"}], "isError": True}
            return {"content": [{"type": "text", "text": text}]}
        except Exception as e:  # noqa: BLE001 — surface any failure to the client
            return {"content": [{"type": "text", "text": f"Error: {e}"}], "isError": True}
    if method == "ping":
        return {}
    if msg.get("id") is not None:
        return {"error": {"code": -32601, "message": f"Method not found: {method}"}}
    return None  # notification, no response


def main():
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except json.JSONDecodeError:
            continue
        if not isinstance(msg, dict):
            continue
        try:
            resp = handle(msg)
        except Exception as e:  # noqa: BLE001
            resp = {"error": {"code": -32603, "message": str(e)}}
        if resp is not None:
            sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": msg.get("id"), "result": resp}) + "\n")
            sys.stdout.flush()


if __name__ == "__main__":
    main()