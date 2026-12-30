package dang

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Union bodies: `union Msg { Start; Loaded { read: Int! } }` declares a type for
// each alternative along with the union of them. It is only another spelling of
//
//	type Start {}
//	type Loaded { read: Int! }
//	union Msg = Start | Loaded
//
// and the parser reads it as that: the types are forms of their own, right
// before the union (see declaredForms), so everything after the parser sees
// ordinary declarations. An alternative is written like any type, without the
// word `type`: with docs, directives, interfaces, and whatever a type's braces
// may hold, or without braces. UnionDecl.Declared keeps which types were written
// in the body, for the formatter to write them back there.

// UnionBody is the body of a union that declares its alternatives.
type UnionBody struct {
	// Types are the declared types, in order. They are the same nodes as
	// those among the forms around the union.
	Types []*ObjectDecl
	Loc   *SourceLocation
}

// unionWithBody builds `union name body`.
func unionWithBody(name *Symbol, body *UnionBody, loc *SourceLocation) *UnionDecl {
	members := make([]*Symbol, len(body.Types))
	for i, t := range body.Types {
		members[i] = &Symbol{Name: t.Name.Name, Loc: t.Name.Loc}
	}
	return &UnionDecl{
		Name:       name,
		Members:    members,
		Visibility: PublicVisibility,
		Declared:   body,
		Loc:        loc,
	}
}

// unionAlternative builds the type an alternative in a union's body declares.
// One written without braces has an empty body, located where it is.
func unionAlternative(name *Symbol, block any, loc *SourceLocation) *ObjectDecl {
	body, ok := block.(*Block)
	if !ok {
		body = &Block{Loc: loc}
	}
	return &ObjectDecl{Name: name, Value: body, Visibility: PublicVisibility, Loc: loc}
}

// hasBraces reports whether t, declared in a union's body, was written with
// braces, which start after its name.
func hasBraces(t *ObjectDecl) bool {
	return t.Value.Loc.Line != t.Loc.Line || t.Value.Loc.Column != t.Loc.Column
}

// declaredForms puts the types declared in the bodies of the unions among
// forms beside them.
func declaredForms(forms []Node) []Node {
	if !slices.ContainsFunc(forms, hasUnionBody) {
		return forms
	}
	declared := make([]Node, 0, len(forms))
	for _, form := range forms {
		if hasUnionBody(form) {
			for _, t := range form.(*UnionDecl).Declared.Types {
				declared = append(declared, t)
			}
		}
		declared = append(declared, form)
	}
	return declared
}

// writtenForms undoes declaredForms: it leaves out the types written in the
// body of a union among forms.
func writtenForms(forms []Node) []Node {
	inBody := unionBodyTypes(forms)
	if len(inBody) == 0 {
		return forms
	}
	written := make([]Node, 0, len(forms))
	for _, form := range forms {
		if t, ok := form.(*ObjectDecl); ok && inBody[t] != nil {
			continue
		}
		written = append(written, form)
	}
	return written
}

// writtenBlock is b with its writtenForms.
func writtenBlock(b *Block) *Block {
	if b == nil || !slices.ContainsFunc(b.Forms, hasUnionBody) {
		return b
	}
	return &Block{Forms: writtenForms(b.Forms), Loc: b.Loc}
}

func hasUnionBody(form Node) bool {
	u, ok := form.(*UnionDecl)
	return ok && u.Declared != nil
}

// unionBodyTypes maps the types declared in the body of a union among forms to
// the union.
func unionBodyTypes(forms []Node) map[*ObjectDecl]*UnionDecl {
	var types map[*ObjectDecl]*UnionDecl
	for _, form := range forms {
		if !hasUnionBody(form) {
			continue
		}
		u := form.(*UnionDecl)
		for _, t := range u.Declared.Types {
			setIn(&types, t, u)
		}
	}
	return types
}

// checkUnionBodies rejects an alternative declared in a union's body whose
// name something else in the same scope declares too: another alternative, a
// type or a value. files are the forms of the scope, which a directory's files
// share.
//
// Two `type` declarations of one name are taken for one type, declared twice.
// That would make a bare name in a body quietly stand for a type declared
// elsewhere, where it always declares a new one.
func checkUnionBodies(errs *InferenceErrors, files ...[]Node) {
	alternatives := map[*ObjectDecl]*UnionDecl{}
	for _, forms := range files {
		for t, u := range unionBodyTypes(forms) {
			alternatives[t] = u
		}
	}
	if len(alternatives) == 0 {
		return
	}
	// The declarations of each name, those outside a body first, so that of
	// two of them the error is at the one in a body, or at the later one.
	declared := map[string]Node{}
	eachForm := func(fn func(form Node, alternative bool)) {
		for _, forms := range files {
			for _, form := range forms {
				switch form.(type) {
				case *ImportDecl:
					// An import gives way to a declaration, or says why not.
					continue
				case *DirectiveDecl:
					// Directives are named apart from types and values.
					continue
				}
				t, ok := form.(*ObjectDecl)
				fn(form, ok && alternatives[t] != nil)
			}
		}
	}
	eachForm(func(form Node, alternative bool) {
		if alternative {
			return
		}
		for _, name := range form.DeclaredSymbols() {
			if declared[name] == nil {
				declared[name] = form
			}
		}
	})
	eachForm(func(form Node, alternative bool) {
		if !alternative {
			return
		}
		t := form.(*ObjectDecl)
		name := t.Name.Name
		if other := declared[name]; other != nil {
			errs.Add(NewInferError(fmt.Errorf(
				"%s is already declared%s, and union %s declares a new type %s here: %s",
				name, declaredAt(declaredName(other), t.Name), alternatives[t].Name.Name, name,
				unionBodyCollisionHint(other, t, alternatives)), t.Name))
			return
		}
		declared[name] = form
	})
}

