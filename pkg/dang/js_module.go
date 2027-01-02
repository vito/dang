package dang

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Inlining a binding's JS module (see jsgen_ffi.go): the ES module's source
// becomes the body of a function, its `export` keywords dropped. Everything
// else is kept byte for byte, on its own line, so what matters is telling the
// module's own syntax from text that looks like it: `export const x` in a
// template, a comment or a regular expression. So the source is scanned into
// tokens as JavaScript's grammar reads them (jsScanner), and only the export
// declarations among them are touched.

// inlineESModule turns an ES module's source into a strict function's body,
// with the local names of its exports, by exported name. It takes a
// restricted shape: exports are declarations (`export function f`, `export
// async function f`, `export class C`, `export const a = 1, b = 2`) or lists
// (`export { a, b as c }`). What a function can't do as a module would is
// refused, with its line: there is no bundler to resolve imports and
// re-exports, and a classic script has no import.meta or top-level await. An
// import() is an expression, which works in a script, and is refused unless
// dynamicImports is set.
func inlineESModule(src string, dynamicImports bool) (string, map[string]string, error) {
	toks, err := scanJS(src)
	if err != nil {
		return "", nil, err
	}
	m := &jsModuleSource{src: src, toks: toks, exports: map[string]string{}}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind != jsWord {
			continue
		}
		switch t.text {
		case "import":
			if err := m.checkImport(i, dynamicImports); err != nil {
				return "", nil, err
			}
		case "await", "return":
			if t.inFunc {
				continue
			}
			if t.text == "await" {
				return "", nil, t.errorf("top-level await isn't supported")
			}
			return "", nil, t.errorf("return outside a function")
		case "export":
			if t.depth > 0 {
				return "", nil, t.errorf("unexpected export: it must be at the top level")
			}
			if err := m.export(i); err != nil {
				return "", nil, err
			}
		}
	}
	if err := m.checkDeclared(); err != nil {
		return "", nil, err
	}
	return m.apply(), m.exports, nil
}

type jsModuleSource struct {
	src     string
	toks    []jsToken
	exports map[string]string
	// listed are the local names in export lists, which must be declared.
	listed []jsToken
	edits  []jsEdit
	// lists are the token ranges of export lists.
	lists [][2]int
}

// jsEdit replaces src[start:end] with text.
type jsEdit struct {
	start, end int
	text       string
}

// at is the token at i, or the zero token past the end.
func (m *jsModuleSource) at(i int) jsToken {
	if i < len(m.toks) {
		return m.toks[i]
	}
	return jsToken{}
}

func (m *jsModuleSource) checkImport(i int, dynamic bool) error {
	t, next := m.toks[i], m.at(i+1)
	switch {
	case next.is("."):
		return t.errorf("import.%s isn't supported: the module is inlined into a classic script", m.at(i+2).text)
	case !next.is("("):
		return t.errorf("the module can't import (there is no bundler); put what it needs in the module")
	case !dynamic:
		return t.errorf("the module can't use import(), whatever it loads: it has to hold all it needs; put that in the module")
	}
	// A dynamic import is an expression, which works in a script too, but
	// one relative to the module would load relative to the bundle.
	j := i + 2
	for m.at(j).is("(") {
		j++
	}
	if arg := m.at(j); arg.kind == jsString || arg.kind == jsTemplate {
		if path := strings.Trim(arg.text, "\"'`"); strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
			return t.errorf("the module can't import %s: it is inlined into the bundle, so a relative path would resolve from there", arg.text)
		}
	}
	return nil
}

// export handles the export declaration at token i.
func (m *jsModuleSource) export(i int) error {
	t, next := m.toks[i], m.at(i+1)
	unsupported := func(at jsToken) error {
		if at.kind == jsEOF {
			at = t
		}
		return at.errorf("unsupported export; export a function, a class, or const, let or var names")
	}
	switch {
	case next.is("default"):
		return t.errorf("default exports aren't supported; export a name")
	case next.is("*"):
		return t.errorf("re-exports aren't supported")
	case next.is("{"):
		return m.exportList(i)
	}

	// A declaration: drop the keyword and the spaces after it.
	end := t.end
	for end < len(m.src) && (m.src[end] == ' ' || m.src[end] == '\t') {
		end++
	}
	m.edits = append(m.edits, jsEdit{start: t.start, end: end})

	j := i + 1
	switch next.text {
	case "const", "let", "var":
		return m.exportVars(j+1, unsupported)
	case "async":
		j++
		if !m.at(j).is("function") || m.at(j).newline {
			return unsupported(next)
		}
		fallthrough
	case "function":
		j++
		if m.at(j).is("*") {
			j++
		}
	case "class":
		j++
	default:
		return unsupported(next)
	}
	if name := m.at(j); name.kind == jsWord && name.text != "extends" {
		return m.add(name, name.text, name.text)
	}
	return unsupported(next)
}

