package dang

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// SourceLocation represents a location in source code
type SourceLocation struct {
	Filename string
	Line     int
	Column   int
	Length   int             // Length of the syntax node that caused the error
	End      *SourcePosition // Optional: end position of the node (for range-based operations)
}

// SourcePosition represents a position in source code
type SourcePosition struct {
	Line   int
	Column int
}

// IsWithin checks if this location is within the given range
// Returns true if this location falls within the bounds of the given range
func (loc *SourceLocation) IsWithin(bounds *SourceLocation) bool {
	if loc == nil || bounds == nil {
		return false
	}

	// Check if we're in the same file (or if bounds has no filename, accept any file)
	if bounds.Filename != "" && loc.Filename != bounds.Filename {
		return false
	}

	// Check if we have end position for bounds
	if bounds.End == nil {
		// Can't determine range without end position
		return false
	}

	// Check if location starts before the bounds
	if loc.Line < bounds.Line {
		return false
	}

	// Check if location starts after the bounds end
	if loc.Line > bounds.End.Line {
		return false
	}

	// If on the same line as bounds start, check column
	if loc.Line == bounds.Line && loc.Column < bounds.Column {
		return false
	}

	// If on the same line as bounds end, check column
	if loc.Line == bounds.End.Line && loc.Column > bounds.End.Column {
		return false
	}

	return true
}

// SourceError represents an error with source location information
type SourceError struct {
	Inner    error
	Location *SourceLocation
	Source   string // The source code of the file

	// Pitfall, when set, is the common mistake the error is (see Pitfall).
	Pitfall *Pitfall
}

// NewSourceError creates a new SourceError
func NewSourceError(inner error, location *SourceLocation, source string) *SourceError {
	return &SourceError{
		Inner:    inner,
		Location: location,
		Source:   source,
	}
}

func (e *SourceError) Unwrap() error {
	return e.Inner
}

func (e *SourceError) Error() string {
	if e.Location == nil {
		return e.Inner.Error() + pitfallNotes(PitfallOf(e))
	}

	return e.FormatWithHighlighting()
}

// FormatWithHighlighting returns a nicely formatted error with syntax highlighting
func (e *SourceError) FormatWithHighlighting() string {
	pitfall := PitfallOf(e)
	if e.Location == nil && e.Source == "" {
		return e.Inner.Error() + pitfallNotes(pitfall)
	}

	if e.Source == "" && e.Location.Filename != "" {
		contents, err := os.ReadFile(e.Location.Filename)
		if err == nil {
			e.Source = string(contents)
		}
	}

	const red = "\033[31m"
	out, ok := formatSourceAnnotation(e.Location, e.Source, "Error:", red, e.Inner.Error(), pitfall)
	if !ok {
		return e.Inner.Error() + pitfallNotes(pitfall)
	}
	return out
}

// pitfallNotes is a pitfall's hint and docs link, as lines to append to a
// plain message; empty for no pitfall.
func pitfallNotes(p *Pitfall) string {
	if p == nil {
		return ""
	}
	return "\n  hint: " + p.Hint + "\n  docs: " + p.Docs
}

// PitfallNotes is the hint and docs link of the pitfall err is (see
// PitfallOf), as lines to append to its message where it is shown plain,
// like a type error's: a *SourceError shows them itself, so it has none.
func PitfallNotes(err error) string {
	var sourceErr *SourceError
	if errors.As(err, &sourceErr) {
		return ""
	}
	return pitfallNotes(PitfallOf(err))
}