// unionBodyCollisionHint says what to do about the alternative t having the
// name of other.
func unionBodyCollisionHint(other Node, t *ObjectDecl, alternatives map[*ObjectDecl]*UnionDecl) string {
	union := alternatives[t]
	if o, ok := other.(*ObjectDecl); ok && alternatives[o] != union {
		return fmt.Sprintf("give it another name, or make a union of existing types with `union %s = %s | ...`",
			union.Name.Name, t.Name.Name)
	}
	return "give it another name"
}

// declaredName is the name of form, a declaration, or form itself if it has none.
func declaredName(form Node) Node {
	var name *Symbol
	switch d := form.(type) {
	case *FieldDecl:
		name = d.Name
	case *ObjectDecl:
		name = d.Name
	case *InterfaceDecl:
		name = d.Name
	case *UnionDecl:
		name = d.Name
	case *EnumDecl:
		name = d.Name
	case *ScalarDecl:
		name = d.Name
	case *FragmentDecl:
		name = d.Name
	}
	if name != nil {
		return name
	}
	return form
}

// rejectEmptyUnionBody rejects a union's body without alternatives.
func (c *current) rejectEmptyUnionBody(name *Symbol, body *UnionBody) {
	if len(body.Types) == 0 {
		c.reject(body.Loc, fmt.Sprintf("union %s declares no alternatives: name at least one in its body", name.Name))
	}
}

// rejectUnionBodyParams rejects type parameters on a union with a body.
func (c *current) rejectUnionBodyParams(name *Symbol, params []*TypeParam) {
	list := formatTypeParams(params)
	c.reject(name.Loc, fmt.Sprintf(
		"a union with a body can't have type parameters: declare its alternatives as types, and write `union %s%s = ...`",
		name.Name, list))
}

var (
	unionBodyWord = regexp.MustCompile(`^\$?[a-zA-Z_][a-zA-Z0-9_]*`)
	// A field, or a method with arguments.
	unionBodyField = regexp.MustCompile(`^&?\$?[a-zA-Z_][a-zA-Z0-9_]*(\[[^\]]*\])?[ \t]*(\(.*\)[ \t]*)?:`)
)

// unionBodyKeywords start declarations a union's body doesn't take.
var unionBodyKeywords = map[string]bool{
	"interface": true, "enum": true, "scalar": true, "union": true,
	"fragment": true, "extend": true, "directive": true, "import": true,
	"new": true, "self": true,
}

const (
	unionBodyOnly   = "a union's body only declares its alternatives, each written like a type, without the word `type`"
	unionBodyFields = "a union has no fields or methods of its own: put them in the braces of an alternative"
	unionBodyBar    = "`|` doesn't separate the alternatives a union's body declares: put each on its own line, or for a union of existing types write `union Name = A | B`"
	unionBodyApart  = "put each alternative on its own line, or separate them with `;`"
)

// rejectInUnionBody rejects what isn't an alternative in a union's body. The
// text matched is the rest of its line, after any docs and directives.
func (c *current) rejectInUnionBody() {
	text := string(c.text)
	word := unionBodyWord.FindString(text)
	rest := strings.TrimLeft(text[len(word):], " \t")
	var msg string
	switch {
	case strings.HasPrefix(text, "}"):
		msg = "no alternative follows these docs or directives"
	case strings.HasPrefix(text, ","):
		msg = "a comma doesn't separate a union's alternatives: put each on its own line, or separate them with `;`"
	case strings.HasPrefix(text, "|"), word != "" && strings.HasPrefix(rest, "|"):
		msg = unionBodyBar
	case word == "type" && unionBodyWord.MatchString(rest):
		msg = "leave out `type`: each alternative in a union's body declares one"
	case word == "pub", word == "let", unionBodyField.MatchString(text):
		msg = unionBodyFields
	case unionBodyKeywords[word]:
		msg = unionBodyOnly + ": declare anything else outside it"
	case word != "" && strings.HasPrefix(rest, "["):
		msg = "an alternative in a union's body can't have type parameters or arguments: declare it as a `type` of its own, and name it in `union Name = A | B`"
	case word != "" && strings.HasPrefix(rest, "("):
		msg = unionBodyOnly + ": write `Name { field: Type }`"
	case word != "" && unionBodyWord.MatchString(rest):
		msg = unionBodyApart
	default:
		msg = unionBodyOnly
	}
	c.rejectAtToken(text, msg)
}

// rejectAfterUnionMember rejects what follows the braces of an alternative. The
// text matched is the rest of the line.
func (c *current) rejectAfterUnionMember() {
	text := string(c.text)
	msg := unionBodyApart
	if strings.HasPrefix(text, "|") {
		msg = unionBodyBar
	}
	c.rejectAtToken(text, msg)
}

// rejectAtToken rejects the first token of text, which starts the match.
func (c *current) rejectAtToken(text, msg string) {
	loc := c.Loc()
	loc.Length = 1
	if word := unionBodyWord.FindString(text); word != "" {
		loc.Length = utf8.RuneCountInString(word)
	}
	loc.End = &SourcePosition{Line: loc.Line, Column: loc.Column + loc.Length}
	c.reject(loc, msg)
}