// exportVars adds the names a declaration declares, from its first one, at
// token j, on.
func (m *jsModuleSource) exportVars(j int, unsupported func(jsToken) error) error {
	for {
		name := m.at(j)
		if name.kind != jsWord {
			return unsupported(name)
		}
		if err := m.add(name, name.text, name.text); err != nil {
			return err
		}
		// Up to the comma before the next one, if any: a comma at the
		// top level of an initializer can't be anything else.
		for j++; ; j++ {
			t := m.at(j)
			if t.kind == jsEOF || t.depth == 0 && (t.is(";") || t.starts) {
				return nil
			}
			if t.depth == 0 && t.is(",") {
				break
			}
		}
		j++
	}
}

// exportList handles the list at token i: `export { a, b as c }`.
func (m *jsModuleSource) exportList(i int) error {
	t := m.toks[i]
	j := i + 2
	for !m.at(j).is("}") {
		local := m.at(j)
		if local.kind == jsString && m.at(j+1).is("as") {
			// Only a re-export's local name may be a string.
			return t.errorf("re-exports aren't supported")
		}
		if local.kind != jsWord {
			return local.errorf("unsupported export %s", local.text)
		}
		j++
		name := local
		if m.at(j).is("as") {
			name = m.at(j + 1)
			if name.kind != jsWord {
				return name.errorf("unsupported export %s as %s", local.text, name.text)
			}
			j += 2
		}
		if !m.at(j).is(",") && !m.at(j).is("}") {
			return m.at(j).errorf("unexpected %s in an export list", m.at(j).text)
		}
		if err := m.add(name, name.text, local.text); err != nil {
			return err
		}
		m.listed = append(m.listed, local)
		if m.at(j).is(",") {
			j++
		}
	}
	if m.at(j + 1).is("from") {
		return t.errorf("re-exports aren't supported")
	}
	// An empty statement takes the list's place, lest the ones around it
	// run together, on as many lines.
	end := m.toks[j].end
	if m.at(j + 1).is(";") {
		end = m.toks[j+1].end
	}
	m.edits = append(m.edits, jsEdit{start: t.start, end: end, text: ";" + strings.Repeat("\n", strings.Count(m.src[t.start:end], "\n"))})
	m.lists = append(m.lists, [2]int{i, j})
	return nil
}

func (m *jsModuleSource) add(at jsToken, name, local string) error {
	if strings.Contains(name+local, "\\") {
		return at.errorf("unsupported export %s: write the name without escapes", at.text)
	}
	if _, dup := m.exports[name]; dup {
		return at.errorf("%s is exported twice", name)
	}
	m.exports[name] = local
	return nil
}

// checkDeclared refuses a list exporting a name the module says nowhere else,
// which JavaScript refuses too.
func (m *jsModuleSource) checkDeclared() error {
	if len(m.listed) == 0 {
		return nil
	}
	named := map[string]bool{}
	lists := m.lists
	for i, t := range m.toks {
		if len(lists) > 0 && i > lists[0][1] {
			lists = lists[1:]
		}
		if t.kind == jsWord && (len(lists) == 0 || i < lists[0][0]) {
			named[t.text] = true
		}
	}
	for _, t := range m.listed {
		if !named[t.text] {
			return t.errorf("%s is exported but not declared", t.text)
		}
	}
	return nil
}

