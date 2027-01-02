package dang

import (
	"fmt"
	"strings"
	"unicode/utf16"
)

// checkJSRegexps checks the syntax of the regular expression literals in an ES
// module's source: a wrong one keeps the whole script it is in from parsing.
func checkJSRegexps(src string) error {
	toks, err := scanJS(src)
	if err != nil {
		return err
	}
	for _, t := range toks {
		if t.kind != jsRegexp {
			continue
		}
		if err := checkJSRegexp(t.text); err != nil {
			return t.errorf("the regular expression %s: %v", t.text, err)
		}
	}
	return nil
}

// checkJSRegexp checks a regular expression literal, /body/flags, by
// ECMAScript's grammar for patterns: Annex B's, or the strict one of the u and
// v flags. It leaves to the browser which names \p takes, and how v's sets
// combine.
func checkJSRegexp(literal string) error {
	end := strings.LastIndexByte(literal, '/')
	if end < 1 {
		return fmt.Errorf("it is never closed")
	}
	flags := literal[end+1:]
	u, v := strings.Contains(flags, "u"), strings.Contains(flags, "v")
	if u && v {
		return fmt.Errorf("the flags u and v can't be combined")
	}
	p := &jsPattern{src: []rune(literal[1:end]), strict: u || v, sets: v, groups: map[string]bool{}}
	if !p.strict {
		// Its characters are UTF-16's code units.
		units := utf16.Encode(p.src)
		p.src = make([]rune, len(units))
		for i, unit := range units {
			p.src[i] = rune(unit)
		}
	}
	p.countGroups()
	if _, err := p.alternatives(false); err != nil {
		return err
	}
	return nil
}

type jsPattern struct {
	src []rune
	pos int
	// strict is the grammar of the u and v flags, and sets v's classes.
	strict, sets bool
	// groups are the names of the named groups, and count how many
	// capture.
	groups map[string]bool
	count  int
}

func (p *jsPattern) at(i int) rune {
	if p.pos+i < len(p.src) {
		return p.src[p.pos+i]
	}
	return -1
}

func (p *jsPattern) has(s string) bool {
	for i, r := range []rune(s) {
		if p.at(i) != r {
			return false
		}
	}
	return true
}

// countGroups finds the groups that capture, which what comes before them may
// refer to.
func (p *jsPattern) countGroups() {
	defer func() { p.pos = 0 }()
	class := false
	for ; p.pos < len(p.src); p.pos++ {
		switch p.src[p.pos] {
		case '\\':
			p.pos++
		case '[':
			class = true
		case ']':
			class = false
		case '(':
			if class {
				continue
			}
			if p.at(1) != '?' {
				p.count++
			} else if p.at(2) == '<' && p.at(3) != '=' && p.at(3) != '!' {
				p.count++
				p.pos += 3
				name := ""
				for ; p.at(0) >= 0 && p.at(0) != '>'; p.pos++ {
					name += string(p.at(0))
				}
				p.groups[name] = true
			}
		}
	}
}

// alternatives reads up to the end, or in a group its ), returning the names of
// the groups in it.
func (p *jsPattern) alternatives(group bool) (map[string]bool, error) {
	all, here := map[string]bool{}, map[string]bool{}
	merge := func() {
		for name := range here {
			all[name] = true
		}
		here = map[string]bool{}
	}
	for {
		switch c := p.at(0); c {
		case -1:
			if group {
				return nil, fmt.Errorf("a group is never closed")
			}
			merge()
			return all, nil
		case ')':
			if !group {
				return nil, fmt.Errorf("unmatched )")
			}
			p.pos++
			merge()
			return all, nil
		case '|':
			p.pos++
			// Only one alternative matches, so each may name a group.
			merge()
		default:
			names, repeats, err := p.term()
			if err != nil {
				return nil, err
			}
			for name := range names {
				if here[name] {
					return nil, fmt.Errorf("two groups are named %s", name)
				}
				here[name] = true
			}
			quantified, err := p.quantifier()
			if err != nil {
				return nil, err
			}
			if quantified && !repeats {
				return nil, fmt.Errorf("nothing to repeat")
			}
		}
	}
}

// term reads an assertion or an atom, returning the names of the groups in it,
// and whether it can be repeated.
func (p *jsPattern) term() (map[string]bool, bool, error) {
	switch c := p.at(0); c {
	case '^', '$':
		p.pos++
		return nil, false, nil
	case '(':
		return p.group()
	case '[':
		p.pos++
		return nil, true, p.class()
	case '\\':
		if p.at(1) == 'b' || p.at(1) == 'B' {
			p.pos += 2
			return nil, false, nil
		}
		_, err := p.escape(false)
		return nil, true, err
	case '*', '+', '?':
		return nil, false, fmt.Errorf("nothing to repeat")
	case '{':
		start := p.pos
		if ok, err := p.quantifier(); ok || err != nil {
			return nil, false, fmt.Errorf("nothing to repeat")
		}
		p.pos = start
		if p.strict {
			return nil, false, fmt.Errorf("{ needs a \\ before it")
		}
	case '}', ']':
		if p.strict {
			return nil, false, fmt.Errorf("unmatched %c", c)
		}
	}
	p.pos++
	return nil, true, nil
}

