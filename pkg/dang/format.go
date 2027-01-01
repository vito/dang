package dang

import (
	"bytes"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxLineLength = 80
	indentString  = "  "
)

// Comment represents a comment with its location
type Comment struct {
	Line       int    // 1-indexed line number
	Text       string // comment text including the # prefix
	IsTrailing bool   // true if comment is after code on the same line
}

// Formatter formats Dang AST nodes into canonical source code
type Formatter struct {
	buf      bytes.Buffer
	indent   int
	col      int // current column (approximate, for line length decisions)
	comments []Comment
	lastLine int    // last source line we've processed (for comment emission)
	source   []byte // original source (for #nofmt regions)

	// Line-based comment map from parser (line number -> comment text).
	// This is the primary comment data source when available.
	commentMap map[int]string
	// Set of line numbers whose comments have already been emitted.
	emittedComments map[int]bool

	// Comma-owning contexts postpone an expression's closing-line comment
	// until after the comma. A stack preserves nested boundaries on one line.
	deferredCommentLines []int

	// Code written after an emitted trailing comment must start a new line.
	// This is emission state, never inferred from literal or copied source text.
	afterTrailingComment bool

	// Dang version whose syntax to emit (e.g. object selection braces).
	// Zero means CurrentVersion.
	version Version

	// migrating is set when the source was parsed in an older version than
	// version. Templates then re-print their ${...} interpolations instead
	// of echoing them (see formatTemplate).
	migrating bool

	// Migration preserves import order: native modules may have effects,
	// and imports can contribute overlapping unqualified names.
	preserveImports bool

	// explicitCall is the call at a reference-only operand, where dropping
	// its parentheses would suppress invocation instead of auto-calling.
	explicitCall *FunCall

	// inTrial is set on formatters that only trial-render (see renderInline).
	inTrial bool
}

// Format formats a node and returns the formatted source code
func Format(node Node) string {
	f := &Formatter{emittedComments: make(map[int]bool)}
	f.formatNode(node)
	return f.buf.String()
}

// FormatFile parses and formats a Dang source file written in CurrentVersion.
func FormatFile(source []byte) (string, error) {
	return FormatFileWithVersion(source, CurrentVersion)
}

// FormatFileWithVersion parses and formats a Dang source file written in the
// given Dang version, emitting that version's syntax.
func FormatFileWithVersion(source []byte, version Version) (string, error) {
	return stabilizeFormat("format", string(source), version, false)
}

// stabilizeFormat re-parses each rendering so layout decisions based on source
// line breaks can catch up with wrapping introduced by the preceding pass.
func stabilizeFormat(filename, source string, version Version, preserveImports bool) (string, error) {
	return formatFixedPoint(source, func(source string) (string, error) {
		return formatSource(filename, []byte(source), version, version, false, preserveImports)
	})
}

// Bound both time and retained output when a formatter bug prevents convergence.
// Exceeding the cap fails explicitly, even if more passes might eventually settle.
const maxFormatPasses = 10

// formatFixedPoint returns only stable output. A cycle or endlessly changing
// output is a formatter bug, not a reason to return partially formatted source.
func formatFixedPoint(source string, format func(string) (string, error)) (string, error) {
	seen := map[string]bool{source: true}
	for pass := 1; pass <= maxFormatPasses; pass++ {
		next, err := format(source)
		if err != nil {
			return "", err
		}
		if next == source {
			return next, nil
		}
		if seen[next] {
			return "", fmt.Errorf("formatting did not converge: cycle detected after %d passes", pass)
		}
		seen[next] = true
		source = next
	}
	return "", fmt.Errorf("formatting did not converge after %d passes", maxFormatPasses)
}

// formatSource parses source written in version from and formats it in
// version to's syntax. migrating re-prints template interpolations rather
// than echoing them; preserveImports keeps their order; see MigrateSource.
func formatSource(filename string, source []byte, from, to Version, migrating, preserveImports bool) (string, error) {
	result, commentMap, err := ParseWithComments(filename, source, WithVersion(from))
	if err != nil {
		return "", err
	}

	// Also extract structured comments for nofmt/blank-line logic
	comments := extractComments(source, commentMap, result.(*FileBlock))

	f := &Formatter{
		comments:        comments,
		lastLine:        0,
		source:          source,
		commentMap:      commentMap,
		emittedComments: make(map[int]bool),
		version:         to,
		migrating:       migrating,
		preserveImports: preserveImports,
	}
	f.formatNode(result.(*FileBlock))

	// Emit any trailing comments
	f.emitRemainingComments()

	return trimTrailingWhitespace(f.buf.String()), nil
}

// trimTrailingWhitespace removes trailing whitespace from each line
func trimTrailingWhitespace(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.Join(lines, "\n")
}

// isNoFmtText returns true if a comment's text is a #nofmt directive.
func isNoFmtText(commentText string) bool {
	text := strings.TrimSpace(strings.TrimPrefix(commentText, "#"))
	return text == "nofmt" || strings.HasPrefix(text, "nofmt ")
}

// hasNoFmtComment checks if a node has a #nofmt comment attached to it
// (either as a preceding standalone comment or a trailing comment on the same line)
func (f *Formatter) hasNoFmtComment(node Node) bool {
	// Don't check container nodes - the comment should apply to their contents
	switch node.(type) {
	case *FileBlock, *Block:
		return false
	}

	loc := node.GetSourceLocation()
	if loc == nil {
		return false
	}

	// Check for preceding #nofmt comment (standalone comment on line before)
	for _, c := range f.comments {
		if !c.IsTrailing && c.Line == loc.Line-1 && isNoFmtText(c.Text) {
			return true
		}
	}

	// Check for trailing #nofmt comment on the same line
	for _, c := range f.comments {
		if c.IsTrailing && c.Line == loc.Line && isNoFmtText(c.Text) {
			return true
		}
	}

	return false
}

// getOriginalSource extracts exactly the node's source span. Trailing comments
// stay outside it: the enclosing expression may still need to write punctuation
// before those comments, and literal rewriting expects its closing delimiter last.
func (f *Formatter) getOriginalSource(node Node) string {
	loc := node.GetSourceLocation()
	if loc == nil || loc.End == nil {
		return ""
	}

	startOffset := f.lineColumnToOffset(loc.Line, loc.Column)
	endOffset := f.lineColumnToOffset(loc.End.Line, loc.End.Column)
	if startOffset < 0 || endOffset < 0 || endOffset > len(f.source) {
		return ""
	}

	return string(f.source[startOffset:endOffset])
}

// lineColumnToOffset converts a 1-indexed line and column to a byte offset
func (f *Formatter) lineColumnToOffset(line, col int) int {
	if f.source == nil || line < 1 || col < 1 {
		return -1
	}

	offset := 0
	currentLine := 1

	for offset < len(f.source) && currentLine < line {
		if f.source[offset] == '\n' {
			currentLine++
		}
		offset++
	}

	// Parser columns count runes, not bytes. Decode each column so source
	// slices stay aligned after non-ASCII text.
	for column := 1; column < col && offset < len(f.source); column++ {
		_, size := utf8.DecodeRune(f.source[offset:])
		offset += size
	}
	return offset
}

// extractComments lists the comments the parser found in source (commentMap,
// line number to comment text), in line order. The parser knows which `#`
// starts a comment: inside a string, including one nested in an
// interpolation, it is text. Comments within a multi-line string or template
// of root, inside its ${...} interpolations, are left out: the literal is
// written as it is in the source, comments and all.
func extractComments(source []byte, commentMap map[int]string, root Node) []Comment {
	inLiteral := map[int]bool{}
	root.Walk(func(n Node) bool {
		var loc *SourceLocation
		switch n := n.(type) {
		case *Template:
			loc = n.Loc
		case *String:
			// Only a triple-quoted string spans lines. (A synthesized
			// one, like the message of the else clause added to a case
			// before 2.1, borrows the location of other code.)
			if n.TripleQuoted {
				loc = n.Loc
			}
		}
		// A comment runs to the end of its line, so one on the literal's
		// last line follows it.
		if loc != nil && loc.End != nil {
			for line := loc.Line; line < loc.End.Line; line++ {
				inLiteral[line] = true
			}
		}
		return true
	})
	lineNums := make([]int, 0, len(commentMap))
	for line := range commentMap {
		if !inLiteral[line] {
			lineNums = append(lineNums, line)
		}
	}
	sort.Ints(lineNums)
	lines := bytes.Split(source, []byte("\n"))
	comments := make([]Comment, 0, len(lineNums))
	for _, lineNum := range lineNums {
		text := commentMap[lineNum]
		hasCodeBefore := false
		if lineNum >= 1 && lineNum <= len(lines) {
			// A comment runs to the end of its line.
			lineStr := string(lines[lineNum-1])
			if prefix, ok := strings.CutSuffix(lineStr, text); ok {
				hasCodeBefore = strings.TrimSpace(prefix) != ""
			}
		}
		comments = append(comments, Comment{
			Line:       lineNum,
			Text:       text,
			IsTrailing: hasCodeBefore,
		})
	}
	return comments
}

// hasTrailingCommentOnLine reports whether a source line has an un-emitted
// trailing comment.
func (f *Formatter) hasTrailingCommentOnLine(line int) bool {
	if line <= 0 || f.emittedComments[line] {
		return false
	}
	for _, comment := range f.comments {
		if comment.Line == line && comment.IsTrailing {
			return true
		}
		if comment.Line > line {
			break
		}
	}
	return false
}

// emitTrailingComment emits a trailing comment for the given line if one exists
func (f *Formatter) emitTrailingComment(line int) {
	// Skip if already emitted via nl(), or postponed by a comma-owning parent.
	if f.emittedComments[line] || slices.Contains(f.deferredCommentLines, line) {
		return
	}
	for i, comment := range f.comments {
		if comment.Line == line && comment.IsTrailing {
			f.write(" ")
			f.write(comment.Text)
			f.afterTrailingComment = true
			f.emittedComments[line] = true
			// Remove this comment from the list
			f.comments = append(f.comments[:i], f.comments[i+1:]...)
			return
		}
		if comment.Line > line {
			break
		}
	}
}

// emitNodeTrailingComment emits a chain node's comment only when no enclosing
// syntax follows the node on that source line. Otherwise the parent must emit
// it after its suffix (an operator, index, assertion, etc.), not inside it.
// A chain's trailing dot is the exception: it moves to the next element's line.
func (f *Formatter) emitNodeTrailingComment(node Node, continues bool) {
	loc := node.GetSourceLocation()
	if loc == nil || loc.End == nil {
		return
	}
	text, ok := f.commentMap[loc.End.Line]
	if !ok {
		return
	}
	end := f.lineColumnToOffset(loc.End.Line, loc.End.Column)
	if end < 0 || end > len(f.source) {
		return
	}
	tail := f.source[end:]
	if newline := bytes.IndexByte(tail, '\n'); newline >= 0 {
		tail = tail[:newline]
	}
	comment := bytes.LastIndex(tail, []byte(text))
	if comment < 0 {
		return
	}
	suffix := bytes.TrimSpace(tail[:comment])
	if len(suffix) == 0 || (continues && bytes.Equal(suffix, []byte("."))) {
		f.emitTrailingComment(loc.End.Line)
	}
}

// writeOriginalSource accounts for comments copied with a node's source so later
// comment emission does not print them again. Comments on the closing line are
// outside the AST span and are emitted by the enclosing form or expression.
func (f *Formatter) writeOriginalSource(node Node, source string) {
	f.write(source)
	loc := node.GetSourceLocation()
	if loc == nil || loc.End == nil {
		return
	}
	for line := range f.commentMap {
		if line >= loc.Line && line < loc.End.Line {
			f.emittedComments[line] = true
		}
	}
}

// emitCommentsForNode emits comments that "hug" this node (appear on lines before it)
func (f *Formatter) emitCommentsForNode(node Node) {
	line := nodeEffectiveStartLine(node)
	if line > 0 {
		f.emitCommentsBeforeNode(line, nodeHasDocString(node))
		f.lastLine = line
	}
}

// docStringStartLineBefore finds the opening fence of the docstring attached
// before line. Docstring locations are not retained in the AST, so recover the
// span from the source when deciding whether a preceding blank line was real.
func (f *Formatter) docStringStartLineBefore(line int) int {
	if len(f.source) == 0 {
		return 0
	}
	end := f.lineColumnToOffset(line, 1)
	if end <= 0 {
		return 0
	}
	marker := []byte(`"""`)
	close := bytes.LastIndex(f.source[:end], marker)
	if close < 0 {
		return 0
	}
	open := bytes.LastIndex(f.source[:close], marker)
	if open < 0 {
		return 0
	}
	return bytes.Count(f.source[:open], []byte("\n")) + 1
}

// emitCommentsBeforeNode emits comments before a node, optionally suppressing
// the blank line that would normally be added for a gap (used when node has docstring)
func (f *Formatter) emitCommentsBeforeNode(line int, hasDocString bool) {
	f.emitStandaloneComments(line)

	// If the node has a docstring, measure the gap to its opening fence rather
	// than to the declaration line. The docstring normally fills that apparent
	// gap, but a blank line before the fence should still be preserved.
	gapLine := line
	if hasDocString {
		docLine := f.docStringStartLineBefore(line)
		if docLine == 0 {
			return
		}
		gapLine = docLine
	}
	if f.lastLine > 0 && gapLine > f.lastLine+1 {
		f.newline()
	}
}

// emitCommentsBeforeClose emits comments before a closing delimiter (brace,
// bracket, paren). Unlike emitCommentsBeforeNode, it does not preserve a blank
// line between the last content and the delimiter: empty lines before a closing
// delimiter (with nothing but the delimiter following) are dropped.
func (f *Formatter) emitCommentsBeforeClose(line int) {
	f.emitStandaloneComments(line)
}

// emitStandaloneComments emits standalone comments appearing before the given
// line, preserving blank-line gaps between comment groups.
func (f *Formatter) emitStandaloneComments(line int) {
	for len(f.comments) > 0 && f.comments[0].Line < line {
		// Skip over trailing comments - they're emitted by emitTrailingComment.
		if f.comments[0].IsTrailing || f.emittedComments[f.comments[0].Line] {
			f.comments = f.comments[1:]
			continue
		}

		comment := f.comments[0]
		f.comments = f.comments[1:]

		// Add blank lines if there's a gap from the last processed line
		// (preserves spacing between comment groups)
		if f.lastLine > 0 && comment.Line > f.lastLine+1 {
			f.newline()
		}

		f.writeIndent()
		f.write(comment.Text)
		f.emittedComments[comment.Line] = true
		f.newline()
		f.lastLine = comment.Line
	}
}

// emitOpeningLineComments emits the comments between the name of a declaration
// and its body, up to and on the line of the opening brace, if that is a later
// one than the name's, which the brace now follows.
func (f *Formatter) emitOpeningLineComments(name *Symbol, body *Block) {
	if name.Loc == nil || body.Loc == nil || body.Loc.Line <= name.Loc.Line {
		return
	}
	f.emitCommentLines(name.Loc.Line+1, body.Loc.Line)
	f.lastLine = body.Loc.Line
}

// emitCommentLines emits the comments on the lines from first to last. Those that
// followed code get a line of their own.
func (f *Formatter) emitCommentLines(first, last int) {
	for line := first; line <= last; line++ {
		f.emitStandaloneComments(line)
		if f.hasTrailingCommentOnLine(line) {
			f.writeIndent()
			f.write(f.commentMap[line])
			f.emittedComments[line] = true
			f.newline()
			f.lastLine = line
		}
	}
}

// nodeEffectiveStartLine returns the first line where a node's content would appear,
// accounting for docstrings that precede the actual code
func nodeEffectiveStartLine(node Node) int {
	// For fields with prefix directives, the effective start is the first directive
	if s, ok := node.(*FieldDecl); ok {
		for _, d := range s.Directives {
			if d.IsPrefix && d.Loc != nil {
				return d.Loc.Line
			}
		}
	}
	if loc := node.GetSourceLocation(); loc != nil {
		return loc.Line
	}
	return 0
}

// nodeHasDocString returns true if the node has a docstring that would be formatted before it
func nodeHasDocString(node Node) bool {
	switch n := node.(type) {
	case *FieldDecl:
		return n.DocString != ""
	case *ObjectDecl:
		return n.DocString != ""
	case *unionAlternativeForm:
		return n.DocString != ""
	case *ExtendDecl:
		return n.DocString != ""
	case *InterfaceDecl:
		return n.DocString != ""
	case *UnionDecl:
		return n.DocString != ""
	case *EnumDecl:
		return n.DocString != ""
	case *FragmentDecl:
		return n.DocString != ""
	default:
		return false
	}
}

// emitChainCommentsBefore emits standalone comments before a given source line
// within a method chain. Comments are emitted on their own lines at the current
// indentation level.
func (f *Formatter) emitChainCommentsBefore(line int) {
	for len(f.comments) > 0 && f.comments[0].Line < line {
		if f.comments[0].IsTrailing || f.emittedComments[f.comments[0].Line] {
			f.comments = f.comments[1:]
			continue
		}

		comment := f.comments[0]
		f.comments = f.comments[1:]

		f.newline()
		f.writeIndent()
		f.write(comment.Text)
		f.emittedComments[comment.Line] = true
		f.lastLine = comment.Line
	}
}

// emitRemainingComments emits any comments at the end of the file
func (f *Formatter) emitRemainingComments() {
	for _, comment := range f.comments {
		if f.emittedComments[comment.Line] {
			continue
		}
		if f.lastLine > 0 && comment.Line > f.lastLine+1 {
			f.newline()
		}
		f.writeIndent()
		f.write(comment.Text)
		f.newline()
		f.lastLine = comment.Line
	}
	f.comments = nil
}

// typeNodeLine extracts the source line from a TypeNode if available.
func typeNodeLine(t TypeNode) int {
	switch n := t.(type) {
	case *NamedTypeNode:
		if n.Loc != nil {
			return n.Loc.Line
		}
	case NonNullTypeNode:
		return typeNodeLine(n.Elem)
	case NullableTypeNode:
		return typeNodeLine(n.Elem)
	case *ListTypeNode:
		return typeNodeLine(n.Elem)
	case VariableTypeNode:
		return locLine(n.Loc)
	}
	return 0
}