func (m *jsModuleSource) apply() string {
	sort.Slice(m.edits, func(i, j int) bool { return m.edits[i].start < m.edits[j].start })
	var b strings.Builder
	at := 0
	for _, e := range m.edits {
		b.WriteString(m.src[at:e.start])
		b.WriteString(e.text)
		at = e.end
	}
	b.WriteString(m.src[at:])
	body := b.String()
	if strings.HasPrefix(body, "#!") {
		// Only a file may start with a hashbang.
		body = "//" + body[2:]
	}
	return body
}

type jsTokenKind int

const (
	jsEOF jsTokenKind = iota
	// jsWord is an identifier or keyword, jsName one that only names
	// something: a property, a key, a private name.
	jsWord
	jsName
	jsNumber
	jsString
	jsTemplate // up to a substitution, or the end
	jsRegexp
	jsPunct
)

type jsToken struct {
	kind       jsTokenKind
	text       string
	start, end int
	line       int
	// newline: a line ends between the previous token and this one.
	newline bool
	// depth counts the brackets around the token; an opening one is at
	// the depth it is in, as is its closing one.
	depth int
	// starts: the token begins a statement.
	starts bool
	// inFunc: the token is in a function's parameters or body.
	inFunc bool
}

// is reports whether t is the word or punctuator s.
func (t jsToken) is(s string) bool {
	return (t.kind == jsPunct || t.kind == jsWord) && t.text == s
}

func (t jsToken) errorf(format string, args ...any) error {
	return fmt.Errorf("line %d: %s", t.line, fmt.Sprintf(format, args...))
}

// jsState is what the grammar expects next, which is what decides whether a /
// divides or starts a regular expression, and whether a { is a block's.
type jsState int

const (
	jsAtStmt     jsState = iota // a statement
	jsAtOperand                 // an operand, inside an expression
	jsAtOperator                // an operator, after an operand
)

type jsFrameKind int

const (
	jsBlockFrame jsFrameKind = iota // a block, a declared function's body, a list of exports
	jsExprBody                      // a function expression's body
	jsMethodBody                    // a method's, or a class's static block
	jsObjectFrame
	jsClassFrame
	jsParenFrame
	jsBracketFrame
	jsSubstFrame // ${ ... } in a template
)

// jsFrame is an open bracket, or the program.
type jsFrame struct {
	kind jsFrameKind
	open jsToken
	// after is the state its closing leaves.
	after jsState
	// body, for the parentheses of a function's parameters, is the kind of
	// the body that follows them.
	body    jsFrameKind
	hasBody bool
	// inFunc: inside a function.
	inFunc bool
	// arrow is set in the body of an arrow function that has no braces:
	// one more than the conditionals open where it began.
	arrow int
	// conds counts the conditionals (? ... :) whose : is still to come.
	conds int
	// classes are the classes begun whose body is still to come: whether
	// each is an expression.
	classes []bool
	// key: in an object or class, a property's name comes next.
	key bool
	// names: every word is a name (an import or export list's).
	names bool
	// exprClass: a class expression's body.
	exprClass bool
	// isFor: the parentheses of a for.
	isFor bool
}

type jsScanner struct {
	src    string
	pos    int
	line   int
	toks   []jsToken
	frames []*jsFrame
	state  jsState
	// starts: the token coming next begins a statement.
	starts bool
	// funcBody is the kind of the function body that must come next.
	funcBody    jsFrameKind
	hasFuncBody bool
	// fn is the function keyword whose parameters come next: the kind of
	// its body.
	fn    jsFrameKind
	hasFn bool
	// control is the word before the parentheses that come next: if, for...
	control string
	// beforeAsync is the state before the `async` just scanned.
	beforeAsync jsState
}

// jsOperandWords are the keywords an operand follows.
var jsOperandWords = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "new": true, "delete": true,
	"void": true, "throw": true, "case": true, "yield": true, "await": true, "extends": true,
	"const": true, "let": true, "var": true, "default": true,
}

// jsPuncts are the punctuators of several characters whose parts would be
// read otherwise, longest first.
var jsPuncts = []string{"...", "??=", "=>", "++", "--", "?.", "??", "==", "!=", "<=", ">="}

