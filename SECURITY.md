# Security policy

## Reporting a vulnerability

**Please do not report security vulnerabilities through public GitHub
issues.**

Report them privately instead, through GitHub's private vulnerability
reporting for this repository:
<https://github.com/stamenkrumov/agenty/security/advisories/new>

If that channel is unavailable, contact the project maintainer directly on
GitHub ([@stamenkrumov](https://github.com/stamenkrumov)) and agree a private
channel before sharing details.

Please include:

- a description of the vulnerability and its impact,
- steps to reproduce (a proof of concept is welcome),
- the version or commit affected (the `VERSION` file / `git log`).

You should receive an acknowledgment as soon as possible. We will work with
you on a fix and credit you in the release notes unless you prefer otherwise.

## Supported versions

The latest release on `main` is the supported line — fixes land on `main`
first and are tagged. Pre-release commits are not supported.

## Secrets in this project

agenty handles MCP allowlists that carry API keys
(`config/mcp-keep*.json`), so the repo treats secrets as a first-class
concern:

- **Credentials never go into git.** The tracked template
  (`config/mcp-keep.template.json`) carries `<REPLACE_ME>` placeholders only;
  the real allowlist lives in `~/.config/agenty/` and is git-ignored there —
  `install.sh` never seeds it from the repo.
- **The smoke suite scans every commit.** `tests/smoke.sh` asserts that no
  credential-shaped strings (API keys, private keys) appear in tracked files,
  and that the real MCP allowlists are never tracked. A leak fails the gate on
  every commit, not just at release time.
- **The history was audited too.** The open-source audit of 2026-12-21
  (`docs/PLAN-open-source-release.md`) content-scanned every commit and found
  no secret in the history.

If you find a credential that reached a tracked file or the history, report
it through the private channel above and **rotate it** — treat any exposed
credential as compromised, even if it has been removed again.