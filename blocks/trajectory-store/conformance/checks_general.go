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
	"fmt"
	"math"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// The general requirements, the limits and the restart check.

// call is the outcome of one call of the interface.
type call struct {
	name string
	// onTrajectory says the call addresses one trajectory.
	onTrajectory bool
	err          error
}

// everyCall makes each of the ten calls with the given ids and otherwise
// valid arguments.
func (e *env) everyCall(run, id string) []call {
	_, register := e.c.RegisterTrajectory(e.ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: id})
	_, open := e.c.OpenTrajectory(e.ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: id})
	_, appendTurn := e.c.AppendTurn(e.ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: id, WriteToken: "token", Turn: turn(0, "")})
	_, truncate := e.c.TruncateTrajectory(e.ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: id, WriteToken: "token"})
	_, checkpoint := e.c.RecordCheckpoint(e.ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: id, Reference: "ref"})
	_, finish := e.c.FinishTrajectory(e.ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: id, Status: completed})
	_, metrics := e.c.UpdateMetrics(e.ctx, &pb.UpdateMetricsRequest{RunId: run, TrajectoryId: id, Metrics: object(map[string]any{"k": 1.0})})
	_, _, get := e.get(&pb.GetTrajectoryRequest{RunId: run, TrajectoryId: id})
	_, summaries := e.c.GetSummaries(e.ctx, &pb.GetSummariesRequest{RunId: run, TrajectoryIds: []string{"a"}})
	_, list := e.c.ListTrajectories(e.ctx, &pb.ListTrajectoriesRequest{RunId: run})
	return []call{
		{"RegisterTrajectory", true, register},
		{"OpenTrajectory", true, open},
		{"AppendTurn", true, appendTurn},
		{"TruncateTrajectory", true, truncate},
		{"RecordCheckpoint", true, checkpoint},
		{"FinishTrajectory", true, finish},
		{"UpdateMetrics", true, metrics},
		{"GetTrajectory", true, get},
		{"GetSummaries", false, summaries},
		{"ListTrajectories", false, list},
	}
}

func checkIDs(e *env) {
	for _, tc := range []struct {
		what, run, id string
		everyCall     bool
	}{
		{"an empty run_id", "", "a", true},
		{"a NUL character in run_id", e.run + "\x00", "a", true},
		{"an empty trajectory_id", e.run, "", false},
		{"a NUL character in trajectory_id", e.run, "a\x00b", false},
	} {
		for _, c := range e.everyCall(tc.run, tc.id) {
			if c.onTrajectory || tc.everyCall {
				e.code(c.err, c.name+" with "+tc.what, codes.InvalidArgument)
			}
		}
	}
	// The other strings in which TS-1 forbids a NUL character.
	for what, d := range map[string]*pb.TrajectoryDescription{
		"session_id":               {SessionId: "s\x00"},
		"sample_key":               {SampleKey: "k\x00"},
		"task_id":                  {TaskId: "\x00"},
		"group_id":                 {GroupId: "g\x00g"},
		"continued_trajectory_ref": {ContinuedTrajectoryRef: "next\x00"},
		"a label key":              {Labels: map[string]string{"k\x00": "v"}},
		"a label value":            {Labels: map[string]string{"k": "\x00v"}},
	} {
		_, err := e.register("a", describe(d))
		e.code(err, "RegisterTrajectory with a NUL character in "+what, codes.InvalidArgument)
		_, err = e.open("a", &pb.OpenTrajectoryRequest{Description: d})
		e.code(err, "OpenTrajectory with a NUL character in "+what, codes.InvalidArgument)
	}
	token := e.writer("a")
	e.code(e.checkpoint("a", "", 0, "ref\x00"), "RecordCheckpoint with a NUL character in reference", codes.InvalidArgument)
	_, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Outcome: "done\x00"})
	e.code(err, "FinishTrajectory with a NUL character in outcome", codes.InvalidArgument)
	for what, step := range map[string]*pb.Step{
		"policy_version": {PolicyVersion: "v\x00"},
		"model_name":     {ModelName: "\x00"},
	} {
		_, err := e.append("a", token, agentTurn(0, step))
		e.code(err, "AppendTurn with a NUL character in "+what, codes.InvalidArgument)
	}
	// A label key must not be empty.
	noKey := map[string]string{"": "v", "k": "v"}
	_, err = e.register("a", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{Labels: noKey}})
	e.code(err, "RegisterTrajectory with an empty label key", codes.InvalidArgument)
	_, err = e.open("a", &pb.OpenTrajectoryRequest{Description: &pb.TrajectoryDescription{Labels: noKey}})
	e.code(err, "OpenTrajectory with an empty label key", codes.InvalidArgument)
	_, err = e.list(&pb.ListTrajectoriesRequest{Labels: noKey})
	e.code(err, "ListTrajectories with an empty label key", codes.InvalidArgument)
	e.mustAppend("a", token, turn(0, ""))
	_, err = e.summaries(&pb.GetSummariesRequest{TrajectoryIds: []string{"a", "b\x00"}})
	e.code(err, "GetSummaries with a NUL character in a trajectory id", codes.InvalidArgument)
	_, err = e.summaries(&pb.GetSummariesRequest{SampleKeys: []string{"k\x00"}})
	e.code(err, "GetSummaries with a NUL character in a sample key", codes.InvalidArgument)
	_, err = e.list(&pb.ListTrajectoriesRequest{TaskId: "t\x00"})
	e.code(err, "ListTrajectories with a NUL character in task_id", codes.InvalidArgument)
	_, err = e.list(&pb.ListTrajectoriesRequest{Labels: map[string]string{"k": "v\x00"}})
	e.code(err, "ListTrajectories with a NUL character in a label value", codes.InvalidArgument)
}

func checkReadYourWrites(e *env) {
	token := e.writer("a")
	for i := 0; i < 20; i++ {
		e.mustAppend("a", token, turn(i, "v1"))
		e.that(int(e.summary("a").GetNumTurns()) == i+1, "the summary read after turn %d was stored does not count it", i)
		e.that(len(e.turns("a")) == i+1, "the turns read after turn %d was stored do not include it", i)
	}
	e.mustRegister("a", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{SampleKey: "key", Labels: map[string]string{"k": "v"}}})
	e.that(e.summary("a").GetDescription().GetLabels()["k"] == "v", "a label is not in the summary read after it was set")
	found, err := e.summaries(&pb.GetSummariesRequest{SampleKeys: []string{"key"}})
	e.ok(err, "GetSummaries")
	e.that(len(found.GetSummaries()) == 1, "GetSummaries does not find a trajectory by the sample key just set")
	e.that(len(e.listAll(&pb.ListTrajectoriesRequest{Labels: map[string]string{"k": "v"}})) == 1, "ListTrajectories does not find a trajectory by the label just set")
	_, err = e.truncate("a", token, 5)
	e.ok(err, "TruncateTrajectory")
	e.that(len(e.turns("a")) == 5, "the turns read after a truncation still include dropped turns")
	e.ok(e.checkpoint("a", token, 5, "ref"), "RecordCheckpoint")
	e.that(len(e.summary("a").GetCheckpoints()) == 1, "a checkpoint is not in the summary read after it was recorded")
	e.mustFinish("a", completed)
	e.that(e.summary("a").GetStatus() == completed, "the summary read after the finish is not finished")
}