// formatSourceAnnotation renders a source location as a labeled, highlighted
// snippet — the shared rendering behind both error and warning output. label is
// the bold colored prefix (e.g. "Error:" / "Warning:") and accent is the ANSI
// color used for that prefix and the "^^^" underline. A pitfall's hint and
// docs link follow the snippet. It returns ok=false when the location can't
// be highlighted (no location, or line out of range) so the caller can fall
// back to a plain message.
func formatSourceAnnotation(loc *SourceLocation, source, label, accent, message string, pitfall *Pitfall) (string, bool) {
	if loc == nil {
		return "", false
	}

	lines := strings.Split(source, "\n")
	if loc.Line < 1 || loc.Line > len(lines) {
		return "", false
	}

	// Colors for terminal output
	const (
		blue  = "\033[34m"
		bold  = "\033[1m"
		reset = "\033[0m"
		dim   = "\033[2m"
	)

	var result strings.Builder

	// Header
	fmt.Fprintf(&result, "%s%s%s%s %s\n", bold, accent, label, reset, message)
	fmt.Fprintf(&result, "  %s%s--> %s:%d:%d%s\n", dim, blue, loc.Filename, loc.Line, loc.Column, reset)

	// Top separator pipe (aligned with line numbers)
	fmt.Fprintf(&result, " %s%s |%s\n", dim, padLeft("", 3), reset)

	// Show context lines
	startLine := max(1, loc.Line-2)
	endLine := min(len(lines), loc.Line+2)

	for i := startLine; i <= endLine; i++ {
		lineStr := fmt.Sprintf("%d", i)
		paddedLineStr := padLeft(lineStr, 3)
		if i == loc.Line {
			// Highlight the annotated line
			fmt.Fprintf(&result, " %s%s%s%s | %s%s\n",
				dim, blue, bold, paddedLineStr, reset, lines[i-1])

			// Add underline for the specific location
			// Calculate padding: 1 space + 3 for line number + " | " (3 chars) + column position - 1
			padding := strings.Repeat(" ", 1+3+3+loc.Column-1)
			underline := strings.Repeat("^", max(1, loc.Length))
			fmt.Fprintf(&result, "%s%s%s%s%s\n",
				dim, padding, accent, underline, reset)
		} else {
			// Context lines
			fmt.Fprintf(&result, " %s%s | %s%s\n",
				dim, paddedLineStr, lines[i-1], reset)
		}
	}

	// Bottom separator pipe (aligned with line numbers)
	fmt.Fprintf(&result, " %s%s |%s\n", dim, padLeft("", 3), reset)

	// A pitfall's guidance, rustc-style, under the pipe
	if pitfall != nil {
		fmt.Fprintf(&result, " %s%s =%s %shint:%s %s\n", dim, padLeft("", 3), reset, bold, reset, pitfall.Hint)
		fmt.Fprintf(&result, " %s%s =%s %sdocs:%s %s\n", dim, padLeft("", 3), reset, bold, reset, pitfall.Docs)
	}

	return result.String(), true
}

func padLeft(s string, width int) string {
	if len(s) >= width {
		return s
	}
	return strings.Repeat(" ", width-len(s)) + s
}

// EvalContext carries evaluation context including source information
type EvalContext struct {
	Filename string
	Source   string

	// sources, when set, holds the text of other files evaluation may report
	// errors in, by filename: the files of a module a snippet runs in (see
	// Session), which may not be on disk. A location in a file it lacks
	// other than Filename gets no source, and is read from disk if it can be.
	sources map[string]string

	// warnedDeprecations dedupes deprecation warnings by call site within a
	// single evaluation run, so calling a deprecated builtin inside a loop warns
	// once rather than on every iteration. Eval is single-threaded, so no lock is
	// needed.
	warnedDeprecations map[string]bool
}

// sourceFor returns the source text to report a location in.
func (ctx *EvalContext) sourceFor(loc *SourceLocation) string {
	if ctx.sources != nil && loc != nil {
		if src, ok := ctx.sources[loc.Filename]; ok {
			return src
		}
		if loc.Filename != ctx.Filename {
			return ""
		}
	}
	return ctx.Source
}

