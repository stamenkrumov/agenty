package main

// LOCA-179 — the flows face of the workflow builder (docs/PLAN-workflow-builder.md
// §3.4, story LOCA-177). `agenty flows` is the terminal face of the builder
// core (builder_core.go): list / show / new / delete over the two scopes, and
// compile — validate the graph, write the compiled workflow to the USER
// workflows catalog and print it. The compiled file is a normal catalog
// workflow, so `agenty workflows compose` and the watcher's spawn path consume
// it unchanged.
//
// Go-only subcommand — the same precedent and the same dispatch rules as
// workflows_cli.go (the file header there carries the full note); the usage
// text above stays oracle-verbatim and flows carries its own help.

import (
	"fmt"
	"os"
	"strings"
)

func flowsUsageText() string {
	return `usage: agenty flows <list|show|new|delete|compile|export|import>

  list                both scopes: name, origin (project|global), block count,
                      description — or the parse error
  show <name>         the graph summary: scope, path, blocks, validation
  new <name>           a valid starter flow (start → end); --scope
                      project|global (default project)
  delete <name>        removes a user flow; --scope project|global (default:
                      the project scope first, like show)
  compile <name>       validate, then write the compiled workflow to the user
                      catalog (~/.config/agenty/workflows/) and print it —
                      shipped seeds are never touched
  export <name>        the flow as a portable bundle (agenty.export/v1, the
                      graph inline); --out FILE writes it, stdout by default
  import FILE          validates a bundle and copy-writes it into a scope —
                      --scope project|global (default global); an existing
                      name imports as "<name> (imported)", never overwriting

Flows live under the config dir: ~/.config/agenty/projects/<key>/flows/
(project scope — <key> identifies the project's directory, its basename plus
a path hash) and ~/.config/agenty/flows/ (global scope); AGENTY_FLOWS_DIR /
AGENTY_FLOWS_GLOBAL_DIR override the dirs.
See also: agenty workflows <list|show|compose|new|delete|attach|detach>`
}

func flowsUsage() {
	fmt.Fprintln(os.Stderr, flowsUsageText())
	os.Exit(1)
}

// flowsMain dispatches `agenty flows`. Every verb's arg count is checked
// against the usage line; --scope is the only flag (new/delete).
func flowsMain(args []string) {
	// LOCA-114: the mark leads this surface's output — once per run on a
	// terminal, never in a pipe (the gate lives in cliui.go).
	printBannerOnce()
	if len(args) == 0 {
		flowsUsage()
	}
	scope, rest := flowsSplitScope(args[1:])
	switch args[0] {
	case "list":
		if len(rest) != 0 {
			flowsUsage()
		}
		fmt.Println(flowsListText())
	case "show":
		if len(rest) != 1 {
			flowsUsage()
		}
		out, err := flowsShowText(rest[0])
		if err != nil {
			flowsCliDie(err)
		}
		fmt.Println(out)
	case "new":
		if len(rest) != 1 {
			flowsUsage()
		}
		path, err := flowsNew(rest[0], scope)
		if err != nil {
			flowsCliDie(err)
		}
		fmt.Printf("saved to %s — edit it in agenty builder\n", path)
	case "delete":
		if len(rest) != 1 {
			flowsUsage()
		}
		out, err := flowsDelete(rest[0], scope)
		if err != nil {
			flowsCliDie(err)
		}
		fmt.Println(out)
	case "compile":
		if len(rest) != 1 {
			flowsUsage()
		}
		text, path, err := flowsCompileNamed(rest[0])
		if err != nil {
			flowsCliDie(err)
		}
		fmt.Print(text)
		fmt.Fprintf(os.Stderr, "compiled to %s\n", path)
	case "export":
		// LOCA-183: the bundle face — stdout by default (pipeable), --out
		// writes the file and reports where it landed.
		name, out, ok := exportSplitOut(args[1:])
		if !ok {
			flowsUsage()
		}
		bundle, err := flowsExportBundle(name)
		if err != nil {
			flowsCliDie(err)
		}
		if out == "" {
			fmt.Println(string(bundle))
			return
		}
		if err := os.WriteFile(out, append(bundle, '\n'), 0o644); err != nil {
			flowsCliDie(err)
		}
		fmt.Printf("exported flow %q → %s\n", name, out)
	case "import":
		// The outer --scope split already holds the scope and the file.
		if len(rest) != 1 {
			flowsUsage()
		}
		raw, err := os.ReadFile(rest[0])
		if err != nil {
			flowsCliDie(err)
		}
		msg, err := flowsImportCore(raw, scope)
		if err != nil {
			flowsCliDie(err)
		}
		fmt.Println(msg)
	default:
		flowsUsage()
	}
}