func checkExactRoundTrip(e *env) {
	token := e.writer("a")
	reward, done, cost := -1e-300, true, 0.1
	calls, copied := int32(1), false
	prompt, completion, cached := int32(math.MaxInt32), int32(3), int32(0)
	duration := 3.2
	full := &pb.Turn{
		Index: 0,
		Steps: []*pb.Step{
			{Source: system, Message: text("text with a NUL \x00, an accent é, a wide character 世 and an emoji \U0001F600"),
				Timestamp: timestamppb.New(time.Date(2001, 2, 3, 4, 5, 6, 789, time.UTC)), IsCopiedContext: &copied,
				Extra: object(map[string]any{"": 1.0, "nested": map[string]any{"list": []any{1.0, "two", nil, true, 1e300, -0.5}}, "key\x00": "value"})},
			{Source: user, Reward: &reward, Done: &done, Message: &pb.Content{Parts: []*pb.ContentPart{
				{Part: &pb.ContentPart_Text{Text: "<not>&markup"}},
				{Part: &pb.ContentPart_Image{Image: &pb.ImageSource{MediaType: "image/png", Path: "images/a b.png"}}},
				{Part: &pb.ContentPart_Audio{Audio: &pb.AudioSource{MediaType: "audio/wav", Path: "audio/q.wav", DurationSec: &duration}}},
				{Part: &pb.ContentPart_Text{}},
			}}},
			{Source: agent, ModelName: "a model/name é", Message: text("reply"), ReasoningContent: "thinking",
				ReasoningEffort: &pb.Step_ReasoningEffortScore{ReasoningEffortScore: 0.75},
				ToolCalls: []*pb.ToolCall{
					{ToolCallId: "call-1", FunctionName: "bash", Arguments: object(map[string]any{"command": "ls\n\x00"}), Extra: object(map[string]any{"timeout": 5.0})},
					{ToolCallId: "call-2"},
				},
				Metrics: &pb.Metrics{PromptTokens: &prompt, CompletionTokens: &completion, CachedTokens: &cached, CostUsd: &cost,
					CompletionTokenIds: []int32{5, 0, math.MaxInt32}, Logprobs: []float64{-0.25, -1e300, 0, -math.SmallestNonzeroFloat64},
					Extra: object(map[string]any{"latency_ms": 12.0})},
				LlmCallCount: &calls, PolicyVersion: "step 7 é", PromptSuffixTokenIds: []int32{0, -1, math.MaxInt32}},
		},
	}
	e.mustAppend("a", token, full)
	second := &pb.Turn{
		Index: 1,
		Results: []*pb.ObservationResult{
			{SourceCallId: "call-1", Content: text("out"), Extra: object(map[string]any{"exit_code": 1.0}),
				SubagentTrajectoryRef: []*pb.SubagentTrajectoryRef{{TrajectoryId: "sub", TrajectoryPath: "path", SessionId: "s", Extra: object(map[string]any{"k": "v"})}}},
			{Content: &pb.Content{Parts: []*pb.ContentPart{{Part: &pb.ContentPart_Text{Text: "no call"}}}}},
		},
		Steps: []*pb.Step{{Source: agent, PromptPrefixLen: 6, PromptSuffixTokenIds: []int32{9}, ReasoningEffort: &pb.Step_ReasoningEffortLabel{ReasoningEffortLabel: "low"}}},
	}
	e.mustAppend("a", token, second)
	turns := e.turns("a")
	e.that(len(turns) == 2 && sameTurn(turns[0], full) && sameTurn(turns[1], second), "a turn did not come back as written: got %v", turns)

	labels := map[string]string{"k": "", "é": "世", "a b": "<&>"}
	set := &pb.TrajectoryDescription{SessionId: "session é", SampleKey: "sample é/7", TaskId: "task\ttab", GroupId: "group \U0001F600", GroupIndex: int32p(0),
		Attempt: math.MaxInt32, ContinuedTrajectoryRef: "next é", Labels: labels,
		Agent: &pb.Agent{Name: "agent é", Version: "1.0\x00", ModelName: "model", Extra: object(map[string]any{"k": []any{}}),
			ToolDefinitions: []*structpb.Struct{object(map[string]any{"type": "function", "function": map[string]any{"name": "bash"}}), object(nil)}},
		Notes: "notes\x00 é", Extra: object(map[string]any{"sample": "x", "": map[string]any{}})}
	e.mustRegister("a", describe(set))
	outcome := "timed out after 3 tries é"
	_, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: truncated, TotalReward: &reward, Outcome: outcome})
	e.ok(err, "FinishTrajectory")
	sum := e.details("a")
	e.that(proto.Equal(sum.GetDescription(), set), "the description did not come back as written: got %v, want %v", sum.GetDescription(), set)
	e.that(sum.TotalReward != nil && math.Float64bits(sum.GetTotalReward()) == math.Float64bits(reward), "the total reward did not come back as written: %v", sum.TotalReward)
	e.that(sum.GetOutcome() == outcome, "the outcome did not come back as written: %q", sum.GetOutcome())
	e.that(sum.GetFirstPolicyVersion() == reply(full).GetPolicyVersion(), "the policy version did not come back as written: %q", sum.GetFirstPolicyVersion())

	// Every string that is not a name may hold a NUL character, in a turn
	// and in the details.
	token = e.writer("nul")
	nul := &pb.Turn{Steps: []*pb.Step{
		{Source: user, Message: text("\x00"), Extra: object(map[string]any{"k\x00": "v\x00"})},
		{Source: agent, Message: &pb.Content{Parts: []*pb.ContentPart{{Part: &pb.ContentPart_Text{Text: "t\x00"}}}}, ReasoningContent: "r\x00",
			ReasoningEffort: &pb.Step_ReasoningEffortLabel{ReasoningEffortLabel: "low\x00"},
			ToolCalls:       []*pb.ToolCall{{ToolCallId: "\x00id", FunctionName: "bash\x00", Arguments: object(map[string]any{"cmd": "ls\x00"})}}},
	}}
	e.mustAppend("nul", token, nul)
	e.mustAppend("nul", token, &pb.Turn{Index: 1, Results: []*pb.ObservationResult{{SourceCallId: "\x00id", Content: text("out\x00")}}})
	stored := e.turns("nul")
	e.that(len(stored) == 2 && sameTurn(stored[0], nul) && stored[1].GetResults()[0].GetSourceCallId() == "\x00id",
		"a turn with NUL characters in its content did not come back as written")
	nulDetails := &pb.TrajectoryDescription{Agent: &pb.Agent{Name: "a\x00", Version: "\x00"}, Notes: "n\x00", Extra: object(map[string]any{"\x00": "\x00"})}
	e.mustRegister("nul", describe(nulDetails))
	e.that(sameDetails(e.details("nul"), nulDetails), "details with NUL characters did not come back as written")
}

