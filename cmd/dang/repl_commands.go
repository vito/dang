package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/tuist"
)

// ── command definitions ─────────────────────────────────────────────────────

// replCommandDef defines a REPL command with its name, description, optional
// aliases, and handler. The handler receives the replComponent, event context,
// entry, and any arguments after the command name.
type replCommandDef struct {
	name    string
	aliases []string
	desc    string
	handler func(ctx tuist.Context, r *replComponent, e *replEntry, args []string)
}

// buildCommandDefs returns the command definitions for the REPL. This is a
// method so that handlers can reference the REPL's own command list without
// creating a package-level initialization cycle.
func (r *replComponent) buildCommandDefs() []replCommandDef {
	return []replCommandDef{
		{
			name: "help",
			desc: "Show available commands",
			handler: func(ctx tuist.Context, r *replComponent, e *replEntry, _ []string) {
				e.writeLogLine("Available commands:")
				maxName := 0
				for _, cmd := range r.commands {
					if len(cmd.name) > maxName {
						maxName = len(cmd.name)
					}
				}
				for _, cmd := range r.commands {
					e.writeLogLine(dimStyle.Render(fmt.Sprintf("  :%-*s - %s", maxName, cmd.name, cmd.desc)))
				}
				e.writeLogLine("")
				e.writeLogLine(dimStyle.Render("Type Dang expressions to evaluate them."))
				multilineHint := "Alt+Enter"
				if ctx.HasKittyKeyboard() {
					multilineHint = "Shift+Enter"
				}
				e.writeLogLine(dimStyle.Render(fmt.Sprintf("Tab for completion, Up/Down for history, %s for multiline, Ctrl+L to clear.", multilineHint)))
			},
		},
		{
			name:    "exit",
			aliases: []string{"quit"},
			desc:    "Exit the REPL",
			handler: func(_ tuist.Context, r *replComponent, _ *replEntry, _ []string) {
				r.requestQuit()
			},
		},
		{
			name: "doc",
			desc: "Interactive API browser",
			handler: func(ctx tuist.Context, r *replComponent, _ *replEntry, _ []string) {
				r.showDocBrowser(ctx)
			},
		},
		{
			name: "env",
			desc: "Show environment bindings",
			handler: func(_ tuist.Context, r *replComponent, e *replEntry, args []string) {
				r.envCommand(e, args)
			},
		},
		{
			name: "type",
			desc: "Show type of an expression",
			handler: func(_ tuist.Context, r *replComponent, e *replEntry, args []string) {
				r.typeCommand(e, args)
			},
		},
		{
			name:    "find",
			aliases: []string{"search"},
			desc:    "Find functions/types by pattern",
			handler: func(_ tuist.Context, r *replComponent, e *replEntry, args []string) {
				r.findCommand(e, args)
			},
		},
		{
			name: "reset",
			desc: "Reset the environment",
			handler: func(_ tuist.Context, r *replComponent, e *replEntry, _ []string) {
				r.typeScope, r.valueScope = dang.BuildScopesFromImports("", r.importConfigs)
				r.refreshCompletions()
				e.writeLogLine(resultStyle.Render("Environment reset."))
			},
		},
		{
			name: "clear",
			desc: "Clear the screen",
			handler: func(_ tuist.Context, r *replComponent, _ *replEntry, _ []string) {
				r.entryContainer.Clear()
			},
		},
		{
			name: "debug",
			desc: "Toggle debug mode",
			handler: func(_ tuist.Context, r *replComponent, e *replEntry, _ []string) {
				r.debug = !r.debug
				status := "disabled"
				if r.debug {
					status = "enabled"
				}
				e.writeLogLine(resultStyle.Render(fmt.Sprintf("Debug mode %s.", status)))
			},
		},

		{
			name: "version",
			desc: "Show version info",
			handler: func(_ tuist.Context, r *replComponent, e *replEntry, _ []string) {
				version, commit := versionInfo()
				e.writeLogLine(resultStyle.Render(fmt.Sprintf("Dang REPL %s (%s)", version, commit)))
				if len(r.importConfigs) > 0 {
					var names []string
					for _, ic := range r.importConfigs {
						names = append(names, ic.Name)
					}
					e.writeLogLine(dimStyle.Render(fmt.Sprintf("Imports: %s", strings.Join(names, ", "))))
				} else {
					e.writeLogLine(dimStyle.Render("No imports configured (create a dang.toml)"))
				}
			},
		},
		{
			name: "history",
			desc: "Show recent history",
			handler: func(_ tuist.Context, r *replComponent, e *replEntry, _ []string) {
				e.writeLogLine("Recent history:")
				entries := r.history.Entries
				start := 0
				if len(entries) > 20 {
					start = len(entries) - 20
				}
				for i := start; i < len(entries); i++ {
					e.writeLogLine(dimStyle.Render(fmt.Sprintf("  %d: %s", i+1, entries[i])))
				}
			},
		},
	}
}

// ── command dispatch ────────────────────────────────────────────────────────

func (r *replComponent) handleCommand(ctx tuist.Context, cmdLine string) {
	ev := r.activeEntryView()
	e := ev.entry

	parts := strings.Fields(cmdLine)
	if len(parts) == 0 {
		e.writeLogLine(errorStyle.Render("empty command"))
		ev.Update()
		return
	}

	cmd := parts[0]
	args := parts[1:]

	for _, def := range r.commands {
		if def.name == cmd || slices.Contains(def.aliases, cmd) {
			def.handler(ctx, r, e, args)
			ev.Update()
			return
		}
	}

	e.writeLogLine(errorStyle.Render(fmt.Sprintf("unknown command: %s (type :help for available commands)", cmd)))
	ev.Update()
}