func (f *Formatter) write(s string) {
	if f.afterTrailingComment {
		code := strings.TrimLeft(s, " \t\r")
		if code != "" {
			if !strings.HasPrefix(code, "\n") {
				f.buf.WriteByte('\n')
				indent := strings.Repeat(indentString, f.indent)
				f.buf.WriteString(indent)
				f.col = len(indent)
				s = code
			}
			f.afterTrailingComment = false
		}
	}
	f.buf.WriteString(s)
	// Update column tracking (approximate)
	if idx := strings.LastIndex(s, "\n"); idx >= 0 {
		f.col = len(s) - idx - 1
	} else {
		f.col += len(s)
	}
}

func (f *Formatter) newline() {
	f.write("\n")
	f.col = 0
}

// nl emits any not-yet-printed trailing comment on the given source line,
// then writes a newline. This is the preferred way to end a line when the
// source line number is known.
func (f *Formatter) nl(line int) {
	if line > 0 && f.commentMap != nil && !slices.Contains(f.deferredCommentLines, line) {
		if text, ok := f.commentMap[line]; ok && !f.emittedComments[line] {
			// Only emit as trailing if there's code on this line (i.e., we've
			// already written something on this output line).
			if f.col > 0 {
				f.write(" ")
				f.write(text)
				f.afterTrailingComment = true
			}
			f.emittedComments[line] = true
		}
	}
	f.write("\n")
	f.col = 0
}

func (f *Formatter) writeIndent() {
	for i := 0; i < f.indent; i++ {
		f.write(indentString)
	}
}

func (f *Formatter) indented(fn func()) {
	f.indent++
	fn()
	f.indent--
}

// resetLastLineForForms resets lastLine to just before the first form,
// preventing a spurious blank line at the start of a body.
func (f *Formatter) resetLastLineForForms(forms []Node) {
	if len(forms) > 0 {
		if loc := forms[0].GetSourceLocation(); loc != nil && loc.Line > 0 {
			f.lastLine = loc.Line - 1
		}
	}
}

// finishForm emits a trailing comment for the form and updates lastLine.
func (f *Formatter) finishForm(form Node) {
	if loc := form.GetSourceLocation(); loc != nil {
		f.emitTrailingComment(loc.Line)
	}
	if endLine := nodeEndLine(form); endLine > 0 {
		f.emitTrailingComment(endLine)
		f.lastLine = endLine
	}
}

// handleNoFmtForm checks if a form has a #nofmt directive and, if so, emits its
// original source text (preserving formatting). Returns true when the form was
// handled; the caller is responsible for any trailing newline.
func (f *Formatter) handleNoFmtForm(form Node) bool {
	if !f.hasNoFmtComment(form) {
		return false
	}
	orig := f.getOriginalSource(form)
	if orig == "" {
		return false
	}
	f.emitCommentsForNode(form)
	f.writeIndent()
	f.writeOriginalSource(form, orig)
	fullLoc := form.GetSourceLocation()
	if fullLoc != nil && fullLoc.End != nil {
		f.emitTrailingComment(fullLoc.End.Line)
		f.lastLine = fullLoc.End.Line
	}
	return true
}

// formatDeclForms formats a list of declaration forms with blank-line
// separation and comment handling. It is used for module, object, and
// interface bodies.
func (f *Formatter) formatDeclForms(forms []Node) {
	f.resetLastLineForForms(forms)
	for i, form := range forms {
		if i > 0 && f.needsBlankLineBetween(forms[i-1], form) {
			f.newline()
			if loc := form.GetSourceLocation(); loc != nil && loc.Line > 0 {
				f.lastLine = loc.Line - 1
			}
		}
		if f.handleNoFmtForm(form) {
			f.newline()
			continue
		}
		f.emitCommentsForNode(form)
		f.writeIndent()
		f.formatNode(form)
		f.finishForm(form)
		f.newline()
	}
}

// estimateLength estimates how long a node would be if rendered on one line
func (f *Formatter) estimateLength(node Node) int {
	// Measuring is a trial too, so nothing within it trial-renders again
	// (see renderInline).
	temp := &Formatter{inTrial: true}
	temp.formatNodeInline(node)
	return len(temp.buf.String())
}

func (f *Formatter) formatNode(node Node) {
	// Check for #nofmt comment - if present, emit original source
	if f.hasNoFmtComment(node) {
		orig := f.getOriginalSource(node)
		if orig != "" {
			f.writeOriginalSource(node, orig)
			return
		}
	}

	switch n := node.(type) {
	case *FileBlock:
		f.formatFileBlock(n)
	case *ObjectDecl:
		f.formatObjectDecl(n)
	case *unionAlternativeForm:
		f.formatUnionAlternative(n.ObjectDecl)
	case *ExtendDecl:
		f.formatExtendDecl(n)
	case *InterfaceDecl:
		f.formatInterfaceDecl(n)
	case *UnionDecl:
		f.formatUnionDecl(n)
	case *FragmentDecl:
		f.formatFragmentDecl(n)
	case *EnumDecl:
		f.formatEnumDecl(n)
	case *ScalarDecl:
		f.formatScalarDecl(n)
	case *FieldDecl:
		f.formatFieldDecl(n)
	case *FunDecl:
		f.formatFunDecl(n)
	case *DirectiveDecl:
		f.formatDirectiveDecl(n)
	case *NewConstructorDecl:
		f.formatNewConstructorDecl(n)
	case *SelfBlockDecl:
		f.formatSelfBlockDecl(n)
	case *ImportDecl:
		f.formatImportDecl(n)
	case *Block:
		f.formatBlock(n)
	case *FunCall:
		f.formatFunCall(n, false)
	case *Select:
		f.formatSelect(n, false)
	case *Symbol:
		f.formatSymbol(n)
	case *String:
		f.formatString(n)
	case *Template:
		f.formatTemplate(n)
	case *Int:
		f.formatInt(n)
	case *Float:
		f.formatFloat(n)
	case *Boolean:
		f.formatBoolean(n)
	case *Null:
		f.write("null")
	case *SelfKeyword:
		f.write("self")
	case *List:
		f.formatList(n)
	case *MapLiteral:
		f.formatMap(n)
	case *ObjectLiteral:
		f.formatObject(n)
	case *RescueExpr:
		f.formatRescueExpr(n)
	case *Raise:
		f.formatRaise(n)
	case *Emit:
		f.write("emit ")
		f.formatNode(n.Value)
	case *HandleExpr:
		f.formatHandleExpr(n)
	case *Return:
		f.formatReturn(n)
	case *Conditional:
		f.formatConditional(n)
	case *Case:
		f.formatCase(n)
	case *Break:
		f.formatBreak(n)
	case *Continue:
		f.formatContinue(n)
	case *Reassignment:
		f.formatReassignment(n)
	case *TypeHint:
		f.formatTypeHint(n)
	case *Index:
		f.formatIndex(n)
	case *ObjectSelection:
		f.formatObjectSelection(n)
	case *DotApply:
		f.formatDotApply(n)
	case *BlockArg:
		f.formatBlockArg(n)
	case *Default:
		f.formatBinaryOp(n.Left, n.Right, "??")
	case *LogicalOr:
		f.formatLogicalOp(n, n.Left, n.Right, "or")
	case *LogicalAnd:
		f.formatLogicalOp(n, n.Left, n.Right, "and")
	case *Equality:
		f.formatBinaryOp(n.Left, n.Right, "==")
	case *UnaryNegation:
		f.formatUnaryNegation(n)
	case *UnaryMinus:
		f.formatUnaryMinus(n)
	case *NonNullAssert:
		f.formatNonNullAssert(n)
	case *FunctionRef:
		f.formatFunctionRef(n)
	case *Addition:
		f.formatBinaryOp(n.Left, n.Right, "+")
	case *Subtraction:
		f.formatBinaryOp(n.Left, n.Right, "-")
	case *Multiplication:
		f.formatBinaryOp(n.Left, n.Right, "*")
	case *Division:
		f.formatBinaryOp(n.Left, n.Right, "/")
	case *Modulo:
		f.formatBinaryOp(n.Left, n.Right, "%")
	case *LessThan:
		f.formatBinaryOp(n.Left, n.Right, "<")
	case *LessThanEqual:
		f.formatBinaryOp(n.Left, n.Right, "<=")
	case *GreaterThan:
		f.formatBinaryOp(n.Left, n.Right, ">")
	case *GreaterThanEqual:
		f.formatBinaryOp(n.Left, n.Right, ">=")
	case *Inequality:
		f.formatBinaryOp(n.Left, n.Right, "!=")
	case *Grouped:
		f.formatGrouped(n)
	case *Coerce:
		// Inference wraps checked values in Coerce; it isn't syntax, so an
		// inferred tree (in a diagnostic, say) prints as its source.
		f.formatNode(n.Expr)
	default:
		// Fallback for unknown node types
		f.write(fmt.Sprintf("/* unknown node type: %T */", node))
	}
}

// formatNodeInline formats a node without any newlines (for length estimation)
func (f *Formatter) formatNodeInline(node Node) {
	switch n := node.(type) {
	case *FunCall:
		f.formatFunCallInline(n)
	case *Select:
		f.formatSelectInline(n)
	case *List:
		f.formatListInline(n)
	case *MapLiteral:
		f.formatMapInline(n)
	case *ObjectLiteral:
		f.formatObjectInline(n)
	default:
		f.formatNode(node)
	}
}

// sortImports sorts import declarations in-place within a module block.
// Imports are sorted alphabetically by their source/name while preserving
// their position relative to non-import forms.
func (f *Formatter) sortImports(m *FileBlock) {
	// Find the range of consecutive imports at the start (after any leading non-imports)
	// Actually, collect all imports and their indices, then sort and put back
	var importIndices []int
	var imports []*ImportDecl
	for i, form := range m.Forms {
		if imp, ok := form.(*ImportDecl); ok {
			importIndices = append(importIndices, i)
			imports = append(imports, imp)
		}
	}
	if len(imports) <= 1 {
		return
	}

	sort.SliceStable(imports, func(i, j int) bool {
		return importSortKey(imports[i]) < importSortKey(imports[j])
	})

	for i, idx := range importIndices {
		m.Forms[idx] = imports[i]
	}
}

// importSortKey returns the string to sort an import by
func importSortKey(imp *ImportDecl) string {
	if imp.Name != nil {
		return imp.Name.Name
	}
	return ""
}

func (f *Formatter) formatFileBlock(m *FileBlock) {
	// Sort imports: collect them, sort, and reorder in the forms slice
	if !f.preserveImports {
		f.sortImports(m)
	}
	f.formatDeclForms(writtenForms(m.Forms))
}

// needsBlankLineBetween determines if a blank line should separate two forms
func (f *Formatter) needsBlankLineBetween(prev, next Node) bool {
	// Preserve blank lines from original source
	if f.hadBlankLineBetween(prev, next) {
		return true
	}

	// Always add blank line after imports when followed by non-import
	if isImport(prev) && !isImport(next) {
		return true
	}

	// No blank line between consecutive imports
	if isImport(prev) && isImport(next) {
		return false
	}

	// Always add blank line before/after multi-line type declarations
	if f.isTypeDecl(prev) || f.isTypeDecl(next) {
		return true
	}

	// Always add blank line before/after directive declarations
	if isDirectiveDecl(prev) || isDirectiveDecl(next) {
		return true
	}

	// Always add blank line before/after function definitions
	if isFunctionDef(prev) || isFunctionDef(next) {
		return true
	}

	// No blank line between consecutive asserts
	if isAssert(prev) && isAssert(next) {
		return false
	}

	// No blank line between simple field assignments
	if isSimpleAssignment(prev) && isSimpleAssignment(next) {
		return false
	}

	// Default: no blank line
	return false
}

// hadBlankLineBetween checks if there was a blank line between two nodes in the original source
// (not counting comment lines - those are handled by comment emission)
func (f *Formatter) hadBlankLineBetween(prev, next Node) bool {
	prevEnd := nodeEndLine(prev)
	nextLoc := next.GetSourceLocation()
	if prevEnd <= 0 || nextLoc == nil || nextLoc.Line <= 0 {
		return false
	}

	// Count how many lines between prev end and next start are comments
	commentLines := 0
	for _, c := range f.comments {
		if c.Line > prevEnd && c.Line < nextLoc.Line && !c.IsTrailing {
			commentLines++
		}
	}

	// There's a blank line if there's more than 1 line gap after accounting for comments
	gap := nextLoc.Line - prevEnd - 1 // lines between prev and next
	return gap > commentLines
}

// nodeEndLine returns the last line of a node (using End if available, otherwise start line)
func nodeEndLine(node Node) int {
	// Use nodeFullLocation first to get the full span (e.g., FieldDecl.Loc includes the
	// value block, whereas nodeLocation returns just the name location). This prevents
	// hadBlankLineBetween from seeing a false gap when a form expands to multiline.
	loc := node.GetSourceLocation()
	if loc == nil {
		return 0
	}
	if loc.End != nil {
		return loc.End.Line
	}
	return loc.Line
}

// nodeStartLine returns the lexical start of an expression. Chain nodes store
// the location of their suffix, so walk back to the receiver for their true
// start line.
func nodeStartLine(node Node) int {
	switch n := node.(type) {
	case *FunCall:
		return nodeStartLine(n.Fun)
	case *Select:
		if n.Receiver != nil {
			return nodeStartLine(n.Receiver)
		}
	case *DotApply:
		return nodeStartLine(n.Receiver)
	case *ObjectSelection:
		if n.Receiver != nil {
			return nodeStartLine(n.Receiver)
		}
	case *Index:
		return nodeStartLine(n.Receiver)
	}
	if loc := node.GetSourceLocation(); loc != nil {
		return loc.Line
	}
	return 0
}

// isTypeDecl reports whether node is a declaration laid out over several
// lines, which gets blank lines around it. A one-line declaration (a bare
// scalar, an undocumented type whose body fits on its line) reads as a
// simple one, keeping the blank lines written around it.
func (f *Formatter) isTypeDecl(node Node) bool {
	switch n := node.(type) {
	case *ObjectDecl:
		if len(n.Value.Forms) > 0 && wasMultiline(n.Value) {
			return true
		}
		return f.spansLines(n)
	case *ExtendDecl:
		if len(n.Value.Forms) > 0 && wasMultiline(n.Value) {
			return true
		}
		return f.spansLines(n)
	case *InterfaceDecl:
		if len(n.Value.Forms) > 0 && wasMultiline(n.Value) {
			return true
		}
		return f.spansLines(n)
	case *UnionDecl, *unionAlternativeForm:
		return f.spansLines(n)
	case *ScalarDecl:
		// Only body-bearing scalars format like type declarations; a bare
		// `scalar Name` reads as a simple one-line declaration.
		return n.Value != nil
	default:
		return false
	}
}

// spansLines reports whether node, a declaration, prints over several lines,
// docs and prefix directives included, by printing it where it would go.
// Comments still pending above node belong before it, not in it, so the
// trial leaves them out.
func (f *Formatter) spansLines(node Node) bool {
	t := f.trial(node, 0)
	t.inTrial = false
	if start := nodeStartLine(node); start > 0 {
		t.comments = slices.DeleteFunc(t.comments, func(c Comment) bool {
			return c.Line < start
		})
	}
	t.writeIndent()
	t.formatNode(node)
	return strings.Contains(strings.TrimRight(t.buf.String(), "\n"), "\n")
}

// inlineDeclBody reports whether the body of the type or interface name prints
// on one line, as any block's does (see formatBlockContents): when it is empty,
// or was written on one line and all its forms render on it, its `{` at column
// col, within maxLineLength. A comment on a line after the name's, before the
// brace or in an empty body, needs a line of its own there.
func (f *Formatter) inlineDeclBody(name *Symbol, b *Block, col int) bool {
	if b == nil {
		return false
	}
	if b.Loc != nil && b.Loc.End != nil {
		first, end := b.Loc.Line+1, b.Loc.Line
		if name.Loc != nil {
			first = name.Loc.Line + 1
		}
		if len(b.Forms) == 0 {
			end = b.Loc.End.Line
		}
		// Look for comments in the source, not those pending: this is asked
		// again once they are printed (see isTypeDecl).
		for line := first; line < end; line++ {
			if _, ok := f.commentMap[line]; ok {
				return false
			}
		}
	}
	if len(b.Forms) == 0 {
		return true
	}
	if wasMultiline(b) {
		return false
	}
	col += len("{ ")
	for i, form := range b.Forms {
		if i > 0 {
			col += len("; ")
		}
		if f.isMultilineNode(form) {
			return false
		}
		width, ok := f.renderInline(form, col)
		if !ok {
			return false
		}
		col += width
	}
	return col+len(" }") <= maxLineLength
}

func isDirectiveDecl(node Node) bool {
	_, ok := node.(*DirectiveDecl)
	return ok
}

func isImport(node Node) bool {
	_, ok := node.(*ImportDecl)
	return ok
}

func isAssert(node Node) bool {
	call, ok := node.(*FunCall)
	if !ok {
		return false
	}
	sym, ok := call.Fun.(*Symbol)
	if !ok {
		return false
	}
	return sym.Name == "assert"
}

func isFunctionDef(node Node) bool {
	if _, ok := node.(*NewConstructorDecl); ok {
		return true
	}
	field, ok := node.(*FieldDecl)
	if !ok {
		return false
	}
	// Check if the value is a FunDecl (function with args/body)
	if _, ok := field.Value.(*FunDecl); ok {
		return true
	}
	// A typed block default (`foo: T = { ... }`) is a value, not a function,
	// but is laid out like one: blank lines around it.
	if _, ok := field.Value.(*Block); ok {
		return field.Type_ != nil
	}
	return false
}

func isSimpleAssignment(node Node) bool {
	field, ok := node.(*FieldDecl)
	if !ok {
		return false
	}
	// Simple assignment: has a value that's not a block, or no type annotation with a block
	if field.Value == nil {
		return false
	}
	if _, ok := field.Value.(*Block); ok {
		// A typed block default is laid out like a function (see
		// isFunctionDef).
		return field.Type_ == nil
	}
	// Non-block value is a simple assignment
	return true
}

func (f *Formatter) formatObjectDecl(c *ObjectDecl) {
	f.formatObjectHeader(c, "type "+f.ident(c.Name.Name))
	f.formatTypeBody(c.Name, c.Value, c.Loc)
}

