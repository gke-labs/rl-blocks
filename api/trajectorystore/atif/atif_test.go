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

package atif_test

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/gke-labs/rl-blocks/api/trajectorystore/atif"
	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// The fixture is shared with the Python client, so that both mappings are
// held to one document.
const fixtures = "../../../blocks/trajectory-store/testdata/atif/"

func fixture(t *testing.T) (*pb.TrajectorySummary, []*pb.Turn) {
	t.Helper()
	data, err := os.ReadFile(fixtures + "trajectory.json")
	if err != nil {
		t.Fatal(err)
	}
	var input struct {
		Summary json.RawMessage   `json:"summary"`
		Turns   []json.RawMessage `json:"turns"`
	}
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	summary := &pb.TrajectorySummary{}
	if err := protojson.Unmarshal(input.Summary, summary); err != nil {
		t.Fatal(err)
	}
	var turns []*pb.Turn
	for _, raw := range input.Turns {
		turn := &pb.Turn{}
		if err := protojson.Unmarshal(raw, turn); err != nil {
			t.Fatal(err)
		}
		turns = append(turns, turn)
	}
	return summary, turns
}

// The mapping of the fixture is the expected document, field for field, and
// the validator accepts it.
func TestDocument(t *testing.T) {
	summary, turns := fixture(t)
	text, err := atif.Marshal(summary, turns)
	if err != nil {
		t.Fatal(err)
	}
	if err := atif.Validate(text); err != nil {
		t.Errorf("the document is not valid ATIF: %v", err)
	}
	want, err := os.ReadFile(fixtures + "document.json")
	if err != nil {
		t.Fatal(err)
	}
	var got, expected any
	if err := json.Unmarshal(text, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("the mapping built\n%s\nwant the document of document.json", text)
	}
}

// A trajectory whose steps carry no metrics has no totals but the number of
// steps, and a document shares no memory with the turns it was built from.
func TestDocumentOfPlainSteps(t *testing.T) {
	turns := []*pb.Turn{{Steps: []*pb.Step{
		{StepId: 1, Source: pb.StepSource_STEP_SOURCE_USER},
		{StepId: 2, Source: pb.StepSource_STEP_SOURCE_AGENT, Metrics: &pb.Metrics{CompletionTokenIds: []int32{1, 2}, Logprobs: []float64{-1, -2}}},
	}}}
	doc, err := atif.Document(&pb.TrajectorySummary{TrajectoryId: "a", NumTurns: 1}, turns)
	if err != nil {
		t.Fatal(err)
	}
	if final := doc["final_metrics"].(map[string]any); len(final) != 1 || final["total_steps"] != 2 {
		t.Errorf("final_metrics is %v, want only total_steps 2", final)
	}
	metrics := step(doc, 1)["metrics"].(map[string]any)
	metrics["completion_token_ids"].([]int32)[0] = 9
	metrics["logprobs"].([]float64)[0] = 9
	if m := turns[0].GetSteps()[1].GetMetrics(); m.GetCompletionTokenIds()[0] != 1 || m.GetLogprobs()[0] != -1 {
		t.Error("changing the document changed the turn it was built from")
	}
}

// Input that is not one state of a trajectory has no document.
func TestDocumentRefuses(t *testing.T) {
	agent := func(prefix int32) *pb.Step {
		return &pb.Step{Source: pb.StepSource_STEP_SOURCE_AGENT, PromptPrefixLen: prefix}
	}
	user := &pb.Step{Source: pb.StepSource_STEP_SOURCE_USER}
	for name, tc := range map[string]struct {
		numTurns int32
		turns    []*pb.Turn
		noSteps  bool
	}{
		"no steps":                            {0, nil, true},
		"turns with results only":             {1, []*pb.Turn{{}}, true},
		"fewer turns than the summary counts": {2, []*pb.Turn{{Steps: []*pb.Step{user}}}, false},
		"more turns than the summary counts":  {1, []*pb.Turn{{Steps: []*pb.Step{user}}, {Index: 1, Steps: []*pb.Step{user}}}, false},
		"a turn out of place":                 {1, []*pb.Turn{{Index: 1, Steps: []*pb.Step{user}}}, false},
		"results before any agent step":       {1, []*pb.Turn{{Results: []*pb.ObservationResult{{}}, Steps: []*pb.Step{user}}}, false},
		"a prefix longer than the sequence":   {1, []*pb.Turn{{Steps: []*pb.Step{agent(1)}}}, false},
		"a source that ATIF does not have":    {1, []*pb.Turn{{Steps: []*pb.Step{{}}}}, false},
	} {
		_, err := atif.Document(&pb.TrajectorySummary{TrajectoryId: "a", NumTurns: tc.numTurns}, tc.turns)
		if err == nil || errors.Is(err, atif.ErrNoSteps) != tc.noSteps {
			t.Errorf("%s: got the error %v", name, err)
		}
	}
}

