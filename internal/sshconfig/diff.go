package sshconfig

import (
	"fmt"
	"strings"
)

const diffContext = 3

type editKind int

const (
	editEqual editKind = iota
	editDelete
	editInsert
)

type edit struct {
	kind editKind
	text string
}

// unifiedDiff renders the change from a to b as a unified diff (3 lines of
// context, hunks merged when their contexts touch). Empty when a == b.
func unifiedDiff(a, b []string, name string) string {
	edits := diffLines(a, b)
	changed := false
	for _, e := range edits {
		if e.kind != editEqual {
			changed = true
			break
		}
	}
	if !changed {
		return ""
	}

	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s (new)\n", name, name)

	// aLine/bLine: 1-based line number of each edit in a/b (for inserts,
	// the a-line is the one it would precede, and vice versa for deletes).
	n := len(edits)
	aLine := make([]int, n)
	bLine := make([]int, n)
	ai, bi := 1, 1
	for i, e := range edits {
		aLine[i], bLine[i] = ai, bi
		switch e.kind {
		case editEqual:
			ai++
			bi++
		case editDelete:
			ai++
		case editInsert:
			bi++
		}
	}

	i := 0
	for i < n {
		// Find the next change.
		for i < n && edits[i].kind == editEqual {
			i++
		}
		if i >= n {
			break
		}
		start := i - diffContext
		if start < 0 {
			start = 0
		}
		// Extend the hunk while the next change is within 2*context.
		end := i
		for {
			for end < n && edits[end].kind != editEqual {
				end++
			}
			next := end
			for next < n && edits[next].kind == editEqual {
				next++
			}
			if next < n && next-end <= 2*diffContext {
				end = next
				continue
			}
			break
		}
		stop := end + diffContext
		if stop > n {
			stop = n
		}

		aCount, bCount := 0, 0
		for _, e := range edits[start:stop] {
			if e.kind != editInsert {
				aCount++
			}
			if e.kind != editDelete {
				bCount++
			}
		}
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(aLine[start], aCount), hunkRange(bLine[start], bCount))
		for _, e := range edits[start:stop] {
			switch e.kind {
			case editEqual:
				out.WriteString(" " + e.text + "\n")
			case editDelete:
				out.WriteString("-" + e.text + "\n")
			case editInsert:
				out.WriteString("+" + e.text + "\n")
			}
		}
		i = stop
	}
	return out.String()
}

// hunkRange formats one side of a hunk header the way diff -u does: the
// count is omitted when it is 1, and an empty side points at the line
// before it.
func hunkRange(start, count int) string {
	switch count {
	case 0:
		return fmt.Sprintf("%d,0", start-1)
	case 1:
		return fmt.Sprintf("%d", start)
	}
	return fmt.Sprintf("%d,%d", start, count)
}

// diffLines computes a line edit script. Common prefix/suffix are stripped
// first, so the quadratic LCS only ever runs over the edited region.
func diffLines(a, b []string) []edit {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]

	var edits []edit
	for _, l := range a[:pre] {
		edits = append(edits, edit{editEqual, l})
	}

	// lcs[i][j] = LCS length of ma[i:] and mb[j:].
	lcs := make([][]int, len(ma)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(mb)+1)
	}
	for i := len(ma) - 1; i >= 0; i-- {
		for j := len(mb) - 1; j >= 0; j-- {
			if ma[i] == mb[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	i, j := 0, 0
	for i < len(ma) || j < len(mb) {
		switch {
		case i < len(ma) && j < len(mb) && ma[i] == mb[j]:
			edits = append(edits, edit{editEqual, ma[i]})
			i++
			j++
		case j < len(mb) && (i == len(ma) || lcs[i][j+1] > lcs[i+1][j]):
			edits = append(edits, edit{editInsert, mb[j]})
			j++
		default:
			edits = append(edits, edit{editDelete, ma[i]})
			i++
		}
	}

	for _, l := range a[len(a)-suf:] {
		edits = append(edits, edit{editEqual, l})
	}
	return edits
}