// formatObjectHeader writes what comes before the body of c, a type declared
// with the given words, its name included.
func (f *Formatter) formatObjectHeader(c *ObjectDecl, name string) {
	// Doc string
	if c.DocString != "" {
		f.formatDocString(c.DocString)
	}

	// Prefix directives
	for _, d := range c.Directives {
		if d.Loc != nil && c.Name.Loc != nil && d.Loc.Line < c.Name.Loc.Line {
			f.formatDirectiveApplication(d)
			f.emitTrailingComment(d.Loc.Line)
			f.newline()
			f.writeIndent()
		}
	}

	f.write(name)
	f.write(formatTypeParams(c.TypeParams))

	// Implements clause
	if len(c.Implements) > 0 {
		f.write(" implements ")
		for i, impl := range c.Implements {
			if i > 0 {
				f.write(" & ")
			}
			f.formatTypeRef(impl, typeRefArgs(c.ImplementsArgs, i))
		}
	}

	// Suffix directives (on same line)
	for _, d := range c.Directives {
		if d.Loc == nil || c.Name.Loc == nil || d.Loc.Line >= c.Name.Loc.Line {
			f.write(" ")
			f.formatDirectiveApplication(d)
		}
	}
}

// formatExtendDecl writes `extend type Bag[a: Ordered!] { ... }`.
func (f *Formatter) formatExtendDecl(d *ExtendDecl) {
	if d.DocString != "" {
		f.formatDocString(d.DocString)
	}
	f.write("extend type ")
	f.write(f.ident(d.Name.Name))
	if len(d.List) > 0 {
		f.write("[")
		for i, a := range d.List {
			if i > 0 {
				f.write(", ")
			}
			if a.Param != nil {
				f.write(a.Param.String())
			} else {
				f.formatTypeNode(a.Type)
			}
		}
		f.write("]")
	}
	f.formatTypeBody(d.Name, d.Value, d.Loc)
}

// formatTypeBody writes the body of the declaration at loc of the type name.
func (f *Formatter) formatTypeBody(name *Symbol, body *Block, loc *SourceLocation) {
	body = writtenBlock(body)
	if f.inlineDeclBody(name, body, f.col+len(" ")) {
		f.write(" ")
		f.formatBlock(body)
		if loc != nil && loc.End != nil {
			f.emitTrailingComment(loc.End.Line)
		}
		return
	}

	f.write(" {")
	// Emit trailing comment on the "type Foo {" line before the newline
	if name.Loc != nil {
		f.nl(name.Loc.Line)
	} else {
		f.newline()
	}

	// Format block contents with blank lines between function definitions
	f.indented(func() {
		f.emitOpeningLineComments(name, body)
		f.formatDeclForms(body.Forms)

		// Emit any remaining comments inside the body (before closing brace)
		if body.Loc != nil && body.Loc.End != nil {
			f.emitCommentsBeforeClose(body.Loc.End.Line)
		}
	})

	f.writeIndent()
	f.write("}")
	// Emit trailing comment on closing brace line
	if loc != nil && loc.End != nil {
		f.emitTrailingComment(loc.End.Line)
	}
}

func (f *Formatter) formatSelfBlockDecl(n *SelfBlockDecl) {
	f.write("self ")
	f.formatBlock(n.BodyBlock)
}

func (f *Formatter) formatNewConstructorDecl(n *NewConstructorDecl) {
	if n.DocString != "" {
		f.formatDocString(n.DocString)
	}

	if len(n.Args) > 0 || n.BlockParam != nil {
		f.write("new(")
		f.formatFunctionArgs(n.Args, n.BlockParam, locLine(n.Loc))
		f.write(") ")
	} else {
		f.write("new ")
	}
	f.formatBlock(n.BodyBlock)
}

func (f *Formatter) formatInterfaceDecl(i *InterfaceDecl) {
	if i.DocString != "" {
		f.formatDocString(i.DocString)
	}

	f.write("interface ")
	f.write(f.ident(i.Name.Name))
	f.write(formatTypeParams(i.TypeParams))

	if len(i.Implements) > 0 {
		f.write(" implements ")
		for idx, impl := range i.Implements {
			if idx > 0 {
				f.write(" & ")
			}
			f.formatTypeRef(impl, typeRefArgs(i.ImplementsArgs, idx))
		}
	}

	f.formatTypeBody(i.Name, i.Value, i.Loc)
}

func (f *Formatter) formatUnionDecl(u *UnionDecl) {
	if u.DocString != "" {
		f.formatDocString(u.DocString)
	}

	f.write("union ")
	f.write(f.ident(u.Name.Name))
	f.write(formatTypeParams(u.TypeParams))
	if u.Declared != nil {
		body := &Block{Loc: u.Declared.Loc}
		for _, t := range u.Declared.Types {
			body.Forms = append(body.Forms, &unionAlternativeForm{t})
		}
		f.formatTypeBody(u.Name, body, u.Loc)
		return
	}
	f.write(" = ")
	for i, member := range u.Members {
		if i > 0 {
			f.write(" | ")
		}
		f.formatTypeRef(member, typeRefArgs(u.MemberArgs, i))
	}
}

// unionAlternativeForm is a type declared in the body of a union, which is
// written there without `type`, and without braces if it was.
type unionAlternativeForm struct{ *ObjectDecl }

func (f *Formatter) formatUnionAlternative(t *ObjectDecl) {
	name := f.ident(t.Name.Name)
	if !hasBraces(t) {
		f.formatObjectHeader(t, name)
		return
	}
	if name == "new" {
		// Bare, it would read as a constructor.
		name = "$new"
	}
	f.formatObjectHeader(t, name)
	f.formatTypeBody(t.Name, t.Value, t.Loc)
}

// formatTypeRef writes a type a declaration names, with its type arguments
// if any: `Container[a]`.
func (f *Formatter) formatTypeRef(name *Symbol, args []TypeNode) {
	f.write(f.ident(name.Name))
	if len(args) == 0 {
		return
	}
	f.write("[")
	for i, a := range args {
		if i > 0 {
			f.write(", ")
		}
		f.formatTypeNode(a)
	}
	f.write("]")
}

func (f *Formatter) formatEnumDecl(e *EnumDecl) {
	if e.DocString != "" {
		f.formatDocString(e.DocString)
	}

	f.write("enum ")
	f.write(f.ident(e.Name.Name))

	// Check if enum was originally on a single line
	singleLine := e.Loc != nil && (e.Loc.End == nil || e.Loc.End.Line == e.Loc.Line)

	if singleLine {
		f.write(" { ")
		for i, val := range e.Values {
			if i > 0 {
				f.write(" ")
			}
			f.write(val.Name)
		}
		f.write(" }")
	} else {
		f.write(" {")
		if e.Loc != nil {
			f.nl(e.Loc.Line)
		} else {
			f.newline()
		}

		f.indented(func() {
			// The opening brace may have been on a line after the name's.
			if e.Name.Loc != nil && len(e.Values) > 0 && e.Values[0].Loc != nil {
				f.emitCommentLines(e.Name.Loc.Line+1, e.Values[0].Loc.Line-1)
			}
			for _, val := range e.Values {
				// Emit comments for this enum value
				if val.Loc != nil {
					f.emitCommentsBeforeNode(val.Loc.Line, false)
					f.lastLine = val.Loc.Line
				}
				f.writeIndent()
				f.write(val.Name)
				f.newline()
			}
		})

		f.writeIndent()
		f.write("}")
		// Emit trailing comment on closing brace line
		if e.Loc != nil && e.Loc.End != nil {
			f.emitTrailingComment(e.Loc.End.Line)
		}
	}
}

func (f *Formatter) formatScalarDecl(s *ScalarDecl) {
	if s.DocString != "" {
		f.formatDocString(s.DocString)
	}

	// Prefix directives
	for _, d := range s.Directives {
		if d.Loc != nil && s.Name.Loc != nil && d.Loc.Line < s.Name.Loc.Line {
			f.formatDirectiveApplication(d)
			f.emitTrailingComment(d.Loc.Line)
			f.newline()
			f.writeIndent()
		}
	}

	f.write("scalar ")
	f.write(f.ident(s.Name.Name))

	// Suffix directives (on same line)
	for _, d := range s.Directives {
		if d.Loc == nil || s.Name.Loc == nil || d.Loc.Line >= s.Name.Loc.Line {
			f.write(" ")
			f.formatDirectiveApplication(d)
		}
	}

	if s.Value == nil {
		return
	}

	f.write(" {")
	if s.Name.Loc != nil {
		f.nl(s.Name.Loc.Line)
	} else {
		f.newline()
	}

	f.indented(func() {
		f.emitOpeningLineComments(s.Name, s.Value)
		f.formatDeclForms(writtenForms(s.Value.Forms))
		if s.Value.Loc != nil && s.Value.Loc.End != nil {
			f.emitCommentsBeforeClose(s.Value.Loc.End.Line)
		}
	})

	f.writeIndent()
	f.write("}")
	if s.Loc != nil && s.Loc.End != nil {
		f.emitTrailingComment(s.Loc.End.Line)
	}
}

// wereSuffixDirectivesMultiline checks if suffix directives were originally on
// separate lines from the preceding content (identified by precedingLine).
func wereSuffixDirectivesMultiline(directives []*DirectiveApplication, precedingLine int) bool {
	for _, d := range directives {
		if d.IsPrefix {
			continue
		}
		if d.Loc != nil && d.Loc.Line > precedingLine {
			return true
		}
	}
	return false
}

// formatSuffixDirectives emits suffix directives, preserving multiline layout
// when the directives were originally on separate lines. precedingLine is the
// source line of the content that appeared before the directives.
func (f *Formatter) formatSuffixDirectives(directives []*DirectiveApplication, precedingLine int) {
	multiline := wereSuffixDirectivesMultiline(directives, precedingLine)
	if multiline {
		f.indent++
		defer func() { f.indent-- }()
	}
	prevLine := precedingLine
	for _, d := range directives {
		if d.IsPrefix {
			continue
		}
		if multiline && d.Loc != nil && d.Loc.Line > prevLine {
			f.newline()
			f.writeIndent()
		} else {
			f.write(" ")
		}
		f.formatDirectiveApplication(d)
		if d.Loc != nil {
			prevLine = d.Loc.Line
		}
	}
}

func (f *Formatter) formatFieldDecl(s *FieldDecl) {
	// Doc string
	if s.DocString != "" {
		f.formatDocString(s.DocString)
	}

	// Prefix directives
	prevDirectiveLine := 0
	for _, d := range s.Directives {
		if d.IsPrefix {
			if prevDirectiveLine > 0 {
				if d.Loc != nil && d.Loc.Line > prevDirectiveLine {
					// Directive on a new line
					f.newline()
					f.writeIndent()
				} else {
					// Directive on same line as previous
					f.write(" ")
				}
			}
			f.formatDirectiveApplication(d)
			if d.Loc != nil {
				f.emitTrailingComment(d.Loc.Line)
				prevDirectiveLine = d.Loc.Line
			}
		}
	}
	// If last prefix directive was on a different line than the name, newline; otherwise space
	if prevDirectiveLine > 0 {
		if s.Name.Loc != nil && s.Name.Loc.Line > prevDirectiveLine {
			f.newline()
			f.writeIndent()
		} else {
			f.write(" ")
		}
	}

	// Visibility. Public is the default and is left implicit, except on the
	// bare `name = value` form (no type annotation), which would re-parse as a
	// reassignment without an explicit keyword. `let` always marks private.
	switch s.Visibility {
	case PublicVisibility:
		if s.Type_ == nil {
			f.write("pub ")
		}
	case PrivateVisibility:
		f.write("let ")
	}

	if s.BlockField {
		f.write("&")
	}
	f.write(f.ident(s.Name.Name))

	// Determine the source line of the name for directive multiline detection
	nameLine := 0
	if s.Name.Loc != nil {
		nameLine = s.Name.Loc.Line
	}

	// Check if this is a function declaration
	if funDecl, ok := s.Value.(*FunDecl); ok {
		f.formatFunDeclSignature(funDecl, nameLine)
		return
	}

	// A member header's type parameters: name[a: Ordered](...): T
	f.write(formatTypeParams(s.TypeParams))

	// Type annotation
	if ft, ok := s.Type_.(FunTypeNode); ok && s.BlockField {
		// &name(args): ret, its arguments laid out as a method's are.
		if len(ft.Args) > 0 {
			regular, block := splitBlockParams(ft.Args)
			f.write("(")
			f.formatFunctionArgs(regular, block, nameLine)
			f.write(")")
		}
		f.write(": ")
		f.formatTypeNode(ft.Ret)

		// Suffix directives follow the signature, on whichever line it ends. A
		// default block opens on the line of its `=`.
		f.formatSuffixDirectives(s.Directives, max(nameLine, typeNodeLine(ft.Ret)))
		if s.Value != nil {
			f.write(" = ")
			f.formatNode(s.Value)
		}
		return
	} else if s.Type_ != nil {
		// For FunTypeNode with args, output as method signature: name(args): ret
		// For other types or FunTypeNode without args, output as: name: type
		if ft, ok := s.Type_.(FunTypeNode); ok && len(ft.Args) > 0 {
			// The trailing block parameter goes last, as in a declaration
			// with a body (see formatFunctionArgs).
			ordered := ft.Args
			if regular, block := splitBlockParams(ft.Args); block != nil {
				ordered = append(regular, block)
			}
			f.write("(")
			for i, arg := range ordered {
				if i > 0 {
					f.write(", ")
				}
				if arg.IsBlockParam {
					f.write("&")
					f.write(f.ident(arg.Name.Name))
					if funType, ok := arg.Type_.(FunTypeNode); ok {
						f.formatBlockParamType(funType)
					} else {
						f.write(": ")
						f.formatTypeNode(arg.Type_)
					}
					if arg.Value != nil {
						f.write(" = ")
						f.formatNode(arg.Value)
					}
					continue
				}
				f.write(f.ident(arg.Name.Name))
				f.write(": ")
				f.formatTypeNode(arg.Type_)
			}
			f.write("): ")
			f.formatTypeNode(ft.Ret)
			f.formatEmitsRow(ft.Emits)
		} else {
			f.write(": ")
			f.formatTypeNode(s.Type_)
			if ft, ok := s.Type_.(FunTypeNode); ok {
				f.formatEmitsRow(ft.Emits)
			}
		}
	}

	// Value and suffix directives - placement depends on value type
	if s.Value != nil {
		if block, ok := s.Value.(*Block); ok {
			// Block value: suffix directives come before the block
			// (pub foo: Type @directive = { ... }). Always keep the `=`:
			// `foo: Type { ... }` without it is a computed field (a FunDecl,
			// handled above), evaluated on every read rather than once.
			f.formatSuffixDirectives(s.Directives, nameLine)
			f.write(" = {")
			f.formatBlockContents(block)
			f.write("}")
		} else {
			// Non-block value: suffix directives come before the default value,
			// matching the grammar (Type <directives> = value).
			// pub foo: Type @directive = value OR pub foo @directive = value
			f.formatSuffixDirectives(s.Directives, nameLine)
			valuePrecedingLine := nameLine
			if typeLine := typeNodeLine(s.Type_); typeLine > valuePrecedingLine {
				valuePrecedingLine = typeLine
			}
			for _, directive := range s.Directives {
				if !directive.IsPrefix && nodeEndLine(directive) > valuePrecedingLine {
					valuePrecedingLine = nodeEndLine(directive)
				}
			}
			valueLine := nodeStartLine(s.Value)
			if valuePrecedingLine > 0 && valueLine > valuePrecedingLine {
				f.write(" =")
				f.newline()
				f.indented(func() {
					f.writeIndent()
					f.formatNode(s.Value)
				})
			} else {
				f.write(" = ")
				f.formatNode(s.Value)
			}
		}
	} else {
		// No value - just type with suffix directives
		// pub foo: Type @directive
		f.formatSuffixDirectives(s.Directives, nameLine)
	}
}

func (f *Formatter) formatFunDecl(fn *FunDecl) {
	// This is typically called via FieldDecl, but handle standalone case
	nameLine := 0
	if fn.Loc != nil {
		nameLine = fn.Loc.Line
	}
	f.formatFunDeclSignature(fn, nameLine)
}

func (f *Formatter) formatFunDeclSignature(fn *FunDecl, fieldNameLine int) {
	f.write(formatTypeParams(fn.TypeParams))

	// Arguments. Multiline detection anchors on the name's line, not fn.Loc —
	// a multi-line prefix directive puts the decl's start lines above the
	// signature itself.
	if len(fn.Args) > 0 || fn.BlockParam != nil {
		f.write("(")
		parentLine := fieldNameLine
		if parentLine == 0 {
			parentLine = locLine(fn.Loc)
		}
		f.formatFunctionArgs(fn.Args, fn.BlockParam, parentLine)
		f.write(")")
	}

	// Return type
	if fn.Ret != nil {
		f.write(": ")
		f.formatTypeNode(fn.Ret)
	}
	f.formatEmitsRow(fn.Emits)

	// Directives (only suffix; prefix directives are emitted by formatFieldDecl)
	// When args are multiline, the closing "): Type @directive" is on a later
	// line than fieldNameLine. Compute the line of the closing paren / return
	// type so that directives on the same line aren't forced onto a new line.
	directivePrecedingLine := fieldNameLine
	if fn.Ret != nil {
		if retLine := typeNodeLine(fn.Ret); retLine > directivePrecedingLine {
			directivePrecedingLine = retLine
		}
	}
	if directivePrecedingLine == fieldNameLine {
		// No return type or return type on same line as name — check last arg
		lastArg := fn.BlockParam
		if lastArg == nil && len(fn.Args) > 0 {
			lastArg = fn.Args[len(fn.Args)-1]
		}
		if lastArg != nil {
			if argEnd := nodeEndLine(lastArg); argEnd > directivePrecedingLine {
				// The closing paren is on or after the last arg's line
				directivePrecedingLine = argEnd
			}
		}
	}
	f.formatSuffixDirectives(fn.Directives, directivePrecedingLine)

	// Body
	if fn.FunctionBase.Body != nil {
		if block, ok := fn.FunctionBase.Body.(*Block); ok {
			f.write(" {")
			f.formatBlockContents(block)
			f.write("}")
		} else {
			f.write(" {")
			if fn.Loc != nil {
				f.nl(fn.Loc.Line)
			} else {
				f.newline()
			}
			f.indented(func() {
				f.writeIndent()
				f.formatNode(fn.FunctionBase.Body)
				f.newline()
			})
			f.writeIndent()
			f.write("}")
		}
	}
}