// scanJS splits an ES module's source into tokens. It doesn't check the
// module's syntax beyond what splitting it needs: node and browsers do.
func scanJS(src string) ([]jsToken, error) {
	s := &jsScanner{src: src, line: 1, frames: []*jsFrame{{}}}
	if strings.HasPrefix(src, "#!") {
		s.toLineEnd()
	}
	for {
		newline, err := s.space()
		if err != nil {
			return nil, err
		}
		if s.pos >= len(s.src) {
			break
		}
		if err := s.token(newline); err != nil {
			return nil, err
		}
	}
	if len(s.frames) > 1 {
		open := s.top().open
		if open.kind == jsTemplate {
			return nil, open.errorf("a template's substitution is never closed")
		}
		return nil, open.errorf("%s is never closed", open.text)
	}
	return s.toks, nil
}

func (s *jsScanner) top() *jsFrame { return s.frames[len(s.frames)-1] }

func (s *jsScanner) errorf(format string, args ...any) error {
	return jsToken{line: s.line}.errorf(format, args...)
}

// lineEnd is the length of the line terminator at i, or 0.
func (s *jsScanner) lineEnd(i int) int {
	switch rest := s.src[i:]; {
	case strings.HasPrefix(rest, "\r\n"):
		return 2
	case strings.HasPrefix(rest, "\n"), strings.HasPrefix(rest, "\r"):
		return 1
	case strings.HasPrefix(rest, "\u2028"), strings.HasPrefix(rest, "\u2029"):
		return 3
	}
	return 0
}

// skipTo moves past src[pos:end], counting the lines editors do.
func (s *jsScanner) skipTo(end int) {
	s.line += strings.Count(s.src[s.pos:end], "\n")
	s.pos = end
}

func (s *jsScanner) toLineEnd() {
	for s.pos < len(s.src) && s.lineEnd(s.pos) == 0 {
		s.pos++
	}
}

// space skips spaces and comments, reporting whether a line ended.
func (s *jsScanner) space() (bool, error) {
	newline := len(s.toks) == 0
	for s.pos < len(s.src) {
		rest := s.src[s.pos:]
		if n := s.lineEnd(s.pos); n > 0 {
			newline = true
			s.skipTo(s.pos + n)
			continue
		}
		switch {
		case strings.HasPrefix(rest, "//"):
			s.toLineEnd()
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				return false, s.errorf("a comment is never closed")
			}
			if strings.ContainsAny(rest[:end+2], "\n\r\u2028\u2029") {
				newline = true
			}
			s.skipTo(s.pos + end + 4)
		case strings.HasPrefix(rest, "<!--"), newline && strings.HasPrefix(rest, "-->"):
			// Operators in a module, but a comment in a classic script,
			// which the bundle is.
			return false, s.errorf("<!-- and --> start comments in the classic script the module is inlined into; put spaces in them")
		default:
			r, n := utf8.DecodeRuneInString(rest)
			if !jsSpace(r) {
				return newline, nil
			}
			s.pos += n
		}
	}
	return newline, nil
}

// jsSpace: JavaScript has a byte order mark be a space anywhere.
func jsSpace(r rune) bool { return r == '\ufeff' || unicode.IsSpace(r) }

// jsWordStart takes any character outside ASCII, which nothing else but
// spaces, strings and comments may hold: node knows which a name may.
func jsWordStart(r rune) bool {
	return r == '$' || r == '_' || r == '\\' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= utf8.RuneSelf && !jsSpace(r)
}

func jsWordPart(r rune) bool {
	return jsWordStart(r) || r >= '0' && r <= '9'
}

func (s *jsScanner) wordEnd(i int) int {
	for i < len(s.src) {
		r, n := utf8.DecodeRuneInString(s.src[i:])
		if r == '\\' && strings.HasPrefix(s.src[i:], "\\u{") {
			if end := strings.IndexByte(s.src[i:], '}'); end > 0 {
				i += end + 1
				continue
			}
		}
		if !jsWordPart(r) {
			break
		}
		i += n
	}
	return i
}

// emit adds the token src[pos:end], and moves past it.
func (s *jsScanner) emit(kind jsTokenKind, end int, newline bool) {
	f := s.top()
	s.toks = append(s.toks, jsToken{
		kind: kind, text: s.src[s.pos:end], start: s.pos, end: end, line: s.line,
		newline: newline, depth: len(s.frames) - 1, starts: s.starts, inFunc: f.inFunc || f.arrow > 0,
	})
	s.starts = false
	s.skipTo(end)
}

