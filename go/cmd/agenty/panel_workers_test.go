package main

// LOCA-217 (O4 of story LOCA-208, docs/PLAN-worker-workflow-relation.md) —
// unit tests for the worker-type face of the settings panel:
// GET /api/workers, the registry's JSON document behind the Workflows
// screen's Worker types card (doop canvas MgQy45lKWS, frame 56). The pins
// are the task's acceptance criterion "the panel API + UI are covered by a
// test (a worker type or broken link is reflected)":
//
//  1. a shipped worker type answers with its display name, source and its
//     mode→workflow links, none of them missing;
//  2. a user entry whose resume link names a workflow that is not in the
//     catalog is reflected BOTH as a per-link missing mark AND as a problem
//     line naming the offending file — the CLI's honesty rule, on this face
//     too;
//  3. a catalog built without worker dirs (the pre-214 shape) answers with
//     an empty list and a problem line — never a panic, never a fake
//     catalog.
//
// Hermetic: throwaway catalog dirs in t.TempDir(), the catalog seam swapped
// for the fixture (withSkillsCatalog), no daemon, no live config, no
// network.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// workersWebFixture builds a throwaway catalog WITH the worker-type registry
// (LOCA-214): the shipped seed is the real task-rotation shape (pull →
// worker, resume → worker-resume), and the user dir carries one entry whose
// resume link names a workflow the catalog does not have — the broken-link
// case the card must mark, never paper over.
func workersWebFixture(t *testing.T) *skillCatalog {
	t.Helper()
	root := t.TempDir()
	userW := filepath.Join(root, "user", "workflows")
	userS := filepath.Join(root, "user", "skills")
	seedW := filepath.Join(root, "seed", "workflows")
	seedS := filepath.Join(root, "seed", "skills")
	userWorkers := filepath.Join(root, "user", "workers")
	seedWorkers := filepath.Join(root, "seed", "workers")
	for _, d := range []string{userW, userS, seedW, seedS, userWorkers, seedWorkers} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(dir, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(seedW, "worker", "---\nname: worker\ndescription: general worker\n---\n\nBase body of the worker workflow.\n")
	write(seedW, "worker-resume", "---\nname: worker-resume\ndescription: resume worker\n---\n\nResume body of the worker workflow.\n")
	// Worker entries carry no body — the frontmatter fully defines the
	// type (workerParseDoc refuses one), so the files end at the closing
	// delimiter.
	write(seedWorkers, "task-rotation", "---\ndisplay-name: Task-rotation worker\nworkflows:\n  - pull: worker\n  - resume: worker-resume\n---\n")
	write(userWorkers, "night-review", "---\ndisplay-name: Night review\nworkflows:\n  - pull: worker\n  - resume: review-night\n---\n")
	return newSkillCatalogWithWorkers(userW, userS, seedW, seedS, userWorkers, seedWorkers)
}

type workersDocShape struct {
	Ok      bool `json:"ok"`
	Workers []struct {
		Name        string `json:"name"`
		DisplayName string `json:"display_name"`
		Source      string `json:"source"`
		Path        string `json:"path"`
		Links       []struct {
			Mode     string `json:"mode"`
			Workflow string `json:"workflow"`
			Missing  bool   `json:"missing"`
		} `json:"links"`
	} `json:"workers"`
	Problems []string `json:"problems"`
}

func getWorkersDoc(t *testing.T, p *panel) workersDocShape {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/workers", nil)
	rec := httptest.NewRecorder()
	p.handleWorkersGet(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/workers must answer 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var doc workersDocShape
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("GET /api/workers body is not JSON: %v", err)
	}
	return doc
}

func TestPanelWorkersList(t *testing.T) {
	cat := workersWebFixture(t)
	withSkillsCatalog(t, cat)
	p := &panel{confDir: t.TempDir(), store: newSessionStore()}
	doc := getWorkersDoc(t, p)
	if !doc.Ok {
		t.Fatal("GET /api/workers must carry ok:true")
	}
	// sorted by id — deterministic, never map-iteration order.
	if len(doc.Workers) != 2 {
		t.Fatalf("want 2 worker types, got %d", len(doc.Workers))
	}
	if doc.Workers[0].Name != "night-review" || doc.Workers[1].Name != "task-rotation" {
		t.Fatalf("want the list sorted by id (night-review, task-rotation), got %s, %s",
			doc.Workers[0].Name, doc.Workers[1].Name)
	}

	tr := doc.Workers[1]
	if tr.Source != skillSourceShipped {
		t.Errorf("task-rotation source = %q, want %q", tr.Source, skillSourceShipped)
	}
	if tr.DisplayName != "Task-rotation worker" {
		t.Errorf("task-rotation display_name = %q", tr.DisplayName)
	}
	if len(tr.Links) != 2 {
		t.Fatalf("task-rotation wants 2 links, got %d", len(tr.Links))
	}
	if tr.Links[0].Mode != "pull" || tr.Links[0].Workflow != "worker" || tr.Links[0].Missing {
		t.Errorf("task-rotation pull link = %+v, want pull→worker resolved", tr.Links[0])
	}
	if tr.Links[1].Mode != "resume" || tr.Links[1].Workflow != "worker-resume" || tr.Links[1].Missing {
		t.Errorf("task-rotation resume link = %+v, want resume→worker-resume resolved", tr.Links[1])
	}

	nr := doc.Workers[0]
	if nr.Source != skillSourceUser {
		t.Errorf("night-review source = %q, want %q", nr.Source, skillSourceUser)
	}
	if len(nr.Links) != 2 {
		t.Fatalf("night-review wants 2 links, got %d", len(nr.Links))
	}
	if !nr.Links[1].Missing || nr.Links[1].Workflow != "review-night" {
		t.Errorf("night-review resume link = %+v, want resume→review-night marked missing", nr.Links[1])
	}
	// The honesty rule, per binding AND per file: the problem line names the
	// offending file and the workflow that is not in the catalog.
	if len(doc.Problems) != 1 {
		t.Fatalf("want exactly 1 problem line, got %d: %v", len(doc.Problems), doc.Problems)
	}
	if !strings.Contains(doc.Problems[0], "night-review.md") || !strings.Contains(doc.Problems[0], "review-night") {
		t.Errorf("problem line must name the file and the workflow: %q", doc.Problems[0])
	}
}

// TestPanelWorkersNoRegistry pins the pre-214 catalog shape (workers nil):
// the endpoint answers with an empty list and a problem line naming the
// absent registry — the registry's own rule, "an error, never a silent
// default", on this face.
func TestPanelWorkersNoRegistry(t *testing.T) {
	cat := newSkillCatalog("", "", "", "")
	withSkillsCatalog(t, cat)
	p := &panel{confDir: t.TempDir(), store: newSessionStore()}
	doc := getWorkersDoc(t, p)
	if len(doc.Workers) != 0 {
		t.Fatalf("a registry-less catalog must list no worker types, got %d", len(doc.Workers))
	}
	if len(doc.Problems) == 0 || !strings.Contains(strings.Join(doc.Problems, " "), "registry") {
		t.Errorf("a registry-less catalog must report the absent registry, got %v", doc.Problems)
	}
}