// locLine returns a location's line, or 0 when unknown.
func locLine(loc *SourceLocation) int {
	if loc == nil {
		return 0
	}
	return loc.Line
}

func (f *Formatter) formatFunctionArgs(args []*FieldDecl, blockParam *FieldDecl, parentLine int) {
	// Check if any arg has a docstring - if so, force multiline
	hasDocString := false
	for _, arg := range args {
		if arg.DocString != "" {
			hasDocString = true
			break
		}
	}
	if blockParam != nil && blockParam.DocString != "" {
		hasDocString = true
	}

	// Check if args were originally on multiple lines
	wasMultiline := false
	// If the first arg is on a different line than the parent declaration, it's multiline
	if parentLine > 0 && len(args) > 0 {
		firstArgLoc := args[0].GetSourceLocation()
		if firstArgLoc != nil && firstArgLoc.Line > parentLine {
			wasMultiline = true
		}
	}
	// Also check if any arg starts on a different line than a previous arg
	for i := 1; i < len(args); i++ {
		prevLoc := args[i-1].GetSourceLocation()
		currLoc := args[i].GetSourceLocation()
		if prevLoc != nil && currLoc != nil && currLoc.Line > prevLoc.Line {
			wasMultiline = true
			break
		}
	}
	// Also check block param
	if !wasMultiline && blockParam != nil && len(args) > 0 {
		lastArgLoc := args[len(args)-1].GetSourceLocation()
		blockParamLoc := blockParam.GetSourceLocation()
		if lastArgLoc != nil && blockParamLoc != nil && blockParamLoc.Line > lastArgLoc.Line {
			wasMultiline = true
		}
	}

	// Estimate total length
	totalLen := 0
	for i, arg := range args {
		if i > 0 {
			totalLen += 2 // ", "
		}
		totalLen += f.estimateArgLength(arg)
	}
	if blockParam != nil {
		if len(args) > 0 {
			totalLen += 2
		}
		totalLen += f.estimateArgLength(blockParam)
	}

	multiline := hasDocString || wasMultiline || f.col+totalLen > maxLineLength

	if multiline {
		f.newline()
		// Arguments start a nested list at the declaration line. In particular,
		// don't let a prefix directive's line make the first argument look like
		// it was separated from the opening parenthesis by a blank line.
		if parentLine > 0 {
			f.lastLine = parentLine
		}
		// The trailing block parameter moves to the end of the list; where
		// it was, the args around it are as close as they were to it.
		// Its comments go with it.
		movedFrom := 0
		if blockParam != nil {
			movedFrom = nodeEffectiveStartLine(blockParam)
		}
		movedTo := movedFrom
		if blockParam != nil && blockParam.Loc != nil && blockParam.Loc.End != nil {
			movedTo = blockParam.Loc.End.Line
		}
		// The comments above it, and those within it (in a default block),
		// which formatting it emits.
		var moved, within []Comment
		f.indented(func() {
			for _, arg := range args {
				if movedFrom > f.lastLine && movedFrom < nodeEffectiveStartLine(arg) {
					var rest []Comment
					for _, c := range f.comments {
						switch {
						case c.Line > f.lastLine && c.Line < movedFrom && !c.IsTrailing && !f.emittedComments[c.Line]:
							moved = append(moved, c)
							f.emittedComments[c.Line] = true
						case c.Line >= movedFrom && c.Line <= movedTo:
							within = append(within, c)
						default:
							rest = append(rest, c)
						}
					}
					f.comments = rest
					f.lastLine = movedTo
				}
				f.emitCommentsForNode(arg)
				f.writeIndent()
				f.formatArgDecl(arg)
				f.write(",")
				f.newline()
			}
			if blockParam != nil {
				for _, c := range moved {
					f.writeIndent()
					f.write(c.Text)
					f.newline()
				}
				f.comments = append(within, f.comments...)
				f.emitCommentsForNode(blockParam)
				f.writeIndent()
				f.formatArgDecl(blockParam)
				f.write(",")
				f.newline()
			}
		})
		f.writeIndent()
	} else {
		for i, arg := range args {
			if i > 0 {
				f.write(", ")
			}
			f.formatArgDecl(arg)
		}
		if blockParam != nil {
			if len(args) > 0 {
				f.write(", ")
			}
			f.formatArgDecl(blockParam)
		}
	}
}

func (f *Formatter) estimateArgLength(arg *FieldDecl) int {
	length := len(f.ident(arg.Name.Name))
	if arg.IsBlockParam {
		length++ // &
	}
	if arg.Type_ != nil {
		length += 2 + f.estimateTypeLength(arg.Type_)
	}
	if arg.Value != nil {
		length += 3 + f.estimateLength(arg.Value)
	}
	return length
}

func (f *Formatter) formatArgDecl(arg *FieldDecl) {
	// Doc string for arg (only in multiline mode)
	if arg.DocString != "" {
		f.formatDocString(arg.DocString)
	}

	// Prefix directives (those that appeared before the name)
	for _, d := range arg.Directives {
		if d.IsPrefix {
			f.formatDirectiveApplication(d)
			f.write(" ")
		}
	}

	if arg.IsBlockParam {
		f.write("&")
	}
	f.write(f.ident(arg.Name.Name))

	if arg.Type_ != nil {
		// Block params have special syntax: &block(args): ret instead of &block: (args): ret
		if arg.IsBlockParam {
			if funType, ok := arg.Type_.(FunTypeNode); ok {
				f.formatBlockParamType(funType)
			} else {
				f.write(": ")
				f.formatTypeNode(arg.Type_)
			}
		} else {
			f.write(": ")
			f.formatTypeNode(arg.Type_)
		}
	}

	// Suffix directives (those that appeared after the type)
	for _, d := range arg.Directives {
		if !d.IsPrefix {
			f.write(" ")
			f.formatDirectiveApplication(d)
		}
	}

	if arg.Value != nil {
		f.write(" = ")
		f.formatNode(arg.Value)
	}
}

func (f *Formatter) formatBlockParamType(funType FunTypeNode) {
	// Format as (args): retType or just : retType if no args
	if len(funType.Args) > 0 {
		f.write("(")
		if slices.ContainsFunc(funType.Args, func(arg *FieldDecl) bool { return arg.DocString != "" }) {
			regular, block := splitBlockParams(funType.Args)
			f.formatFunctionArgs(regular, block, 0)
		} else {
			for i, arg := range funType.Args {
				if i > 0 {
					f.write(", ")
				}
				f.formatArgDecl(arg)
			}
		}
		f.write(")")
	}
	f.write(": ")
	f.formatTypeNode(funType.Ret)
}

func (f *Formatter) formatDirectiveDecl(d *DirectiveDecl) {
	if d.DocString != "" {
		f.formatDocString(d.DocString)
	}

	f.write("directive @")
	f.write(f.ident(d.Name))

	if len(d.Args) > 0 {
		f.write("(")
		f.formatFunctionArgs(d.Args, nil, 0)
		f.write(")")
	}

	f.write(" on ")
	for i, loc := range d.Locations {
		if i > 0 {
			f.write(" | ")
		}
		f.write(loc.Name)
	}
}

func (f *Formatter) formatImportDecl(i *ImportDecl) {
	f.write("import ")
	f.write(f.ident(i.Name.Name))
}

func (f *Formatter) formatDirectiveApplication(d *DirectiveApplication) {
	f.write("@")
	if d.Scope != nil {
		f.write(d.Scope.Name)
		f.write(".")
	}
	f.write(f.ident(d.Name))

	if len(d.Args) > 0 {
		f.write("(")
		f.formatCallArgs(d.Args, false, 0)
		f.write(")")
	}
}

func (f *Formatter) formatBlock(b *Block) {
	f.write("{")
	f.formatBlockContents(b)
	f.write("}")
}

func (f *Formatter) formatBlockContents(b *Block) {
	b = writtenBlock(b)
	if len(b.Forms) == 0 {
		// Even with no forms, there may be comments inside the block
		if b.Loc != nil && b.Loc.End != nil && f.hasCommentsInBlock(b) {
			f.nl(b.Loc.Line)
			f.indented(func() {
				f.lastLine = b.Loc.Line
				f.emitCommentsBeforeClose(b.Loc.End.Line)
			})
			f.writeIndent()
		}
		return
	}

	// Check if block can be single line (only if no comments and wasn't originally multiline)
	if !wasMultiline(b) && f.canFormatBlockInline(b) {
		// Trial-render all forms, where they would go, to check none
		// produce multiline output
		allInline := true
		col := f.col + len(" ")
		for i, form := range b.Forms {
			if i > 0 {
				col += len("; ")
			}
			width, ok := f.renderInline(form, col)
			if !ok {
				allInline = false
				break
			}
			col += width
		}
		if allInline {
			f.write(" ")
			for i, form := range b.Forms {
				if i > 0 {
					f.write("; ")
				}
				f.formatNode(form)
			}
			f.write(" ")
			return
		}
	}

	// Use nl() to emit any trailing comment on the opening { line
	if b.Loc != nil {
		f.nl(b.Loc.Line)
	} else {
		f.newline()
	}
	f.indented(func() {
		f.resetLastLineForForms(b.Forms)
		for _, form := range b.Forms {
			if f.handleNoFmtForm(form) {
				f.newline()
				continue
			}
			f.emitCommentsForNode(form)
			f.writeIndent()
			f.formatNode(form)
			f.finishForm(form)
			f.newline()
		}

		// Emit comments between last form and closing }
		if b.Loc != nil && b.Loc.End != nil {
			f.emitCommentsBeforeClose(b.Loc.End.Line)
		}
	})
	f.writeIndent()
}

// renderInline trial-renders node starting at column col of the current line,
// reporting whether it renders without breaking onto another line and, if
// so, how wide it is.
//
// Within a trial it renders nothing and reports true: the trial's own output
// shows any line break, and nesting trials would double the work at every
// level.
func (f *Formatter) renderInline(node Node, col int) (int, bool) {
	if f.inTrial {
		return 0, true
	}
	trial := f.trial(node, col)
	trial.formatNode(node)
	out := trial.buf.String()
	if strings.Contains(out, "\n") {
		return 0, false
	}
	return len(out), true
}

// trial returns a formatter for trial renders of node starting at column
// col, which prints like f (same version, re-printing interpolations when
// migrating) but works on copies of the pending comments, so it consumes
// none. Only the comments up to node's last line are copied: rendering node
// can't reach those after it.
func (f *Formatter) trial(node Node, col int) *Formatter {
	pending := f.comments
	if end := nodeEndLine(node); end > 0 {
		n := 0
		for n < len(pending) && pending[n].Line <= end {
			n++
		}
		pending = pending[:n]
	}
	emitted := map[int]bool{}
	for _, c := range pending {
		if f.emittedComments[c.Line] {
			emitted[c.Line] = true
		}
	}
	return &Formatter{
		comments:             slices.Clone(pending),
		source:               f.source,
		commentMap:           f.commentMap,
		emittedComments:      emitted,
		deferredCommentLines: slices.Clone(f.deferredCommentLines),
		afterTrailingComment: f.afterTrailingComment,
		version:              f.version,
		migrating:            f.migrating,
		preserveImports:      f.preserveImports,
		explicitCall:         f.explicitCall,
		indent:               f.indent,
		col:                  col,
		inTrial:              true,
	}
}

// canFormatBlockInline checks if a block's forms can all be rendered inline
func (f *Formatter) canFormatBlockInline(b *Block) bool {
	for _, form := range b.Forms {
		if f.isMultilineNode(form) || f.hasCommentsBeforeNode(form) {
			return false
		}
	}
	// Also reject inlining if there are comments after the last form
	if f.hasCommentsInBlock(b) {
		lastForm := b.Forms[len(b.Forms)-1]
		lastLine := nodeEndLine(lastForm)
		if lastLine == 0 {
			if loc := lastForm.GetSourceLocation(); loc != nil {
				lastLine = loc.Line
			}
		}
		if b.Loc != nil && b.Loc.End != nil && lastLine > 0 {
			for _, c := range f.comments {
				if c.Line > lastLine && c.Line < b.Loc.End.Line && !c.IsTrailing {
					return false
				}
			}
		}
	}
	return true
}

// hasCommentsInBlock checks if there are standalone comments inside a block's line range
func (f *Formatter) hasCommentsInBlock(b *Block) bool {
	if b.Loc == nil || b.Loc.End == nil {
		return false
	}
	for _, c := range f.comments {
		if c.Line > b.Loc.Line && c.Line < b.Loc.End.Line && !c.IsTrailing {
			return true
		}
	}
	return false
}

// hasCommentsBeforeNode checks if there are standalone comments that would precede this node
func (f *Formatter) hasCommentsBeforeNode(node Node) bool {
	if loc := node.GetSourceLocation(); loc != nil && loc.Line > 0 {
		for _, c := range f.comments {
			if c.Line < loc.Line && !c.IsTrailing {
				return true
			}
		}
	}
	return false
}

// wasMultiline checks if a node was originally written across multiple lines
func wasMultiline(node Node) bool {
	loc := node.GetSourceLocation()
	if loc == nil {
		return false
	}

	// Check if node has an explicit end position on a different line
	if loc.End != nil && loc.End.Line > loc.Line {
		return true
	}

	// For blocks, check if any form is on a different line than the block start
	if block, ok := node.(*Block); ok {
		for _, form := range block.Forms {
			if formLoc := form.GetSourceLocation(); formLoc != nil && formLoc.Line != loc.Line {
				return true
			}
		}
	}

	// For function calls, check if args span multiple lines
	if call, ok := node.(*FunCall); ok {
		if len(call.Args) > 0 {
			firstArg := call.Args[0]
			lastArg := call.Args[len(call.Args)-1]
			firstLoc := firstArg.Value.GetSourceLocation()
			lastLoc := lastArg.Value.GetSourceLocation()
			if firstLoc != nil && lastLoc != nil && lastLoc.Line > firstLoc.Line {
				return true
			}
		}
		// Check if block arg is on different line
		if call.BlockArg != nil {
			if argLoc := call.BlockArg.BodyNode.GetSourceLocation(); argLoc != nil && argLoc.Line != loc.Line {
				return true
			}
		}
	}

	// For method chains (Select), check if receiver is on different line
	if sel, ok := node.(*Select); ok && sel.Receiver != nil {
		if recvLoc := sel.Receiver.GetSourceLocation(); recvLoc != nil && recvLoc.Line != loc.Line {
			return true
		}
	}

	return false
}

func (f *Formatter) isMultilineNode(node Node) bool {
	switch n := node.(type) {
	case *Block:
		return true
	case *Conditional:
		return wasMultiline(n)
	case *Case:
		return true
	case *FunCall:
		// Check if it's a chain that should be split
		return f.isChainedCall(n) && f.estimateLength(n) > maxLineLength-f.col
	default:
		return false
	}
}

func (f *Formatter) isChainedCall(node Node) bool {
	switch n := node.(type) {
	case *FunCall:
		if _, ok := n.Fun.(*Select); ok {
			return true
		}
		return f.isChainedCall(n.Fun)
	case *Select:
		return true
	default:
		return false
	}
}

func (f *Formatter) formatCallDirective(d *DirectiveApplication) {
	if d != nil {
		f.write(" ")
		f.formatDirectiveApplication(d)
	}
}

func (f *Formatter) formatFunCall(c *FunCall, forceMultiline bool) {
	// Check if this is a method chain that should be split
	if f.shouldSplitChain(c) {
		f.formatChainedCall(c)
		return
	}

	if f.formatForLoop(c) {
		return
	}

	f.formatNode(c.Fun)

	// Format arguments
	if len(c.Args) > 0 {
		f.write("(")
		// Use the opening paren's line for arg splitting decisions. For method
		// calls (Select), this is the field name's line rather than the overall
		// expression start, so that e.g. a multiline list receiver doesn't
		// force the method's args onto separate lines.
		parenLoc := c.Loc
		if sel, ok := c.Fun.(*Select); ok && sel.Field.Loc != nil {
			parenLoc = sel.Field.Loc
		}
		multiline := forceMultiline || f.shouldSplitArgs(c.Args, parenLoc)
		if multiline && parenLoc != nil {
			f.emitTrailingComment(parenLoc.Line)
		}
		closingLine := 0
		if c.BlockArg == nil && c.Loc != nil && c.Loc.End != nil {
			closingLine = c.Loc.End.Line
		}
		f.formatCallArgs(c.Args, multiline, closingLine)
		f.write(")")
	} else if f.emptyCallParens(c) {
		f.write("()")
	}

	// Block arg
	if c.BlockArg != nil {
		f.write(" ")
		f.formatBlockArg(c.BlockArg)
	}
	f.formatCallDirective(c.CallDirective)
}

// emptyCallParens keeps parentheses only where a bare expression cannot
// auto-call. Symbols, selections and indexes auto-call when no arguments are
// required, for functions and constructors alike. A block makes any call explicit.
func (f *Formatter) emptyCallParens(c *FunCall) bool {
	if c.BlockArg != nil {
		return false
	}
	if c.CallDirective != nil || c == f.explicitCall {
		return true
	}
	switch c.Fun.(type) {
	case *Symbol, *Select, *Index:
		return false
	default:
		return true
	}
}

func (f *Formatter) formatFunCallInline(c *FunCall) {
	if f.formatForLoop(c) {
		return
	}
	f.formatNodeInline(c.Fun)
	if len(c.Args) > 0 {
		f.write("(")
		f.formatCallArgs(c.Args, false, 0)
		f.write(")")
	} else if f.emptyCallParens(c) {
		f.write("()")
	}
	if c.BlockArg != nil {
		f.write(" ")
		f.formatBlockArg(c.BlockArg)
	}
	f.formatCallDirective(c.CallDirective)
}

// nodeEndLineForChain returns the end line of a node using its direct Loc field,
// which includes the full span (args, block args, etc.)
func (f *Formatter) nodeEndLineForChain(node Node) int {
	switch n := node.(type) {
	case *FunCall:
		if n.Loc != nil && n.Loc.End != nil {
			return n.Loc.End.Line
		}
		if n.Loc != nil {
			return n.Loc.Line
		}
	case *Select:
		if n.Loc != nil && n.Loc.End != nil {
			return n.Loc.End.Line
		}
		if n.Loc != nil {
			return n.Loc.Line
		}
	case *DotApply:
		if n.Loc != nil && n.Loc.End != nil {
			return n.Loc.End.Line
		}
		if n.Loc != nil {
			return n.Loc.Line
		}
	}
	// Fall back to nodeEndLine for other types
	return nodeEndLine(node)
}