func checkErrorOrder(e *env) {
	token := e.writer("open", "v1")
	stale := e.writer("fenced", "v1")
	e.writer("fenced")
	finishedToken := e.writer("finished", "v1")
	e.mustFinish("finished", completed)

	// INVALID_ARGUMENT comes before everything else.
	_, err := e.append("unknown", "", turn(0, ""))
	e.code(err, "AppendTurn without a token on an unknown trajectory", codes.InvalidArgument)
	_, err = e.append("finished", "", turn(9, ""))
	e.code(err, "AppendTurn without a token on a finished trajectory", codes.InvalidArgument)
	_, err = e.truncate("finished", "not a token", -1)
	e.code(err, "TruncateTrajectory with a negative count, a bad token and a finished trajectory", codes.InvalidArgument)
	e.code(e.checkpoint("unknown", "", -1, "ref"), "RecordCheckpoint with a negative count on an unknown trajectory", codes.InvalidArgument)
	_, err = e.finish("unknown", &pb.FinishTrajectoryRequest{Status: running})
	e.code(err, "FinishTrajectory with status RUNNING on an unknown trajectory", codes.InvalidArgument)
	// It still does when the request is also over any limit there may be.
	many := make([]string, 50000)
	for i := range many {
		many[i] = fmt.Sprint("id-", i)
	}
	_, err = e.summaries(&pb.GetSummariesRequest{TrajectoryIds: many, Statuses: []pb.TrajectoryStatus{0}})
	e.code(err, "GetSummaries with 50000 ids and a bad status filter", codes.InvalidArgument)
	_, err = e.list(&pb.ListTrajectoriesRequest{TaskId: strings.Repeat("x", 1<<16), PageToken: "this is not a page token"})
	e.code(err, "ListTrajectories with a task id of 64 KiB and a page token that is not one", codes.InvalidArgument)
	_, err = e.append("open", token, &pb.Turn{Index: -1, Steps: []*pb.Step{{Source: agent, PolicyVersion: strings.Repeat("x", 1<<16)}}})
	e.code(err, "AppendTurn with a negative index and a policy version of 64 KiB", codes.InvalidArgument)
	// A turn that breaks a rule of its shape comes before the state of the
	// trajectory, and what the turn does not fit comes last.
	_, err = e.append("unknown", "not a token", &pb.Turn{Index: 0})
	e.code(err, "AppendTurn with a turn that holds nothing on an unknown trajectory", codes.InvalidArgument)
	_, err = e.append("finished", finishedToken, &pb.Turn{Index: 1, Steps: []*pb.Step{{Message: text("no source")}}})
	e.code(err, "AppendTurn with a step without a source on a finished trajectory", codes.InvalidArgument)
	unfit := &pb.Turn{Index: 1, Results: []*pb.ObservationResult{{SourceCallId: "no such call"}}}
	_, err = e.append("finished", finishedToken, unfit)
	e.code(err, "AppendTurn with results that fit nothing on a finished trajectory", codes.FailedPrecondition)
	_, err = e.append("fenced", stale, unfit)
	e.code(err, "AppendTurn with results that fit nothing and a stale token", codes.Aborted)
	_, err = e.append("open", token, unfit)
	e.code(err, "AppendTurn with results that fit nothing", codes.OutOfRange)
	_, err = e.metrics("unknown", nil)
	e.code(err, "UpdateMetrics without a key on an unknown trajectory", codes.InvalidArgument)

	// Details that a merge would take past the limit, when the
	// implementation has such a limit: RESOURCE_EXHAUSTED comes before
	// ABORTED, and after the FAILED_PRECONDITION of a trajectory that is
	// finished with another status (TS-83).
	e.mustRegister("large", describe(e.sizedDetails(16*mib)))
	staleLarge := e.writer("large")
	e.writer("large")
	more := object(map[string]any{"more": pattern(mib)})
	_, err = e.finish("large", &pb.FinishTrajectoryRequest{Status: completed, Extra: more})
	e.code(err, "FinishTrajectory that takes details of 16 MiB to 17 MiB", codes.OK, codes.ResourceExhausted)
	if err != nil {
		_, err = e.finish("large", &pb.FinishTrajectoryRequest{Status: completed, WriteToken: staleLarge, Extra: more})
		e.code(err, "FinishTrajectory with a stale token that takes details past the limit", codes.ResourceExhausted)
		e.mustFinish("large", completed)
	}
	_, err = e.finish("large", &pb.FinishTrajectoryRequest{Status: cancelled, WriteToken: staleLarge, Extra: more})
	e.code(err, "FinishTrajectory with another status, a stale token and details past the limit", codes.FailedPrecondition)
	// Finishing again with the same status changes nothing, so neither the
	// token nor the size of a merge is looked at (TS-82).
	again, err := e.finish("large", &pb.FinishTrajectoryRequest{Status: completed, WriteToken: staleLarge, Extra: more})
	e.ok(err, "FinishTrajectory with the same status, a stale token and details past the limit")
	e.that(again.GetAlreadyFinished(), "FinishTrajectory with the same status does not report already_finished")

	// RESOURCE_EXHAUSTED, when the implementation has such a limit, comes
	// before NOT_FOUND.
	_, err = e.c.AppendTurn(e.ctx, &pb.AppendTurnRequest{RunId: e.run, TrajectoryId: strings.Repeat("x", 1<<16), WriteToken: "token", Turn: turn(0, "")}, callOptions...)
	e.code(err, "AppendTurn on an unknown trajectory with an id of 64 KiB", codes.ResourceExhausted, codes.NotFound)

	// NOT_FOUND comes before the checks that need a trajectory.
	_, err = e.append("unknown", "not a token", turn(5, ""))
	e.code(err, "AppendTurn on an unknown trajectory with a bad token and index", codes.NotFound)
	e.code(e.checkpoint("unknown", "not a token", 5, "ref"), "RecordCheckpoint on an unknown trajectory with a bad token", codes.NotFound)

	// FAILED_PRECONDITION comes before ABORTED and OUT_OF_RANGE.
	_, err = e.append("finished", "not a token", turn(9, ""))
	e.code(err, "AppendTurn on a finished trajectory with a bad token and index", codes.FailedPrecondition)
	_, err = e.append("finished", finishedToken, turn(9, ""))
	e.code(err, "AppendTurn on a finished trajectory with a bad index", codes.FailedPrecondition)
	_, err = e.truncate("finished", "not a token", 0)
	e.code(err, "TruncateTrajectory on a finished trajectory with a bad token", codes.FailedPrecondition)
	e.code(e.checkpoint("finished", "not a token", 9, "ref"), "RecordCheckpoint on a finished trajectory with a bad token and count", codes.FailedPrecondition)
	_, err = e.finish("finished", &pb.FinishTrajectoryRequest{Status: cancelled, WriteToken: "not a token"})
	e.code(err, "FinishTrajectory with another status and a bad token", codes.FailedPrecondition)

	// ABORTED comes before OUT_OF_RANGE.
	_, err = e.append("fenced", stale, turn(9, ""))
	e.code(err, "AppendTurn with a stale token and a bad index", codes.Aborted)
	e.code(e.checkpoint("fenced", stale, 9, "ref"), "RecordCheckpoint with a stale token and a count past the turns stored", codes.Aborted)

	// With nothing else wrong, the index is what is reported.
	_, err = e.append("open", token, turn(9, ""))
	e.code(err, "AppendTurn with a bad index", codes.OutOfRange)
}