// The validator is what the conformance suite trusts, so it must refuse what
// ATIF forbids. Each case changes the valid document in one way.
func TestValidateRefuses(t *testing.T) {
	summary, turns := fixture(t)
	for name, change := range map[string]func(doc map[string]any){
		"a field that ATIF does not have": func(doc map[string]any) { doc["status"] = "COMPLETED" },
		"another schema version":          func(doc map[string]any) { doc["schema_version"] = "ATIF-v9.9" },
		"no agent":                        func(doc map[string]any) { delete(doc, "agent") },
		"no steps":                        func(doc map[string]any) { doc["steps"] = []any{} },
		"a step id out of order":          func(doc map[string]any) { step(doc, 1)["step_id"] = 7 },
		"a source that ATIF does not have": func(doc map[string]any) {
			step(doc, 0)["source"] = "environment"
		},
		"no message":                    func(doc map[string]any) { delete(step(doc, 0), "message") },
		"metrics on a user step":        func(doc map[string]any) { step(doc, 4)["metrics"] = map[string]any{} },
		"a tool call without arguments": func(doc map[string]any) { delete(step(doc, 2)["tool_calls"].([]any)[0].(map[string]any), "arguments") },
		"a result for a tool call of another step": func(doc map[string]any) {
			step(doc, 3)["observation"] = map[string]any{"results": []any{map[string]any{"source_call_id": "c1"}}}
		},
		"an unknown media type": func(doc map[string]any) {
			step(doc, 1)["message"].([]any)[1].(map[string]any)["source"].(map[string]any)["media_type"] = "image/svg+xml"
		},
		"a text part with a source": func(doc map[string]any) {
			step(doc, 1)["message"].([]any)[0].(map[string]any)["source"] = map[string]any{"media_type": "image/png", "path": "p"}
		},
		"a token id that is not an integer": func(doc map[string]any) {
			step(doc, 2)["metrics"].(map[string]any)["completion_token_ids"] = []any{1.5}
		},
		"a subagent reference that names nothing": func(doc map[string]any) {
			results := step(doc, 2)["observation"].(map[string]any)["results"].([]any)
			results[1].(map[string]any)["subagent_trajectory_ref"] = []any{map[string]any{"session_id": "s"}}
		},
		"metrics on an agent step that made no model call": func(doc map[string]any) { step(doc, 3)["llm_call_count"] = 0 },
	} {
		doc, err := atif.Document(summary, turns)
		if err != nil {
			t.Fatal(err)
		}
		// Through JSON, so that every case changes plain JSON values.
		text, _ := json.Marshal(doc)
		var plain map[string]any
		if err := json.Unmarshal(text, &plain); err != nil {
			t.Fatal(err)
		}
		change(plain)
		text, _ = json.Marshal(plain)
		if err := atif.Validate(text); err == nil {
			t.Errorf("%s: the validator accepted the document", name)
		}
	}
	if err := atif.Validate([]byte("{")); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Errorf("text that is not JSON: got %v", err)
	}
	// Text after the document, also text that closes nothing.
	valid, err := atif.Marshal(summary, turns)
	if err != nil {
		t.Fatal(err)
	}
	for _, tail := range []string{"}", "]", " {}", "x"} {
		if atif.Validate(append(valid, tail...)) == nil {
			t.Errorf("the validator accepted a document followed by %q", tail)
		}
	}
	if err := atif.Validate(append(valid, " \n"...)); err != nil {
		t.Errorf("the validator refused a document followed by white space: %v", err)
	}
}

func step(doc map[string]any, i int) map[string]any {
	return doc["steps"].([]any)[i].(map[string]any)
}
