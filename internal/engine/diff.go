package engine

import (
	"strconv"
	"strings"

	"github.com/mlloyd5/mola/internal/workspace"
)

// diffFiles lists the files that a diff names on either side, each with the
// last line that the diff shows of its new version. For text that isn't a diff
// it is empty, also if a line of it starts with --- or +++. The checkout can lack such a file: the change under review may
// delete or rename it, or not be in this checkout at all.
func diffFiles(text string) map[string]int {
	files := map[string]int{}
	bare := false          // the names have no a/ and b/
	current := ""          // the new name of the file that the hunks are about
	removed, added := 0, 0 // lines that the hunk still has
	header := false        // in what Git says about a file before its hunks
	name := func(s string, prefixed bool) string {
		s, _, _ = strings.Cut(s, "\t") // Git ends a name that has spaces with one
		if unquoted, err := strconv.Unquote(s); err == nil && s[0] == '"' {
			s = unquoted
		}
		if s == "/dev/null" {
			return ""
		}
		if prefixed && !bare {
			s = workspace.WithoutPrefix(s)
		}
		if s != "" {
			files[s] = max(files[s], 0)
		}
		return s
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		if rest, ok := strings.CutPrefix(line, "diff --git "); ok {
			removed, added, current, header = 0, 0, "", true
			// Only a rename has two names, and it says them again below.
			left, right := rest[:len(rest)/2], rest[min(len(rest)/2+1, len(rest)):]
			bare = left == right
			if bare || cutPrefix(left) == cutPrefix(right) {
				current = name(right, true)
			}
			continue
		}
		if removed > 0 || added > 0 { // a removed "-- x" looks like a header
			switch line[:min(len(line), 1)] {
			case "-":
				removed--
			case "+":
				added--
			case `\`: // no newline at the end of the file
			default:
				removed, added = removed-1, added-1
			}
			continue
		}
		if s, ok := strings.CutPrefix(line, "--- "); ok {
			// Only with these two lines after it does it name a file.
			if i+2 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ") && strings.HasPrefix(lines[i+2], "@@") {
				name(s, true)
				current = name(strings.TrimRight(lines[i+1][len("+++ "):], "\r"), true)
			}
		} else if s, ok := strings.CutPrefix(line, "rename from "); ok && header {
			name(s, false)
		} else if s, ok := strings.CutPrefix(line, "rename to "); ok && header {
			name(s, false)
		} else if s, ok := strings.CutPrefix(line, "@@ -"); ok {
			header = false
			var first int
			first, removed, added = hunk(s)
			if current != "" && added > 0 {
				files[current] = max(files[current], first+added-1)
			}
		}
	}
	return files
}

// cutPrefix is WithoutPrefix for a name that may be quoted.
func cutPrefix(name string) string {
	return workspace.WithoutPrefix(strings.TrimPrefix(name, `"`))
}

// hunk reads "1,2 +3,4 @@", a hunk header after its "@@ -". A count of 1 can be
// left out. first is the first line of the new version.
func hunk(s string) (first, removed, added int) {
	fields := strings.Fields(s)
	if len(fields) < 2 || !strings.HasPrefix(fields[1], "+") {
		return 0, 0, 0
	}
	span := func(s string) (at, n int) {
		start, count, ok := strings.Cut(s, ",")
		if !ok {
			count = "1"
		}
		at, err := strconv.Atoi(start)
		n, err2 := strconv.Atoi(count)
		if err != nil || err2 != nil || at < 0 || n < 0 {
			return 0, 0
		}
		return at, n
	}
	_, removed = span(fields[0])
	first, added = span(fields[1][1:])
	return first, removed, added
}
