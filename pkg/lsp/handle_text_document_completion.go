package lsp

import (
	"context"

	"github.com/creachadair/jrpc2"
	"github.com/vito/dang/v2/pkg/dang"
	"github.com/vito/dang/v2/pkg/dang/analysis"
)

func (h *langHandler) handleTextDocumentCompletion(ctx context.Context, req *jrpc2.Request) (any, error) {
	if !req.HasParams() {
		return nil, jrpc2.Errorf(jrpc2.InvalidParams, "missing parameters")
	}

	var params CompletionParams
	if err := req.UnmarshalParams(&params); err != nil {
		return nil, err
	}

	f := h.waitForFile(params.TextDocument.URI)
	if f == nil {
		return []CompletionItem{}, nil
	}

	env := h.buildCompletionTypeScope(f, params.Position)
	if env != nil {
		// Completion re-parses fragments of the buffer (e.g. the receiver
		// before a `.`), which have no path of their own: parse them in the
		// Dang version of the file they came from.
		if path, err := fromURI(params.TextDocument.URI); err == nil {
			ctx = dang.ContextWithVersion(ctx, versionForFile(ctx, path))
		}
		// And check them for the target the file was: on the web target a
		// GraphQL expression before a `.` is a query, not its data.
		if f.Analysis != nil {
			ctx = dang.ContextWithTarget(ctx, f.Analysis.Target)
		}
		result := analysis.Complete(ctx, env, f.Text, analysis.Pos{
			Line:   params.Position.Line + 1,
			Column: params.Position.Character + 1,
		})
		if len(result.Items) > 0 {
			return completionsToItems(result.Items), nil
		}
	}

	// Fall back to the same scope, not the final frame of each block.
	if f.AST != nil && env != nil {
		return lexicalCompletions(env), nil
	}

	return nil, nil
}

// buildCompletionTypeScope creates a type environment that includes the file-level
// env plus all enclosing scope bindings at the given position. This allows
// resolving local variables (e.g. "ctr") that are not in the top-level env.
func (h *langHandler) buildCompletionTypeScope(f *File, pos Position) dang.TypeScope {
	if f.Analysis != nil {
		return f.Analysis.ScopeAt(f.Path, analysisPos(pos))
	}

	if f.TypeScope == nil {
		return nil
	}

	if f.AST == nil {
		return f.TypeScope
	}

	return dang.InspectionScope(f.TypeScope, findEnclosingEnvironments(f.AST, pos))
}

func lexicalCompletions(scope dang.TypeScope) []CompletionItem {
	var items []CompletionItem
	for _, m := range analysis.ScopeMembers(scope) {
		if m.TypeOnly {
			continue
		}
		kind := VariableCompletion
		if m.Kind == analysis.KindFunction {
			kind = FunctionCompletion
		}
		items = append(items, CompletionItem{
			Label:         m.Name,
			Kind:          kind,
			Detail:        m.Detail(),
			Documentation: m.Doc,
		})
	}
	return items
}

// completionsToItems converts shared dang.Completion values to LSP CompletionItems.
func completionsToItems(completions []dang.Completion) []CompletionItem {
	items := make([]CompletionItem, len(completions))
	for i, c := range completions {
		kind := VariableCompletion
		if c.IsFunction {
			kind = MethodCompletion
		}
		if c.IsArg {
			kind = FieldCompletion
		}
		items[i] = CompletionItem{
			Label:         c.Label,
			Kind:          kind,
			Detail:        c.Detail,
			Documentation: c.Documentation,
		}
	}
	return items
}