func checkFailureChangesNothing(e *env) {
	e.mustRegister("a", describe(&pb.TrajectoryDescription{SampleKey: "key", TaskId: "task", GroupId: "group", Labels: map[string]string{"k": "v"},
		Agent: &pb.Agent{Name: "agent"}, Extra: object(map[string]any{"k": "v"})}))
	_, err := e.metrics("a", object(map[string]any{"k": "v"}))
	e.ok(err, "UpdateMetrics")
	stale := e.writer("a", "v1")
	token := e.writer("a")
	e.mustAppend("a", token, turn(1, "v1"))
	e.ok(e.checkpoint("a", token, 1, "ref"), "RecordCheckpoint")
	snapshot := func() (*pb.TrajectorySummary, []*pb.Turn) {
		sum, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "a", IncludeDetails: true})
		e.ok(err, "GetTrajectory")
		return sum, turns
	}
	unchanged := func(wantSum *pb.TrajectorySummary, wantTurns []*pb.Turn, after string) {
		sum, turns := snapshot()
		e.that(proto.Equal(sum, wantSum), "the summary changed after %s: before %v, after %v", after, wantSum, sum)
		e.that(len(turns) == len(wantTurns), "the number of turns changed after %s", after)
		for i := range turns {
			e.that(proto.Equal(turns[i], wantTurns[i]), "turn %d changed after %s", i, after)
		}
	}

	sum, turns := snapshot()
	e.that(sum.GetDescription().GetAgent().GetName() == "agent" && sum.GetMetrics().GetFields()["k"].GetStringValue() == "v", "the snapshot lacks the details or the metrics: %v", sum)
	failing := map[string]func() error{
		"an AppendTurn with a stale token":               func() error { _, err := e.append("a", stale, turn(2, "v2")); return err },
		"an AppendTurn that replaces with a stale token": func() error { _, err := e.append("a", stale, turn(1, "v2")); return err },
		"an AppendTurn with a bad index":                 func() error { _, err := e.append("a", token, turn(5, "v2")); return err },
		"an AppendTurn without a turn":                   func() error { _, err := e.append("a", token, nil); return err },
		"a TruncateTrajectory with a stale token":        func() error { _, err := e.truncate("a", stale, 0); return err },
		"a TruncateTrajectory with a negative count":     func() error { _, err := e.truncate("a", token, -1); return err },
		"a RecordCheckpoint past the turns stored":       func() error { return e.checkpoint("a", token, 3, "other") },
		"a RecordCheckpoint with a stale token":          func() error { return e.checkpoint("a", stale, 1, "other") },
		"a RecordCheckpoint without a reference":         func() error { return e.checkpoint("a", token, 1, "") },
		"a FinishTrajectory with a stale token": func() error {
			_, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, WriteToken: stale, Outcome: "x", Extra: object(map[string]any{"k": "other"})})
			return err
		},
		"a FinishTrajectory with the reserved key": func() error {
			_, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Outcome: "x", Extra: object(map[string]any{"k": "other", "rl_blocks": 1.0})})
			return err
		},
		"an AppendTurn with results that fit nothing": func() error {
			_, err := e.append("a", token, &pb.Turn{Index: 2, Results: []*pb.ObservationResult{{SourceCallId: "no such call"}}, Steps: turn(2, "v2").GetSteps()})
			return err
		},
		"an AppendTurn that replaces with a prefix that is too long": func() error {
			_, err := e.append("a", token, agentTurn(1, &pb.Step{PromptPrefixLen: 5, PolicyVersion: "v2"}))
			return err
		},
		"an UpdateMetrics without a key": func() error { _, err := e.metrics("a", object(nil)); return err },
		"an UpdateMetrics with a number that is not finite": func() error {
			_, err := e.metrics("a", &structpb.Struct{Fields: map[string]*structpb.Value{"k": structpb.NewNumberValue(math.Inf(1)), "other": structpb.NewStringValue("v")}})
			return err
		},
		"a RegisterTrajectory with a negative attempt": func() error {
			_, err := e.register("a", describe(&pb.TrajectoryDescription{TaskId: "other", Notes: "other", Attempt: -1}))
			return err
		},
		"a FinishTrajectory with status PENDING": func() error {
			_, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: pending, Outcome: "x"})
			return err
		},
		"a RegisterTrajectory with a NUL character": func() error {
			_, err := e.register("a", describe(&pb.TrajectoryDescription{TaskId: "other", SampleKey: "\x00", Extra: object(map[string]any{"k": "other"})}))
			return err
		},
		"an OpenTrajectory with a NUL character": func() error {
			_, err := e.open("a", &pb.OpenTrajectoryRequest{Description: &pb.TrajectoryDescription{TaskId: "other", Labels: map[string]string{"k": "\x00"}}})
			return err
		},
	}
	for what, fail := range failing {
		e.that(fail() != nil, "%s succeeded", what)
		unchanged(sum, turns, what)
	}
	// The token still works, so the failed OpenTrajectory issued none.
	e.mustAppend("a", token, turn(2, "v1"))

	// A finished trajectory, with its details.
	_, err = e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Outcome: "done", Extra: object(map[string]any{"k": "finish"})})
	e.ok(err, "FinishTrajectory")
	sum, turns = snapshot()
	_, err = e.finish("a", &pb.FinishTrajectoryRequest{Status: cancelled, Outcome: "other", Extra: object(map[string]any{"k": "other"})})
	e.that(err != nil, "a FinishTrajectory with another status succeeded")
	unchanged(sum, turns, "a FinishTrajectory with another status")
	_, err = e.append("a", token, turn(3, "v1"))
	e.that(err != nil, "an AppendTurn on a finished trajectory succeeded")
	unchanged(sum, turns, "an AppendTurn on a finished trajectory")
	// A call that is refused for what the trajectory already holds, when
	// the implementation has such a limit: labels that, merged with those
	// stored, are more than a trajectory may carry.
	labels := func(from, to int) map[string]string {
		m := map[string]string{}
		for i := from; i < to; i++ {
			m[fmt.Sprintf("label-%d", i)] = fmt.Sprint(i)
		}
		return m
	}
	e.mustRegister("full", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{Labels: labels(0, 32)}})
	fullToken := e.writer("full", "v1")
	before := e.summary("full")
	opened, err := e.open("full", &pb.OpenTrajectoryRequest{Description: &pb.TrajectoryDescription{TaskId: "other", Labels: labels(32, 33)}})
	e.code(err, "OpenTrajectory with a label 33", codes.OK, codes.ResourceExhausted)
	if err != nil {
		e.that(proto.Equal(e.summary("full"), before), "an OpenTrajectory refused with RESOURCE_EXHAUSTED changed the trajectory: before %v, after %v", before, e.summary("full"))
		e.mustAppend("full", fullToken, turn(1, "v1"))
	} else {
		fullToken = opened.GetWriteToken()
	}
	before = e.summary("full")
	_, err = e.register("full", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{TaskId: "another", Labels: labels(33, 60)}})
	e.code(err, "RegisterTrajectory with labels 34 to 60", codes.OK, codes.ResourceExhausted)
	if err != nil {
		e.that(proto.Equal(e.summary("full"), before), "a RegisterTrajectory refused with RESOURCE_EXHAUSTED changed the trajectory: before %v, after %v", before, e.summary("full"))
		_, err = e.append("full", fullToken, turn(7, "v1"))
		e.code(err, "AppendTurn with a wrong index and the token from before a refused RegisterTrajectory", codes.OutOfRange)
	}

	// A call on a trajectory that does not exist must not create it.
	_, err = e.append("unknown", token, turn(0, "v1"))
	e.code(err, "AppendTurn on an unknown trajectory", codes.NotFound)
	_, _, err = e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "unknown"})
	e.code(err, "GetTrajectory after a failed AppendTurn on an unknown trajectory", codes.NotFound)
}

