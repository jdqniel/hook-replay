package replay

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jdqniel/hook-replay/internal/render"
	"github.com/jdqniel/hook-replay/internal/store"
)

const (
	diffContext = 2
	maxDiffCell = 4_000_000 // beyond this, changed regions are shown whole
)

// Diff compares two responses by status and body. It returns one string per
// line, prefixed with "- ", "+ ", or "  ", and nil when they match. JSON bodies
// are compared by content, so key order and whitespace do not matter.
func Diff(before, after *store.Attempt) []string {
	var out []string
	if before.Status != after.Status {
		out = append(out, fmt.Sprintf("- status %d", before.Status), fmt.Sprintf("+ status %d", after.Status))
	}
	a, b := normalized(before), normalized(after)
	if a == b {
		return out
	}
	return append(out, trimContext(diffLines(strings.Split(a, "\n"), strings.Split(b, "\n")))...)
}

func normalized(a *store.Attempt) string {
	body := render.Decoded(a.Headers, a.Body)
	if v, err := DecodeJSON(body); err == nil {
		if sorted, err := json.MarshalIndent(v, "", "  "); err == nil {
			return string(render.Body(nil, sorted))
		}
	}
	if !render.IsText(body) {
		return fmt.Sprintf("%s, sha256 %s", render.Body(nil, body), render.Hash(body))
	}
	return string(render.Body(nil, body))
}

func diffLines(a, b []string) []string {
	var head, tail []string
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		head = append(head, "  "+a[0])
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		tail = append(tail, "  "+a[len(a)-1])
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	slices.Reverse(tail)

	out := head
	if len(a)*len(b) <= maxDiffCell {
		// lcs[i][j] is the longest common subsequence of a[i:] and b[j:].
		lcs := make([][]int32, len(a)+1)
		for i := range lcs {
			lcs[i] = make([]int32, len(b)+1)
		}
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		i, j := 0, 0
		for i < len(a) && j < len(b) {
			switch {
			case a[i] == b[j]:
				out = append(out, "  "+a[i])
				i, j = i+1, j+1
			case lcs[i+1][j] >= lcs[i][j+1]:
				out = append(out, "- "+a[i])
				i++
			default:
				out = append(out, "+ "+b[j])
				j++
			}
		}
		a, b = a[i:], b[j:]
	}
	for _, l := range a {
		out = append(out, "- "+l)
	}
	for _, l := range b {
		out = append(out, "+ "+l)
	}
	return append(out, tail...)
}

// trimContext drops unchanged lines that are far from any change.
func trimContext(lines []string) []string {
	keep := make([]bool, len(lines))
	for i, l := range lines {
		if strings.HasPrefix(l, "  ") {
			continue
		}
		for j := max(0, i-diffContext); j <= min(len(lines)-1, i+diffContext); j++ {
			keep[j] = true
		}
	}
	var out []string
	for i, l := range lines {
		if keep[i] {
			out = append(out, l)
		} else if i == 0 || keep[i-1] {
			out = append(out, "  ...")
		}
	}
	return out
}