func (f *Formatter) shouldSplitChain(c *FunCall) bool {
	// Only split if the chain itself was originally on multiple lines
	return f.wasChainMultiline(c)
}

// wasChainMultiline checks if any part of a method chain was on a different line
func (f *Formatter) wasChainMultiline(node Node) bool {
	switch n := node.(type) {
	case *FunCall:
		if sel, ok := n.Fun.(*Select); ok {
			// Use Field.Loc to precisely check if the field name is on a
			// different line than the receiver ends. This avoids false
			// positives from dots elsewhere on the same source line.
			if sel.Field.Loc != nil {
				recvEndLine := f.nodeEndLineForChain(sel.Receiver)
				if recvEndLine > 0 && sel.Field.Loc.Line > recvEndLine {
					return true
				}
			}
			return f.wasChainMultiline(sel.Receiver)
		}
		return false
	case *Select:
		if n.Field.Loc != nil && n.Receiver != nil {
			recvEndLine := f.nodeEndLineForChain(n.Receiver)
			if recvEndLine > 0 && n.Field.Loc.Line > recvEndLine {
				return true
			}
		}
		if n.Receiver != nil {
			return f.wasChainMultiline(n.Receiver)
		}
		return false
	case *DotApply:
		// A dot-block makes the chain multiline if any part of it (the `.{`
		// or its block body) extends past the receiver's last line. Unlike
		// regular block args, a multiline dot-block body alone is enough to
		// split the chain into leading-dot style.
		recvEndLine := f.nodeEndLineForChain(n.Receiver)
		if n.Loc != nil && n.Loc.End != nil && recvEndLine > 0 && n.Loc.End.Line > recvEndLine {
			return true
		}
		return f.wasChainMultiline(n.Receiver)
	default:
		return false
	}
}

func (f *Formatter) formatChainedCall(c Node) {
	// Collect the chain
	var chain []Node
	var root Node
	f.collectChain(c, &chain, &root)

	// Format root
	f.formatNode(root)

	// Emit trailing comment on the root's line before breaking to chain
	f.emitNodeTrailingComment(root, true)

	// Format chain elements with leading dots
	f.indented(func() {
		for i, elem := range chain {
			// Emit any standalone comments that precede this chain element
			var elemLine int
			switch e := elem.(type) {
			case *FunCall:
				if sel, ok := e.Fun.(*Select); ok && sel.Field.Loc != nil {
					elemLine = sel.Field.Loc.Line
				}
			case *Select:
				if e.Field.Loc != nil {
					elemLine = e.Field.Loc.Line
				}
			case *DotApply:
				if e.Block.Loc != nil {
					elemLine = e.Block.Loc.Line
				}
			}
			if elemLine > 0 {
				f.emitChainCommentsBefore(elemLine)
			}

			f.newline()
			f.writeIndent()
			f.write(".")
			switch e := elem.(type) {
			case *FunCall:
				var fieldLoc *SourceLocation
				if sel, ok := e.Fun.(*Select); ok {
					f.write(f.fieldName(sel.Field.Name))
					fieldLoc = sel.Field.Loc
				}
				if len(e.Args) > 0 {
					f.write("(")
					// In chains, don't use single-arg line check since we've already
					// reformatted the chain structure. Only split if multiple args
					// were on different lines.
					callLine := 0
					if fieldLoc != nil {
						callLine = fieldLoc.Line
					}
					multiline := f.shouldSplitArgs(e.Args, nil)
					if !multiline && f.hasCommentsBeforeArgs(e.Args, callLine) {
						multiline = true
					}
					if !multiline && callLine > 0 && f.hasTrailingCommentOnLine(callLine) {
						if firstArgLoc := e.Args[0].Value.GetSourceLocation(); firstArgLoc != nil && firstArgLoc.Line > callLine {
							multiline = true
						}
					}
					if multiline && callLine > 0 {
						f.emitTrailingComment(callLine)
					}
					closingLine := 0
					if e.BlockArg == nil && e.Loc != nil && e.Loc.End != nil {
						closingLine = e.Loc.End.Line
					}
					f.formatCallArgs(e.Args, multiline, closingLine)
					f.write(")")
				} else if f.emptyCallParens(e) {
					f.write("()")
				}
				if e.BlockArg != nil {
					f.write(" ")
					f.formatBlockArg(e.BlockArg)
				}
				f.formatCallDirective(e.CallDirective)
			case *Select:
				f.write(f.fieldName(e.Field.Name))
				f.formatCallDirective(e.CallDirective)
			case *DotApply:
				// The leading "." is already written; the block renders as
				// `{ ... }` right after it.
				f.formatBlockArg(e.Block)
			}
			f.emitNodeTrailingComment(elem, i < len(chain)-1)
		}
	})
}

func (f *Formatter) collectChain(node Node, chain *[]Node, root *Node) {
	switch n := node.(type) {
	case *FunCall:
		if sel, ok := n.Fun.(*Select); ok {
			f.collectChain(sel.Receiver, chain, root)
			*chain = append(*chain, n)
		} else {
			*root = node
		}
	case *Select:
		f.collectChain(n.Receiver, chain, root)
		*chain = append(*chain, n)
	case *DotApply:
		f.collectChain(n.Receiver, chain, root)
		*chain = append(*chain, n)
	default:
		*root = node
	}
}

func (f *Formatter) hasCommentsBeforeArgs(args []Keyed[Node], callLine int) bool {
	prevLine := callLine
	for _, arg := range args {
		loc := arg.Value.GetSourceLocation()
		argLine := 0
		if loc != nil {
			argLine = loc.Line
		}
		if prevLine > 0 && argLine > 0 {
			for _, comment := range f.comments {
				if comment.Line <= prevLine || f.emittedComments[comment.Line] {
					continue
				}
				if comment.Line >= argLine {
					break
				}
				if !comment.IsTrailing {
					return true
				}
			}
		}
		if endLine := nodeEndLine(arg.Value); endLine > 0 {
			prevLine = endLine
		} else if argLine > 0 {
			prevLine = argLine
		}
	}
	return false
}

func (f *Formatter) shouldSplitArgs(args Record, callLoc *SourceLocation) bool {
	if len(args) == 0 {
		return false
	}

	callLine := 0
	if callLoc != nil {
		callLine = callLoc.Line
	}
	if f.hasCommentsBeforeArgs(args, callLine) {
		return true
	}

	// Check if any arg STARTS on a different line than the previous arg STARTS
	// This respects user's intent to keep args on the same line
	for i := 1; i < len(args); i++ {
		prevLoc := args[i-1].Value.GetSourceLocation()
		currLoc := args[i].Value.GetSourceLocation()
		if prevLoc != nil && currLoc != nil && currLoc.Line > prevLoc.Line {
			return true
		}
	}

	// For a single arg, check if it's on a different line than the opening paren
	if len(args) == 1 && callLoc != nil {
		argLoc := args[0].Value.GetSourceLocation()
		if argLoc != nil && argLoc.Line > callLoc.Line {
			return true
		}
	}

	// Check if any arg spans multiple lines (e.g., a multiline chain). A
	// block passed by name (for a named block parameter, usually) stays on
	// the call's line when it was written on one, as a trailing block does.
	for _, arg := range args {
		if isBlockLiteral(arg.Value) && !arg.Positional {
			if wasMultiline(arg.Value) {
				return true
			}
			continue
		}
		if f.isMultilineNode(arg.Value) {
			return true
		}
	}

	// When there are multiple args and any arg would start past
	// maxLineLength, force splitting even if the original was one line.
	if len(args) > 1 {
		col := f.col
		for i, arg := range args {
			if i > 0 {
				col += 2 // ", "
			}
			if col >= maxLineLength {
				return true
			}
			// Skip past this arg's rendered length
			if !arg.Positional && arg.Key != "" {
				col += len(f.fieldName(arg.Key)) + 2 // "key: "
			}
			col += f.estimateLength(arg.Value)
		}
	}

	// All args were on the same line - keep them that way
	return false
}

// isBlockLiteral reports whether n is braces around code: a block, or a
// block with parameters.
func isBlockLiteral(n Node) bool {
	switch n.(type) {
	case *Block, *BlockArg:
		return true
	}
	return false
}

// formatBeforeComma leaves the final comment for the caller to emit after its
// separator. Other expression parents retain ordinary inline comment emission.
func (f *Formatter) formatBeforeComma(node Node) {
	depth := len(f.deferredCommentLines)
	f.deferredCommentLines = append(f.deferredCommentLines, nodeEndLine(node))
	defer func() { f.deferredCommentLines = f.deferredCommentLines[:depth] }()
	f.formatNode(node)
}

func (f *Formatter) formatCallArgs(args []Keyed[Node], multiline bool, closingLine int) {
	if multiline {
		f.newline()
		f.indented(func() {
			if len(args) > 0 {
				if loc := args[0].Value.GetSourceLocation(); loc != nil && loc.Line > 0 {
					f.lastLine = loc.Line - 1
				}
			}
			for _, arg := range args {
				f.emitCommentsForNode(arg.Value)
				f.writeIndent()
				if !arg.Positional && arg.Key != "" {
					f.write(f.fieldName(arg.Key))
					f.write(": ")
				}
				f.formatBeforeComma(arg.Value)
				f.write(",")
				if endLine := nodeEndLine(arg.Value); endLine > 0 {
					f.emitTrailingComment(endLine)
					f.lastLine = endLine
				}
				f.newline()
			}
			if closingLine > 0 {
				f.emitCommentsBeforeClose(closingLine)
			}
		})
		f.writeIndent()
	} else {
		for i, arg := range args {
			if i > 0 {
				f.write(", ")
			}
			if !arg.Positional && arg.Key != "" {
				f.write(f.fieldName(arg.Key))
				f.write(": ")
			}
			f.formatNode(arg.Value)
		}
	}
}

func (f *Formatter) formatSelect(s *Select, forceMultiline bool) {
	// Check if this is a multiline chain that should be formatted with leading dots
	if f.wasChainMultiline(s) || forceMultiline {
		f.formatSelectChain(s)
		return
	}
	f.formatNode(s.Receiver)
	f.write(".")
	f.write(f.fieldName(s.Field.Name))
	f.formatCallDirective(s.CallDirective)
}

// formatSelectChain formats a select chain with leading dots on new lines
func (f *Formatter) formatSelectChain(s *Select) {
	// Collect the chain - keep the Select nodes for trailing comments
	var selects []*Select
	var root Node
	current := Node(s)
	for {
		if sel, ok := current.(*Select); ok {
			selects = append([]*Select{sel}, selects...)
			current = sel.Receiver
		} else {
			root = current
			break
		}
	}

	// Format the root
	f.formatNode(root)

	// Emit trailing comment on the root's line before breaking to chain
	f.emitNodeTrailingComment(root, true)

	// Format each field on its own line with a leading dot, indented one level
	f.indented(func() {
		for i, sel := range selects {
			// Emit any standalone comments that precede this chain element
			if sel.Field.Loc != nil && sel.Field.Loc.Line > 0 {
				f.emitChainCommentsBefore(sel.Field.Loc.Line)
			}

			f.newline()
			f.writeIndent()
			f.write(".")
			f.write(f.fieldName(sel.Field.Name))
			f.formatCallDirective(sel.CallDirective)
			f.emitNodeTrailingComment(sel, i < len(selects)-1)
		}
	})
}

func (f *Formatter) formatSelectInline(s *Select) {
	f.formatNodeInline(s.Receiver)
	f.write(".")
	f.write(f.fieldName(s.Field.Name))
	f.formatCallDirective(s.CallDirective)
}

func (f *Formatter) formatSymbol(s *Symbol) {
	if isForLoopBuiltin(s.Name) {
		// A desugared `for` loop, in the current spelling (see
		// formatForLoop).
		f.write("loop")
		return
	}
	f.write(f.ident(s.Name))
}

// formatForLoop prints a desugared `for` loop as the `for` loop it was, where
// the version has those (see desugarForLoop), and reports whether it did.
// Elsewhere it prints as a `loop` call, its current spelling.
func (f *Formatter) formatForLoop(c *FunCall) bool {
	sym, ok := c.Fun.(*Symbol)
	if !ok || !isForLoopBuiltin(sym.Name) || !f.version.forLoops() || c.BlockArg == nil {
		return false
	}
	body, ok := c.BlockArg.BodyNode.(*Block)
	if !ok {
		return false
	}
	var cond Node
	if sym.Name == forCondLoopBuiltin {
		if len(body.Forms) != 1 {
			return false
		}
		guard, ok := body.Forms[0].(*Conditional)
		if !ok {
			return false
		}
		then, ok := guard.Then.(*Block)
		if !ok {
			return false
		}
		cond, body = guard.Condition, then
	}
	f.write("for ")
	if cond != nil {
		f.write("(")
		f.formatNode(cond)
		f.write(") ")
	}
	f.formatBlock(body)
	return true
}

// ident spells name where an identifier is expected: as `$name` if it is a
// reserved word in the version being formatted, or a keyword whose bare
// spelling may parse as something else where a name can go (see
// nameKeywords), which the escape makes an identifier (see RawWordToken),
// and as is otherwise.
func (f *Formatter) ident(name string) string {
	if f.version.reserves(name) || nameKeywords[name] || (name == "for" && f.version.forLoops()) {
		return "$" + name
	}
	return name
}

// nameKeywords are the keywords that are not reserved, so they may be
// names, but whose bare spelling where a name can go may parse as
// something else: as a value (`true`, `self`), as a statement (`break`,
// `if(x) ...`, `return - 1`), as a case's catch-all (`else =>`), or as the
// visibility of a declaration (`pub(...)`, which the formatter writes for a
// public `pub` taking arguments). Other keywords stay as they are: their
// syntax needs more than the word, so a name spelled like them parses as a
// name (see TestKeywordNamesRoundTrip).
var nameKeywords = map[string]bool{
	"true":     true,
	"false":    true,
	"null":     true,
	"self":     true,
	"break":    true,
	"continue": true,
	"return":   true,
	"raise":    true,
	"if":       true,
	"else":     true,
	"pub":      true,
	"let":      true,
}

// fieldName spells name where it can only be a name: a field after a dot or
// in a selection, a named argument, or an object or object type key. There a
// reserved word is a name too, except null (see FieldId and ReservedName).
func (f *Formatter) fieldName(name string) string {
	if name == "null" {
		return "$" + name
	}
	return name
}

func (f *Formatter) formatTemplate(t *Template) {
	// Echo the original source when available. Templates carry layout
	// the AST throws away — the dedent algorithm strips intentional
	// indentation from multi-line content. Preserving source also keeps
	// any comments living inside ${...} interpolations intact.
	if orig := f.getOriginalSource(t); orig != "" && !f.movesOpeningLineText(t, orig) {
		if f.migrating {
			orig = f.migrateInterpolations(t, orig)
		}
		if t.Fence >= 3 {
			orig = f.normalizeMultilineLiteral(t, orig)
		}
		f.writeOriginalSource(t, orig)
		return
	}

	if t.Quote == '"' {
		f.formatQuotedTemplate(t)
		return
	}

	fence := strings.Repeat("`", t.Fence)
	if t.Fence == 1 {
		f.write(fence)
		for _, p := range t.Parts {
			f.formatTemplatePart(t, p)
		}
		f.write(fence)
		return
	}

	// Fallback for multi-line templates without source (synthetic AST).
	f.write(fence)
	if t.Lang != "" {
		f.write(t.Lang)
	}
	f.newline()
	needIndent := true
	for _, p := range t.Parts {
		if p.Expr != nil {
			if needIndent {
				f.writeIndent()
				needIndent = false
			}
			f.write("${")
			f.formatNodeInline(p.Expr)
			f.write("}")
			continue
		}
		lines := strings.Split(p.Lit, "\n")
		for i, line := range lines {
			if i > 0 {
				f.newline()
				needIndent = true
			}
			if line == "" {
				continue
			}
			if needIndent {
				f.writeIndent()
				needIndent = false
			}
			f.write(strings.ReplaceAll(line, "${", "\\${"))
		}
	}
	if !needIndent {
		f.newline()
	}
	f.writeIndent()
	f.write(fence)
}

// movesOpeningLineText reports whether template t, whose source is orig, has
// text on the opening line of its multi-line fence, as before 2.5, and f's
// version requires the text to start on the next line. It is then written
// from its parts rather than echoed, which keeps its value.
func (f *Formatter) movesOpeningLineText(t *Template, orig string) bool {
	if t.Fence < 3 || t.Lang != "" || t.Quote == '"' || f.version.literalQuotes() {
		return false
	}
	firstLine, _, multiline := strings.Cut(strings.TrimLeft(orig, "`"), "\n")
	return multiline && strings.TrimSpace(firstLine) != ""
}