func (s *jsScanner) token(newline bool) error {
	rest := s.src[s.pos:]
	r, size := utf8.DecodeRuneInString(rest)
	digit := func(i int) bool { return i < len(rest) && rest[i] >= '0' && rest[i] <= '9' }
	switch {
	case jsWordStart(r):
		s.word(newline)
		return nil
	case r == '#' && len(rest) > 1:
		s.begin(newline)
		s.emit(jsName, s.wordEnd(s.pos+1), newline)
		s.state = jsAtOperator
		return nil
	case digit(0) || r == '.' && digit(1):
		s.begin(newline)
		s.emit(jsNumber, s.numberEnd(), newline)
		s.state = jsAtOperator
		return nil
	case r == '"' || r == '\'':
		end, err := s.stringEnd(byte(r))
		if err != nil {
			return err
		}
		s.begin(newline)
		s.emit(jsString, end, newline)
		s.state = jsAtOperator
		return nil
	case r == '`':
		if s.state == jsAtStmt {
			s.begin(newline)
		}
		return s.template(newline)
	case r == '/' && s.state != jsAtOperator:
		end, err := s.regexpEnd()
		if err != nil {
			return err
		}
		s.begin(newline)
		s.emit(jsRegexp, end, newline)
		s.state = jsAtOperator
		return nil
	}
	for _, p := range jsPuncts {
		if strings.HasPrefix(rest, p) && (p != "?." || !digit(2)) {
			size = len(p)
			break
		}
	}
	if !strings.ContainsRune("{}()[];,<>+-*/%&|^!~?:=.", r) {
		return s.errorf("unexpected %q", r)
	}
	return s.punct(rest[:size], newline)
}

// begin readies the state for a token that can't continue an expression: after
// an operand, on a new line, it begins a statement (or a class's next field).
func (s *jsScanner) begin(newline bool) {
	f := s.top()
	if newline && s.state != jsAtOperand {
		switch f.kind {
		case jsClassFrame:
			f.key = true
			f.arrow, f.conds = 0, 0
		case jsBlockFrame, jsExprBody, jsMethodBody:
			s.state = jsAtStmt
		}
	}
	if s.state == jsAtStmt {
		f.arrow, f.conds = 0, 0
		s.starts = true
	}
}

func (s *jsScanner) prevIs(words ...string) bool {
	if len(s.toks) == 0 {
		return false
	}
	for _, w := range words {
		if s.toks[len(s.toks)-1].is(w) {
			return true
		}
	}
	return false
}

func (s *jsScanner) word(newline bool) {
	f := s.top()
	end := s.wordEnd(s.pos)
	text := s.src[s.pos:end]
	if s.prevIs(".", "?.") {
		s.emit(jsName, end, newline)
		s.state = jsAtOperator
		return
	}
	if text == "in" || text == "instanceof" {
		if s.state == jsAtOperator && !f.key {
			s.emit(jsWord, end, newline)
			s.state = jsAtOperand
			return
		}
	}
	s.begin(newline)
	if f.names {
		s.emit(jsWord, end, newline)
		return
	}
	if f.key {
		s.emit(jsName, end, newline)
		s.state = jsAtOperator
		return
	}
	before, prevAsync := s.state, s.prevIs("async") && !newline
	s.emit(jsWord, end, newline)
	s.state = jsAtOperator
	switch text {
	case "async":
		s.beforeAsync = before
	case "function":
		if prevAsync {
			before = s.beforeAsync
		}
		s.hasFn, s.fn = true, jsBlockFrame
		if before == jsAtOperand {
			s.fn = jsExprBody
		}
	case "class":
		f.classes = append(f.classes, before == jsAtOperand)
	case "if", "while", "for", "with", "switch", "catch":
		s.control = text
		if text == "catch" {
			s.state = jsAtStmt
		}
	case "else", "do", "try", "finally", "export":
		s.state = jsAtStmt
	case "of":
		if f.isFor {
			s.state = jsAtOperand
		}
	default:
		if jsOperandWords[text] {
			s.state = jsAtOperand
		}
		if text == "await" && s.control == "for" {
			return
		}
		if text != "await" {
			s.control = ""
		}
	}
}