// ── command helpers ─────────────────────────────────────────────────────────

func (r *replComponent) envCommand(e *replEntry, args []string) {
	filter := ""
	showAll := false
	if len(args) > 0 {
		if args[0] == "all" {
			showAll = true
		} else {
			filter = args[0]
		}
	}
	e.writeLogLine("Current environment bindings:")
	e.writeLogLine("")
	count := 0
	for name, scheme := range r.typeScope.Bindings(dang.PublicVisibility) {
		if filter != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(filter)) {
			continue
		}
		if !showAll && count >= 20 {
			e.writeLogLine(dimStyle.Render("  ... use ':env all' to see all"))
			break
		}
		t, _ := scheme.Type()
		if t != nil {
			e.writeLogLine(dimStyle.Render(fmt.Sprintf("  %s : %s", name, dang.FormatType(t))))
		} else {
			e.writeLogLine(dimStyle.Render(fmt.Sprintf("  %s", name)))
		}
		count++
	}
	e.writeLogLine("")
	e.writeLogLine(dimStyle.Render("Use ':doc' for interactive API browsing"))
}

func (r *replComponent) typeCommand(e *replEntry, args []string) {
	if len(args) == 0 {
		e.writeLogLine(dimStyle.Render("Usage: :type <expression>"))
		return
	}
	expr := strings.Join(args, " ")
	result, err := dang.ParseWithRecovery("type-check", []byte(expr), dang.WithVersion(dang.VersionFromContext(r.ctx)))
	if err != nil {
		e.writeLogLine(errorStyle.Render(fmt.Sprintf("parse error: %v", err)))
		return
	}
	node, ok := result.(hm.Expression)
	if !ok {
		e.writeLogLine(errorStyle.Render("unexpected parse result"))
		return
	}
	// Whether or not the name alone is an expression: constructing a value
	// may take more.
	defer r.writeVariance(e, strings.TrimSpace(expr))
	ctx := r.ctx
	if block, ok := node.(*dang.FileBlock); ok && len(block.Forms) > 0 {
		// The expression's value is the one asked about, not dropped.
		ctx = dang.WithResultForms(ctx, block.Forms[len(block.Forms)-1])
	}
	inferredType, err := dang.InspectType(ctx, r.typeScope, node)
	if err != nil {
		e.writeLogLine(errorStyle.Render(fmt.Sprintf("type error: %v%s", err, dang.PitfallNotes(err))))
		return
	}
	e.writeLogLine(fmt.Sprintf("Expression: %s", expr))
	typeStr := dang.FormatScheme(inferredType)
	e.writeLogLine(resultStyle.Render(fmt.Sprintf("Type: %s", typeStr)))
	// A selected method's own signature shows the bounds the selection
	// instantiated away, and what it needs of its receiver: [1].sort is
	// [Int!]!, and sort is one of List[a: Ordered!].
	if n, ok := node.(dang.Node); ok {
		if block, ok := n.(*dang.FileBlock); ok && len(block.Forms) > 0 {
			n = block.Forms[len(block.Forms)-1]
		}
		if m, ok := analysis.SelectedMember(n); ok && (m.TypeParams != "" || m.Requires != "") {
			e.writeLogLine(dimStyle.Render(fmt.Sprintf("Method: %s", m.QualifiedSignature())))
		}
	}
	trimmed := strings.TrimSpace(expr)
	if !strings.Contains(trimmed, " ") {
		if scheme, found := r.typeScope.SchemeOf(trimmed); found {
			if t, _ := scheme.Type(); t != nil {
				// The binding's own scheme, where it reads differently
				// from the expression's type.
				if schemeStr := dang.FormatScheme(scheme); schemeStr != typeStr {
					e.writeLogLine(dimStyle.Render(fmt.Sprintf("Scheme: %s", schemeStr)))
				}
			}
		}
	}
}

// writeVariance says how the generic type name varies, and whether that was
// declared or what it was inferred from.
func (r *replComponent) writeVariance(e *replEntry, name string) {
	named, found := r.typeScope.NamedType(name)
	if !found {
		return
	}
	if t, ok := named.(*dang.Type); ok {
		for _, note := range t.VarianceNotes(true) {
			e.writeLogLine(dimStyle.Render(fmt.Sprintf("Variance: %s", note)))
		}
	}
}

func (r *replComponent) findCommand(e *replEntry, args []string) {
	if len(args) == 0 {
		e.writeLogLine(dimStyle.Render("Usage: :find <pattern>"))
		return
	}
	pattern := strings.ToLower(args[0])
	e.writeLogLine(fmt.Sprintf("Searching for '%s'...", pattern))
	found := false
	for name, scheme := range r.typeScope.Bindings(dang.PublicVisibility) {
		if strings.Contains(strings.ToLower(name), pattern) {
			t, _ := scheme.Type()
			if t != nil {
				e.writeLogLine(dimStyle.Render(fmt.Sprintf("  %s : %s", name, dang.FormatType(t))))
			} else {
				e.writeLogLine(dimStyle.Render(fmt.Sprintf("  %s", name)))
			}
			found = true
		}
	}
	for name, env := range r.typeScope.NamedTypes() {
		if strings.Contains(strings.ToLower(name), pattern) {
			doc := env.GetTypeDocString()
			if doc != "" {
				if len(doc) > 60 {
					doc = doc[:57] + "..."
				}
				e.writeLogLine(dimStyle.Render(fmt.Sprintf("  %s - %s", name, doc)))
			} else {
				e.writeLogLine(dimStyle.Render(fmt.Sprintf("  %s", name)))
			}
			found = true
		}
	}
	if !found {
		e.writeLogLine(dimStyle.Render(fmt.Sprintf("No matches found for '%s'", pattern)))
	}
}
