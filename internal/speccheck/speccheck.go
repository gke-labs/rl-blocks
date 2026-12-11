// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package speccheck compares the requirement tables of a block's SPEC.md
// with the table of checks of its conformance suite. A block calls Compare
// from a test in its conformance package.
//
// It reads every table whose first column is headed "#". Such a table has a
// column headed "Checked". The first word of that cell is yes, stress,
// restart or no, and a comma may follow it with a note. A retired
// requirement has a text that starts with "Retired" and an empty cell. All
// numbers of one spec share a prefix. A line that starts with "|" is a row of
// a table, and lines inside a fenced code block are not read.
package speccheck

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

// Check is one row of a suite's table: a requirement number, and whether
// the suite checks it.
type Check struct {
	ID      string
	Checked bool
}

var (
	idPattern = regexp.MustCompile(`^[A-Z]+-[0-9]+$`)
	separator = regexp.MustCompile(`^:?-+:?$`)
)

// Compare returns one line for each disagreement between the spec at
// specPath and the suite's table.
func Compare(specPath string, suite []Check) ([]string, error) {
	text, err := os.ReadFile(specPath)
	if err != nil {
		return nil, err
	}
	return compare(string(text), suite), nil
}

func compare(spec string, suite []Check) (problems []string) {
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	// The spec: for each requirement that is not retired, whether it is checked.
	checked, retired := map[string]bool{}, map[string]bool{}
	var header []string
	checkedCol := -1
	prefix, fenced := "", false
	for n, line := range strings.Split(spec, "\n") {
		if text := strings.TrimSpace(line); strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~") {
			fenced = !fenced
		}
		cells := row(line)
		at := fmt.Sprintf("spec line %d", n+1)
		switch {
		case cells == nil || fenced:
			header = nil
			continue
		case header == nil:
			header, checkedCol = cells, -1
			for i, name := range cells {
				if name == "Checked" {
					checkedCol = i
				}
			}
			if cells[0] == "#" && checkedCol < 0 {
				report("%s: a requirement table has no Checked column", at)
			}
			continue
		case separator.MatchString(cells[0]):
			continue
		}
		id := cells[0]
		switch {
		case header[0] != "#":
			if idPattern.MatchString(id) {
				report("%s: %s is in a table whose first column is not headed #", at, id)
			}
			continue
		case !idPattern.MatchString(id):
			report("%s: %q is not a requirement number", at, id)
			continue
		case len(cells) != len(header) || checkedCol < 0:
			report("%s: %s has %d cells and its table has %d columns, one of them Checked", at, id, len(cells), len(header))
			continue
		case has(checked, id) || retired[id]:
			report("%s: %s appears twice in the spec", at, id)
			continue
		}
		if own, _, _ := strings.Cut(id, "-"); prefix == "" {
			prefix = own
		} else if own != prefix {
			report("%s: %s does not have the prefix %s of the requirements before it", at, id, prefix)
		}
		how, _, _ := strings.Cut(cells[checkedCol], ",")
		how = strings.TrimSpace(how)
		isRetired := strings.HasPrefix(cells[1], "Retired")
		switch {
		case isRetired && how == "":
			retired[id] = true
		case isRetired:
			report("%s: %s is retired and its Checked cell is %q, want it empty", at, id, how)
		case how == "yes" || how == "stress" || how == "restart":
			checked[id] = true
		case how == "no":
			checked[id] = false
		default:
			report("%s: the Checked cell of %s starts with %q, want yes, stress, restart or no", at, id, how)
			checked[id] = false
		}
	}
	if len(checked) == 0 {
		report("the spec has no requirement table")
	}

	// The suite, against the spec.
	listed := map[string]bool{}
	for _, c := range suite {
		want, inSpec := checked[c.ID]
		switch {
		case listed[c.ID]:
			report("%s appears twice in the suite's table", c.ID)
		case retired[c.ID]:
			report("%s is retired in the spec and still in the suite's table", c.ID)
		case !inSpec:
			report("%s is in the suite's table and not in the spec", c.ID)
		case want && !c.Checked:
			report("the spec says %s is checked and the suite has no check for it", c.ID)
		case !want && c.Checked:
			report("the spec says %s is not checked and the suite has a check for it", c.ID)
		}
		listed[c.ID] = true
	}
	var missing []string
	for id := range checked {
		if !listed[id] {
			missing = append(missing, id+" is in the spec and not in the suite's table")
		}
	}
	sort.Strings(missing)
	return append(problems, missing...)
}

func has(m map[string]bool, key string) bool {
	_, ok := m[key]
	return ok
}

// row returns the cells of a line of a Markdown table, and nil for any
// other line. Every line that starts with "|" is a row, with or without a
// closing "|", so that a row with a mistake in it is compared with its
// header and not skipped. A "\|" in a cell is not a column border.
func row(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return nil
	}
	line = strings.TrimSuffix(strings.ReplaceAll(line[1:], `\|`, "\x00"), "|")
	cells := strings.Split(line, "|")
	for i, cell := range cells {
		cells[i] = strings.TrimSpace(strings.ReplaceAll(cell, "\x00", `\|`))
	}
	return cells
}
