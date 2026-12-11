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
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/gke-labs/rl-blocks/api/trajectorystore/atif"
	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// The requirements on the steps of a turn, on the metrics of a trajectory
// and on the ATIF mapping.

// refused fails the check unless AppendTurn refuses each of the turns with
// the given code and stores none of them.
func (e *env) refused(id, token string, code codes.Code, turns map[string]*pb.Turn) {
	before, _, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: id, SummaryOnly: true})
	for what, t := range turns {
		_, appendErr := e.append(id, token, t)
		e.code(appendErr, "AppendTurn with "+what, code)
	}
	if err == nil {
		e.that(proto.Equal(e.summary(id), before), "an AppendTurn that was refused changed the trajectory %q", id)
	}
}

// calling is an agent step that makes the given tool calls.
func calling(ids ...string) *pb.Step {
	step := &pb.Step{Source: agent, Message: text("calling")}
	for _, id := range ids {
		step.ToolCalls = append(step.ToolCalls, &pb.ToolCall{ToolCallId: id, FunctionName: "bash"})
	}
	return step
}

// results is the results that answer the given tool calls. An empty id is a
// result that answers no tool call.
func results(ids ...string) []*pb.ObservationResult {
	var out []*pb.ObservationResult
	for _, id := range ids {
		out = append(out, &pb.ObservationResult{SourceCallId: id, Content: text("output of " + id)})
	}
	return out
}

func said(source pb.StepSource) *pb.Step {
	return &pb.Step{Source: source, Message: text("said")}
}

// stepIDs prints the step ids of the stored turns, turn by turn.
func (e *env) stepIDs(id string) string {
	var ids [][]int32
	for _, t := range e.turns(id) {
		of := []int32{}
		for _, step := range t.GetSteps() {
			of = append(of, step.GetStepId())
		}
		ids = append(ids, of)
	}
	return fmt.Sprint(ids)
}

func checkStepIDs(e *env) {
	token := e.writer("a")
	numbered := func(want string, steps int32, after string) {
		e.that(e.stepIDs("a") == want, "%s the step ids are %s, want %s", after, e.stepIDs("a"), want)
		e.that(e.summary("a").GetNumSteps() == steps, "%s num_steps is %d, want %d", after, e.summary("a").GetNumSteps(), steps)
	}
	numbered("[]", 0, "with no turns")
	// A step_id that a caller sends is ignored.
	first := &pb.Turn{Index: 0, Steps: []*pb.Step{said(system), said(user), calling("c1")}}
	for _, step := range first.GetSteps() {
		step.StepId = 7
	}
	e.mustAppend("a", token, first)
	e.mustAppend("a", token, &pb.Turn{Index: 1, Results: results("c1")})
	e.mustAppend("a", token, &pb.Turn{Index: 2, Steps: []*pb.Step{said(user)}})
	e.mustAppend("a", token, turn(3, "v1"))
	numbered("[[1 2 3] [] [4] [5 6]]", 6, "after turns of 3, 0, 1 and 2 steps")
	e.mustAppend("a", token, &pb.Turn{Index: 3, Steps: []*pb.Step{said(user), said(system), said(agent)}})
	numbered("[[1 2 3] [] [4] [5 6 7]]", 7, "after the last turn was replaced by one of 3 steps")
	e.mustAppend("a", token, &pb.Turn{Index: 3, Steps: []*pb.Step{said(user)}})
	numbered("[[1 2 3] [] [4] [5]]", 5, "after the last turn was replaced by one of 1 step")
	_, err := e.truncate("a", token, 2)
	e.ok(err, "TruncateTrajectory")
	numbered("[[1 2 3] []]", 3, "after the turns were dropped down to one without steps")
	e.mustAppend("a", token, turn(2, "v1"))
	numbered("[[1 2 3] [] [4 5]]", 5, "after a turn was appended to the kept turns")
	_, err = e.truncate("a", token, 0)
	e.ok(err, "TruncateTrajectory")
	numbered("[]", 0, "after every turn was dropped")
	e.mustAppend("a", token, turn(0, "v1"))
	numbered("[[1 2]]", 2, "after starting over")
	open := e.mustOpen("a").GetSummary()
	e.that(open.GetNumSteps() == 2, "OpenTrajectory reports %d steps, want 2", open.GetNumSteps())
}

func checkTurnShape(e *env) {
	token := e.writer("a")
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{calling("c1")}})
	e.refused("a", token, codes.InvalidArgument, map[string]*pb.Turn{
		"no result and no step":                  {Index: 1},
		"two agent steps":                        {Index: 1, Steps: []*pb.Step{said(agent), said(agent)}},
		"an agent step before a user step":       {Index: 1, Steps: []*pb.Step{said(agent), said(user)}},
		"an agent step that is first of three":   {Index: 1, Steps: []*pb.Step{said(agent), said(user), said(system)}},
		"an agent step on either side of a user": {Index: 1, Steps: []*pb.Step{said(agent), said(user), said(agent)}},
	})
	// The rule comes before the state of the trajectory (TS-40).
	e.refused("unknown", "token", codes.InvalidArgument, map[string]*pb.Turn{
		"no result and no step, on an unknown trajectory": {Index: 0},
		"two agent steps, on an unknown trajectory":       {Index: 0, Steps: []*pb.Step{said(agent), said(agent)}},
	})
	// Every shape that the rule allows.
	for i, t := range []*pb.Turn{
		{Results: results("c1")},
		{Steps: []*pb.Step{said(system)}},
		{Steps: []*pb.Step{said(user), said(system), said(user)}},
		{Steps: []*pb.Step{said(agent)}},
		{Steps: []*pb.Step{said(system), said(user), said(agent)}},
		{Results: results(""), Steps: []*pb.Step{said(user), calling("c2")}},
		{Results: results("c2", ""), Steps: []*pb.Step{said(agent)}},
	} {
		t.Index = int32(i + 1)
		e.mustAppend("a", token, t)
	}
	e.that(e.summary("a").GetNumTurns() == 8, "the trajectory holds %d turns, want the 8 that were valid", e.summary("a").GetNumTurns())
}

