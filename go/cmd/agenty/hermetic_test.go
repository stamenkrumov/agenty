package main

// LOCA-226 — the test binary never inherits a git redirection.
//
// Under the pre-commit hook (a worktree checkout) git exports GIT_DIR
// pointing at the worktree's gitdir INSIDE the host repo (plus GIT_INDEX_FILE,
// GIT_PREFIX and the committer's identity). The production git reads go
// through `git -C <proj>` — with GIT_DIR inherited, every such read resolves
// against the HOST repo instead of the test fixture: the digest tests then
// fail against the wrong repository. Read-only, but confusing, and it breaks
// the suite's hermeticity claim. Strip the redirection variables once, for
// the whole package, before any test runs. Identity variables are left
// alone — the fixtures set their own explicitly (ctxGitRepo).

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	for _, v := range []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE",
		"GIT_PREFIX", "GIT_CONFIG_PARAMETERS",
	} {
		os.Unsetenv(v)
	}
	os.Exit(m.Run())
}
