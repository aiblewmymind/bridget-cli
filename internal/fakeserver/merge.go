package fakeserver

import "strings"

// Merge3 is a line-based three-way merge good enough for tests: it applies the edits that
// a→ours and a→theirs make to base, and reports a conflict when they touch overlapping or
// adjacent base lines with different results.
func Merge3(base, ours, theirs string) (string, bool) {
	if ours == theirs {
		return ours, true
	}
	if base == ours {
		return theirs, true
	}
	if base == theirs {
		return ours, true
	}
	b, o, t := splitLines(base), splitLines(ours), splitLines(theirs)
	if len(b)*len(o) > 4_000_000 || len(b)*len(t) > 4_000_000 {
		return "", false
	}
	ho := hunks(b, o)
	ht := hunks(b, t)
	var out []string
	pos := 0
	i, j := 0, 0
	for i < len(ho) || j < len(ht) {
		var h hunk
		switch {
		case j >= len(ht) || (i < len(ho) && ho[i].start <= ht[j].start):
			h = ho[i]
			// overlap with theirs?
			if j < len(ht) && overlaps(h, ht[j]) {
				if h.start == ht[j].start && h.end == ht[j].end && equal(h.lines, ht[j].lines) {
					j++
				} else {
					return "", false
				}
			}
			i++
		default:
			h = ht[j]
			if i < len(ho) && overlaps(h, ho[i]) {
				return "", false
			}
			j++
		}
		out = append(out, b[pos:h.start]...)
		out = append(out, h.lines...)
		pos = h.end
	}
	out = append(out, b[pos:]...)
	return strings.Join(out, ""), true
}

type hunk struct {
	start, end int // base lines [start, end) replaced
	lines      []string
}

func overlaps(a, b hunk) bool {
	// Adjacent or overlapping ranges conflict (insertions at the same point included).
	return a.start <= b.end && b.start <= a.end
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.SplitAfter(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// hunks diffs a→b with an LCS table and returns the changed base ranges.
func hunks(a, b []string) []hunk {
	n, m := len(a), len(b)
	dp := make([][]int32, n+1)
	for i := range dp {
		dp[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var out []hunk
	i, j := 0, 0
	var cur *hunk
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	for i < n || j < m {
		switch {
		case i < n && j < m && a[i] == b[j]:
			flush()
			i++
			j++
		case j < m && (i >= n || dp[i][j+1] >= dp[i+1][j]):
			if cur == nil {
				cur = &hunk{start: i, end: i}
			}
			cur.lines = append(cur.lines, b[j])
			j++
		default:
			if cur == nil {
				cur = &hunk{start: i, end: i}
			}
			i++
			cur.end = i
		}
	}
	flush()
	return out
}