func checkDetailsOnlyOnRequest(e *env) {
	set := &pb.TrajectoryDescription{SampleKey: "key", Labels: map[string]string{"k": "v"},
		Agent: &pb.Agent{Name: "agent", Version: "1"}, Notes: "note", Extra: object(map[string]any{"sample": "opaque"})}
	none := func(sum *pb.TrajectorySummary, what string) {
		e.that(sum != nil, "%s returned no summary", what)
		d := sum.GetDescription()
		e.that(proto.Size(d.GetAgent()) == 0 && d.GetNotes() == "" && len(d.GetExtra().GetFields()) == 0, "%s carries details: %v", what, d)
		e.that(d.GetSampleKey() == "key" && d.GetLabels()["k"] == "v", "%s lacks the rest of the description: %v", what, d)
	}
	has := func(sum *pb.TrajectorySummary, what string) {
		e.that(sameDetails(sum, &pb.TrajectoryDescription{Agent: set.GetAgent(), Notes: "note", Extra: object(map[string]any{"sample": "opaque", "finish": true})}),
			"%s does not carry the details: %v", what, sum.GetDescription())
	}
	none(e.mustRegister("a", describe(set)), "the response to RegisterTrajectory")
	open, err := e.open("a", &pb.OpenTrajectoryRequest{Description: set})
	e.ok(err, "OpenTrajectory")
	none(open.GetSummary(), "the response to OpenTrajectory")
	e.mustAppend("a", open.GetWriteToken(), turn(0, "v1"))
	updated, err := e.metrics("a", object(map[string]any{"k": 1.0}))
	e.ok(err, "UpdateMetrics")
	none(updated, "the response to UpdateMetrics")
	fin, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Extra: object(map[string]any{"finish": true})})
	e.ok(err, "FinishTrajectory")
	none(fin.GetSummary(), "the response to FinishTrajectory")
	fin, err = e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Extra: object(map[string]any{"finish": true})})
	e.ok(err, "FinishTrajectory, repeated")
	none(fin.GetSummary(), "the response to a repeated FinishTrajectory")
	none(e.mustRegister("a", nil), "the response to RegisterTrajectory on a finished trajectory")
	none(e.mustOpen("a").GetSummary(), "the response to OpenTrajectory on a finished trajectory")

	none(e.summary("a"), "GetTrajectory without include_details")
	sum, _, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "a", IncludeDetails: true})
	e.ok(err, "GetTrajectory")
	has(sum, "GetTrajectory with include_details")
	found, err := e.summaries(&pb.GetSummariesRequest{TrajectoryIds: []string{"a"}})
	e.ok(err, "GetSummaries")
	e.that(len(found.GetSummaries()) == 1, "GetSummaries returned %d summaries, want 1", len(found.GetSummaries()))
	none(found.GetSummaries()[0], "GetSummaries without include_details")
	found, err = e.summaries(&pb.GetSummariesRequest{SampleKeys: []string{"key"}, IncludeDetails: true})
	e.ok(err, "GetSummaries")
	e.that(len(found.GetSummaries()) == 1, "GetSummaries returned %d summaries, want 1", len(found.GetSummaries()))
	has(found.GetSummaries()[0], "GetSummaries with include_details")
	listed := e.listAll(&pb.ListTrajectoriesRequest{})
	e.that(len(listed) == 1, "ListTrajectories returned %d summaries, want 1", len(listed))
	none(listed[0], "ListTrajectories")
}

func checkTimes(e *env) {
	created := e.mustRegister("a", nil)
	e.that(created.GetCreateTime().IsValid() && created.GetCreateTime().AsTime().Unix() > 0, "create_time is not set on a new trajectory")
	last := created
	// step checks a summary taken after another write.
	step := func(sum *pb.TrajectorySummary, after string) {
		e.that(sum.GetCreateTime().AsTime().Equal(created.GetCreateTime().AsTime()), "create_time changed after %s", after)
		e.that(!sum.GetUpdateTime().AsTime().Before(sum.GetCreateTime().AsTime()), "update_time is earlier than create_time after %s", after)
		e.that(!sum.GetUpdateTime().AsTime().Before(last.GetUpdateTime().AsTime()), "update_time moved backwards after %s", after)
		last = sum
	}
	step(created, "RegisterTrajectory")
	open := e.mustOpen("a")
	step(open.GetSummary(), "OpenTrajectory")
	token := open.GetWriteToken()
	// A time that a caller sends is ignored.
	past := turn(0, "v1")
	past.CreateTime = timestamppb.New(time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC))
	e.mustAppend("a", token, past)
	step(e.summary("a"), "AppendTurn")
	stored := e.turns("a")[0].GetCreateTime()
	e.that(stored.IsValid() && !stored.AsTime().Equal(past.GetCreateTime().AsTime()),
		"the store kept the create_time a caller sent on a turn, or set none: %v", stored)
	e.ok(e.checkpoint("a", token, 1, "ref"), "RecordCheckpoint")
	step(e.summary("a"), "RecordCheckpoint")
	step(e.mustRegister("a", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{TaskId: "task"}}), "a second RegisterTrajectory")
	_, err := e.truncate("a", token, 0)
	e.ok(err, "TruncateTrajectory")
	step(e.summary("a"), "TruncateTrajectory")
	// The timestamp of a step belongs to the caller and is kept.
	when := turn(0, "v1")
	when.GetSteps()[0].Timestamp = past.GetCreateTime()
	e.mustAppend("a", token, when)
	kept := e.turns("a")[0].GetSteps()[0].GetTimestamp()
	e.that(proto.Equal(kept, past.GetCreateTime()), "the store changed the timestamp a caller set on a step: %v", kept)
	fin := e.mustFinish("a", completed).GetSummary()
	step(fin, "FinishTrajectory")
	e.that(fin.GetFinishTime().IsValid(), "finish_time is not set on a finished trajectory")
	step(e.summary("a"), "a read")
	updated, err := e.metrics("a", object(map[string]any{"k": 1.0}))
	e.ok(err, "UpdateMetrics")
	step(updated, "UpdateMetrics on a finished trajectory")
	e.that(proto.Equal(updated.GetFinishTime(), fin.GetFinishTime()), "UpdateMetrics changed finish_time")
}

// pattern returns a text of n bytes that is not all alike, so that a store
// that mixed it up would be noticed.
func pattern(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + (i*7+i>>9)%26)
	}
	return string(b)
}

// sizedTurn returns a turn whose serialized size is exactly size bytes.
func (e *env) sizedTurn(index, size int) *pb.Turn {
	t := turn(index, "v1")
	for range 10 {
		grow := size - proto.Size(t)
		if grow == 0 {
			return t
		}
		reply(t).Message = text(strings.Repeat("x", len(reply(t).GetMessage().GetText())+grow))
	}
	e.failf("the suite could not build a turn of exactly %d bytes", size)
	return nil
}

// sizedDetails returns details whose serialized size is exactly size bytes:
// the size of the agent, the notes and the extra data together, which is
// what TS-19 limits.
func (e *env) sizedDetails(size int) *pb.TrajectoryDescription {
	d := &pb.TrajectoryDescription{Agent: &pb.Agent{Name: "agent"}, Notes: "x", Extra: object(map[string]any{"sample": "x"})}
	for range 10 {
		grow := size - proto.Size(d)
		if grow == 0 {
			return d
		}
		d.Notes = pattern(len(d.GetNotes()) + grow)
	}
	e.failf("the suite could not build details of exactly %d bytes", size)
	return nil
}

const mib = 1 << 20

func checkMessageSize(e *env) {
	// Two trajectories whose details add up to just under 32 MiB, read back
	// in one response. The largest request the limits allow is a turn or
	// details of 16 MiB, which TS-11 and TS-19 send.
	details := e.sizedDetails(16*mib - 200<<10)
	for _, id := range []string{"a", "b"} {
		e.mustRegister(id, describe(details))
	}
	resp, err := e.summaries(&pb.GetSummariesRequest{TrajectoryIds: []string{"a", "b"}, IncludeDetails: true})
	e.ok(err, "GetSummaries with a response just under 32 MiB")
	size := proto.Size(resp)
	e.that(size > 31*mib && size <= 32*mib, "the suite built a response of %d bytes, not one just under 32 MiB", size)
	e.that(len(resp.GetSummaries()) == 2, "GetSummaries returned %d summaries, want 2", len(resp.GetSummaries()))
	for _, sum := range resp.GetSummaries() {
		e.that(sameDetails(sum, details), "details of 15.8 MiB did not come back as written")
	}
}

