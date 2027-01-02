package dang

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckJSRegexp(t *testing.T) {
	for literal, want := range map[string]string{
		`/a|b*?(?:c{2,3})+[^\]/-]$/gi`: "",
		`/(?<year>\d{4})-\k<year>/`:    "",
		`/\k<x>/`:                      "", // k, where no group has a name.
		`/(?<=a)(?<!b)(?=c)*/`:         "",
		`/{,5}a{,5}]}/`:                "", // Annex B's: as they are.
		`/[\w-a]\8\1/`:                 "",
		`/\u{1F600}{2}[😀-😁]\p{L}/u`:    "",
		`/[\p{L}--[a-z]]/v`:            "",
		`/(?i-s:a)/`:                   "",
		`/(?:(?<a>x)|(?<a>y))\k<a>/`:   "",
		`/[]/`:                         "",

		`/(/`:                    "a group is never closed",
		`/a)/`:                   "unmatched )",
		`/*a/`:                   "nothing to repeat",
		`/a**/`:                  "nothing to repeat",
		`/^*/`:                   "nothing to repeat",
		`/{2}/`:                  "nothing to repeat",
		`/(?<=a)*/`:              "nothing to repeat",
		`/a{3,2}/`:               "out of order",
		`/[z-a]/`:                "out of order",
		`/[😀-😁]/`:                "out of order", // By UTF-16's units.
		`/(?<1a>x)/`:             "invalid group name",
		`/(?<a>x)\k<b>/`:         "no group is named b",
		`/(?<a>x)(?<a>y)/`:       "two groups are named a",
		`/(?x)/`:                 "invalid group",
		`/(?=a)*/u`:              "nothing to repeat",
		`/]/u`:                   "unmatched ]",
		`/\-/u`:                  `invalid escape \-`,
		`/\1/u`:                  "no group 1",
		`/\u{110000}/u`:          `invalid escape \u`,
		`/[\w-a]/u`:              "a range",
		`/[(]/v`:                 "needs a \\ before it",
		`/a/uv`:                  "can't be combined",
		`/(?<a>x)(?:y|(?<a>z))/`: "two groups are named a",
	} {
		err := checkJSRegexp(literal)
		if want == "" {
			require.NoError(t, err, literal)
		} else {
			require.ErrorContains(t, err, want, literal)
		}
	}
}

// What is refused is what a JavaScript engine refuses, and no more: patterns
// put together at random, compared with node's own.
func TestCheckJSRegexpAgrees(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	tokens := strings.Fields(`a b 0 1 9 - - , : = ! ^ $ . | | ( ( (?: (?= (?! (?<= (?<! (?<n> ) ) ) ) ) [ [ [^ ] ] ] { } {2} {2,} {3,2} {1,3} {,2} * + ?
		\a \b \B \d \D \w \0 \1 \2 \7 \8 \01 \40 \400 \c \cA \c1 \x \x4 \x41 \u \u004 \u0041 \u{41} \u{110000} \ud83d\ude00 \ud83d \k \k<n> \k<m> \- \/ \\ \. \$ \( \) \[ \] \{ \} \| é 😀 😁`)
	type pattern struct{ Body, Flags string }
	r := rand.New(rand.NewSource(1))
	var patterns []pattern
	for range 60000 {
		var b strings.Builder
		for range 1 + r.Intn(7) {
			b.WriteString(tokens[r.Intn(len(tokens))])
		}
		// Whether two groups may have a name depends on the engine's age.
		if body := b.String(); strings.Count(body, "(?<n>") < 2 {
			patterns = append(patterns, pattern{body, []string{"", "u"}[r.Intn(2)]})
		}
	}
	in, err := json.Marshal(patterns)
	require.NoError(t, err)
	cmd := exec.Command(node, "-e", `
		const patterns = JSON.parse(require("fs").readFileSync(0, "utf8"));
		console.log(JSON.stringify(patterns.map(({Body, Flags}) => {
			try { new RegExp(Body, Flags); return ""; } catch (err) { return err.message; }
		})));`)
	cmd.Stdin = bytes.NewReader(in)
	out, err := cmd.Output()
	require.NoError(t, err)
	var want []string
	require.NoError(t, json.Unmarshal(out, &want))
	require.Len(t, want, len(patterns))
	var wrong []string
	for i, p := range patterns {
		if err := checkJSRegexp("/" + p.Body + "/" + p.Flags); (err == nil) != (want[i] == "") {
			said := "accepted"
			if err != nil {
				said = err.Error()
			}
			wrong = append(wrong, "/"+p.Body+"/"+p.Flags+": "+said+"; node: "+want[i])
		}
	}
	slices.SortFunc(wrong, func(a, b string) int { return len(a) - len(b) })
	if len(wrong) > 0 {
		t.Errorf("%d of %d disagree:\n%s", len(wrong), len(patterns), strings.Join(wrong[:min(len(wrong), 20)], "\n"))
	}
	accepted := 0
	for _, w := range want {
		if w == "" {
			accepted++
		}
	}
	require.Greater(t, accepted, len(patterns)/20, "too few patterns are valid to tell")
}
