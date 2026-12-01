package review

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/leodnlv/vteam/internal/model"
)

type fileLines struct {
	oldPath string
	// lines maps each new-side line in a hunk to its old-side line, 0 for an added line.
	lines map[int]int
}

// Diff is the set of lines of a unified diff that a review comment can be anchored to: added and unchanged lines
// of the new version, the lines GitHub and GitLab both accept.
type Diff struct {
	files map[string]*fileLines
	order []string
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func diffPath(s, prefix string) string {
	s = strings.TrimRight(s, "\t\r")
	if s == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(s, prefix)
}

func count(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}

// ParseDiff reads a unified git diff. Hunk line counts decide where a hunk ends, so a removed line that starts
// with "--" is never mistaken for a file header.
func ParseDiff(patch string) Diff {
	d := Diff{files: map[string]*fileLines{}}
	var oldPath string
	var file *fileLines
	oldLine, newLine, oldLeft, newLeft := 0, 0, 0, 0
	for _, line := range strings.Split(patch, "\n") {
		if oldLeft > 0 || newLeft > 0 {
			switch {
			case strings.HasPrefix(line, "+"):
				if file != nil {
					file.lines[newLine] = 0
				}
				newLine++
				newLeft--
			case strings.HasPrefix(line, "-"):
				oldLine++
				oldLeft--
			case strings.HasPrefix(line, " "), line == "":
				if file != nil {
					file.lines[newLine] = oldLine
				}
				oldLine++
				newLine++
				oldLeft--
				newLeft--
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			oldPath, file = "", nil
		case strings.HasPrefix(line, "--- "):
			oldPath = diffPath(line[4:], "a/")
		case strings.HasPrefix(line, "+++ "):
			path := diffPath(line[4:], "b/")
			file = nil
			if path != "" {
				if oldPath == "" {
					oldPath = path
				}
				file = d.files[path]
				if file == nil {
					file = &fileLines{oldPath: oldPath, lines: map[int]int{}}
					d.files[path] = file
					d.order = append(d.order, path)
				}
			}
		default:
			if m := hunkHeader.FindStringSubmatch(line); m != nil {
				oldLine, _ = strconv.Atoi(m[1])
				newLine, _ = strconv.Atoi(m[3])
				oldLeft, newLeft = count(m[2]), count(m[4])
			}
		}
	}
	return d
}

// Files are the paths of the new version that have commentable lines, in diff order.
func (d Diff) Files() []string {
	return d.order
}

// Anchor places a comment on the diff, or reports false when its line is not in a hunk.
func (d Diff) Anchor(c model.ReviewLineComment) (model.InlineComment, bool) {
	file := d.files[strings.TrimPrefix(c.Path, "./")]
	if file == nil {
		return model.InlineComment{}, false
	}
	oldLine, ok := file.lines[c.Line]
	if !ok {
		return model.InlineComment{}, false
	}
	return model.InlineComment{Path: strings.TrimPrefix(c.Path, "./"), OldPath: file.oldPath, Line: c.Line, OldLine: oldLine, Body: c.Body}, true
}

// Place puts a comment on the diff. A comment on a line outside the hunks of a file in the diff moves to that file's
// nearest commentable line (the earlier one on a tie), and exact is false. ok is false when the file is not in the diff.
func (d Diff) Place(c model.ReviewLineComment) (placed model.InlineComment, exact, ok bool) {
	if ic, found := d.Anchor(c); found {
		return ic, true, true
	}
	path := strings.TrimPrefix(c.Path, "./")
	file := d.files[path]
	if file == nil || len(file.lines) == 0 {
		return model.InlineComment{}, false, false
	}
	best := -1
	for line := range file.lines {
		if best < 0 || distance(line, c.Line) < distance(best, c.Line) || (distance(line, c.Line) == distance(best, c.Line) && line < best) {
			best = line
		}
	}
	return model.InlineComment{Path: path, OldPath: file.oldPath, Line: best, OldLine: file.lines[best], Body: c.Body}, false, true
}

func distance(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}

// Ranges lists each file's commentable lines as compact ranges, e.g. "1-4, 20-22", in diff order.
func (d Diff) Ranges() []FileRanges {
	out := make([]FileRanges, 0, len(d.order))
	for _, path := range d.order {
		lines := slices.Sorted(maps.Keys(d.files[path].lines))
		var parts []string
		for i := 0; i < len(lines); {
			j := i
			for j+1 < len(lines) && lines[j+1] == lines[j]+1 {
				j++
			}
			if i == j {
				parts = append(parts, strconv.Itoa(lines[i]))
			} else {
				parts = append(parts, fmt.Sprintf("%d-%d", lines[i], lines[j]))
			}
			i = j + 1
		}
		if len(parts) > 0 {
			out = append(out, FileRanges{Path: path, Lines: strings.Join(parts, ", ")})
		}
	}
	return out
}

type FileRanges struct {
	Path  string
	Lines string
}