func checkTurnSize(e *env) {
	token := e.writer("a")
	big := e.sizedTurn(0, 16*mib)
	e.mustAppend("a", token, big)
	turns := e.turns("a")
	e.that(len(turns) == 1 && sameTurn(turns[0], big), "a turn of 16 MiB did not come back as written")
	// Past the minimum, an implementation accepts the turn or refuses it
	// with RESOURCE_EXHAUSTED, and a refusal changes nothing.
	_, err := e.append("a", token, e.sizedTurn(1, 17*mib))
	e.code(err, "AppendTurn with a turn of 17 MiB", codes.OK, codes.ResourceExhausted)
	want := int32(1)
	if err == nil {
		want = 2
	}
	e.that(e.summary("a").GetNumTurns() == want, "after AppendTurn with a turn of 17 MiB the trajectory has %d turns, want %d", e.summary("a").GetNumTurns(), want)
}

func checkDetailsSize(e *env) {
	// In one request, and then merged from two that are each under the limit.
	details := e.sizedDetails(16 * mib)
	e.mustRegister("a", describe(details))
	e.that(sameDetails(e.details("a"), details), "details of 16 MiB did not come back as written")
	half := e.sizedDetails(8 * mib)
	e.mustRegister("b", describe(half))
	_, err := e.finish("b", &pb.FinishTrajectoryRequest{Status: completed, Extra: object(map[string]any{"more": pattern(8*mib - 64)})})
	e.ok(err, "FinishTrajectory that brings the details to just under 16 MiB")
	e.that(e.details("b").GetDescription().GetExtra().GetFields()["more"].GetStringValue() == pattern(8*mib-64), "details merged to just under 16 MiB did not come back as written")

	// Past the minimum, an implementation accepts the details or refuses
	// them with RESOURCE_EXHAUSTED, and a refusal changes nothing. The limit
	// is on what is stored after the merge.
	e.mustRegister("c", describe(half))
	_, err = e.finish("c", &pb.FinishTrajectoryRequest{Status: completed, Extra: object(map[string]any{"more": pattern(9 * mib)})})
	e.code(err, "FinishTrajectory that brings the details to 17 MiB", codes.OK, codes.ResourceExhausted)
	if err != nil {
		e.that(e.summary("c").GetStatus() == pending, "a FinishTrajectory refused with RESOURCE_EXHAUSTED changed the trajectory")
		e.that(sameDetails(e.details("c"), half), "a FinishTrajectory refused with RESOURCE_EXHAUSTED changed the details")
	}
	_, err = e.register("d", describe(e.sizedDetails(17*mib)))
	e.code(err, "RegisterTrajectory with details of 17 MiB", codes.OK, codes.ResourceExhausted)
}

// sizedMetrics returns metrics whose serialized size is exactly size bytes.
func (e *env) sizedMetrics(key string, size int) *structpb.Struct {
	m := object(map[string]any{key: "x"})
	for range 10 {
		grow := size - proto.Size(m)
		if grow == 0 {
			return m
		}
		m = object(map[string]any{key: pattern(len(m.GetFields()[key].GetStringValue()) + grow)})
	}
	e.failf("the suite could not build metrics of exactly %d bytes", size)
	return nil
}

func checkMetricsSize(e *env) {
	const kib = 1 << 10
	e.mustRegister("a", nil)
	full := e.sizedMetrics("k", 64*kib)
	sum, err := e.metrics("a", full)
	e.ok(err, "UpdateMetrics with metrics of 64 KiB")
	e.that(proto.Equal(sum.GetMetrics(), full) && proto.Equal(e.summary("a").GetMetrics(), full), "metrics of 64 KiB did not come back as written")
	// Past the minimum, an implementation accepts the metrics or refuses
	// them with RESOURCE_EXHAUSTED, and a refusal changes nothing. The limit
	// is on what is stored after the merge.
	_, err = e.metrics("a", object(map[string]any{"other": "x"}))
	e.code(err, "UpdateMetrics that brings the metrics past 64 KiB", codes.OK, codes.ResourceExhausted)
	if err != nil {
		e.that(proto.Equal(e.summary("a").GetMetrics(), full), "an UpdateMetrics refused with RESOURCE_EXHAUSTED changed the metrics")
	}
	_, err = e.metrics("b", e.sizedMetrics("k", mib))
	e.code(err, "UpdateMetrics with metrics of 1 MiB on an unknown trajectory", codes.NotFound, codes.ResourceExhausted)
}

// name256 returns a string of exactly 256 bytes that starts with prefix and
// holds characters of more than one byte.
func name256(prefix string) string {
	s := prefix
	for len(s)+2 <= 256 && len(s) < len(prefix)+64 {
		s += "é"
	}
	return s + strings.Repeat("x", 256-len(s))
}

func checkNameLength(e *env) {
	e.that(len(e.run) < 200, "the run id %q is too long for this check: pass a shorter --run-id", e.run)
	run, id := name256(e.run+"-"), name256("id-")
	labels := map[string]string{name256("label-"): name256("value-")}
	set := &pb.TrajectoryDescription{SessionId: name256("session-"), SampleKey: name256("key-"), TaskId: name256("task-"), GroupId: name256("group-"), Labels: labels}
	ctx := e.ctx
	_, err := e.c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: id, Description: set})
	e.ok(err, "RegisterTrajectory with ids, a sample key and a label of 256 bytes")
	open, err := e.c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: id})
	e.ok(err, "OpenTrajectory with ids of 256 bytes")
	long := turn(0, name256("version-"))
	reply(long).ModelName = name256("model-")
	_, err = e.c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: id, WriteToken: open.GetWriteToken(), Turn: long})
	e.ok(err, "AppendTurn with ids, a policy version and a model name of 256 bytes")
	sum, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: run, TrajectoryId: id})
	e.ok(err, "GetTrajectory with ids of 256 bytes")
	e.that(len(turns) == 1 && sameTurn(turns[0], long) && sum.GetLastPolicyVersion() == reply(long).GetPolicyVersion(), "a policy version and a model name of 256 bytes did not come back as written")
	e.that(sum.GetRunId() == run && sum.GetTrajectoryId() == id && proto.Equal(sum.GetDescription(), set), "values of 256 bytes did not come back as written: %v", sum)
	found, err := e.c.GetSummaries(ctx, &pb.GetSummariesRequest{RunId: run, TrajectoryIds: []string{id}, SampleKeys: []string{set.GetSampleKey()}})
	e.ok(err, "GetSummaries with an id and a sample key of 256 bytes")
	e.that(len(found.GetSummaries()) == 1, "GetSummaries by an id and a sample key of 256 bytes returned %d summaries, want 1", len(found.GetSummaries()))
	inLongRun := *e
	inLongRun.run = run
	listed := inLongRun.listAll(&pb.ListTrajectoriesRequest{TaskId: set.GetTaskId(), GroupId: set.GetGroupId(), Labels: labels})
	e.that(len(listed) == 1, "ListTrajectories with a run id and filters of 256 bytes returned %d summaries, want 1", len(listed))

	// Past the minimum, an implementation accepts the value or refuses it
	// with RESOURCE_EXHAUSTED.
	huge := strings.Repeat("x", 1<<16)
	for what, req := range map[string]*pb.RegisterTrajectoryRequest{
		"a trajectory id": {RunId: e.run, TrajectoryId: huge},
		"a session id":    {RunId: e.run, TrajectoryId: "a", Description: &pb.TrajectoryDescription{SessionId: huge}},
		"a sample key":    {RunId: e.run, TrajectoryId: "b", Description: &pb.TrajectoryDescription{SampleKey: huge}},
		"a task id":       {RunId: e.run, TrajectoryId: "c", Description: &pb.TrajectoryDescription{TaskId: huge}},
		"a label value":   {RunId: e.run, TrajectoryId: "d", Description: &pb.TrajectoryDescription{Labels: map[string]string{"k": huge}}},
	} {
		_, err := e.c.RegisterTrajectory(ctx, req)
		e.code(err, "RegisterTrajectory with "+what+" of 64 KiB", codes.OK, codes.ResourceExhausted)
	}
	token := e.writer("e")
	for what, step := range map[string]*pb.Step{"a policy version": {PolicyVersion: huge}, "a model name": {ModelName: huge}} {
		_, err := e.append("e", token, agentTurn(0, step))
		e.code(err, "AppendTurn with "+what+" of 64 KiB", codes.OK, codes.ResourceExhausted)
		if err != nil {
			e.that(e.summary("e").GetNumTurns() == 0, "an AppendTurn refused with RESOURCE_EXHAUSTED stored a turn")
		} else {
			_, err = e.truncate("e", token, 0)
			e.ok(err, "TruncateTrajectory")
		}
	}
}