func (p *jsPattern) group() (map[string]bool, bool, error) {
	p.pos++
	name, repeats := "", true
	switch {
	case p.at(0) != '?':
	case p.has("?:"):
		p.pos += 2
	case p.has("?="), p.has("?!"):
		p.pos += 2
		repeats = !p.strict
	case p.has("?<="), p.has("?<!"):
		p.pos += 3
		repeats = false
	case p.has("?<"):
		p.pos += 2
		var err error
		if name, err = p.groupName(); err != nil {
			return nil, false, err
		}
	default:
		p.pos++
		if err := p.modifiers(); err != nil {
			return nil, false, err
		}
	}
	names, err := p.alternatives(true)
	if err != nil {
		return nil, false, err
	}
	if name != "" {
		if names[name] {
			return nil, false, fmt.Errorf("two groups are named %s", name)
		}
		names[name] = true
	}
	return names, repeats, nil
}

// groupName reads a group's name, from after its <, and the > after it.
func (p *jsPattern) groupName() (string, error) {
	start := p.pos
	for ; p.at(0) != '>'; p.pos++ {
		if c := p.at(0); c < 0 || !jsWordPart(c) || p.pos == start && !jsWordStart(c) {
			return "", fmt.Errorf("invalid group name")
		}
	}
	name := string(p.src[start:p.pos])
	if name == "" {
		return "", fmt.Errorf("invalid group name")
	}
	p.pos++
	return name, nil
}

// modifiers reads the flags a group sets and unsets, (?i-s:, up to the colon.
func (p *jsPattern) modifiers() error {
	seen, minus := "", false
	for {
		c := p.at(0)
		p.pos++
		switch {
		case c == ':' && (seen != ""):
			return nil
		case c == '-' && !minus:
			minus = true
		case c == 'i' || c == 'm' || c == 's':
			if strings.ContainsRune(seen, c) {
				return fmt.Errorf("invalid group")
			}
			seen += string(c)
		default:
			return fmt.Errorf("invalid group")
		}
	}
}

// quantifier reads a quantifier, if there is one.
func (p *jsPattern) quantifier() (bool, error) {
	switch p.at(0) {
	case '*', '+', '?':
		p.pos++
	case '{':
		start := p.pos
		p.pos++
		least := p.digits()
		most, bounded := least, true
		if least != "" && p.at(0) == ',' {
			p.pos++
			most = p.digits()
			bounded = most != ""
		}
		if least == "" || p.at(0) != '}' {
			p.pos = start
			return false, nil
		}
		p.pos++
		if bounded && (len(least) > len(most) || len(least) == len(most) && least > most) {
			return false, fmt.Errorf("numbers out of order in a {} quantifier")
		}
	default:
		return false, nil
	}
	if p.at(0) == '?' {
		p.pos++
	}
	return true, nil
}

// digits reads a number, without its leading zeros.
func (p *jsPattern) digits() string {
	start := p.pos
	for p.at(0) >= '0' && p.at(0) <= '9' {
		p.pos++
	}
	s := string(p.src[start:p.pos])
	if trimmed := strings.TrimLeft(s, "0"); trimmed != "" || s == "" {
		return trimmed
	}
	return "0"
}

func (p *jsPattern) hex(at, n int) (rune, bool) {
	var x rune
	for i := 0; i < n; i++ {
		d := strings.IndexRune("0123456789abcdef", p.at(at+i)|0x20)
		if d < 0 || p.at(at+i) < 0 {
			return 0, false
		}
		x = x<<4 | rune(d)
	}
	return x, true
}