func checkStepSource(e *env) {
	token := e.writer("a")
	bad := map[string]*pb.Turn{}
	for _, source := range []pb.StepSource{0, 4, 99, -1} {
		bad[fmt.Sprintf("a step with the source %d", source)] = &pb.Turn{Index: 0, Steps: []*pb.Step{said(source)}}
		bad[fmt.Sprintf("a step with the source %d before an agent step", source)] = &pb.Turn{Index: 0, Steps: []*pb.Step{said(source), said(agent)}}
	}
	e.refused("a", token, codes.InvalidArgument, bad)
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{said(system), said(user), said(agent)}})
}

func checkAgentOnlyFields(e *env) {
	token := e.writer("a")
	fields := map[string]func(step *pb.Step){
		"model_name":               func(step *pb.Step) { step.ModelName = "model" },
		"a reasoning effort label": func(step *pb.Step) { step.ReasoningEffort = &pb.Step_ReasoningEffortLabel{ReasoningEffortLabel: "low"} },
		"a reasoning effort score": func(step *pb.Step) { step.ReasoningEffort = &pb.Step_ReasoningEffortScore{ReasoningEffortScore: 0.5} },
		"reasoning_content":        func(step *pb.Step) { step.ReasoningContent = "thinking" },
		"tool_calls":               func(step *pb.Step) { step.ToolCalls = []*pb.ToolCall{{ToolCallId: "c"}} },
		"metrics":                  func(step *pb.Step) { step.Metrics = &pb.Metrics{CompletionTokenIds: []int32{1}} },
		"policy_version":           func(step *pb.Step) { step.PolicyVersion = "v1" },
		"prompt_prefix_len":        func(step *pb.Step) { step.PromptPrefixLen = 1 },
		"prompt_suffix_token_ids":  func(step *pb.Step) { step.PromptSuffixTokenIds = []int32{1} },
	}
	bad := map[string]*pb.Turn{}
	for what, set := range fields {
		for _, source := range []pb.StepSource{system, user} {
			step := said(source)
			set(step)
			bad[fmt.Sprintf("%s on a step with source %s", what, source)] = &pb.Turn{Index: 0, Steps: []*pb.Step{step, said(agent)}}
		}
	}
	// An agent step that made no model call carries nothing that a model
	// call leaves behind.
	none := int32(0)
	for what, set := range map[string]func(step *pb.Step){
		"metrics":                     func(step *pb.Step) { step.Metrics = &pb.Metrics{CompletionTokenIds: []int32{1}} },
		"reasoning_content":           func(step *pb.Step) { step.ReasoningContent = "thinking" },
		"a prompt_prefix_len above 0": func(step *pb.Step) { step.PromptPrefixLen = 1 },
		"prompt_suffix_token_ids":     func(step *pb.Step) { step.PromptSuffixTokenIds = []int32{1} },
	} {
		step := calling("c")
		step.LlmCallCount = &none
		set(step)
		bad[what+" on an agent step with llm_call_count 0"] = &pb.Turn{Index: 0, Steps: []*pb.Step{step}}
	}
	e.refused("a", token, codes.InvalidArgument, bad)
	// It may still call tools and name a model and a policy version.
	dispatch := calling("c")
	dispatch.LlmCallCount, dispatch.ModelName, dispatch.PolicyVersion = &none, "model", "v1"
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{dispatch}})
	_, err := e.truncate("a", token, 0)
	e.ok(err, "TruncateTrajectory")
	// An agent step may carry each of them, and any step the other fields.
	reward, done, calls, copied := 0.5, false, int32(0), true
	other := said(user)
	other.Reward, other.Done, other.LlmCallCount, other.IsCopiedContext = &reward, &done, &calls, &copied
	other.Extra = object(map[string]any{"k": "v"})
	full := said(agent)
	for what, set := range fields {
		if what != "prompt_prefix_len" { // There is no sequence before the first agent step.
			set(full)
		}
	}
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{other, full}})
}

func checkContentShape(e *env) {
	token := e.writer("a", "v1")
	part := func(p *pb.ContentPart) *pb.Content { return &pb.Content{Parts: []*pb.ContentPart{p}} }
	textPart := &pb.ContentPart{Part: &pb.ContentPart_Text{Text: "part"}}
	bad := map[string]*pb.Turn{}
	for what, content := range map[string]*pb.Content{
		"both a text and parts":       {Text: "text", Parts: []*pb.ContentPart{textPart}},
		"a part of no kind":           part(&pb.ContentPart{}),
		"a part of no kind after one": {Parts: []*pb.ContentPart{textPart, {}}},
	} {
		bad["a message with "+what] = &pb.Turn{Index: 1, Steps: []*pb.Step{{Source: user, Message: content}}}
		bad["an agent message with "+what] = &pb.Turn{Index: 1, Steps: []*pb.Step{{Source: agent, Message: content}}}
		bad["a result whose content has "+what] = &pb.Turn{Index: 1, Results: []*pb.ObservationResult{{Content: content}}}
	}
	e.refused("a", token, codes.InvalidArgument, bad)
	// What the content holds is the caller's: a media type that ATIF does
	// not know is stored as written.
	odd := part(&pb.ContentPart{Part: &pb.ContentPart_Image{Image: &pb.ImageSource{MediaType: "image/x-unknown", Path: ""}}})
	valid := &pb.Turn{Index: 1,
		Results: []*pb.ObservationResult{{Content: part(textPart)}, {Content: text("text")}, {Content: &pb.Content{}}, {}},
		Steps:   []*pb.Step{{Source: system}, {Source: user, Message: &pb.Content{}}, {Source: user, Message: odd}, {Source: agent, Message: part(&pb.ContentPart{Part: &pb.ContentPart_Audio{Audio: &pb.AudioSource{}}})}}}
	e.mustAppend("a", token, valid)
	e.that(sameTurn(e.turns("a")[1], valid), "a turn with contents of every valid shape did not come back as written")
}

