package dang

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// maxSuggestions is how many names a "did you mean" offers at most.
const maxSuggestions = 3

// similarNames returns the candidates close in spelling to name, a name that
// was not found, closest first and at most maxSuggestions of them. Spelling
// is compared ignoring case, by edit distance (an adjacent transposition is
// one edit), allowing more edits the longer name is (see maxEdits); ties keep
// the candidates' order, so pass them in declaration order. Duplicates, and
// name itself, are skipped.
func similarNames(name string, candidates []string) []string {
	if name == "" {
		return nil
	}
	lower := strings.ToLower(name)
	n := utf8.RuneCountInString(lower)
	limit := maxEdits(n)
	type near struct {
		name string
		dist int
	}
	var found []near
	seen := map[string]bool{name: true}
	for _, cand := range candidates {
		if cand == "" || seen[cand] {
			continue
		}
		seen[cand] = true
		// Names whose lengths alone differ by more edits can't be close.
		if diff := n - utf8.RuneCountInString(cand); diff > limit || -diff > limit {
			continue
		}
		dist := EditDistance(lower, strings.ToLower(cand))
		if dist <= limit {
			found = append(found, near{cand, dist})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].dist < found[j].dist })
	if len(found) > maxSuggestions {
		found = found[:maxSuggestions]
	}
	if len(found) == 0 {
		return nil
	}
	names := make([]string, len(found))
	for i, n := range found {
		names[i] = n.name
	}
	return names
}

// maxEdits is how many edits a name of length n may be from another and
// still count as a misspelling of it. A difference in case alone is always
// a misspelling.
func maxEdits(n int) int {
	switch {
	case n <= 2:
		return 0
	case n <= 5:
		return 1
	case n <= 8:
		return 2
	default:
		return 3
	}
}

// EditDistance is the Damerau-Levenshtein distance between a and b (in its
// optimal string alignment form): how many insertions, deletions,
// substitutions and transpositions of adjacent characters turn one into the
// other. `lenght` is one edit from `length`.
func EditDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	// Three rows: two back for transpositions.
	prev2 := make([]int, len(rb)+1)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(rb)]
}

// didYouMean phrases suggestions as a question: `did you mean "href"?`,
// `did you mean "a" or "b"?`. Empty when there are none.
func didYouMean(near []string) string {
	if len(near) == 0 {
		return ""
	}
	quoted := make([]string, len(near))
	for i, n := range near {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	return "did you mean " + joinProse(quoted, "or") + "?"
}

// joinProse joins items as prose with conj: "a", "a or b", "a, b or c".
func joinProse(items []string, conj string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " " + conj + " " + items[len(items)-1]
}