// escape reads an escape, returning the character it is of, or -1 for a set of
// them or what isn't one.
func (p *jsPattern) escape(class bool) (rune, error) {
	invalid := func() (rune, error) {
		return -1, fmt.Errorf("invalid escape \\%c", p.at(1))
	}
	c := p.at(1)
	if c < 0 {
		return -1, fmt.Errorf("\\ at the end")
	}
	skip := func(n int) { p.pos += n }
	switch c {
	case 'd', 'D', 's', 'S', 'w', 'W':
		skip(2)
		return -1, nil
	case 't', 'n', 'v', 'f', 'r':
		skip(2)
		return map[rune]rune{'t': '\t', 'n': '\n', 'v': '\v', 'f': '\f', 'r': '\r'}[c], nil
	case 'b', '-':
		if class && (c == 'b' || p.strict) {
			skip(2)
			return map[rune]rune{'b': '\b', '-': '-'}[c], nil
		}
	case 'c':
		if l := p.at(2) | 0x20; p.at(2) >= 0 && l >= 'a' && l <= 'z' {
			x := p.at(2) % 32
			skip(3)
			return x, nil
		}
		if p.strict {
			return invalid()
		}
		if class && (p.at(2) >= '0' && p.at(2) <= '9' || p.at(2) == '_') {
			x := p.at(2) % 32
			skip(3)
			return x, nil
		}
		// The \ alone is the character.
		skip(1)
		return '\\', nil
	case 'x':
		if x, ok := p.hex(2, 2); ok {
			skip(4)
			return x, nil
		}
		if p.strict {
			return invalid()
		}
	case 'u':
		if x, ok := p.hex(2, 4); ok {
			skip(6)
			if low, ok := p.hex(2, 4); p.strict && x >= 0xd800 && x < 0xdc00 && p.has("\\u") && ok && low >= 0xdc00 && low < 0xe000 {
				skip(6)
				return (x-0xd800)<<10 + (low - 0xdc00) + 0x10000, nil
			}
			return x, nil
		}
		if p.strict {
			if p.at(2) != '{' {
				return invalid()
			}
			x, i := rune(0), 3
			for ; p.at(i) != '}'; i++ {
				d, ok := p.hex(i, 1)
				if x = x<<4 | d; !ok || x > 0x10ffff {
					return invalid()
				}
			}
			if i == 3 {
				return invalid()
			}
			skip(i + 1)
			return x, nil
		}
	case 'p', 'P':
		if p.strict {
			i := 3
			for ; p.at(2) == '{' && p.at(i) >= 0 && p.at(i) != '}'; i++ {
				if c := p.at(i); c >= 0x80 || c != '=' && !jsWordPart(c) {
					return invalid()
				}
			}
			if i == 3 || p.at(i) != '}' {
				return invalid()
			}
			skip(i + 1)
			return -1, nil
		}
	case 'q':
		if class && p.sets && p.at(2) == '{' {
			for skip(3); p.at(0) >= 0 && p.at(0) != '}'; skip(1) {
				if p.at(0) == '\\' {
					skip(1)
				}
			}
			skip(1)
			return -1, nil
		}
	case 'k':
		if !class && (p.strict || len(p.groups) > 0) {
			if p.at(2) != '<' {
				return invalid()
			}
			skip(3)
			name, err := p.groupName()
			if err == nil && !p.groups[name] {
				err = fmt.Errorf("no group is named %s", name)
			}
			return -1, err
		}
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if p.strict {
			if c == '0' && (p.at(2) < '0' || p.at(2) > '9') {
				skip(2)
				return 0, nil
			}
			if c == '0' || class {
				return invalid()
			}
			skip(1)
			n := 0
			for p.at(0) >= '0' && p.at(0) <= '9' {
				if n = n*10 + int(p.at(0)-'0'); n > p.count {
					return -1, fmt.Errorf("no group %d", n)
				}
				skip(1)
			}
			return -1, nil
		}
		// An octal escape, or a back reference.
		if c < '8' {
			x, i := rune(0), 1
			for ; i < 4 && p.at(i) >= '0' && p.at(i) < '8' && x*8+p.at(i)-'0' < 256; i++ {
				x = x*8 + p.at(i) - '0'
			}
			skip(i)
			return x, nil
		}
	}
	if p.strict && !strings.ContainsRune(`^$\.*+?()[]{}|/`, c) &&
		!(class && p.sets && strings.ContainsRune("&-!#%,:;<=>@`~", c)) {
		return invalid()
	}
	skip(2)
	return c, nil
}

// class reads a class, from after its [.
func (p *jsPattern) class() error {
	if p.at(0) == '^' {
		p.pos++
	}
	if p.sets {
		return p.set()
	}
	atom := func() (rune, error) {
		if p.at(0) == '\\' {
			return p.escape(true)
		}
		p.pos++
		return p.at(-1), nil
	}
	for p.at(0) != ']' {
		if p.at(0) < 0 {
			return fmt.Errorf("[ is never closed")
		}
		from, err := atom()
		if err != nil {
			return err
		}
		if p.at(0) != '-' || p.at(1) == ']' || p.at(1) < 0 {
			continue
		}
		p.pos++
		to, err := atom()
		if err != nil {
			return err
		}
		if from < 0 || to < 0 {
			if p.strict {
				return fmt.Errorf("a range in [] needs a character at each end")
			}
		} else if from > to {
			return fmt.Errorf("a range in [] is out of order")
		}
	}
	p.pos++
	return nil
}

// set reads a class of the v flag, whose sets nest, as far as telling where it
// ends.
func (p *jsPattern) set() error {
	for {
		switch p.at(0) {
		case -1:
			return fmt.Errorf("[ is never closed")
		case ']':
			p.pos++
			return nil
		case '[':
			p.pos++
			if err := p.class(); err != nil {
				return err
			}
		case '\\':
			if _, err := p.escape(true); err != nil {
				return err
			}
		case '(', ')', '{', '}', '/', '|':
			return fmt.Errorf("%c in [] needs a \\ before it", p.at(0))
		default:
			p.pos++
		}
	}
}