func checkTurnResultsDistinct(e *env) {
	token := e.writer("a")
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{calling("c1", "c2")}})
	e.refused("a", token, codes.InvalidArgument, map[string]*pb.Turn{
		"two results for one tool call":                 {Index: 1, Results: results("c1", "c1")},
		"two results for one tool call, around another": {Index: 1, Results: results("c1", "c2", "", "c1")},
		"a negative prompt_prefix_len":                  {Index: 1, Steps: []*pb.Step{{Source: agent, PromptPrefixLen: -1}}},
		// A protobuf timestamp holds the years 1 to 9999, and nanoseconds
		// below a second.
		"a timestamp in the year 10000":      {Index: 1, Steps: []*pb.Step{{Source: user, Timestamp: &timestamppb.Timestamp{Seconds: 253402300800}}}},
		"a timestamp before the year 1":      {Index: 1, Steps: []*pb.Step{{Source: agent, Timestamp: &timestamppb.Timestamp{Seconds: -62135596801}}}},
		"a timestamp with negative nanos":    {Index: 1, Steps: []*pb.Step{{Source: user, Timestamp: &timestamppb.Timestamp{Seconds: 1, Nanos: -1}}}},
		"a timestamp with a second of nanos": {Index: 1, Steps: []*pb.Step{{Source: user, Timestamp: &timestamppb.Timestamp{Seconds: 1, Nanos: 1000000000}}}},
	})
	e.refused("unknown", "token", codes.InvalidArgument, map[string]*pb.Turn{
		"two results for one tool call, on an unknown trajectory": {Index: 0, Results: results("c1", "c1")},
	})
	// Results that answer no tool call are not told apart. The first and
	// the last time that a timestamp holds are valid.
	e.mustAppend("a", token, &pb.Turn{Index: 1, Results: results("", "c2", "", "c1"), Steps: []*pb.Step{
		{Source: user, Timestamp: &timestamppb.Timestamp{Seconds: -62135596800}},
		{Source: user, Timestamp: &timestamppb.Timestamp{Seconds: 253402300799, Nanos: 999999999}},
	}})
	e.document("a")
}

// number is a JSON object with one number in it, which may be one that JSON
// cannot hold.
func number(f float64) *structpb.Struct {
	return &structpb.Struct{Fields: map[string]*structpb.Value{"ok": structpb.NewStringValue("v"), "n": structpb.NewListValue(&structpb.ListValue{
		Values: []*structpb.Value{structpb.NewNumberValue(1), structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{"deep": structpb.NewNumberValue(f)}})}})}}
}

func checkFiniteNumbers(e *env) {
	e.mustRegister("a", describe(&pb.TrajectoryDescription{Notes: "note"}))
	token := e.writer("a")
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{calling("c1")}})
	for name, f := range map[string]float64{"NaN": math.NaN(), "infinity": math.Inf(1), "negative infinity": math.Inf(-1)} {
		f := f
		bad := map[string]*pb.Turn{}
		for what, set := range map[string]func(step *pb.Step){
			"a log-probability":            func(step *pb.Step) { step.Metrics = &pb.Metrics{Logprobs: []float64{-0.5, f}} },
			"a cost":                       func(step *pb.Step) { step.Metrics = &pb.Metrics{CostUsd: &f} },
			"the extra data of metrics":    func(step *pb.Step) { step.Metrics = &pb.Metrics{Extra: number(f)} },
			"a reward":                     func(step *pb.Step) { step.Reward = &f },
			"a reasoning effort score":     func(step *pb.Step) { step.ReasoningEffort = &pb.Step_ReasoningEffortScore{ReasoningEffortScore: f} },
			"the extra data of a step":     func(step *pb.Step) { step.Extra = number(f) },
			"the arguments of a tool call": func(step *pb.Step) { step.ToolCalls = []*pb.ToolCall{{ToolCallId: "c", Arguments: number(f)}} },
			"the duration of an audio part": func(step *pb.Step) {
				step.Message = &pb.Content{Parts: []*pb.ContentPart{{Part: &pb.ContentPart_Audio{Audio: &pb.AudioSource{DurationSec: &f}}}}}
			},
		} {
			step := said(agent)
			set(step)
			bad[fmt.Sprintf("%s in %s", name, what)] = &pb.Turn{Index: 1, Steps: []*pb.Step{step}}
		}
		bad[name+" in the extra data of a result"] = &pb.Turn{Index: 1, Results: []*pb.ObservationResult{{SourceCallId: "c1", Extra: number(f)}}}
		e.refused("a", token, codes.InvalidArgument, bad)

		before := e.details("a")
		for what, d := range map[string]*pb.TrajectoryDescription{
			"the extra data":              {TaskId: "other", Extra: number(f)},
			"the extra data of the agent": {TaskId: "other", Agent: &pb.Agent{Name: "other", Extra: number(f)}},
			"a tool definition":           {TaskId: "other", Agent: &pb.Agent{Name: "other", ToolDefinitions: []*structpb.Struct{number(f)}}},
		} {
			_, err := e.register("a", describe(d))
			e.code(err, fmt.Sprintf("RegisterTrajectory with %s in %s", name, what), codes.InvalidArgument)
			_, err = e.open("a", &pb.OpenTrajectoryRequest{Description: d})
			e.code(err, fmt.Sprintf("OpenTrajectory with %s in %s", name, what), codes.InvalidArgument)
		}
		_, err := e.metrics("a", number(f))
		e.code(err, fmt.Sprintf("UpdateMetrics with %s", name), codes.InvalidArgument)
		_, err = e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, TotalReward: &f})
		e.code(err, fmt.Sprintf("FinishTrajectory with %s as the total reward", name), codes.InvalidArgument)
		_, err = e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Extra: number(f)})
		e.code(err, fmt.Sprintf("FinishTrajectory with %s in the extra data", name), codes.InvalidArgument)
		e.that(proto.Equal(e.details("a"), before), "a call refused for %s changed the trajectory", name)
	}
	// The largest and the smallest numbers that are finite are numbers.
	step := said(agent)
	step.Metrics = &pb.Metrics{Logprobs: []float64{-math.MaxFloat64, math.SmallestNonzeroFloat64}, Extra: number(math.MaxFloat64)}
	e.mustAppend("a", token, &pb.Turn{Index: 1, Steps: []*pb.Step{step}})
}