func checkLabelCount(e *env) {
	labels := func(from, to int) map[string]string {
		m := map[string]string{}
		for i := from; i < to; i++ {
			m[fmt.Sprintf("label-%d", i)] = fmt.Sprint(i)
		}
		return m
	}
	// Half in one call and half in another, since both paths count.
	e.mustRegister("a", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{Labels: labels(0, 16)}})
	sum := e.mustRegister("a", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{Labels: labels(16, 32)}})
	e.that(len(sum.GetDescription().GetLabels()) == 32, "after two calls with 16 labels each the trajectory carries %d labels, want 32", len(sum.GetDescription().GetLabels()))
	sum = e.mustRegister("b", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{Labels: labels(0, 32)}})
	e.that(len(sum.GetDescription().GetLabels()) == 32, "after a call with 32 labels the trajectory carries %d labels, want 32", len(sum.GetDescription().GetLabels()))
	e.that(len(e.listAll(&pb.ListTrajectoriesRequest{Labels: labels(0, 32)})) == 2, "ListTrajectories with 32 labels as a filter did not return the 2 trajectories that carry them")
	// TS-15 limits the labels on a trajectory, not in a filter. A filter
	// with more labels than any trajectory carries matches nothing, unless
	// the implementation has a limit of its own for it.
	resp, err := e.list(&pb.ListTrajectoriesRequest{Labels: labels(0, 40)})
	e.code(err, "ListTrajectories with 40 labels as a filter", codes.OK, codes.ResourceExhausted)
	e.that(len(resp.GetSummaries()) == 0, "ListTrajectories with 40 labels as a filter returned %d trajectories, and none carries them", len(resp.GetSummaries()))

	// Past the minimum, an implementation accepts the labels or refuses
	// them with RESOURCE_EXHAUSTED, and a refusal changes nothing.
	_, err = e.register("a", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{Labels: labels(32, 33)}})
	e.code(err, "RegisterTrajectory with a label 33", codes.OK, codes.ResourceExhausted)
	if err != nil {
		e.that(len(e.summary("a").GetDescription().GetLabels()) == 32, "a RegisterTrajectory refused with RESOURCE_EXHAUSTED changed the labels")
	}
	_, err = e.register("c", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{Labels: labels(0, 1000)}})
	e.code(err, "RegisterTrajectory with 1000 labels", codes.OK, codes.ResourceExhausted)
}

func checkLookupCount(e *env) {
	e.mustRegister("id-7", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{SampleKey: "key-7"}})
	lookups := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%s-%d", prefix, i)
		}
		return out
	}
	// Empty strings are ignored, and so do not count.
	resp, err := e.summaries(&pb.GetSummariesRequest{TrajectoryIds: append(lookups("id", 600), make([]string, 500)...), SampleKeys: append(make([]string, 500), lookups("key", 400)...)})
	e.ok(err, "GetSummaries with 600 ids, 400 sample keys and 1000 empty strings")
	e.that(len(resp.GetSummaries()) == 1 && len(resp.GetMissingTrajectoryIds()) == 599 && len(resp.GetMissingSampleKeys()) == 399,
		"GetSummaries with 600 ids and 400 sample keys returned %d summaries, %d missing ids and %d missing keys, want 1, 599 and 399",
		len(resp.GetSummaries()), len(resp.GetMissingTrajectoryIds()), len(resp.GetMissingSampleKeys()))
	// Past the minimum, an implementation answers or refuses with
	// RESOURCE_EXHAUSTED.
	_, err = e.summaries(&pb.GetSummariesRequest{TrajectoryIds: lookups("id", 1000), SampleKeys: lookups("key", 1)})
	e.code(err, "GetSummaries with 1001 ids and sample keys", codes.OK, codes.ResourceExhausted)
	_, err = e.summaries(&pb.GetSummariesRequest{TrajectoryIds: lookups("id", 50000)})
	e.code(err, "GetSummaries with 50000 ids", codes.OK, codes.ResourceExhausted)
}

func checkTextLength(e *env) {
	// 4096 bytes each, with a character of two bytes at the end.
	reference, outcome, next := strings.Repeat("r", 4094)+"é", strings.Repeat("o", 4094)+"é", strings.Repeat("n", 4094)+"é"
	token := e.writer("a", "v1")
	e.mustRegister("a", describe(&pb.TrajectoryDescription{ContinuedTrajectoryRef: next}))
	e.ok(e.checkpoint("a", token, 1, reference), "RecordCheckpoint with a reference of 4096 bytes")
	_, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, Outcome: outcome})
	e.ok(err, "FinishTrajectory with an outcome of 4096 bytes")
	sum := e.summary("a")
	e.that(len(sum.GetCheckpoints()) == 1 && sum.GetCheckpoints()[0].GetReference() == reference, "a reference of 4096 bytes did not come back as written")
	e.that(sum.GetOutcome() == outcome, "an outcome of 4096 bytes did not come back as written")
	e.that(sum.GetDescription().GetContinuedTrajectoryRef() == next, "a continuation reference of 4096 bytes did not come back as written")

	// Past the minimum, an implementation accepts the value or refuses it
	// with RESOURCE_EXHAUSTED, and a refusal changes nothing.
	huge := strings.Repeat("x", mib)
	e.writer("b", "v1")
	err = e.checkpoint("b", "", 1, huge)
	e.code(err, "RecordCheckpoint with a reference of 1 MiB", codes.OK, codes.ResourceExhausted)
	if err != nil {
		e.that(len(e.summary("b").GetCheckpoints()) == 0, "a RecordCheckpoint refused with RESOURCE_EXHAUSTED was stored")
	}
	_, err = e.register("b", describe(&pb.TrajectoryDescription{ContinuedTrajectoryRef: huge}))
	e.code(err, "RegisterTrajectory with a continuation reference of 1 MiB", codes.OK, codes.ResourceExhausted)
	_, err = e.finish("b", &pb.FinishTrajectoryRequest{Status: completed, Outcome: huge})
	e.code(err, "FinishTrajectory with an outcome of 1 MiB", codes.OK, codes.ResourceExhausted)
	if err != nil {
		e.that(e.summary("b").GetStatus() == running, "a FinishTrajectory refused with RESOURCE_EXHAUSTED changed the trajectory")
	}
}

