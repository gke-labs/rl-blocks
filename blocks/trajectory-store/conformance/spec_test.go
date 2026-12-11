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

package conformance

import (
	"testing"

	"github.com/gke-labs/rl-blocks/internal/speccheck"
)

// TestSuiteMatchesSpec fails when the requirement tables of SPEC.md and the
// requirements table of this suite disagree.
func TestSuiteMatchesSpec(t *testing.T) {
	var suite []speccheck.Check
	for _, req := range requirements {
		suite = append(suite, speccheck.Check{ID: req.id, Checked: req.check != nil || req.id == restartID})
	}
	problems, err := speccheck.Compare("../SPEC.md", suite)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}