func checkReservedKey(e *env) {
	reserved := object(map[string]any{"k": "v", "rl_blocks": map[string]any{"turn_index": 1.0}})
	e.mustRegister("a", describe(&pb.TrajectoryDescription{Notes: "note"}))
	token := e.writer("a")
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{calling("c1")}})
	e.refused("a", token, codes.InvalidArgument, map[string]*pb.Turn{
		"the key rl_blocks in the extra data of an agent step": {Index: 1, Steps: []*pb.Step{{Source: agent, Extra: reserved}}},
		"the key rl_blocks in the extra data of a user step":   {Index: 1, Steps: []*pb.Step{{Source: user, Extra: reserved}, said(agent)}},
	})
	before := e.details("a")
	_, err := e.register("a", describe(&pb.TrajectoryDescription{TaskId: "other", Extra: reserved}))
	e.code(err, "RegisterTrajectory with the key rl_blocks in extra", codes.InvalidArgument)
	_, err = e.open("a", &pb.OpenTrajectoryRequest{Description: &pb.TrajectoryDescription{TaskId: "other", Extra: reserved}})
	e.code(err, "OpenTrajectory with the key rl_blocks in extra", codes.InvalidArgument)
	_, err = e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Extra: reserved})
	e.code(err, "FinishTrajectory with the key rl_blocks in extra", codes.InvalidArgument)
	e.that(proto.Equal(e.details("a"), before), "a call refused for the key rl_blocks changed the trajectory")

	// The key is free below the top level, and in every other object.
	nested := object(map[string]any{"deeper": map[string]any{"rl_blocks": 1.0}})
	step := calling("c2")
	step.Extra = nested
	step.ToolCalls[0].Extra, step.ToolCalls[0].Arguments = reserved, reserved
	step.Metrics = &pb.Metrics{Extra: reserved}
	e.mustAppend("a", token, &pb.Turn{Index: 1, Results: []*pb.ObservationResult{{SourceCallId: "c1", Extra: reserved,
		SubagentTrajectoryRef: []*pb.SubagentTrajectoryRef{{TrajectoryId: "sub", Extra: reserved}}}}, Steps: []*pb.Step{step}})
	e.mustRegister("a", describe(&pb.TrajectoryDescription{Extra: nested, Agent: &pb.Agent{Name: "agent", Extra: reserved, ToolDefinitions: []*structpb.Struct{reserved}}}))
	_, err = e.metrics("a", reserved)
	e.ok(err, "UpdateMetrics with the key rl_blocks")
	_, err = e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Extra: object(map[string]any{"other": map[string]any{"rl_blocks": 1.0}})})
	e.ok(err, "FinishTrajectory with the key rl_blocks below the top level")
}

func checkResultsFit(e *env) {
	token := e.writer("a")
	// No agent step is stored yet, whether or not a result names a call.
	none := map[string]*pb.Turn{
		"a result on a trajectory with no agent step":                    {Results: results("c1")},
		"a result that names no call on a trajectory with no agent step": {Results: results("")},
		"a result before the first agent step of its own turn":           {Results: results("c1"), Steps: []*pb.Step{calling("c1")}},
	}
	e.refused("a", token, codes.OutOfRange, none)
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{said(user)}})
	for _, t := range none {
		t.Index = 1
	}
	e.refused("a", token, codes.OutOfRange, none)

	e.mustAppend("a", token, &pb.Turn{Index: 1, Steps: []*pb.Step{said(user), calling("c1", "c2", "c3")}})
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{
		"a result for a tool call that was not made":              {Index: 2, Results: results("nope")},
		"a result for a tool call that was not made, among valid": {Index: 2, Results: results("c1", "nope", "")},
		// Replacing the last turn: what counts is before that turn.
		"a result for a tool call of the turn it replaces": {Index: 1, Results: results("c1"), Steps: []*pb.Step{calling("c1")}},
	})
	e.mustAppend("a", token, &pb.Turn{Index: 2, Results: results("c1")})
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{
		"a result for a tool call that an earlier turn answered":       {Index: 3, Results: results("c1")},
		"results of which one answers a call that is answered already": {Index: 3, Results: results("c2", "c1"), Steps: []*pb.Step{said(user)}},
	})
	// The same call can be answered again by the turn that replaces the one
	// that answered it.
	e.mustAppend("a", token, &pb.Turn{Index: 3, Results: results("c2"), Steps: []*pb.Step{said(user)}})
	e.mustAppend("a", token, &pb.Turn{Index: 3, Results: results("", "c2"), Steps: []*pb.Step{said(user)}})
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{
		"a replacement that answers a call that the turn before answered": {Index: 3, Results: results("c1")},
	})
	// The next agent step closes the calls of the one before it.
	e.mustAppend("a", token, &pb.Turn{Index: 4, Results: results("c3"), Steps: []*pb.Step{calling("d1")}})
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{
		"a result for a call of an agent step that is not the last": {Index: 5, Results: results("c3")},
		"a result for an answered call of an earlier agent step":    {Index: 5, Results: results("c1")},
	})
	e.mustAppend("a", token, &pb.Turn{Index: 5, Results: results("d1"), Steps: []*pb.Step{said(agent)}})
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{
		"a result for a call of an agent step that made none": {Index: 6, Results: results("d1")},
	})
	e.mustAppend("a", token, &pb.Turn{Index: 6, Results: results("", "")})

	// Dropping turns opens the calls that the dropped turns answered.
	_, err := e.truncate("a", token, 3)
	e.ok(err, "TruncateTrajectory")
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{
		"a result for a call that a kept turn answered": {Index: 3, Results: results("c1")},
		"a result for a call of a dropped agent step":   {Index: 3, Results: results("d1")},
	})
	e.mustAppend("a", token, &pb.Turn{Index: 3, Results: results("c3", "c2")})
	e.that(e.summary("a").GetNumTurns() == 4, "the trajectory holds %d turns, want 4", e.summary("a").GetNumTurns())
}