func (s *jsScanner) numberEnd() int {
	i := s.pos
	at := func(j int) byte {
		if j < len(s.src) {
			return s.src[j]
		}
		return 0
	}
	digits := func() {
		for at(i) >= '0' && at(i) <= '9' || at(i) == '_' {
			i++
		}
	}
	if at(i) == '0' && strings.IndexByte("xXoObB", at(i+1)) >= 0 && at(i+1) != 0 {
		return s.wordEnd(i)
	}
	digits()
	if at(i) == '.' {
		i++
		digits()
	}
	if at(i) == 'e' || at(i) == 'E' {
		i++
		if at(i) == '+' || at(i) == '-' {
			i++
		}
		digits()
	}
	if at(i) == 'n' {
		i++
	}
	return i
}

func (s *jsScanner) stringEnd(quote byte) (int, error) {
	for i := s.pos + 1; i < len(s.src); i++ {
		switch c := s.src[i]; c {
		case quote:
			return i + 1, nil
		case '\\':
			i++
			if strings.HasPrefix(s.src[i:], "\r\n") {
				i++
			}
		case '\n', '\r':
			return 0, s.errorf("a string is never closed")
		}
	}
	return 0, s.errorf("a string is never closed")
}

func (s *jsScanner) regexpEnd() (int, error) {
	class := false
	for i := s.pos + 1; i < len(s.src) && s.lineEnd(i) == 0; i++ {
		switch s.src[i] {
		case '\\':
			i++
			if i >= len(s.src) || s.lineEnd(i) > 0 {
				return 0, s.errorf("a regular expression is never closed")
			}
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				return s.wordEnd(i + 1), nil
			}
		}
	}
	return 0, s.errorf("a regular expression is never closed")
}

// template scans a template from its ` or the } closing a substitution, up to
// the next substitution or its end.
func (s *jsScanner) template(newline bool) error {
	for i := s.pos + 1; i < len(s.src); i++ {
		switch {
		case s.src[i] == '\\':
			i++
		case s.src[i] == '`':
			s.emit(jsTemplate, i+1, newline)
			s.state = jsAtOperator
			return nil
		case strings.HasPrefix(s.src[i:], "${"):
			s.emit(jsTemplate, i+2, newline)
			s.push(jsSubstFrame, jsAtOperator)
			s.state = jsAtOperand
			return nil
		}
	}
	return s.errorf("a template is never closed")
}

// push opens a frame, at the bracket just scanned.
func (s *jsScanner) push(kind jsFrameKind, after jsState) *jsFrame {
	outer := s.top()
	f := &jsFrame{kind: kind, after: after, open: s.toks[len(s.toks)-1], inFunc: outer.inFunc || outer.arrow > 0}
	s.frames = append(s.frames, f)
	return f
}

