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

package speccheck

import (
	"strings"
	"testing"
)

const spec = `
| # | Requirement | Checked |
|---|---|---|
| XX-1 | Must do one | yes, for reads |
| XX-2 | Must do two, a \| b | no |
| XX-3 | Retired. XX-5 replaces it | |

| # | Limit | Minimum | Checked |
|---|---|---|---|
| XX-4 | Size | 1 MiB | stress |
| XX-5 | Count | 10 | restart |
`

func TestCompare(t *testing.T) {
	agree := []Check{{"XX-1", true}, {"XX-2", false}, {"XX-4", true}, {"XX-5", true}}
	table := "| # | Requirement | Checked |\n|---|---|---|\n"
	for _, tc := range []struct {
		name  string
		spec  string
		suite []Check
		want  string
	}{
		{"a requirement without a check", spec, []Check{{"XX-1", false}, {"XX-2", false}, {"XX-4", true}, {"XX-5", true}}, "XX-1 is checked and the suite has no check"},
		{"a check the spec does not ask for", spec, []Check{{"XX-1", true}, {"XX-2", true}, {"XX-4", true}, {"XX-5", true}}, "XX-2 is not checked and the suite has a check"},
		{"a requirement the suite lacks", spec, agree[:3], "XX-5 is in the spec and not in the suite's table"},
		{"a check of a retired requirement", spec, append([]Check{{"XX-3", true}}, agree...), "XX-3 is retired in the spec and still in the suite's table"},
		{"a check the spec lacks", spec, append([]Check{{"XX-9", true}}, agree...), "XX-9 is in the suite's table and not in the spec"},
		{"a number used twice", spec + "| XX-1 | Size again | 1 MiB | yes |\n", agree, "XX-1 appears twice in the spec"},
		{"an unknown way to check", strings.Replace(spec, "| no |", "| maybe |", 1), agree, `XX-2 starts with "maybe"`},
		{"a row with a cell missing", strings.Replace(spec, "| 10 |", "|", 1), agree, "XX-5 has 3 cells"},
		{"a table without the # heading", strings.Replace(spec, "| # | Limit |", "| Id | Limit |", 1), agree, "XX-4 is in a table whose first column is not headed #"},
		{"a row without its closing border", spec + "\n" + table + "| XX-6 | Must do six | yes\n", agree, "XX-6 is in the spec and not in the suite's table"},
		{"a row without its last cell", spec + "\n" + table + "| XX-6 | Must do six\n", agree, "XX-6 has 2 cells"},
		{"a requirement table without a Checked column", "| # | Requirement |\n|---|---|\n| XX-1 | Must do one |\n", nil, "a requirement table has no Checked column"},
		{"a row that has no number", spec + "| | Size again | 1 MiB | yes |\n", agree, `"" is not a requirement number`},
		{"a retired requirement with a Checked cell", strings.Replace(spec, "replaces it | |", "replaces it | yes |", 1), agree, "XX-3 is retired and its Checked cell is"},
		{"a number twice in the suite", spec, append([]Check{{"XX-1", true}}, agree...), "XX-1 appears twice in the suite's table"},
		{"a spec without a requirement table", "| Term | Meaning |\n|---|---|\n| run | One run |\n", nil, "the spec has no requirement table"},
		{"a second prefix", spec + "| YY-6 | Size again | 1 MiB | no |\n", append([]Check{{"YY-6", false}}, agree...), "YY-6 does not have the prefix XX"},
		{"a suite that agrees", spec, agree, ""},
		{"a table inside a fenced code block", spec + "\n```\n" + table + "| XX-9 | An example | yes |\n```\n", agree, ""},
	} {
		problems := strings.Join(compare(tc.spec, tc.suite), "\n")
		if (tc.want == "") != (problems == "") || !strings.Contains(problems, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, problems, tc.want)
		}
	}
}