func checkCheckpointCount(e *env) {
	token := e.writer("a")
	for i := 0; i < 100; i++ {
		e.mustAppend("a", token, turn(i, "v1"))
	}
	// One for each number of turns from 0 to 99.
	for n := int32(0); n < 100; n++ {
		e.ok(e.checkpoint("a", token, n, fmt.Sprint("at-", n)), fmt.Sprintf("RecordCheckpoint number %d on one trajectory", n+1))
	}
	stored := func() []*pb.Checkpoint { return e.mustOpen("a").GetSummary().GetCheckpoints() }
	cps := stored()
	e.that(len(cps) == 100, "after 100 checkpoints were recorded the summary holds %d", len(cps))
	for n, cp := range cps {
		e.that(int(cp.GetNumTurns()) == n && cp.GetReference() == fmt.Sprint("at-", n), "checkpoint %d of 100 is %v", n, cp)
	}
	// Recording again for a number of turns adds none, so it is never over a limit.
	e.ok(e.checkpoint("a", "", 50, "again"), "RecordCheckpoint for a number of turns that has one, with 100 stored")
	// Past the minimum, an implementation accepts the checkpoint or refuses
	// it with RESOURCE_EXHAUSTED, and a refusal changes nothing.
	err := e.checkpoint("a", "", 100, "at-100")
	e.code(err, "RecordCheckpoint number 101 on one trajectory", codes.OK, codes.ResourceExhausted)
	want := 101
	if err != nil {
		want = 100
	}
	e.that(len(stored()) == want, "after RecordCheckpoint number 101 gave %v the summary holds %d checkpoints, want %d", err, len(stored()), want)
}

// restartTurn is turn i of the trajectory that the restart check leaves
// open. From the second turn on it carries the result of the tool call of
// the turn before.
func restartTurn(i int) *pb.Turn {
	t := turn(i, fmt.Sprintf("v%d", i/3))
	step := reply(t)
	step.ToolCalls = []*pb.ToolCall{{ToolCallId: fmt.Sprint("call-", i), FunctionName: "bash", Arguments: object(map[string]any{"i": float64(i)})}}
	step.Metrics = &pb.Metrics{CompletionTokenIds: []int32{int32(i), 2, 3}, Logprobs: []float64{-0.5, -0.25, 0}}
	step.PromptSuffixTokenIds = []int32{7, int32(i)}
	if i > 0 {
		t.Results = []*pb.ObservationResult{{SourceCallId: fmt.Sprint("call-", i-1), Content: text("output")}}
		step.PromptPrefixLen = 5
	}
	return t
}

const restartTurns = 5

// restartWrite stores what restartVerify looks for after the restart.
func restartWrite(e *env) {
	_, _, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "finished", SummaryOnly: true})
	e.code(err, fmt.Sprintf("run id %q already holds the data of a write phase, use a new run id: reading it", e.run), codes.NotFound)

	e.mustRegister("open", describe(&pb.TrajectoryDescription{SampleKey: "restart-key", TaskId: "task", GroupId: "group", SessionId: "session", Attempt: 2,
		Labels: map[string]string{"phase": "write"}, Agent: &pb.Agent{Name: "agent", Version: "1"}, Extra: object(map[string]any{"k": "v"})}))
	_, err = e.metrics("open", object(map[string]any{"measured": 0.5}))
	e.ok(err, "UpdateMetrics")
	stale := e.writer("open")
	current := e.writer("open")
	for i := 0; i < restartTurns; i++ {
		e.mustAppend("open", current, restartTurn(i))
	}
	e.ok(e.checkpoint("open", current, 2, "snapshot-2"), "RecordCheckpoint")

	// The tokens travel through the restart inside the store itself, as
	// extra data of a second trajectory. Tokens are opaque, so the verify
	// phase has no other way to know them.
	token := e.writer("finished", "v1")
	score := 0.5
	_, err = e.finish("finished", &pb.FinishTrajectoryRequest{Status: completed, WriteToken: token, TotalReward: &score, Outcome: "done",
		Extra: object(map[string]any{"stale": stale, "current": current, "finished": token})})
	e.ok(err, "FinishTrajectory")
}

// restartVerify checks, after a restart, that everything restartWrite stored
// is still there and that write tokens kept their meaning.
func restartVerify(e *env) {
	fin, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "finished", IncludeDetails: true})
	e.ok(err, fmt.Sprintf("reading the data of the write phase under run id %q", e.run))
	e.that(fin.GetStatus() == completed && fin.GetTotalReward() == 0.5 && fin.TotalReward != nil && fin.GetOutcome() == "done" && fin.GetNumTurns() == 1 &&
		fin.GetFinishTime().IsValid() && len(turns) == 1 && sameTurn(turns[0], turn(0, "v1")), "the finished trajectory did not survive the restart: %v", fin)
	tokens := fin.GetDescription().GetExtra().GetFields()
	stale, current, token := tokens["stale"].GetStringValue(), tokens["current"].GetStringValue(), tokens["finished"].GetStringValue()
	e.that(stale != "" && current != "" && token != "", "the extra data of the finished trajectory did not survive the restart")

	sum, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "open", IncludeDetails: true})
	e.ok(err, "GetTrajectory")
	d := sum.GetDescription()
	e.that(d.GetSessionId() == "session" && d.GetAttempt() == 2 && d.GetAgent().GetName() == "agent" && d.GetExtra().GetFields()["k"].GetStringValue() == "v" &&
		sum.GetMetrics().GetFields()["measured"].GetNumberValue() == 0.5 && sum.GetNumSteps() == 2*restartTurns,
		"the description, the metrics or the number of steps of the open trajectory did not survive the restart: %v", sum)
	e.that(sum.GetStatus() == running && sum.GetTakeovers() == 1 && sum.GetDescription().GetSampleKey() == "restart-key" && sum.GetDescription().GetTaskId() == "task" &&
		sum.GetDescription().GetGroupId() == "group" && sum.GetDescription().GetLabels()["phase"] == "write" && sum.GetNumTurns() == restartTurns &&
		sum.GetFirstPolicyVersion() == "v0" && sum.GetLastPolicyVersion() == "v1" && sum.GetMixedPolicyVersions(),
		"the summary of the open trajectory did not survive the restart: %v", sum)
	e.that(len(sum.GetCheckpoints()) == 1 && sum.GetCheckpoints()[0].GetNumTurns() == 2 && sum.GetCheckpoints()[0].GetReference() == "snapshot-2",
		"the checkpoint did not survive the restart: %v", sum.GetCheckpoints())
	e.that(len(turns) == restartTurns, "%d turns survived the restart, want %d", len(turns), restartTurns)
	for i, t := range turns {
		e.that(sameTurn(t, restartTurn(i)), "turn %d did not survive the restart as written", i)
	}

	found, err := e.summaries(&pb.GetSummariesRequest{SampleKeys: []string{"restart-key"}, TrajectoryIds: []string{"finished"}})
	e.ok(err, "GetSummaries")
	e.that(len(found.GetSummaries()) == 2, "GetSummaries found %d of the 2 trajectories after the restart", len(found.GetSummaries()))
	ids := e.listIDs(&pb.ListTrajectoriesRequest{})
	e.that(ids == "[finished open]", "ListTrajectories returned %s after the restart, want [finished open]", ids)

	// Tokens mean after the restart what they meant before it. Replacing
	// the last turn with itself keeps this phase repeatable.
	_, err = e.append("open", stale, restartTurn(restartTurns))
	e.code(err, "AppendTurn after the restart with a token that was stale before it", codes.Aborted)
	_, err = e.append("open", current, restartTurn(restartTurns-1))
	e.ok(err, "AppendTurn after the restart with the token that was current before it")
	_, err = e.append("finished", token, turn(1, "v1"))
	e.code(err, "AppendTurn after the restart on a trajectory finished before it", codes.FailedPrecondition)
}