// flowsSplitScope pulls an optional --scope project|global out of args and
// returns the scope ("" = the verb's default) with the remaining args.
func flowsSplitScope(args []string) (string, []string) {
	scope := ""
	var rest []string
	skip := false
	for i, a := range args {
		if skip {
			skip = false
			continue
		}
		switch {
		case a == "--scope":
			if i+1 >= len(args) {
				flowsUsage()
			}
			scope = args[i+1]
			skip = true
		case strings.HasPrefix(a, "--scope="):
			scope = strings.TrimPrefix(a, "--scope=")
		default:
			rest = append(rest, a)
		}
	}
	if scope != "" && scope != FlowScopeProject && scope != FlowScopeGlobal {
		flowsUsage()
	}
	return scope, rest
}

func flowsCliDie(err error) {
	fmt.Fprintf(os.Stderr, "agenty flows: error: %v\n", err)
	os.Exit(1)
}

// flowsListText renders both scopes: one line per flow — name, origin
// marker, block count and description (or the parse error).
func flowsListText() string {
	entries := flowsList()
	if len(entries) == 0 {
		return "no flows yet — agenty flows new <name> (project scope) or agenty builder"
	}
	var b strings.Builder
	for _, e := range entries {
		if e.Err != "" {
			fmt.Fprintf(&b, "%s\t%s\tERROR: %s\n", e.Name, e.Scope, e.Err)
			continue
		}
		counts := map[string]int{}
		for _, nd := range e.Flow.Nodes {
			counts[nd.Type]++
		}
		desc := e.Flow.Description
		if len(desc) > 60 {
			desc = desc[:57] + "..."
		}
		fmt.Fprintf(&b, "%s\t%s\t%d blocks (%d start, %d step, %d condition, %d loop, %d end)\t%s\n",
			e.Name, e.Scope, len(e.Flow.Nodes),
			counts[FlowNodeStart], counts[FlowNodeStep], counts[FlowNodeCondition], counts[FlowNodeLoop], counts[FlowNodeEnd],
			desc)
	}
	return strings.TrimRight(b.String(), "\n")
}

// flowsShowText renders one flow's graph summary.
func flowsShowText(name string) (string, error) {
	e, err := flowsResolve(name)
	if err != nil {
		return "", err
	}
	if e.Err != "" {
		return "", fmt.Errorf("%s does not parse: %s", e.Path, e.Err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "name:        %s\n", e.Name)
	fmt.Fprintf(&b, "scope:       %s\n", e.Scope)
	fmt.Fprintf(&b, "path:        %s\n", e.Path)
	if e.Flow.Description != "" {
		fmt.Fprintf(&b, "description: %s\n", e.Flow.Description)
	}
	counts := map[string]int{}
	for _, nd := range e.Flow.Nodes {
		counts[nd.Type]++
	}
	fmt.Fprintf(&b, "blocks:      %d start, %d step, %d condition, %d loop, %d end\n",
		counts[FlowNodeStart], counts[FlowNodeStep], counts[FlowNodeCondition], counts[FlowNodeLoop], counts[FlowNodeEnd])
	fmt.Fprintf(&b, "edges:       %d\n", len(e.Flow.Edges))
	if findings := e.Flow.Validate(); len(findings) == 0 {
		b.WriteString("validation:  clean\n")
	} else {
		fmt.Fprintf(&b, "validation:  %d problem(s)\n", len(findings))
		for _, fs := range findings {
			fmt.Fprintf(&b, "  [%s] %s: %s\n", fs.Code, fs.Path, fs.Reason)
		}
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// flowsCompileNamed resolves a flow by name, compiles it and writes the
// compiled workflow to the user workflows catalog.
func flowsCompileNamed(name string) (string, string, error) {
	e, err := flowsResolve(name)
	if err != nil {
		return "", "", err
	}
	if e.Err != "" {
		return "", "", fmt.Errorf("%s does not parse: %s", e.Path, e.Err)
	}
	return flowsCompileTo(e.Flow, e.Name)
}