// WithEvalContext stores the EvalContext in the Go context
func WithEvalContext(ctx context.Context, evalCtx *EvalContext) context.Context {
	if f := frameFrom(ctx); f != nil && f.evalCtx == evalCtx {
		return ctx
	}
	f := deriveFrame(ctx)
	f.evalCtx = evalCtx
	return withFrame(ctx, f)
}

// GetEvalContext retrieves the EvalContext from the Go context
func GetEvalContext(ctx context.Context) *EvalContext {
	return currentFrame(ctx).evalCtx
}

// CreateEvalError creates a source error from within an evaluator
func CreateEvalError(ctx context.Context, err error, node SourceLocatable) error {
	if evalCtx := GetEvalContext(ctx); evalCtx != nil {
		return evalCtx.CreateSourceError(err, node)
	}
	return err
}

// InferError represents a type inference error with source location information
type InferError struct {
	Inner    error
	Location *SourceLocation
	Node     any // Keep reference to the AST node for additional context

	// Pitfall, when set, is the common mistake the error is (see Pitfall).
	Pitfall *Pitfall
}

func (e *InferError) Error() string {
	return e.Inner.Error()
}

func (e *InferError) Unwrap() error {
	return e.Inner
}

// NewInferError creates a new InferError with source location from an AST
// node, noting the pitfall it is, if any.
func NewInferError(inner error, node SourceLocatable) *InferError {
	var location *SourceLocation
	if node != nil {
		location = node.GetSourceLocation()
	}
	return &InferError{
		Inner:    inner,
		Location: location,
		Node:     node,
		Pitfall:  typePitfall(inner, node),
	}
}

// WrapInferError wraps an existing error with source location information
func WrapInferError(err error, node SourceLocatable) error {
	var inferErr *InferError
	if errors.As(err, &inferErr) {
		// Already an InferError, don't double-wrap
		return inferErr
	}

	// Create new InferError with the original error's message
	return NewInferError(err, node)
}

// WarnAtSource prints a non-fatal warning to the context's stderr, annotated
// with the given source location (file:line:col) and a highlighted snippet when
// the source is available. Warnings are deduped per call site within an
// evaluation run, so a deprecated call inside a loop warns once. With no stderr
// wired into the context (the default), this is silent.
func WarnAtSource(ctx context.Context, loc *SourceLocation, message string) {
	w := ioctx.StderrFromContext(ctx)

	var source string
	if evalCtx := GetEvalContext(ctx); evalCtx != nil {
		if loc != nil && evalCtx.warnedDeprecations != nil {
			key := fmt.Sprintf("%s:%d:%d", loc.Filename, loc.Line, loc.Column)
			if evalCtx.warnedDeprecations[key] {
				return
			}
			evalCtx.warnedDeprecations[key] = true
		}
		source = evalCtx.sourceFor(loc)
	}

	if source == "" && loc != nil && loc.Filename != "" {
		if contents, err := os.ReadFile(loc.Filename); err == nil {
			source = string(contents)
		}
	}

	const yellow = "\033[33m"
	if out, ok := formatSourceAnnotation(loc, source, "Warning:", yellow, message, nil); ok {
		_, _ = fmt.Fprint(w, out)
		return
	}

	// Fall back to a plain one-line warning when we can't highlight a snippet.
	switch {
	case loc != nil && loc.Filename != "":
		_, _ = fmt.Fprintf(w, "Warning: %s (%s:%d:%d)\n", message, loc.Filename, loc.Line, loc.Column)
	case loc != nil:
		_, _ = fmt.Fprintf(w, "Warning: %s (%d:%d)\n", message, loc.Line, loc.Column)
	default:
		_, _ = fmt.Fprintf(w, "Warning: %s\n", message)
	}
}

// NewEvalContext creates a new evaluation context
func NewEvalContext(filename, source string) *EvalContext {
	return &EvalContext{
		Filename:           filename,
		Source:             source,
		warnedDeprecations: map[string]bool{},
	}
}

type SourceLocatable interface {
	GetSourceLocation() *SourceLocation
}