// tokens is an agent step with a prefix, a suffix of the given length and a
// reply of the given length.
func tokens(prefix int32, suffix, completion int) *pb.Step {
	step := said(agent)
	step.PromptPrefixLen, step.PromptSuffixTokenIds = prefix, make([]int32, suffix)
	if completion > 0 {
		step.Metrics = &pb.Metrics{CompletionTokenIds: make([]int32, completion)}
	}
	return step
}

func checkPrefixFits(e *env) {
	token := e.writer("a")
	at := func(index int, step *pb.Step) *pb.Turn {
		return &pb.Turn{Index: int32(index), Steps: []*pb.Step{said(user), step}}
	}
	// There is no sequence before the first agent step.
	e.mustAppend("a", token, &pb.Turn{Index: 0, Steps: []*pb.Step{said(user)}})
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{"a prefix of 1 on the first agent step": at(1, tokens(1, 3, 2))})
	e.mustAppend("a", token, at(1, tokens(0, 4, 2))) // A full sequence of 6 tokens.
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{
		"a prefix of 7 after a sequence of 6":                        at(2, tokens(7, 0, 0)),
		"a prefix of 1 on a turn that replaces the first agent step": at(1, tokens(1, 0, 0)),
	})
	e.mustAppend("a", token, at(2, tokens(6, 1, 0))) // 7 tokens.
	// A turn without an agent step leaves the sequence as it is.
	e.mustAppend("a", token, &pb.Turn{Index: 3, Steps: []*pb.Step{said(user)}})
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{"a prefix of 8 after a sequence of 7": at(4, tokens(8, 1, 1))})
	e.mustAppend("a", token, at(4, tokens(3, 0, 0))) // 3 tokens: only the prefix.
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{"a prefix of 4 after a sequence of 3": at(5, tokens(4, 0, 0))})
	// Replacing the last turn is checked against the agent step before it.
	e.mustAppend("a", token, at(4, tokens(7, 2, 1))) // 10 tokens.
	e.mustAppend("a", token, at(5, tokens(10, 0, 0)))
	// An agent step that stores no token ids has an empty sequence.
	e.mustAppend("a", token, at(6, said(agent)))
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{"a prefix of 1 after an agent step without token ids": at(7, tokens(1, 0, 0))})
	e.mustAppend("a", token, at(7, tokens(0, 2, 0)))
	// Dropping turns brings back the sequence of the last agent step kept.
	_, err := e.truncate("a", token, 4)
	e.ok(err, "TruncateTrajectory")
	e.refused("a", token, codes.OutOfRange, map[string]*pb.Turn{"a prefix of 8 after dropping back to a sequence of 7": at(4, tokens(8, 0, 0))})
	e.mustAppend("a", token, at(4, tokens(7, 0, 0)))
}

func checkMetrics(e *env) {
	e.mustRegister("a", nil)
	sum, err := e.metrics("a", object(map[string]any{"a": 1.0, "b": "x", "c": map[string]any{"deep": 1.0, "other": 2.0}}))
	e.ok(err, "UpdateMetrics")
	want := object(map[string]any{"a": 1.0, "b": "x", "c": map[string]any{"deep": 1.0, "other": 2.0}})
	e.that(proto.Equal(sum.GetMetrics(), want) && proto.Equal(e.summary("a").GetMetrics(), want), "after the first UpdateMetrics the metrics are %v, want %v", e.summary("a").GetMetrics(), want)
	// A key replaces the stored key as a whole, null is a value, and the
	// keys that the request does not name stay.
	sum, err = e.metrics("a", object(map[string]any{"b": nil, "c": map[string]any{"new": true}, "d": []any{1.0, "two"}}))
	e.ok(err, "UpdateMetrics")
	want = object(map[string]any{"a": 1.0, "b": nil, "c": map[string]any{"new": true}, "d": []any{1.0, "two"}})
	e.that(proto.Equal(sum.GetMetrics(), want) && proto.Equal(e.summary("a").GetMetrics(), want), "after the second UpdateMetrics the metrics are %v, want %v", e.summary("a").GetMetrics(), want)
	// Every summary carries the metrics.
	found, err := e.summaries(&pb.GetSummariesRequest{TrajectoryIds: []string{"a"}})
	e.ok(err, "GetSummaries")
	e.that(len(found.GetSummaries()) == 1 && proto.Equal(found.GetSummaries()[0].GetMetrics(), want), "GetSummaries does not return the metrics")
	listed := e.listAll(&pb.ListTrajectoriesRequest{})
	e.that(len(listed) == 1 && proto.Equal(listed[0].GetMetrics(), want), "ListTrajectories does not return the metrics")
	e.that(proto.Equal(e.mustOpen("a").GetSummary().GetMetrics(), want), "OpenTrajectory does not return the metrics")
	// Repeating a call gives the same result.
	again, err := e.metrics("a", object(map[string]any{"b": nil, "c": map[string]any{"new": true}, "d": []any{1.0, "two"}}))
	e.ok(err, "UpdateMetrics, repeated")
	e.that(proto.Equal(again.GetMetrics(), want), "repeating UpdateMetrics changed the metrics")
}