func (s *jsScanner) punct(p string, newline bool) error {
	f := s.top()
	control := s.control
	s.control = ""
	if f.kind == jsObjectFrame && f.key && (p == "," || p == "}" || p == "=") {
		// In an object, a name alone is a variable's too: { a, b = 1 }.
		if last := &s.toks[len(s.toks)-1]; last.kind == jsName {
			last.kind = jsWord
		}
	}
	switch p {
	case "{":
		s.brace(newline)
		return nil
	case "(", "[":
		if f.kind == jsClassFrame && f.key && p == "[" || s.state == jsAtStmt {
			s.begin(newline)
		}
		s.emit(jsPunct, s.pos+1, newline)
		if p == "[" {
			s.push(jsBracketFrame, jsAtOperator)
			s.state = jsAtOperand
			return nil
		}
		in := s.push(jsParenFrame, jsAtOperator)
		in.isFor = control == "for"
		switch {
		case s.hasFn:
			in.hasBody, in.body = true, s.fn
			s.hasFn = false
			in.inFunc = true
		case f.key:
			in.hasBody, in.body = true, jsMethodBody
			in.inFunc = true
			f.key = false
		case control != "":
			// What follows if (...) is a statement, and what
			// follows switch (...) a block.
			in.after = jsAtStmt
		}
		s.state = jsAtOperand
		return nil
	case "}", ")", "]":
		return s.close(p, newline)
	}

	if p == "++" || p == "--" || p == "!" || p == "~" {
		// Prefix, unless ++ or -- directly follow an operand.
		if s.state == jsAtOperator && !newline && (p == "++" || p == "--") {
			s.emit(jsPunct, s.pos+len(p), newline)
			return nil
		}
		s.begin(newline)
		s.emit(jsPunct, s.pos+len(p), newline)
		s.state = jsAtOperand
		return nil
	}
	s.emit(jsPunct, s.pos+len(p), newline)
	switch p {
	case ".", "?.":
		s.state = jsAtOperator
	case ";":
		f.arrow, f.conds = 0, 0
		s.state = jsAtStmt
		if f.kind == jsParenFrame {
			s.state = jsAtOperand
		}
		if f.kind == jsClassFrame {
			f.key = true
		}
	case ",":
		f.arrow, f.conds = 0, 0
		s.state = jsAtOperand
		if f.kind == jsObjectFrame {
			f.key = true
		}
	case "?":
		f.conds++
		s.state = jsAtOperand
	case ":":
		s.state = jsAtOperand
		switch {
		case f.key:
			f.key = false
		case f.conds > 0:
			f.conds--
			if f.conds+1 < f.arrow {
				f.arrow = 0
			}
		case f.kind != jsParenFrame && f.kind != jsBracketFrame:
			// A label's, or a case's.
			s.state = jsAtStmt
		}
	case "=>":
		s.state = jsAtOperand
		if f.arrow == 0 {
			f.arrow = f.conds + 1
		}
	case "*":
		if !f.key && !s.hasFn {
			s.state = jsAtOperand
		}
	case "=", "...":
		f.key = false
		s.state = jsAtOperand
	default:
		s.state = jsAtOperand
	}
	return nil
}

// brace scans a {, telling what it opens.
func (s *jsScanner) brace(newline bool) {
	f := s.top()
	emit := func() { s.emit(jsPunct, s.pos+1, newline) }
	switch {
	case s.hasFuncBody:
		s.hasFuncBody = false
		emit()
		after := jsAtStmt
		if s.funcBody == jsExprBody {
			after = jsAtOperator
		}
		s.push(s.funcBody, after).inFunc = true
	case s.prevIs("export", "import"):
		emit()
		in := s.push(jsBlockFrame, jsAtStmt)
		in.names = true
	case s.prevIs("=>"):
		// The arrow's braces, not the body f.arrow is for.
		emit()
		if f.arrow == f.conds+1 {
			f.arrow = 0
		}
		s.push(jsBlockFrame, jsAtStmt).inFunc = true
	case len(f.classes) > 0 && s.state == jsAtOperator:
		expr := f.classes[len(f.classes)-1]
		f.classes = f.classes[:len(f.classes)-1]
		emit()
		after := jsAtStmt
		if expr {
			after = jsAtOperator
		}
		in := s.push(jsClassFrame, after)
		in.key = true
		s.state = jsAtOperator
		return
	case f.kind == jsClassFrame && f.key:
		// static { ... }
		emit()
		s.push(jsMethodBody, jsAtStmt).inFunc = true
	default:
		s.begin(newline)
		object := s.state != jsAtStmt
		emit()
		if object {
			s.push(jsObjectFrame, jsAtOperator).key = true
			s.state = jsAtOperator
			return
		}
		s.push(jsBlockFrame, jsAtStmt)
	}
	s.state = jsAtStmt
}

// close scans a closing bracket.
func (s *jsScanner) close(p string, newline bool) error {
	f := s.top()
	want := "}"
	switch f.kind {
	case jsParenFrame:
		want = ")"
	case jsBracketFrame:
		want = "]"
	}
	if len(s.frames) == 1 || p != want {
		return s.errorf("unexpected %s", p)
	}
	s.frames = s.frames[:len(s.frames)-1]
	if f.kind == jsSubstFrame {
		return s.template(newline)
	}
	s.emit(jsPunct, s.pos+1, newline)
	s.state = f.after
	if f.hasBody {
		s.hasFuncBody, s.funcBody = true, f.body
	}
	if outer := s.top(); f.kind == jsMethodBody {
		s.state = jsAtOperator
		if outer.kind == jsClassFrame {
			outer.key = true
		}
	}
	return nil
}