// CreateSourceError creates a SourceError from a regular error, trying to extract location info
func (ctx *EvalContext) CreateSourceError(err error, node SourceLocatable) error {
	var sourceErr *SourceError
	if errors.As(err, &sourceErr) {
		return sourceErr
	}

	// Use the actual source location from the AST node
	location := node.GetSourceLocation()
	if location == nil {
		// No location info; give up
		return err
	}

	return NewSourceError(err, location, ctx.sourceFor(location))
}

// ConvertInferError converts an InferError to a SourceError with source
// context. The source is read when the error is formatted (see
// FormatWithHighlighting), not here: inference runs over source that may not
// be on disk at all (an editor buffer, an embedder's file system), and
// callers that only want the message never need it.
func ConvertInferError(origErr error) error {
	var inferErrs *InferenceErrors
	if errors.As(origErr, &inferErrs) {
		cp := *inferErrs
		for i, e := range inferErrs.Errors {
			cp.Errors[i] = ConvertInferError(e)
		}
		return &cp
	}
	var inferErr *InferError
	if errors.As(origErr, &inferErr) {
		// Convert InferError to SourceError with full context
		location := inferErr.Location
		if location == nil {
			if _, ok := inferErr.Node.(*ImportDecl); ok {
				// An auto-import, which is nowhere in the source
				return origErr
			}
			// Location missing; nothing we can do
			return errors.Join(
				origErr,
				fmt.Errorf("no location info available for node (%T): %#v", inferErr.Node, inferErr.Node),
			)
		}
		if location.Filename != "" {
			return NewSourceError(inferErr, location, "")
		}
	}

	// Not an InferError, handle as regular error
	return origErr
}

// WithInferErrorHandling wraps an Infer method implementation with automatic error handling
func WithInferErrorHandling(node SourceLocatable, fn func() (hm.Type, error)) (hm.Type, error) {
	typ, err := fn()
	if err != nil {
		// Check if error already has source location context
		var inferErr *InferError
		var sourceErr *SourceError
		if errors.As(err, &inferErr) || errors.As(err, &sourceErr) {
			// Already has source location context, preserve it
			return nil, err
		}
		// No source location context, wrap it
		return nil, WrapInferError(err, node)
	}
	// Weak variables bound since the parts of typ were inferred stand for
	// what they are bound to (see hm.NewWeakVar).
	return hm.ResolveWeak(typ), nil
}

// inferRecorded is WithInferErrorHandling for a node that keeps the type it was
// inferred to have (see GetInferredType), for code that reads it afterwards,
// such as the JS backend's.
func inferRecorded(node Node, fn func() (hm.Type, error)) (hm.Type, error) {
	typ, err := WithInferErrorHandling(node, fn)
	if err != nil {
		return nil, err
	}
	node.SetInferredType(typ)
	return typ, nil
}

// WithEvalErrorHandling wraps an Eval method implementation with automatic error handling
func WithEvalErrorHandling(ctx context.Context, node SourceLocatable, fn func() (Value, error)) (Value, error) {
	val, err := fn()
	if err != nil {
		// Check if error already has source location context
		var sourceErr *SourceError
		var assertionErr *AssertionError
		var raisedErr *RaisedError
		if errors.As(err, &sourceErr) || errors.As(err, &assertionErr) || errors.As(err, &raisedErr) || isControlFlowException(err) {
			// Already has context or is a control-flow sentinel; preserve it
			return nil, err
		}
		// No source location context, wrap it
		return nil, CreateEvalError(ctx, err, node)
	}
	return val, nil
}

// AssertionError represents a failed assertion with detailed information
type AssertionError struct {
	Message  string
	Location *SourceLocation
}

func (e *AssertionError) Error() string {
	if e.Location == nil {
		return e.Message
	}
	return fmt.Sprintf("%s\n  Location: %s:%d:%d", e.Message, e.Location.Filename, e.Location.Line, e.Location.Column)
}