func checkMetricsAnyStatus(e *env) {
	set := &pb.TrajectoryDescription{SampleKey: "key", Labels: map[string]string{"k": "v"}, Agent: &pb.Agent{Name: "agent"}, Extra: object(map[string]any{"k": "v"})}
	// same compares two reads of a trajectory apart from the metrics and
	// update_time, which is all that UpdateMetrics may change.
	type read struct {
		sum   *pb.TrajectorySummary
		turns []*pb.Turn
	}
	snapshot := func(id string) read {
		sum, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: id, IncludeDetails: true})
		e.ok(err, "GetTrajectory")
		return read{sum, turns}
	}
	same := func(a, b read) bool {
		x, y := proto.Clone(a.sum).(*pb.TrajectorySummary), proto.Clone(b.sum).(*pb.TrajectorySummary)
		x.Metrics, y.Metrics, x.UpdateTime, y.UpdateTime = nil, nil, nil, nil
		if !proto.Equal(x, y) || len(a.turns) != len(b.turns) {
			return false
		}
		for i := range a.turns {
			if !proto.Equal(a.turns[i], b.turns[i]) {
				return false
			}
		}
		return true
	}
	update := func(id, when string, n float64) {
		before := snapshot(id)
		sum, err := e.metrics(id, object(map[string]any{when: n}))
		e.ok(err, "UpdateMetrics on a trajectory that is "+when)
		after := snapshot(id)
		e.that(sum.GetMetrics().GetFields()[when].GetNumberValue() == n && after.sum.GetMetrics().GetFields()[when].GetNumberValue() == n, "UpdateMetrics on a trajectory that is %s did not set the key", when)
		e.that(same(before, after), "UpdateMetrics on a trajectory that is %s changed more than the metrics: before %v, after %v", when, before.sum, after.sum)
		e.that(!after.sum.GetUpdateTime().AsTime().Before(before.sum.GetUpdateTime().AsTime()), "UpdateMetrics moved update_time backwards")
	}
	e.mustRegister("a", describe(set))
	update("a", "pending", 1)
	token := e.writer("a", "v1", "v2")
	e.ok(e.checkpoint("a", token, 1, "ref"), "RecordCheckpoint")
	update("a", "running", 2)
	// No token is asked for, and the writer's token still works.
	e.mustAppend("a", token, turn(2, "v2"))
	for i, st := range []pb.TrajectoryStatus{completed, truncated, infraFailed, cancelled} {
		id := fmt.Sprint("t", i)
		e.mustRegister(id, describe(set))
		token := e.writer(id, "v1")
		reward := 0.5
		_, err := e.finish(id, &pb.FinishTrajectoryRequest{Status: st, WriteToken: token, TotalReward: &reward, Outcome: "done", Extra: object(map[string]any{"f": 1.0})})
		e.ok(err, "FinishTrajectory")
		update(id, "finished", 3)
		update(id, "finished", 4)
		update(id, "finished again", 5)
		// It stays finished: nothing else gets in.
		_, err = e.append(id, token, turn(1, "v1"))
		e.code(err, "AppendTurn on a finished trajectory after UpdateMetrics", codes.FailedPrecondition)
	}
}

func checkMetricsErrors(e *env) {
	e.mustRegister("a", nil)
	for what, m := range map[string]*structpb.Struct{"no metrics": nil, "metrics without a key": {}, "metrics with an empty map": object(map[string]any{})} {
		for _, id := range []string{"a", "unknown"} {
			_, err := e.metrics(id, m)
			e.code(err, fmt.Sprintf("UpdateMetrics with %s on the trajectory %q", what, id), codes.InvalidArgument)
		}
	}
	e.that(e.summary("a").GetMetrics() == nil, "an UpdateMetrics that was refused set metrics: %v", e.summary("a").GetMetrics())
	_, err := e.metrics("unknown", object(map[string]any{"k": 1.0}))
	e.code(err, "UpdateMetrics on an unknown trajectory", codes.NotFound)
	_, _, err = e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "unknown"})
	e.code(err, "GetTrajectory after UpdateMetrics on an unknown trajectory", codes.NotFound)
}

func checkConcurrentMerges(e *env) {
	const workers, rounds = 8, 10
	e.mustRegister("a", nil)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		problems []string
	)
	problem := func(format string, args ...any) {
		mu.Lock()
		problems = append(problems, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	// Three kinds of callers at once, each setting keys that no other sets:
	// labels and extra data through RegisterTrajectory and OpenTrajectory,
	// and metrics through UpdateMetrics.
	for w := 0; w < workers; w++ {
		for kind := 0; kind < 3; kind++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for r := 0; r < rounds; r++ {
					key := fmt.Sprintf("k%d-%d-%d", kind, w, r)
					d := &pb.TrajectoryDescription{Labels: map[string]string{fmt.Sprintf("l%d-%d", kind, w): "v"}, Extra: object(map[string]any{key: float64(r)})}
					var err error
					switch kind {
					case 0:
						_, err = e.register("a", describe(d))
					case 1:
						_, err = e.open("a", &pb.OpenTrajectoryRequest{Description: d})
					default:
						_, err = e.metrics("a", object(map[string]any{key: float64(r)}))
					}
					if err != nil {
						problem("%v", err)
						return
					}
				}
			}()
		}
	}
	wg.Wait()
	e.that(len(problems) == 0, "%d calls failed, the first: %s", len(problems), fmt.Sprint(problems))
	sum := e.details("a")
	d := sum.GetDescription()
	e.that(len(d.GetLabels()) == 2*workers, "%d of the %d labels set at the same time are stored", len(d.GetLabels()), 2*workers)
	e.that(len(d.GetExtra().GetFields()) == 2*workers*rounds, "%d of the %d keys of extra set at the same time are stored", len(d.GetExtra().GetFields()), 2*workers*rounds)
	e.that(len(sum.GetMetrics().GetFields()) == workers*rounds, "%d of the %d keys of the metrics set at the same time are stored", len(sum.GetMetrics().GetFields()), workers*rounds)
	// Each key holds the value that its one caller set.
	for w := 0; w < workers; w++ {
		for kind := 0; kind < 3; kind++ {
			if label := fmt.Sprintf("l%d-%d", kind, w); kind < 2 {
				e.that(d.GetLabels()[label] == "v", "the label %q holds %q, want the value that was set", label, d.GetLabels()[label])
			}
			for r := 0; r < rounds; r++ {
				key, stored := fmt.Sprintf("k%d-%d-%d", kind, w, r), d.GetExtra().GetFields()
				if kind == 2 {
					stored = sum.GetMetrics().GetFields()
				}
				value, ok := stored[key]
				e.that(ok && value.GetNumberValue() == float64(r), "the key %q holds %v, want the number %d that was set", key, value, r)
			}
		}
	}
}