// formatQuotedTemplate writes a double-quoted string that interpolates,
// for synthetic AST without source.
func (f *Formatter) formatQuotedTemplate(t *Template) {
	if t.Fence == 1 {
		f.write(`"`)
		for _, p := range t.Parts {
			f.formatTemplatePart(t, p)
		}
		f.write(`"`)
		return
	}
	f.write(`"""`)
	f.write(t.Lang)
	f.newline()
	needIndent := true
	for _, p := range t.Parts {
		if p.Expr != nil {
			if needIndent {
				f.writeIndent()
				needIndent = false
			}
			f.formatTemplatePart(t, p)
			continue
		}
		for i, line := range strings.Split(p.Lit, "\n") {
			if i > 0 {
				f.newline()
				needIndent = true
			}
			if line == "" {
				continue
			}
			if needIndent {
				f.writeIndent()
				needIndent = false
			}
			line = strings.ReplaceAll(line, `\`, `\\`)
			line = strings.ReplaceAll(line, "${", `\${`)
			f.write(strings.ReplaceAll(line, `"""`, `\"""`))
		}
	}
	if !needIndent {
		f.newline()
	}
	f.writeIndent()
	f.write(`"""`)
}

// migrateInterpolations returns orig, the source text of template t, with
// each ${...} interpolation re-printed in f's version. The literal text, and
// so the template's layout, is kept byte for byte; only the code inside the
// interpolations changes, since that is what a version can spell
// differently.
func (f *Formatter) migrateInterpolations(t *Template, orig string) string {
	if t.Loc == nil {
		return orig
	}
	start := f.lineColumnToOffset(t.Loc.Line, t.Loc.Column)
	if start < 0 {
		return orig
	}
	var b strings.Builder
	last := 0
	for _, p := range t.Parts {
		if p.Expr == nil {
			continue
		}
		startLine, startCol, endLine, endCol, ok := nodeExtent(p.Expr)
		if !ok {
			continue
		}
		from := f.lineColumnToOffset(startLine, startCol) - start
		to := f.lineColumnToOffset(endLine, endCol) - start
		if from < last || to < from || to > len(orig) {
			continue
		}
		sub := &Formatter{
			comments:        f.comments,
			source:          f.source,
			commentMap:      f.commentMap,
			emittedComments: f.emittedComments,
			version:         f.version,
			migrating:       true,
			preserveImports: f.preserveImports,
			inTrial:         f.inTrial,
		}
		sub.formatNodeInline(p.Expr)
		b.WriteString(orig[last:from])
		b.WriteString(sub.buf.String())
		last = to
	}
	b.WriteString(orig[last:])
	return b.String()
}

// nodeExtent returns the source span covered by node and everything beneath
// it. A node's own Loc doesn't always cover its children: an object
// selection's starts at its braces, after its receiver.
func nodeExtent(node Node) (startLine, startCol, endLine, endCol int, ok bool) {
	node.Walk(func(n Node) bool {
		loc := n.GetSourceLocation()
		if loc == nil || loc.End == nil {
			return true
		}
		if !ok || loc.Line < startLine || (loc.Line == startLine && loc.Column < startCol) {
			startLine, startCol = loc.Line, loc.Column
		}
		if !ok || loc.End.Line > endLine || (loc.End.Line == endLine && loc.End.Column > endCol) {
			endLine, endCol = loc.End.Line, loc.End.Column
		}
		ok = true
		return true
	})
	return
}

func (f *Formatter) formatTemplatePart(t *Template, p TemplatePart) {
	if p.Expr != nil {
		f.write("${")
		f.formatNodeInline(p.Expr)
		f.write("}")
		return
	}
	if t.Quote == '"' {
		lit := quoteString(p.Lit)
		f.write(lit[1 : len(lit)-1])
		return
	}
	// Escape literal interpolation openers so source-less/synthetic templates
	// round-trip with the same value. Parsed templates with original source are
	// handled by formatTemplate's source-preserving path above.
	f.write(strings.ReplaceAll(p.Lit, "${", "\\${"))
}

// normalizeMultilineLiteral takes the original source of a multi-line
// string or template and rewrites its body so that:
//   - if the content was indented above its opening line's indent, content
//     and closing fence sit one indent step deeper than the formatter's
//     current scope;
//   - otherwise content and closing fence sit flush with the current scope.
//
// A closing fence alone on its line sits at the current scope instead; one
// that follows text stays on that text's line.
//
// Single-line literals are returned unchanged; the AST throws away enough
// layout for both forms that echoing the source is the right default. So
// are literals with text on their opening line (before Dang 2.5), whose
// body reindented would mean something else.
func (f *Formatter) normalizeMultilineLiteral(n Node, orig string) string {
	if !strings.Contains(orig, "\n") {
		return orig
	}
	loc := n.GetSourceLocation()
	if loc == nil {
		return orig
	}

	// Outer indent: leading whitespace of the source line that holds the
	// opening fence, up to (but not including) the fence column.
	outerIndent := f.leadingWhitespace(loc.Line, loc.Column)

	lines := strings.Split(orig, "\n")
	// Anything before the first newline is the opening fence (+ lang for
	// backtick templates) and is already correctly placed by the caller.
	openingLine := lines[0]
	if hasOpeningText(n, openingLine) {
		// Text on the opening line, as before Dang 2.5, is unindented to
		// the dedent, so reindenting the body would change the value: keep
		// it as written.
		return orig
	}
	bodyLines := lines[1 : len(lines)-1]
	closingLine := lines[len(lines)-1]
	// Text before the closing fence, on its line, is the last line of the
	// body, indented like the rest: dedenting counts its indent too.
	closesAfterText := !isFence(strings.TrimSpace(closingLine))
	if closesAfterText {
		bodyLines = lines[1:]
	}

	// Min indent of non-empty body lines determines whether the user
	// intended any extra indent.
	minBodyIndent := -1
	for _, line := range bodyLines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		wsLen := leadingWSLen(line)
		if minBodyIndent < 0 || wsLen < minBodyIndent {
			minBodyIndent = wsLen
		}
	}
	if minBodyIndent < 0 {
		// No content lines — use the closing fence's indent as a proxy.
		minBodyIndent = leadingWSLen(closingLine)
	}

	indented := minBodyIndent > len(outerIndent)
	scopePrefix := strings.Repeat(indentString, f.indent)
	bodyPrefix := scopePrefix
	if indented {
		bodyPrefix += indentString
	}

	var buf strings.Builder
	buf.WriteString(openingLine)
	for _, line := range bodyLines {
		buf.WriteByte('\n')
		if strings.TrimSpace(line) == "" {
			// Leave blank lines blank — no trailing whitespace.
			continue
		}
		stripped := line
		if len(stripped) >= minBodyIndent {
			stripped = stripped[minBodyIndent:]
		} else {
			stripped = strings.TrimLeft(stripped, " \t")
		}
		buf.WriteString(bodyPrefix)
		buf.WriteString(stripped)
	}
	if closesAfterText {
		return buf.String()
	}
	buf.WriteByte('\n')
	// Closing fence always aligns with the opening fence's scope, never
	// with the (possibly deeper) body indent.
	buf.WriteString(scopePrefix)
	buf.WriteString(strings.TrimLeft(closingLine, " \t"))
	return buf.String()
}

// isFence reports whether s is the fence of a multi-line string or template
// alone: a run of one kind of quote or of backticks.
func isFence(s string) bool {
	if s == "" || !strings.ContainsRune("'\"`", rune(s[0])) {
		return false
	}
	return strings.Trim(s, s[:1]) == ""
}

// hasOpeningText reports whether openingLine, the first line of multi-line
// literal n, holds text after its fence, rather than nothing or a language
// tag.
func hasOpeningText(n Node, openingLine string) bool {
	if openingLine == "" {
		return false
	}
	rest := strings.TrimSpace(strings.TrimLeft(openingLine, openingLine[:1]))
	if rest == "" {
		return false
	}
	switch n := n.(type) {
	case *String:
		return rest != n.Lang
	case *Template:
		return rest != n.Lang
	}
	return true
}

// leadingWhitespace returns the run of spaces and tabs at the start of the
// given (1-indexed) source line, stopping at maxCol-1 (1-indexed) so we
// never read past where a fence begins.
func (f *Formatter) leadingWhitespace(line, maxCol int) string {
	start := f.lineColumnToOffset(line, 1)
	if start < 0 {
		return ""
	}
	limit := start + maxCol - 1
	if limit > len(f.source) {
		limit = len(f.source)
	}
	end := start
	for end < limit && (f.source[end] == ' ' || f.source[end] == '\t') {
		end++
	}
	return string(f.source[start:end])
}

func leadingWSLen(s string) int {
	n := 0
	for n < len(s) && (s[n] == ' ' || s[n] == '\t') {
		n++
	}
	return n
}

func (f *Formatter) formatString(s *String) {
	if s.TripleQuoted {
		f.formatTripleQuotedString(s)
		return
	}
	if s.Quote == '\'' {
		f.write("'" + s.Value + "'")
		return
	}
	// Migrating to a version where `"..."` interpolates, a string holding
	// `${` reads best single-quoted, as it would in a shell, where it is
	// likely headed: `'${HOME}/bin'` rather than `"\${HOME}/bin"`.
	if f.migrating && !f.version.literalQuotes() && strings.Contains(s.Value, "${") && singleQuotable(s.Value) {
		f.write("'" + s.Value + "'")
		return
	}
	f.write(f.quoteString(s.Value))
}

// quoteString quotes value as a double-quoted string in f's version, which
// escapes `${` where it would interpolate.
func (f *Formatter) quoteString(value string) string {
	if f.version.literalQuotes() {
		return strconv.Quote(value)
	}
	return quoteString(value)
}

// singleQuotable reports whether value can be written as a `'...'` string,
// which can't hold a quote, a newline or anything else that only an escape
// can spell.
func singleQuotable(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r == '\'' || !strconv.IsPrint(r) {
			return false
		}
	}
	return true
}

func (f *Formatter) formatTripleQuotedString(s *String) {
	wasInline := s.Loc != nil && (s.Loc.End == nil || s.Loc.End.Line == s.Loc.Line)
	// Echo the original source so intentional indentation (which the
	// dedent algorithm strips out of s.Value) survives. Matches the
	// behavior of multi-line backtick templates.
	if orig := f.getOriginalSource(s); orig != "" {
		if s.Verbatim && s.Quote != '\'' && !f.version.literalQuotes() {
			// A raw `"""` string from before 2.5, in a version where
			// `"""` strings process escapes and interpolate.
			if f.formatRawTripleQuotedString(s, orig, wasInline) {
				return
			}
		}
		if !wasInline {
			orig = f.normalizeMultilineLiteral(s, orig)
		}
		f.writeOriginalSource(s, orig)
		return
	}
	// Fallback for synthetic AST without source.
	delim, escape := `"""`, !f.version.literalQuotes()
	if s.Quote == '\'' {
		delim, escape = "'''", false
	}
	f.writeTripleQuoted(s.Value, delim, escape, s.Lang, wasInline)
}

// formatRawTripleQuotedString writes s, a raw `"""` string from before 2.5
// whose source is orig, where `"""` strings process escapes and interpolate
// and their opening line holds at most a language tag. It keeps s's value: a
// string whose value holds `\` or `${` becomes a `'''` string where it can,
// and escapes them otherwise, and text on its opening line moves to the
// next. It reports false when orig means the same in f's version, to be
// written as it is.
func (f *Formatter) formatRawTripleQuotedString(s *String, orig string, inline bool) bool {
	delim, escape := `"""`, false
	if strings.Contains(s.Value, `\`) || strings.Contains(s.Value, "${") {
		// Text right before the closing quotes, as on an inline string's
		// one line, runs into them.
		lastLine := orig[strings.LastIndexByte(orig, '\n')+1 : len(orig)-3]
		if inline {
			lastLine = orig[3 : len(orig)-3]
		}
		if tripleSingleQuotable(s.Value, strings.TrimSpace(lastLine) != "") {
			delim = "'''"
		} else {
			escape = true
		}
	}
	openingText := false
	if !inline {
		firstLine, _, _ := strings.Cut(orig[3:], "\n")
		openingText = strings.TrimSpace(firstLine) != ""
	}
	if !escape && !openingText {
		if delim == `"""` {
			return false
		}
		orig = delim + orig[3:len(orig)-3] + delim
		if !inline {
			orig = f.normalizeMultilineLiteral(s, orig)
		}
		f.writeOriginalSource(s, orig)
		return true
	}
	f.writeTripleQuoted(s.Value, delim, escape, "", inline)
	return true
}

// tripleSingleQuotable reports whether value can be written as a `'''`
// string: one holding `'''` can't, nor, when its text runs into the closing
// quotes (closesAfterText), one ending in a quote.
func tripleSingleQuotable(value string, closesAfterText bool) bool {
	if strings.Contains(value, "'''") {
		return false
	}
	return !closesAfterText || !strings.HasSuffix(value, "'")
}

// writeTripleQuoted writes value as a triple-quoted string delimited by
// delim, with the language tag lang, on one line if inline and value fits on
// one. escape escapes the text that a `"""` string would otherwise process:
// backslashes, `${`, and quotes that would close it.
func (f *Formatter) writeTripleQuoted(value, delim string, escape bool, lang string, inline bool) {
	esc := func(text string) string {
		if !escape {
			return text
		}
		text = strings.ReplaceAll(text, `\`, `\\`)
		text = strings.ReplaceAll(text, "${", `\${`)
		return strings.ReplaceAll(text, `"""`, `\"""`)
	}
	if inline && lang == "" && !strings.Contains(value, "\n") {
		text := esc(value)
		if escape && strings.HasSuffix(text, `"`) {
			text = text[:len(text)-1] + `\"`
		}
		f.write(delim)
		f.write(text)
		f.write(delim)
		return
	}
	f.write(delim)
	f.write(lang)
	f.newline()
	for line := range strings.SplitSeq(value, "\n") {
		if line != "" {
			f.writeIndent()
			f.write(esc(line))
		}
		f.newline()
	}
	f.writeIndent()
	f.write(delim)
}

func (f *Formatter) formatInt(i *Int) {
	f.write(strconv.FormatInt(i.Value, 10))
}

func (f *Formatter) formatFloat(fl *Float) {
	// Use original text if available
	if fl.Text != "" {
		f.write(fl.Text)
		return
	}

	// Fallback: format the value
	s := strconv.FormatFloat(fl.Value, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	f.write(s)
}

func (f *Formatter) formatBoolean(b *Boolean) {
	if b.Value {
		f.write("true")
	} else {
		f.write("false")
	}
}

func (f *Formatter) formatList(l *List) {
	if len(l.Elements) == 0 {
		f.write("[]")
		return
	}

	// Check if list was originally multiline (elements on different lines)
	if f.wasListMultiline(l) {
		f.formatListMultiline(l)
		return
	}

	// List was originally on one line - keep it that way
	// (respect user's intent over line length)
	f.formatListInline(l)
}

func (f *Formatter) wasListMultiline(l *List) bool {
	if len(l.Elements) == 0 {
		return false
	}

	// Check if any element STARTS on a different line than the previous element STARTS
	// This distinguishes between:
	//   ["a", "b", """multiline"""] - elements start on same line, not multiline
	//   ["a",
	//    "b"] - elements start on different lines, is multiline
	for i := 1; i < len(l.Elements); i++ {
		prevLoc := l.Elements[i-1].GetSourceLocation()
		currLoc := l.Elements[i].GetSourceLocation()
		if prevLoc != nil && currLoc != nil && currLoc.Line > prevLoc.Line {
			return true
		}
	}

	// For single-element lists, check if the element starts on a different line
	// than the opening bracket (the list's start line)
	if len(l.Elements) == 1 && l.Loc != nil {
		elemLoc := l.Elements[0].GetSourceLocation()
		if elemLoc != nil && elemLoc.Line > l.Loc.Line {
			return true
		}
	}

	return false
}

func (f *Formatter) formatListInline(l *List) {
	f.write("[")
	for i, elem := range l.Elements {
		if i > 0 {
			f.write(", ")
		}
		f.formatNodeInline(elem)
	}
	f.write("]")
}

func (f *Formatter) formatMap(m *MapLiteral) {
	// Map literals are kept inline; the empty map is the special [:] form.
	f.formatMapInline(m)
}

func (f *Formatter) formatMapInline(m *MapLiteral) {
	if len(m.Entries) == 0 {
		f.write("[:]")
		return
	}
	f.write("[")
	for i, entry := range m.Entries {
		if i > 0 {
			f.write(", ")
		}
		f.formatNodeInline(entry.Key)
		f.write(": ")
		f.formatNodeInline(entry.Value)
	}
	f.write("]")
}

func (f *Formatter) formatListMultiline(l *List) {
	f.write("[")
	if l.Loc != nil {
		f.nl(l.Loc.Line)
	} else {
		f.newline()
	}
	f.indented(func() {
		// Reset lastLine to prevent spurious blank line at start of list
		if len(l.Elements) > 0 {
			if loc := l.Elements[0].GetSourceLocation(); loc != nil && loc.Line > 0 {
				f.lastLine = loc.Line - 1
			}
		}

		// Group elements by their original line - elements on the same line stay together
		i := 0
		for i < len(l.Elements) {
			elem := l.Elements[i]
			elemLoc := elem.GetSourceLocation()

			f.emitCommentsForNode(elem)
			f.writeIndent()
			f.formatBeforeComma(elem)

			// Check if next elements are on the same line - if so, keep them together
			for i+1 < len(l.Elements) {
				nextElem := l.Elements[i+1]
				nextLoc := nextElem.GetSourceLocation()
				if elemLoc != nil && nextLoc != nil && nextLoc.Line == elemLoc.Line {
					f.write(", ")
					f.formatBeforeComma(nextElem)
					i++
				} else {
					break
				}
			}

			// Always add trailing comma
			f.write(",")

			if elemLoc != nil {
				f.emitTrailingComment(elemLoc.Line)
			}
			f.emitTrailingComment(nodeEndLine(l.Elements[i]))
			// A multi-line element's last line is the last one written, so
			// the next element isn't taken to follow a blank line.
			if end := nodeEndLine(l.Elements[i]); end > f.lastLine {
				f.lastLine = end
			}
			f.newline()
			i++
		}

		// Comments after the last element (a commented-out one, say) stay
		// inside the brackets.
		if l.Loc != nil && l.Loc.End != nil {
			f.emitCommentsBeforeClose(l.Loc.End.Line)
		}
	})
	f.writeIndent()
	f.write("]")
	// The closing bracket's line is the last one written, so what follows on
	// the next line isn't taken to follow a blank one.
	if l.Loc != nil && l.Loc.End != nil && l.Loc.End.Line > f.lastLine {
		f.lastLine = l.Loc.End.Line
	}
}

// objectFieldShorthand reports whether a record-literal field can render in
// shorthand form `name` (sugar for `name: name`): its value is a plain symbol
// reference with the same name as the key. This keeps record literals aligned
// with object selection, where a bare field name implies `name: name`.
func objectFieldShorthand(field *FieldDecl) bool {
	sym, ok := field.Value.(*Symbol)
	return ok && sym.Name == field.Name.Name
}

func (f *Formatter) formatObject(o *ObjectLiteral) {
	if len(o.Fields) == 0 {
		f.write("{{}}")
		return
	}

	// Check if object was originally multiline
	wasMultiline := o.Loc != nil && o.Loc.End != nil && o.Loc.End.Line > o.Loc.Line

	// Estimate inline length
	length := 4 // {{}}
	spansLines := false
	for i, field := range o.Fields {
		if i > 0 {
			length += 2
		}
		if objectFieldShorthand(field) {
			length += len(f.ident(field.Name.Name))
		} else {
			temp := f.trial(field.Value, 0)
			temp.formatNodeInline(field.Value)
			value := temp.buf.String()
			// A value printing across lines (e.g. a case) spreads the
			// object over them too, so it is multiline when formatted again.
			spansLines = spansLines || strings.Contains(value, "\n")
			length += len(f.fieldName(field.Name.Name)) + 2 + len(value)
		}
	}

	if !wasMultiline && !spansLines && f.col+length <= maxLineLength {
		f.formatObjectInline(o)
	} else {
		f.formatObjectMultiline(o)
	}
}

func (f *Formatter) formatObjectInline(o *ObjectLiteral) {
	f.write("{{")
	for i, field := range o.Fields {
		if i > 0 {
			f.write(", ")
		}
		f.formatObjectFieldKey(field)
		if !objectFieldShorthand(field) {
			f.write(": ")
			f.formatNodeInline(field.Value)
		}
	}
	f.write("}}")
}

// formatObjectFieldKey prints an object literal field's key, which for a
// shorthand field is also a reference to the binding of that name.
func (f *Formatter) formatObjectFieldKey(field *FieldDecl) {
	if objectFieldShorthand(field) {
		f.write(f.ident(field.Name.Name))
	} else {
		f.write(f.fieldName(field.Name.Name))
	}
}

func (f *Formatter) formatObjectMultiline(o *ObjectLiteral) {
	f.write("{{")
	// Emit trailing comment on the opening {{ line
	if o.Loc != nil {
		f.emitTrailingComment(o.Loc.Line)
	}
	f.newline()
	f.indented(func() {
		// Reset lastLine to prevent spurious blank line at start
		if len(o.Fields) > 0 {
			if loc := o.Fields[0].GetSourceLocation(); loc != nil && loc.Line > 0 {
				f.lastLine = loc.Line - 1
			}
		}
		for i, field := range o.Fields {
			f.emitCommentsForNode(field)
			f.writeIndent()
			f.formatObjectFieldKey(field)
			if !objectFieldShorthand(field) {
				f.write(": ")
				f.formatBeforeComma(field.Value)
			}
			// Add trailing comma (except for last field)
			if i < len(o.Fields)-1 {
				f.write(",")
			}
			if loc := field.GetSourceLocation(); loc != nil {
				f.emitTrailingComment(loc.Line)
			}
			f.emitTrailingComment(nodeEndLine(field.Value))
			f.newline()
		}
	})
	f.writeIndent()
	f.write("}}")
}

func (f *Formatter) formatConditional(c *Conditional) {
	f.write("if (")
	f.formatNode(c.Condition)
	f.write(") ")
	f.formatConditionalBody(c.Then)

	if c.Else != nil {
		f.write(" else ")
		// Format `else if` as a continued chain rather than a nested body.
		if cond, ok := c.Else.(*Conditional); ok {
			f.formatConditional(cond)
			return
		}
		// Collapse `else { if ... }` into the same chain.
		if elseBlock, ok := c.Else.(*Block); ok && len(elseBlock.Forms) == 1 {
			if cond, ok := elseBlock.Forms[0].(*Conditional); ok {
				f.formatConditional(cond)
				return
			}
		}
		f.formatConditionalBody(c.Else)
	}
}

// formatConditionalBody formats a conditional branch, which may be a grouping
// block or any other expression.
func (f *Formatter) formatConditionalBody(body Node) {
	if block, ok := body.(*Block); ok {
		f.write("{")
		f.formatBlockContents(block)
		f.write("}")
		return
	}
	f.formatNode(body)
}

func (f *Formatter) formatCase(c *Case) {
	if c.NoOperand {
		f.write("case {")
	} else {
		f.write("case (")
		f.formatNode(c.Expr)
		f.write(") {")
	}
	if c.Loc != nil {
		f.nl(c.Loc.Line)
	} else {
		f.newline()
	}
	f.indented(func() {
		// Reset lastLine to prevent spurious blank line at start of case body
		if len(c.Clauses) > 0 && c.Clauses[0].Loc != nil {
			f.lastLine = c.Clauses[0].Loc.Line - 1
		}
		for _, clause := range c.Clauses {
			// Emit standalone comments before this clause
			if clause.Loc != nil {
				f.emitCommentsBeforeNode(clause.Loc.Line, false)
				// Never backwards: the else a pre-2.1 case gets is located
				// at the last clause, which may span lines.
				f.lastLine = max(f.lastLine, clause.Loc.Line)
			}
			f.writeIndent()
			if clause.IsElse {
				f.write("else")
			} else if clause.IsTypePattern() {
				f.write(f.ident(clause.Binding))
				f.write(": ")
				f.formatTypePattern(clause)
			} else {
				f.formatNode(clause.Value)
			}
			f.write(" => ")
			f.formatNode(clause.Expr)
			// Emit trailing comment on the clause line
			if clause.Loc != nil {
				f.emitTrailingComment(clause.Loc.Line)
			}
			end := nodeEndLine(clause.Expr)
			// The else a pre-2.1 case gets is located at the whole case, so
			// it ends on the case's own last line; no real clause does.
			synthetic := c.Loc != nil && c.Loc.End != nil && end >= c.Loc.End.Line
			// ...and on its last line, when it spans several (`} # done`).
			// One on the case's own last line is outside the clauses.
			if clause.Loc != nil && end > clause.Loc.Line && !synthetic {
				f.emitTrailingComment(end)
			}
			// A clause can span lines (a block, a nested case), so measure
			// the gap before the next clause from where this one ends.
			if end > f.lastLine && !synthetic {
				f.lastLine = end
			}
			f.newline()
		}
		// Comments after the last clause stay inside the case, rather than
		// landing after it (and then moving again when reformatted).
		if c.Loc != nil && c.Loc.End != nil {
			f.emitCommentsBeforeClose(c.Loc.End.Line)
		}
	})
	f.writeIndent()
	f.write("}")
}

func (f *Formatter) formatRescueExpr(t *RescueExpr) {
	if t.TryCatch {
		if !f.version.postfixRescue() || !f.tryCatchModernizes(t) {
			f.formatTryCatch(t)
			return
		}
		f.formatNode(modernizeTryCatch(t, f.tryBodyUnwraps(t), !f.catchHasComments(t)))
		return
	}

	f.formatNode(t.Operand)
	f.write(" rescue ")

	if t.Fallback != nil {
		f.formatNode(t.Fallback)
		return
	}

	f.write("{")
	if t.Loc != nil {
		f.nl(t.Loc.Line)
	} else {
		f.newline()
	}
	f.formatRescueClauses(t.Clauses, func(clause *CaseClause) {
		if clause.IsTypePattern() {
			f.write(f.ident(clause.Binding))
			f.write(": ")
			f.formatTypePattern(clause)
		} else {
			f.write("else")
		}
	})
	f.writeIndent()
	f.write("}")
}

func (f *Formatter) formatHandleExpr(h *HandleExpr) {
	f.formatNode(h.Operand)
	f.write(" handle {")
	if h.Loc != nil {
		f.nl(h.Loc.Line)
	} else {
		f.newline()
	}
	f.indented(func() {
		if len(h.Clauses) > 0 && h.Clauses[0].Loc != nil {
			f.lastLine = h.Clauses[0].Loc.Line - 1
		}
		for _, clause := range h.Clauses {
			if clause.Loc != nil {
				f.emitCommentsBeforeNode(clause.Loc.Line, false)
				f.lastLine = clause.Loc.Line
			}
			f.writeIndent()
			f.write(f.ident(clause.Binding))
			f.write(": ")
			f.formatTypePattern(clause)
			f.write(" => ")
			f.formatNode(clause.Expr)
			if clause.Loc != nil {
				f.emitTrailingComment(clause.Loc.Line)
			}
			if end := nodeEndLine(clause.Expr); end > 0 {
				f.emitTrailingComment(end)
				f.lastLine = end
			}
			f.newline()
		}
	})
	f.writeIndent()
	f.write("}")
}

// formatEmitsRow writes a signature's declared emits row, if any.
func (f *Formatter) formatEmitsRow(row []TypeNode) {
	if len(row) == 0 {
		return
	}
	f.write(" emits ")
	for i, t := range row {
		if i > 0 {
			f.write(" | ")
		}
		f.formatTypeNode(t)
	}
}

// formatTypePattern writes a case or rescue clause's type pattern: the
// non-null type its arm binds. Where the `!` is optional (see barePatterns),
// it is written as it was.
func (f *Formatter) formatTypePattern(clause *CaseClause) {
	if clause.PatternType != nil {
		f.formatTypeNode(clause.PatternType)
	} else {
		f.formatNamedPattern(clause)
	}
	if !f.version.barePatterns() || clause.PatternBang {
		f.write("!")
	}
}

// formatNamedPattern writes a named type pattern, qualifier included
// (`Lib.Greeter`).
func (f *Formatter) formatNamedPattern(clause *CaseClause) {
	if clause.PatternBase != nil {
		f.write(typeNodeString(clause.PatternBase))
		f.write(".")
	}
	f.write(f.ident(clause.TypePattern.Name))
}

// formatTryCatch prints a try/catch as written: for versions without postfix
// rescue, and where its postfix equivalent would lose something (see
// tryCatchModernizes).
func (f *Formatter) formatTryCatch(t *RescueExpr) {
	f.write("try ")
	f.formatNode(t.Operand)
	f.write(" catch {")
	if t.Loc != nil {
		f.nl(t.Loc.Line)
	} else {
		f.newline()
	}
	f.formatRescueClauses(t.Clauses, func(clause *CaseClause) {
		f.write(f.ident(clause.Binding))
		if clause.IsTypePattern() {
			f.write(": ")
			f.formatNamedPattern(clause)
		}
	})
	if t.Loc != nil && t.Loc.End != nil {
		f.indented(func() {
			f.emitCommentsBeforeClose(t.Loc.End.Line)
		})
	}
	f.writeIndent()
	f.write("}")
}

// formatRescueClauses prints the clauses of a rescue or a catch, one per
// line, with pattern printing each clause's pattern.
func (f *Formatter) formatRescueClauses(clauses []*CaseClause, pattern func(*CaseClause)) {
	f.indented(func() {
		if len(clauses) > 0 && clauses[0].Loc != nil {
			f.lastLine = clauses[0].Loc.Line - 1
		}
		for _, clause := range clauses {
			if clause.Loc != nil {
				f.emitCommentsBeforeNode(clause.Loc.Line, false)
				f.lastLine = clause.Loc.Line
			}
			f.writeIndent()
			pattern(clause)
			f.write(" => ")
			f.formatNode(clause.Expr)
			if clause.Loc != nil {
				f.emitTrailingComment(clause.Loc.Line)
			}
			if end := nodeEndLine(clause.Expr); end > 0 {
				f.emitTrailingComment(end)
				f.lastLine = end
			}
			f.newline()
		}
	})
}

// tryCatchModernizes reports whether a try/catch prints as its postfix
// equivalent where postfix rescue is available (see modernizeTryCatch),
// rather than as written, which still runs there, with a warning. It does
// unless that would lose something: a catch whose clauses can't all match
// (postfix rescue rejects unreachable clauses), or one with no clauses but
// with comments, which the equivalent has nowhere to put.
func (f *Formatter) tryCatchModernizes(t *RescueExpr) bool {
	if tryCatchHasDeadClauses(t) {
		return false
	}
	return len(t.Clauses) > 0 || !f.catchHasComments(t)
}

// tryCatchHasDeadClauses reports whether a catch has a clause that can't
// match, as far as the syntax tells: one after a catch-all (a bare binding,
// or a pattern of the Error interface), or a pattern repeating an earlier
// one's type.
func tryCatchHasDeadClauses(t *RescueExpr) bool {
	caught := false
	seen := map[string]bool{}
	for _, clause := range t.Clauses {
		if caught {
			return true
		}
		switch {
		case clause.IsTypePattern():
			name := clause.PatternName()
			if seen[name] {
				return true
			}
			seen[name] = true
			caught = name == "Error"
		case clause.IsElse:
			caught = true
		}
	}
	return false
}

// tryBodyUnwraps reports whether a try body may unwrap to the plain postfix
// form (see modernizeTryCatch): unless comments are on its lines, which the
// block keeps in place.
func (f *Formatter) tryBodyUnwraps(t *RescueExpr) bool {
	block, ok := t.Operand.(*Block)
	if !ok || block.Loc == nil || block.Loc.End == nil {
		return true
	}
	return !f.hasCommentsOnLines(block.Loc.Line, block.Loc.End.Line)
}

// catchHasComments reports whether comments are on the lines of a
// try/catch's catch block.
func (f *Formatter) catchHasComments(t *RescueExpr) bool {
	block, ok := t.Operand.(*Block)
	if !ok || block.Loc == nil || block.Loc.End == nil || t.Loc == nil || t.Loc.End == nil {
		return false
	}
	return f.hasCommentsOnLines(block.Loc.End.Line, t.Loc.End.Line)
}

// hasCommentsOnLines reports whether a comment, standalone or trailing, is
// on a source line from first to last.
func (f *Formatter) hasCommentsOnLines(first, last int) bool {
	for _, c := range f.comments {
		if c.Line >= first && c.Line <= last {
			return true
		}
	}
	return false
}

// modernizeTryCatch returns the postfix-rescue equivalent of a try/catch,
// which the formatter prints in its place where postfix rescue is available,
// and which migration compares it as (see compareAST). A try body holding a
// single form that can stand on rescue's left unparenthesized unwraps to the
// plain postfix form (`try { x() } catch ...` becomes `x() rescue ...`) if
// unwrap allows it; a zero-clause catch, which silently re-raised, drops; a
// single bare-binding catch-all that never reads its binding (`catch { err =>
// "" }`) is the fallback form in disguise (`rescue ""`) if fallback allows
// it; and the other bare bindings become typed catch-alls on the Error
// interface (`err: Error! =>`). t is not modified.
func modernizeTryCatch(t *RescueExpr, unwrap, fallback bool) Node {
	operand := t.Operand
	if block, ok := operand.(*Block); ok && unwrap &&
		len(block.Forms) == 1 && rescueOperandSafe(block.Forms[0]) {
		operand = block.Forms[0]
	}

	if len(t.Clauses) == 0 {
		return operand
	}

	modern := &RescueExpr{
		Operand: operand,
		Loc:     t.Loc,
	}

	if len(t.Clauses) == 1 && fallback {
		clause := t.Clauses[0]
		if clause.IsElse && clause.Binding != "" &&
			!slices.Contains(clause.Expr.ReferencedSymbols(), clause.Binding) &&
			fallbackFormSafe(clause.Expr) {
			modern.Fallback = clause.Expr
			return modern
		}
	}

	for _, clause := range t.Clauses {
		if clause.IsElse && clause.Binding != "" {
			typed := *clause
			typed.IsElse = false
			typed.TypePattern = &Symbol{Name: "Error", Loc: clause.Loc}
			clause = &typed
		}
		modern.Clauses = append(modern.Clauses, clause)
	}
	return modern
}

// fallbackFormSafe reports whether a form re-parses as the fallback
// expression after `rescue`. Same tier as the operand, except a bare block
// cannot go there: a `{` after `rescue` always starts a clause block.
func fallbackFormSafe(n Node) bool {
	if _, isBlock := n.(*Block); isBlock {
		return false
	}
	return rescueOperandSafe(n)
}

// rescueOperandSafe reports whether a form re-parses as the left operand of
// `rescue` without a wrapping block: Terms and operator tiers above catch
// qualify; lower-precedence forms, control flow, and declarations don't.
func rescueOperandSafe(n Node) bool {
	if len(n.DeclaredSymbols()) > 0 {
		return false
	}
	switch n.(type) {
	case *Default, *RescueExpr, *Conditional, *Case, *Raise, *Return,
		*Break, *Continue, *TypeHint, *Reassignment:
		return false
	}
	return true
}

func (f *Formatter) formatRaise(r *Raise) {
	f.write("raise ")
	f.formatNode(r.Value)
}

func (f *Formatter) formatReturn(r *Return) {
	f.write("return ")
	f.formatNode(r.Value)
}

func (f *Formatter) formatBreak(b *Break) {
	f.write("break")
	if b.Value != nil {
		f.write(" ")
		f.formatNode(b.Value)
	}
}

func (f *Formatter) formatContinue(c *Continue) {
	f.write("continue")
	if c.Value != nil {
		f.write(" ")
		f.formatNode(c.Value)
	}
}

func (f *Formatter) formatReassignment(r *Reassignment) {
	f.formatNode(r.Target)
	if r.Modifier == "=" {
		f.write(" = ")
	} else {
		f.write(" " + r.compoundSymbol() + " ")
	}
	f.formatNode(r.Value)
}

func (f *Formatter) formatTypeHint(t *TypeHint) {
	// Check if expr needs parens (binary ops, etc.)
	needsParens := exprNeedsParensForTypeHint(t.Expr)
	if needsParens {
		f.write("(")
	}
	f.formatNode(t.Expr)
	if needsParens {
		f.write(")")
	}
	f.write(" :: ")
	f.formatTypeNode(t.Type)
}

func exprNeedsParensForTypeHint(node Node) bool {
	switch node.(type) {
	case *Addition, *Subtraction, *Multiplication, *Division, *Modulo:
		return true
	case *Equality, *Inequality:
		return true
	case *LessThan, *LessThanEqual, *GreaterThan, *GreaterThanEqual:
		return true
	case *LogicalAnd, *LogicalOr:
		return true
	case *Default:
		return true
	default:
		return false
	}
}

func (f *Formatter) formatIndex(i *Index) {
	f.formatNode(i.Receiver)
	f.write("[")
	f.formatNode(i.Index)
	f.write("]")
}

func (f *Formatter) formatObjectSelection(o *ObjectSelection) {
	// Receiver may be nil for nested selections (e.g., the inner {{c, d}} in a.{{b.{{c, d}}}})
	if o.Receiver != nil {
		f.formatNode(o.Receiver)
		f.write(".")
	}

	// Check if the selection was originally multiline
	multiline := o.Loc != nil && o.Loc.End != nil && o.Loc.End.Line > o.Loc.Line

	openBrace, closeBrace := f.version.selectionBraces()
	f.write(openBrace)
	f.formatSelectionItems(o.sourceItems(), multiline, o.Loc)
	f.write(closeBrace)
}

// formatSelectionItems formats the items of a selection body between its
// braces: fields, named fragment spreads and inline fragments. A body written
// over several lines keeps an item a line. Inline fragments, written a line
// each, are separated by the line alone; the other items by commas too.
func (f *Formatter) formatSelectionItems(items []SelectionItem, multiline bool, loc *SourceLocation) {
	fragments := false
	for _, item := range items {
		if _, ok := item.(*InlineFragment); ok {
			fragments = true
		}
	}
	if !multiline {
		for i, item := range items {
			if i > 0 {
				f.write(", ")
			}
			f.formatSelectionItem(item)
		}
		return
	}
	f.newline()
	f.indented(func() {
		// Reset lastLine to prevent spurious blank line at start
		if len(items) > 0 {
			if l := items[0].GetSourceLocation(); l != nil {
				f.lastLine = l.Line - 1
			}
		}
		for i, item := range items {
			l := item.GetSourceLocation()
			if l != nil {
				f.emitCommentsBeforeNode(l.Line, false)
				f.lastLine = l.Line
			}
			f.writeIndent()
			f.formatSelectionItem(item)
			if !fragments && i < len(items)-1 {
				f.write(",")
			}
			if l != nil {
				endLine := selectionItemEndLine(item)
				if _, ok := item.(*InlineFragment); ok {
					f.emitTrailingComment(endLine)
				} else {
					f.emitTrailingComment(l.Line)
				}
				f.lastLine = endLine
			}
			f.newline()
		}
		// Emit comments between the last item and the closing braces.
		if loc != nil && loc.End != nil {
			f.emitCommentsBeforeClose(loc.End.Line)
		}
	})
	f.writeIndent()
}

// selectionItemEndLine is the line a selection item ends on.
func selectionItemEndLine(item SelectionItem) int {
	l := item.GetSourceLocation()
	switch it := item.(type) {
	case *FieldSelection:
		if it.Selection != nil && it.Selection.Loc != nil && it.Selection.Loc.End != nil {
			return it.Selection.Loc.End.Line
		}
		return l.Line
	case *InlineFragment:
		if l.End != nil {
			return l.End.Line
		}
	}
	return l.Line
}

func (f *Formatter) formatSelectionItem(item SelectionItem) {
	switch it := item.(type) {
	case *FieldSelection:
		f.formatFieldSelection(it)
	case *InlineFragment:
		f.formatInlineFragment(it)
	case *FragmentSpread:
		f.formatFragmentSpread(it)
	}
}

func (f *Formatter) formatFragmentSpread(s *FragmentSpread) {
	f.write("...")
	if s.Qualifier != "" {
		f.write(f.ident(s.Qualifier))
		f.write(".")
	}
	f.write(f.ident(s.Name.Name))
}

func (f *Formatter) formatFragmentDecl(d *FragmentDecl) {
	if d.DocString != "" {
		f.formatDocString(d.DocString)
	}
	for _, dir := range d.Directives {
		f.formatDirectiveApplication(dir)
		if dir.Loc != nil && d.Name.Loc != nil && dir.Loc.Line < d.Name.Loc.Line {
			f.emitTrailingComment(dir.Loc.Line)
			f.newline()
			f.writeIndent()
		} else {
			f.write(" ")
		}
	}
	f.write("fragment ")
	f.write(f.ident(d.Name.Name))
	f.write(" on ")
	if d.Qualifier != "" {
		f.write(f.ident(d.Qualifier))
		f.write(".")
	}
	f.write(f.ident(d.TypeName.Name))
	if d.Depth != nil {
		f.write(fmt.Sprintf(" depth %d", d.Depth.Value))
	}
	f.write(" ")
	f.formatObjectSelection(d.Selection)
}

func (f *Formatter) formatDotApply(d *DotApply) {
	if f.wasChainMultiline(d) {
		f.formatChainedCall(d)
		return
	}
	f.formatNode(d.Receiver)
	f.write(".")
	f.formatBlockArg(d.Block)
}

func (f *Formatter) formatInlineFragment(frag *InlineFragment) {
	f.write("... on ")
	if frag.Qualifier != "" {
		f.write(f.ident(frag.Qualifier))
		f.write(".")
	}
	f.write(f.ident(frag.TypeName.Name))
	if frag.NonNull {
		f.write("!")
	}
	if items := frag.sourceItems(); len(items) > 0 {
		openBrace, closeBrace := f.version.fragmentBraces()
		f.write(" " + openBrace)
		// A fragment written over several lines keeps a field a line, as a
		// selection does.
		if frag.Loc != nil && frag.Loc.End != nil && frag.Loc.End.Line > frag.Loc.Line {
			f.formatSelectionItems(items, true, frag.Loc)
			f.write(closeBrace)
			return
		}
		for i, item := range items {
			if i > 0 {
				f.write(",")
			}
			f.write(" ")
			f.formatSelectionItem(item)
		}
		f.write(" " + closeBrace)
	}
}

func (f *Formatter) formatFieldSelection(field *FieldSelection) {
	// `name` and `name: name` are equivalent, so only render the alias when it
	// actually renames the field.
	if field.Alias != "" && field.Alias != field.Name {
		f.write(f.fieldName(field.Alias))
		f.write(": ")
	}
	f.write(f.fieldName(field.Name))
	if len(field.Args) > 0 {
		f.write("(")
		f.formatCallArgs(field.Args, false, 0)
		f.write(")")
	}
	if field.Selection != nil {
		f.write(".")
		f.formatObjectSelection(field.Selection)
	}
}

func (f *Formatter) formatBlockArg(b *BlockArg) {
	f.write("{")

	if list := f.huggedList(b); list != nil {
		// {[ ... ]}: the list's brackets hug the block's braces, so its
		// elements indent once, like a block's forms.
		f.formatListMultiline(list)
		f.write("}")
		return
	}

	block, isBlock := b.BodyNode.(*Block)
	block = writtenBlock(block)
	// A body written on one line stays there, unless it no longer renders on
	// one where it goes (e.g. a case, which always spans lines): then the
	// block breaks, as it will when formatted again.
	singleLineBody := false
	if isBlock && len(block.Forms) == 1 && !wasMultiline(block) {
		col := f.col + len(" ")
		if len(b.Args) > 0 {
			for i, arg := range b.Args {
				if i > 0 {
					col += len(", ")
				}
				col += len(f.ident(arg.Name.Name))
			}
			col += len(" => ")
		}
		_, singleLineBody = f.renderInline(block.Forms[0], col)
	}

	if len(b.Args) > 0 {
		f.write(" ")
		for i, arg := range b.Args {
			if i > 0 {
				f.write(", ")
			}
			f.write(f.ident(arg.Name.Name))
		}
		if singleLineBody {
			f.write(" => ")
		} else {
			f.write(" =>")
		}
	} else {
		f.write(" ")
	}

	if singleLineBody {
		// Single expression block arg that was originally on one line
		f.formatNode(block.Forms[0])
		f.write(" }")
	} else if isBlock {
		// Multi-line block arg - use nl() to emit trailing comment on opening line
		if block.Loc != nil {
			f.nl(block.Loc.Line)
		} else {
			f.newline()
		}
		f.indented(func() {
			f.resetLastLineForForms(block.Forms)
			for _, form := range block.Forms {
				if f.handleNoFmtForm(form) {
					f.newline()
					continue
				}
				f.emitCommentsForNode(form)
				f.writeIndent()
				f.formatNode(form)
				f.finishForm(form)
				f.newline()
			}

			// Emit comments between last form and closing }
			if block.Loc != nil && block.Loc.End != nil {
				f.emitCommentsBeforeClose(block.Loc.End.Line)
			}
		})
		f.writeIndent()
		f.write("}")
	}
}

// huggedList returns the list a block arg holds when it was written hugging
// the braces across lines, `{[` and `]}`:
//
//	p {[
//	  x,
//	  y,
//	]}
//
// That's a block of no params and only a list, spanning lines, with nothing
// between the brackets and the braces at either end. Otherwise it returns nil
// and the block formats as usual.
func (f *Formatter) huggedList(b *BlockArg) *List {
	if len(b.Args) > 0 || b.Loc == nil || b.Loc.End == nil {
		return nil
	}
	block, ok := b.BodyNode.(*Block)
	if !ok || len(block.Forms) != 1 {
		return nil
	}
	list, ok := block.Forms[0].(*List)
	if !ok || len(list.Elements) == 0 || list.Loc == nil || list.Loc.End == nil {
		return nil
	}
	// Spanning lines is enough: elements sharing a line between `{[` and
	// `]}` stay hugged, on that line.
	if list.Loc.End.Line == list.Loc.Line {
		return nil
	}
	opens := list.Loc.Line == b.Loc.Line && list.Loc.Column == b.Loc.Column+1
	closes := list.Loc.End.Line == b.Loc.End.Line && list.Loc.End.Column == b.Loc.End.Column-1
	if !opens || !closes {
		return nil
	}
	return list
}

func (f *Formatter) formatUnaryNegation(u *UnaryNegation) {
	f.write("!")
	f.formatNode(u.Expr)
}

func (f *Formatter) formatUnaryMinus(u *UnaryMinus) {
	f.write("-")
	f.formatNode(u.Expr)
}

func (f *Formatter) formatFunctionRef(r *FunctionRef) {
	f.write("&")
	f.formatWithoutAutoCall(r.Expr)
}

// References and asserted callees suppress auto-calling at their operand,
// through grouping but not in its children. Keep an explicit call there.
func (f *Formatter) formatWithoutAutoCall(n Node) {
	operand := n
	for {
		group, ok := operand.(*Grouped)
		if !ok {
			break
		}
		operand = group.Expr
	}
	previous := f.explicitCall
	f.explicitCall, _ = operand.(*FunCall)
	defer func() { f.explicitCall = previous }()
	f.formatNode(n)
}

func (f *Formatter) formatNonNullAssert(n *NonNullAssert) {
	if n.Callee {
		f.formatWithoutAutoCall(n.Expr)
	} else {
		f.formatNode(n.Expr)
	}
	f.write("!")
}

func (f *Formatter) formatGrouped(g *Grouped) {
	// Check if this grouped expression spans multiple lines, or will once
	// formatted (e.g. a case, which always spans lines)
	multiline := g.Loc != nil && g.Loc.End != nil && g.Loc.End.Line > g.Loc.Line
	if !multiline {
		_, inline := f.renderInline(g.Expr, f.col+len("("))
		multiline = !inline
	}

	f.write("(")
	if multiline {
		f.newline()
		f.indented(func() {
			f.writeIndent()
			f.formatNode(g.Expr)
			f.emitTrailingComment(nodeEndLine(g.Expr))
			f.newline()
		})
		f.writeIndent()
	} else {
		f.formatNode(g.Expr)
	}
	f.write(")")
}

// formatLogicalOp formats and/or operators, supporting multiline layout.
// When the original source had the operator split across lines, the operands
// are collected into a flat list and each continuation is placed on its own
// line with a leading operator, indented one level:
//
//	condition_a
//	  and condition_b
//	  and condition_c
func (f *Formatter) formatLogicalOp(node Node, left, right Node, op string) {
	if !f.wasLogicalOpMultiline(node, op) {
		f.formatBinaryOp(left, right, op)
		return
	}

	// Collect all chained operands of the same operator into a flat list.
	operands := f.collectLogicalOperands(node, op)

	// Format first operand
	first := operands[0]
	leftNeedsParens := needsParensForPrecedence(first, op, true)
	if leftNeedsParens {
		f.write("(")
	}
	f.formatNode(first)
	if leftNeedsParens {
		f.write(")")
	}

	// Format remaining operands on new lines with leading operator.
	// Copied literals leave their end-line comments for their parent to emit.
	f.indented(func() {
		for i, operand := range operands[1:] {
			f.emitTrailingComment(nodeEndLine(operands[i]))
			f.newline()
			f.writeIndent()
			f.write(op)
			f.write(" ")
			rightNeedsParens := needsParensForPrecedence(operand, op, false)
			if rightNeedsParens {
				f.write("(")
			}
			f.formatNode(operand)
			if rightNeedsParens {
				f.write(")")
			}
		}
	})
}

// wasLogicalOpMultiline checks if any part of a chained and/or expression was
// originally written across multiple lines.
func (f *Formatter) wasLogicalOpMultiline(node Node, op string) bool {
	var left, right Node
	switch n := node.(type) {
	case *LogicalAnd:
		left, right = n.Left, n.Right
	case *LogicalOr:
		left, right = n.Left, n.Right
	default:
		return false
	}

	leftEnd := nodeEndLine(left)
	rightLoc := right.GetSourceLocation()
	if leftEnd > 0 && rightLoc != nil && rightLoc.Line > leftEnd {
		return true
	}

	// Recurse into left child if it's the same operator
	if nodeOperator(left) == op {
		return f.wasLogicalOpMultiline(left, op)
	}
	return false
}

// collectLogicalOperands flattens a left-associative chain of the same logical
// operator into a list of operands. For example, (a and b) and c becomes [a, b, c].
func (f *Formatter) collectLogicalOperands(node Node, op string) []Node {
	var left, right Node
	switch n := node.(type) {
	case *LogicalAnd:
		if op == "and" {
			left, right = n.Left, n.Right
		}
	case *LogicalOr:
		if op == "or" {
			left, right = n.Left, n.Right
		}
	}

	if left == nil {
		return []Node{node}
	}

	// Recurse into left child if it's the same operator
	leftOperands := f.collectLogicalOperands(left, op)
	return append(leftOperands, right)
}

func (f *Formatter) formatBinaryOp(left, right Node, op string) {
	// Check if left operand needs parentheses
	leftNeedsParens := needsParensForPrecedence(left, op, true)
	if leftNeedsParens {
		f.write("(")
	}
	f.formatNode(left)
	if leftNeedsParens {
		f.write(")")
	}

	// Check if right operand needs parentheses (for right-associativity issues)
	rightNeedsParens := needsParensForPrecedence(right, op, false)
	formatRight := func() {
		if rightNeedsParens {
			f.write("(")
		}
		f.formatNode(right)
		if rightNeedsParens {
			f.write(")")
		}
	}

	leftEnd := nodeEndLine(left)
	rightLoc := right.GetSourceLocation()
	if leftEnd > 0 && rightLoc != nil && rightLoc.Line > leftEnd {
		f.emitTrailingComment(leftEnd)
		f.indented(func() {
			f.newline()
			f.writeIndent()
			f.write(op)
			f.write(" ")
			formatRight()
		})
	} else {
		f.write(" ")
		f.write(op)
		f.write(" ")
		formatRight()
	}
}

// needsParensForPrecedence checks if an expression needs parentheses in a binary operation
func needsParensForPrecedence(node Node, parentOp string, isLeft bool) bool {
	childOp := nodeOperator(node)
	if childOp == "" {
		return false
	}

	parentPrec := operatorPrecedence(parentOp)
	childPrec := operatorPrecedence(childOp)

	// If child has lower precedence, needs parens
	if childPrec < parentPrec {
		return true
	}

	// For same precedence on right side, needs parens for left-associative ops
	if childPrec == parentPrec && !isLeft && isLeftAssociative(parentOp) {
		return true
	}

	return false
}

func nodeOperator(node Node) string {
	switch node.(type) {
	case *Addition:
		return "+"
	case *Subtraction:
		return "-"
	case *Multiplication:
		return "*"
	case *Division:
		return "/"
	case *Modulo:
		return "%"
	case *LessThan:
		return "<"
	case *LessThanEqual:
		return "<="
	case *GreaterThan:
		return ">"
	case *GreaterThanEqual:
		return ">="
	case *Equality:
		return "=="
	case *Inequality:
		return "!="
	case *LogicalAnd:
		return "and"
	case *LogicalOr:
		return "or"
	case *Default:
		return "??"
	default:
		return ""
	}
}

func operatorPrecedence(op string) int {
	switch op {
	case "??":
		return 0 // Lowest precedence
	case "or":
		return 1
	case "and":
		return 2
	case "==", "!=":
		return 3
	case "<", "<=", ">", ">=":
		return 4
	case "+", "-":
		return 5
	case "*", "/", "%":
		return 6
	default:
		return -1
	}
}

func isLeftAssociative(op string) bool {
	// ?? is right-associative; all other operators are left-associative
	return op != "??"
}

// formatDocString writes doc on lines of its own, up to where what it documents
// goes.
func (f *Formatter) formatDocString(doc string) {
	f.write(`"""`)
	f.newline()
	lines := strings.SplitSeq(strings.TrimSpace(doc), "\n")
	for line := range lines {
		if line != "" {
			f.writeIndent()
			f.write(line)
		}
		f.newline()
	}
	f.writeIndent()
	f.write(`"""`)
	f.newline()
	f.writeIndent()
}

func (f *Formatter) formatTypeNode(t TypeNode) {
	switch tn := t.(type) {
	case *NamedTypeNode:
		if tn.Base != nil {
			// The whole qualifier: `Outer.Alpha.Box` is not `Alpha.Box`.
			f.formatTypeNode(tn.Base)
			f.write(".")
		}
		f.write(tn.Name)
	case NonNullTypeNode:
		f.formatTypeNode(tn.Elem)
		f.write("!")
	case NullableTypeNode:
		f.formatTypeNode(tn.Elem)
		f.write("?")
	case ListTypeNode:
		f.write("[")
		f.formatTypeNode(tn.Elem)
		f.write("]")
	case *AppliedTypeNode:
		f.formatTypeNode(tn.Base)
		f.write("[")
		for i, arg := range tn.Args {
			if i > 0 {
				f.write(", ")
			}
			f.formatTypeNode(arg)
		}
		f.write("]")
	case ObjectTypeNode:
		f.write("{{")
		for i, field := range tn.Fields {
			if i > 0 {
				f.write(", ")
			}
			f.write(f.fieldName(field.Key))
			f.write(": ")
			f.formatTypeNode(field.Type)
		}
		f.write("}}")
	case FunTypeNode:
		// Function type: (args): returnType
		// If no args, just output the return type directly (for interface field types)
		if len(tn.Args) == 0 {
			f.formatTypeNode(tn.Ret)
		} else {
			f.write("(")
			for i, arg := range tn.Args {
				if i > 0 {
					f.write(", ")
				}
				f.write(f.ident(arg.Name.Name))
				f.write(": ")
				f.formatTypeNode(arg.Type_)
			}
			f.write("): ")
			f.formatTypeNode(tn.Ret)
		}
	case VariableTypeNode:
		f.write(tn.Name)
	default:
		f.write(fmt.Sprintf("%v", t))
	}
}

func (f *Formatter) estimateTypeLength(t TypeNode) int {
	temp := &Formatter{}
	temp.formatTypeNode(t)
	return len(temp.buf.String())
}