// document reads a trajectory with its details, maps it to an ATIF document
// and fails the check unless that document is valid ATIF. It returns the
// document as plain JSON values.
func (e *env) document(id string) map[string]any {
	sum, turns, err := atif.Read(e.ctx, e.c, e.run, id, callOptions...)
	e.ok(err, "GetTrajectory")
	text, err := atif.Marshal(sum, turns)
	e.ok(err, fmt.Sprintf("mapping the trajectory %q to an ATIF document", id))
	e.ok(atif.Validate(text), fmt.Sprintf("the ATIF document of the trajectory %q is not valid %s", id, atif.SchemaVersion))
	var doc map[string]any
	e.ok(json.Unmarshal(text, &doc), "decoding the ATIF document")
	return doc
}

func checkATIF(e *env) {
	// A trajectory as a turn writer stores it, one turn per model call, with
	// everything set that the interface has.
	e.mustRegister("calls", describe(&pb.TrajectoryDescription{SessionId: "session", SampleKey: "key", TaskId: "task", GroupId: "group", GroupIndex: int32p(0), Attempt: 2,
		Labels: map[string]string{"k": "v"}, ContinuedTrajectoryRef: "next", Notes: "notes", Extra: object(map[string]any{"seed": 7.0}),
		Agent: &pb.Agent{Name: "agent", Version: "1", ModelName: "model", Extra: object(map[string]any{"k": "v"}),
			ToolDefinitions: []*structpb.Struct{object(map[string]any{"type": "function", "function": map[string]any{"name": "bash"}})}}}))
	e.writer("calls") // Opened twice, so that the trajectory has a takeover to map.
	token := e.writer("calls")
	for i := 0; i < restartTurns; i++ {
		t := restartTurn(i)
		prompt, completion := int32(10*i+2), int32(3)
		reply(t).Metrics.PromptTokens, reply(t).Metrics.CompletionTokens = &prompt, &completion
		e.mustAppend("calls", token, t)
	}
	e.ok(e.checkpoint("calls", token, 2, "snapshot"), "RecordCheckpoint")
	_, err := e.metrics("calls", object(map[string]any{"advantage": 0.5}))
	e.ok(err, "UpdateMetrics")
	reward := 1.0
	_, err = e.finish("calls", &pb.FinishTrajectoryRequest{Status: completed, TotalReward: &reward, Outcome: "done", Extra: object(map[string]any{"final": true})})
	e.ok(err, "FinishTrajectory")
	doc := e.document("calls")
	steps, _ := doc["steps"].([]any)
	e.that(len(steps) == 2*restartTurns, "the document holds %d steps, want %d", len(steps), 2*restartTurns)
	for i := 0; i < restartTurns; i++ {
		step, _ := steps[2*i+1].(map[string]any)
		observation, _ := step["observation"].(map[string]any)
		folded, _ := observation["results"].([]any)
		if i == restartTurns-1 {
			e.that(observation == nil, "the last agent step has an observation, and no turn after it carries results: %v", observation)
		} else {
			first, _ := folded[0].(map[string]any)
			e.that(len(folded) == 1 && first["source_call_id"] == fmt.Sprint("call-", i), "the results of turn %d are not in the observation of the agent step of turn %d: %v", i+1, i, observation)
		}
		metrics, _ := step["metrics"].(map[string]any)
		want := "[7 0]"
		if i > 0 {
			// The first 5 ids of the sequence before it, then its own suffix.
			want = fmt.Sprintf("[7 0 0 2 3 7 %d]", i)
		}
		e.that(fmt.Sprint(metrics["prompt_token_ids"]) == want, "prompt_token_ids of the agent step of turn %d is %v, want %s", i, metrics["prompt_token_ids"], want)
		extension, _ := step["extra"].(map[string]any)["rl_blocks"].(map[string]any)
		e.that(extension["turn_index"] == float64(i) && extension["policy_version"] == fmt.Sprintf("v%d", i/3), "extra.rl_blocks of the agent step of turn %d is %v", i, extension)
	}
	final, _ := doc["final_metrics"].(map[string]any)
	e.that(final["total_steps"] == float64(2*restartTurns) && final["total_completion_tokens"] == float64(3*restartTurns) && final["total_prompt_tokens"] == float64(110) &&
		fmt.Sprint(final["extra"]) == "map[advantage:0.5]", "final_metrics is %v", final)
	root, _ := doc["extra"].(map[string]any)
	extension, _ := root["rl_blocks"].(map[string]any)
	e.that(root["seed"] == 7.0 && root["final"] == true && extension["run_id"] == e.run && extension["status"] == "COMPLETED" && extension["total_reward"] == 1.0 &&
		extension["takeovers"] == 1.0 && extension["num_turns"] == float64(restartTurns) && extension["mixed_policy_versions"] == true, "extra of the root is %v", root)
	e.that(doc["trajectory_id"] == "calls" && doc["session_id"] == "session" && doc["schema_version"] == atif.SchemaVersion, "the root is %v", doc)

	// Content of every shape, and steps with every field.
	e.writer("rich")
	token = e.writer("rich")
	reward, done, cost, duration := 0.5, true, 0.25, 3.5
	calls, copied, count := int32(1), false, int32(3)
	e.mustAppend("rich", token, &pb.Turn{Steps: []*pb.Step{
		{Source: system, Message: text("system"), IsCopiedContext: &copied, Extra: object(map[string]any{"nested": map[string]any{"list": []any{1.0, nil, "x"}}})},
		{Source: user, Reward: &reward, Done: &done, Message: &pb.Content{Parts: []*pb.ContentPart{
			{Part: &pb.ContentPart_Text{Text: ""}},
			{Part: &pb.ContentPart_Image{Image: &pb.ImageSource{MediaType: "image/png", Path: "images/a.png"}}},
			{Part: &pb.ContentPart_Audio{Audio: &pb.AudioSource{MediaType: "audio/wav", Path: "audio/a.wav", DurationSec: &duration}}},
			{Part: &pb.ContentPart_Audio{Audio: &pb.AudioSource{MediaType: "audio/mpeg", Path: "audio/b.mp3"}}},
		}}},
		{Source: agent, ModelName: "model", ReasoningContent: "thinking", ReasoningEffort: &pb.Step_ReasoningEffortScore{ReasoningEffortScore: 0},
			ToolCalls: []*pb.ToolCall{{ToolCallId: "c1", FunctionName: "bash", Arguments: object(map[string]any{"cmd": "ls"}), Extra: object(map[string]any{"t": 1.0})},
				{ToolCallId: "c2"}, {ToolCallId: "", FunctionName: ""}},
			Metrics:      &pb.Metrics{PromptTokens: &count, CachedTokens: &count, CostUsd: &cost, Logprobs: []float64{-0.5}, Extra: object(map[string]any{"latency_ms": 5.0})},
			LlmCallCount: &calls},
	}})
	e.mustAppend("rich", token, &pb.Turn{Index: 1, Results: []*pb.ObservationResult{
		{SourceCallId: "c2", Content: &pb.Content{Parts: []*pb.ContentPart{{Part: &pb.ContentPart_Text{Text: "part"}}}}, Extra: object(map[string]any{"code": 0.0})},
		{SubagentTrajectoryRef: []*pb.SubagentTrajectoryRef{{TrajectoryId: "sub"}, {TrajectoryPath: "path", SessionId: "s", Extra: object(map[string]any{"k": "v"})}}},
		{SourceCallId: ""},
	}})
	e.mustAppend("rich", token, &pb.Turn{Index: 2, Results: results("c1"), Steps: []*pb.Step{{Source: agent, ReasoningEffort: &pb.Step_ReasoningEffortLabel{ReasoningEffortLabel: "high"}}}})
	e.mustAppend("rich", token, &pb.Turn{Index: 3, Steps: []*pb.Step{{Source: user}}})
	doc = e.document("rich")
	steps, _ = doc["steps"].([]any)
	third, _ := steps[2].(map[string]any)
	folded, _ := third["observation"].(map[string]any)["results"].([]any)
	e.that(len(folded) == 4, "the agent step holds %d results in its observation, want the 3 of the next turn and the 1 of the turn after: %v", len(folded), third["observation"])
	e.that(third["reasoning_effort"] == 0.0, "a reasoning effort score of 0 is written as %v", third["reasoning_effort"])

	// Trajectories with next to nothing set, written one step per turn,
	// changed after they were written, and not finished.
	e.writer("least")
	token = e.writer("least")
	e.mustAppend("least", token, &pb.Turn{Steps: []*pb.Step{{Source: user}}})
	doc = e.document("least")
	named, _ := doc["agent"].(map[string]any)
	e.that(named["name"] == "" && named["version"] == "", "the agent of a trajectory that names none is %v, want an empty name and version", named)
	final, _ = doc["final_metrics"].(map[string]any)
	e.that(len(final) == 1 && final["total_steps"] == 1.0, "final_metrics of a trajectory whose steps carry no metrics is %v, want only total_steps", final)

	token = e.writer("single")
	dispatch, none := calling("x"), int32(0)
	dispatch.LlmCallCount = &none
	for i, t := range []*pb.Turn{
		{Steps: []*pb.Step{said(system)}}, {Steps: []*pb.Step{said(user)}}, {Steps: []*pb.Step{calling("c1", "c2")}}, {Results: results("c1")},
		{Results: results("c2")}, {Results: results("")}, {Steps: []*pb.Step{said(user)}}, {Steps: []*pb.Step{tokens(0, 3, 2)}}, {Steps: []*pb.Step{tokens(4, 1, 0)}},
		// An agent step that made no model call: it only dispatches tools.
		{Steps: []*pb.Step{dispatch}}, {Results: results("x")},
	} {
		t.Index = int32(i)
		e.mustAppend("single", token, t)
	}
	doc = e.document("single")
	steps, _ = doc["steps"].([]any)
	third, _ = steps[2].(map[string]any)
	folded, _ = third["observation"].(map[string]any)["results"].([]any)
	e.that(len(steps) == 7 && len(folded) == 3, "the document of a trajectory written one step per turn has %d steps and %d results on its first agent step, want 7 and 3", len(steps), len(folded))
	last, _ := steps[6].(map[string]any)
	e.that(last["llm_call_count"] == 0.0 && last["metrics"] == nil && last["observation"] != nil, "the agent step that made no model call is mapped to %v", last)

	token = e.writer("changed")
	e.mustAppend("changed", token, &pb.Turn{Steps: []*pb.Step{said(user), calling("c1")}})
	e.mustAppend("changed", token, &pb.Turn{Index: 1, Results: results("c1"), Steps: []*pb.Step{calling("d1")}})
	e.mustAppend("changed", token, &pb.Turn{Index: 2, Results: results("d1"), Steps: []*pb.Step{said(agent)}})
	e.mustAppend("changed", token, &pb.Turn{Index: 2, Results: results(""), Steps: []*pb.Step{said(user)}})
	e.document("changed")
	_, err = e.truncate("changed", token, 1)
	e.ok(err, "TruncateTrajectory")
	doc = e.document("changed")
	steps, _ = doc["steps"].([]any)
	second, _ := steps[1].(map[string]any)
	e.that(second["observation"] == nil, "after the turn that carried its results was dropped the agent step still has the observation %v", second["observation"])
	e.mustAppend("changed", token, &pb.Turn{Index: 1, Results: results("c1")})
	e.document("changed")

	// A trajectory without a step has no document.
	e.mustRegister("empty", nil)
	sum, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "empty", IncludeDetails: true})
	e.ok(err, "GetTrajectory")
	_, err = atif.Document(sum, turns)
	e.that(errors.Is(err, atif.ErrNoSteps), "mapping a trajectory without steps gave %v, want the error that says it has none", err)
}
