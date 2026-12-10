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
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// The requirements on the calls that write.

func checkRegisterCreates(e *env) {
	sum := e.mustRegister("a", describe(&pb.TrajectoryDescription{SampleKey: "key", TaskId: "task", GroupId: "group", Labels: map[string]string{"k": "v"}}))
	e.that(sum.GetStatus() == pending, "a trajectory created by RegisterTrajectory has status %s, want PENDING", sum.GetStatus())
	d := sum.GetDescription()
	e.that(sum.GetRunId() == e.run && sum.GetTrajectoryId() == "a" && d.GetSampleKey() == "key" && d.GetTaskId() == "task" &&
		d.GetGroupId() == "group" && len(d.GetLabels()) == 1 && d.GetLabels()["k"] == "v", "the summary does not carry the fields of the request: %v", sum)
	e.that(sum.GetNumTurns() == 0 && sum.GetNumSteps() == 0 && sum.GetTakeovers() == 0 && sum.TotalReward == nil && sum.GetFinishTime() == nil, "a new trajectory is not empty: %v", sum)
	e.that(proto.Equal(e.summary("a"), sum), "a read does not return the summary that RegisterTrajectory returned")
	// No token is involved: the trajectory stays PENDING and any token is foreign to it.
	_, err := e.append("a", "token", turn(0, ""))
	e.code(err, "AppendTurn with a made-up token on a PENDING trajectory", codes.Aborted)
	e.that(e.mustRegister("b", nil).GetStatus() == pending, "a trajectory created by an empty RegisterTrajectory is not PENDING")
}

// description prints the description of a summary, for comparing. The
// details are printed as the store returned them, which is not at all
// unless the read asked for them.
func description(sum *pb.TrajectorySummary) string {
	d := sum.GetDescription()
	index := "none"
	if d != nil && d.GroupIndex != nil {
		index = fmt.Sprint(d.GetGroupIndex())
	}
	return fmt.Sprintf("session_id=%q sample_key=%q task_id=%q group_id=%q group_index=%s attempt=%d continued=%q labels=%q",
		d.GetSessionId(), d.GetSampleKey(), d.GetTaskId(), d.GetGroupId(), index, d.GetAttempt(), d.GetContinuedTrajectoryRef(), d.GetLabels())
}

func int32p(i int32) *int32 { return &i }

// mergeSteps is a sequence of descriptions and what the trajectory must
// hold after each, by TS-21.
var mergeSteps = []struct {
	set  *pb.TrajectoryDescription
	want string
}{
	{&pb.TrajectoryDescription{SampleKey: "key", TaskId: "task", SessionId: "session", Labels: map[string]string{"a": "1", "b": "2"}},
		`session_id="session" sample_key="key" task_id="task" group_id="" group_index=none attempt=0 continued="" labels=map["a":"1" "b":"2"]`},
	{&pb.TrajectoryDescription{GroupId: "group", GroupIndex: int32p(0), Attempt: 2},
		`session_id="session" sample_key="key" task_id="task" group_id="group" group_index=0 attempt=2 continued="" labels=map["a":"1" "b":"2"]`},
	{&pb.TrajectoryDescription{SampleKey: "key2", ContinuedTrajectoryRef: "next", Labels: map[string]string{"b": "3", "c": "4"}},
		`session_id="session" sample_key="key2" task_id="task" group_id="group" group_index=0 attempt=2 continued="next" labels=map["a":"1" "b":"3" "c":"4"]`},
	{&pb.TrajectoryDescription{TaskId: "task2", GroupId: "group2", GroupIndex: int32p(3), SessionId: "session2", Labels: map[string]string{"a": ""}},
		`session_id="session2" sample_key="key2" task_id="task2" group_id="group2" group_index=3 attempt=2 continued="next" labels=map["a":"" "b":"3" "c":"4"]`},
	{&pb.TrajectoryDescription{Labels: map[string]string{}},
		`session_id="session2" sample_key="key2" task_id="task2" group_id="group2" group_index=3 attempt=2 continued="next" labels=map["a":"" "b":"3" "c":"4"]`},
	{nil,
		`session_id="session2" sample_key="key2" task_id="task2" group_id="group2" group_index=3 attempt=2 continued="next" labels=map["a":"" "b":"3" "c":"4"]`},
}

// detailSteps is a sequence of details and what the trajectory must hold
// after each, by TS-21: an agent replaces the stored agent as a whole, notes
// replace the notes, and each key of the extra data is set.
var detailSteps = []struct {
	set  *pb.TrajectoryDescription
	want *pb.TrajectoryDescription
}{
	{&pb.TrajectoryDescription{Agent: &pb.Agent{Name: "agent", Version: "1", ModelName: "model", Extra: object(map[string]any{"k": "v"})}, Extra: object(map[string]any{"a": 1.0, "b": "two"})},
		&pb.TrajectoryDescription{Agent: &pb.Agent{Name: "agent", Version: "1", ModelName: "model", Extra: object(map[string]any{"k": "v"})}, Extra: object(map[string]any{"a": 1.0, "b": "two"})}},
	{&pb.TrajectoryDescription{Notes: "a note", Extra: object(map[string]any{"b": map[string]any{"nested": true}, "c": nil})},
		&pb.TrajectoryDescription{Agent: &pb.Agent{Name: "agent", Version: "1", ModelName: "model", Extra: object(map[string]any{"k": "v"})}, Notes: "a note",
			Extra: object(map[string]any{"a": 1.0, "b": map[string]any{"nested": true}, "c": nil})}},
	{&pb.TrajectoryDescription{Agent: &pb.Agent{Name: "agent2", ToolDefinitions: []*structpb.Struct{object(map[string]any{"type": "function"})}}},
		&pb.TrajectoryDescription{Agent: &pb.Agent{Name: "agent2", ToolDefinitions: []*structpb.Struct{object(map[string]any{"type": "function"})}}, Notes: "a note",
			Extra: object(map[string]any{"a": 1.0, "b": map[string]any{"nested": true}, "c": nil})}},
	{&pb.TrajectoryDescription{TaskId: "task"},
		&pb.TrajectoryDescription{Agent: &pb.Agent{Name: "agent2", ToolDefinitions: []*structpb.Struct{object(map[string]any{"type": "function"})}}, Notes: "a note",
			Extra: object(map[string]any{"a": 1.0, "b": map[string]any{"nested": true}, "c": nil})}},
}

// sameDetails compares the details of a summary with those wanted.
func sameDetails(sum *pb.TrajectorySummary, want *pb.TrajectoryDescription) bool {
	d := sum.GetDescription()
	return proto.Equal(d.GetAgent(), want.GetAgent()) && d.GetNotes() == want.GetNotes() && proto.Equal(d.GetExtra(), want.GetExtra())
}

func checkRegisterMerges(e *env) {
	for i, step := range mergeSteps {
		sum := e.mustRegister("a", describe(step.set))
		e.that(description(sum) == step.want, "after step %d RegisterTrajectory returned %s, want %s", i, description(sum), step.want)
		e.that(description(e.summary("a")) == step.want, "after step %d the trajectory holds %s, want %s", i, description(e.summary("a")), step.want)
	}
	for i, step := range detailSteps {
		e.mustRegister("b", describe(step.set))
		e.that(sameDetails(e.details("b"), step.want), "after step %d of the details the trajectory holds %v, want %v", i, e.details("b").GetDescription(), step.want)
	}
	for what, d := range map[string]*pb.TrajectoryDescription{"attempt": {Attempt: -1}, "group_index": {GroupIndex: int32p(-1)}} {
		_, err := e.register("a", describe(d))
		e.code(err, "RegisterTrajectory with a negative "+what, codes.InvalidArgument)
		_, err = e.open("a", &pb.OpenTrajectoryRequest{Description: d})
		e.code(err, "OpenTrajectory with a negative "+what, codes.InvalidArgument)
	}
}

func checkRegisterRepeat(e *env) {
	req := func() *pb.RegisterTrajectoryRequest {
		return describe(&pb.TrajectoryDescription{SampleKey: "key", TaskId: "task", GroupId: "group", Labels: map[string]string{"k": "v"},
			Agent: &pb.Agent{Name: "agent"}, Notes: "note", Extra: object(map[string]any{"k": "v"})})
	}
	first := e.mustRegister("a", req())
	e.that(sameSummary(e.mustRegister("a", req()), first), "repeating RegisterTrajectory on a PENDING trajectory changed it")
	token := e.writer("a", "v1", "v2")
	e.ok(e.checkpoint("a", token, 1, "ref"), "RecordCheckpoint")
	before := e.summary("a")
	again := e.mustRegister("a", req())
	e.that(sameSummary(again, before), "repeating RegisterTrajectory on a RUNNING trajectory changed it: before %v, after %v", before, again)
	e.that(sameSummary(e.summary("a"), before), "repeating RegisterTrajectory changed the stored trajectory")
	details := e.details("a")
	e.mustRegister("a", req())
	e.that(sameSummary(e.details("a"), details), "repeating RegisterTrajectory changed the details")
	e.mustAppend("a", token, turn(2, "v2"))
}

func checkRegisterFinished(e *env) {
	e.mustRegister("a", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{SampleKey: "key", TaskId: "task", Labels: map[string]string{"k": "v"}}})
	e.writer("a", "v1")
	e.mustFinish("a", completed)
	before := e.summary("a")
	details := e.details("a")
	sum, err := e.register("a", describe(&pb.TrajectoryDescription{SampleKey: "key2", TaskId: "task2", GroupId: "group2", SessionId: "s", Attempt: 3,
		Labels: map[string]string{"k": "v2", "new": "1"}, Agent: &pb.Agent{Name: "other"}, Notes: "other", Extra: object(map[string]any{"new": 1.0})}))
	e.ok(err, "RegisterTrajectory on a finished trajectory")
	e.that(proto.Equal(sum, before), "RegisterTrajectory on a finished trajectory did not return the stored summary: stored %v, returned %v", before, sum)
	e.that(proto.Equal(e.summary("a"), before), "RegisterTrajectory changed a finished trajectory")
	e.that(proto.Equal(e.details("a"), details), "RegisterTrajectory changed the details of a finished trajectory")
}

func checkOpen(e *env) {
	resp := e.mustOpen("new")
	e.that(resp.GetWriteToken() != "", "OpenTrajectory on a new trajectory returned no write token")
	e.that(resp.GetSummary().GetStatus() == running && resp.GetSummary().GetTrajectoryId() == "new" && resp.GetSummary().GetRunId() == e.run,
		"OpenTrajectory on a new trajectory returned %v, want status RUNNING", resp.GetSummary())
	e.that(e.summary("new").GetStatus() == running, "a trajectory created by OpenTrajectory is stored as %s, want RUNNING", e.summary("new").GetStatus())
	e.mustAppend("new", resp.GetWriteToken(), turn(0, ""))

	e.mustRegister("registered", nil)
	resp = e.mustOpen("registered")
	e.that(resp.GetWriteToken() != "" && resp.GetSummary().GetStatus() == running, "OpenTrajectory on a PENDING trajectory returned %v, want a token and status RUNNING", resp)
	e.that(e.summary("registered").GetStatus() == running, "a PENDING trajectory is stored as %s after OpenTrajectory, want RUNNING", e.summary("registered").GetStatus())
	e.mustAppend("registered", resp.GetWriteToken(), turn(0, ""))
}

// rejected fails the check unless every write that takes a token gives
// ABORTED for this one.
func (e *env) rejected(id, token, what string) {
	n := e.summary(id).GetNumTurns()
	_, err := e.append(id, token, turn(int(n), ""))
	e.code(err, "AppendTurn with "+what, codes.Aborted)
	_, err = e.truncate(id, token, 0)
	e.code(err, "TruncateTrajectory with "+what, codes.Aborted)
	e.code(e.checkpoint(id, token, 0, "ref"), "RecordCheckpoint with "+what, codes.Aborted)
	_, err = e.finish(id, &pb.FinishTrajectoryRequest{Status: completed, WriteToken: token})
	e.code(err, "FinishTrajectory with "+what, codes.Aborted)
}

func checkOpenFences(e *env) {
	first := e.writer("a", "v1")
	second := e.writer("a")
	e.that(second != first, "a second OpenTrajectory returned the first token again")
	e.rejected("a", first, "the token of an earlier OpenTrajectory")
	e.mustAppend("a", second, turn(1, "v1"))
	third := e.writer("a")
	e.rejected("a", first, "the token of the first of three OpenTrajectory calls")
	e.rejected("a", second, "the token of the second of three OpenTrajectory calls")
	e.mustAppend("a", third, turn(2, "v1"))
	e.that(len(e.turns("a")) == 3, "the trajectory holds %d turns, want the 3 written with current tokens", len(e.turns("a")))
}

func checkTokensUnique(e *env) {
	const workers, opens = 8, 25
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		tokens []string
		errs   []error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < opens; i++ {
				resp, err := e.open("a", nil)
				mu.Lock()
				tokens, errs = append(tokens, resp.GetWriteToken()), append(errs, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for i, token := range tokens {
		e.ok(errs[i], "OpenTrajectory")
		e.that(token != "", "OpenTrajectory returned no write token")
		e.that(!seen[token], "a write token was issued twice in %d concurrent OpenTrajectory calls", workers*opens)
		seen[token] = true
	}
	e.that(len(seen) == workers*opens, "%d OpenTrajectory calls returned %d tokens", workers*opens, len(seen))
	// Then one after the other.
	for i := 0; i < 50; i++ {
		token := e.writer("a")
		e.that(!seen[token], "a write token was issued twice")
		seen[token] = true
	}
}

func checkOpenSummary(e *env) {
	e.mustRegister("a", nil)
	resp := e.mustOpen("a")
	e.that(resp.GetSummary().GetTakeovers() == 0 && resp.GetSummary().GetNumTurns() == 0, "the first OpenTrajectory returned %v, want no takeovers and no turns", resp.GetSummary())
	for i := 0; i < 3; i++ {
		e.mustAppend("a", resp.GetWriteToken(), turn(i, "v1"))
	}
	// RegisterTrajectory issues no token, so it is no takeover.
	e.mustRegister("a", &pb.RegisterTrajectoryRequest{Description: &pb.TrajectoryDescription{TaskId: "task"}})
	for takeovers := int32(1); takeovers <= 3; takeovers++ {
		resp = e.mustOpen("a")
		e.that(resp.GetSummary().GetNumTurns() == 3, "OpenTrajectory reports %d turns, want the 3 stored", resp.GetSummary().GetNumTurns())
		e.that(resp.GetSummary().GetTakeovers() == takeovers, "OpenTrajectory number %d reports %d takeovers, want %d", takeovers+1, resp.GetSummary().GetTakeovers(), takeovers)
		e.that(e.summary("a").GetTakeovers() == takeovers, "the stored summary reports %d takeovers, want %d", e.summary("a").GetTakeovers(), takeovers)
	}
	e.mustAppend("a", resp.GetWriteToken(), turn(3, "v1"))
	last := e.mustOpen("a").GetSummary()
	e.that(last.GetNumTurns() == 4 && last.GetNumSteps() == 8, "OpenTrajectory reports %d turns and %d steps after 4 turns of 2 steps", last.GetNumTurns(), last.GetNumSteps())
}

func checkOpenFinished(e *env) {
	e.writer("a", "v1")
	e.mustFinish("a", infraFailed)
	before := e.summary("a")
	details := e.details("a")
	resp, err := e.open("a", &pb.OpenTrajectoryRequest{Description: &pb.TrajectoryDescription{SampleKey: "key", TaskId: "task", GroupId: "group", Labels: map[string]string{"k": "v"},
		Notes: "note", Extra: object(map[string]any{"k": "v"})}})
	e.ok(err, "OpenTrajectory on a finished trajectory")
	e.that(proto.Equal(e.details("a"), details), "OpenTrajectory changed the details of a finished trajectory")
	e.that(resp.GetWriteToken() == "", "OpenTrajectory on a finished trajectory returned a write token")
	e.that(proto.Equal(resp.GetSummary(), before), "OpenTrajectory on a finished trajectory did not return the stored summary: stored %v, returned %v", before, resp.GetSummary())
	e.that(proto.Equal(e.summary("a"), before), "OpenTrajectory changed a finished trajectory")
}

func checkOpenDescribes(e *env) {
	for i, step := range mergeSteps {
		resp, err := e.open("a", &pb.OpenTrajectoryRequest{Description: step.set})
		e.ok(err, "OpenTrajectory")
		e.that(description(resp.GetSummary()) == step.want, "after step %d OpenTrajectory returned %s, want %s", i, description(resp.GetSummary()), step.want)
		e.that(description(e.summary("a")) == step.want, "after step %d the trajectory holds %s, want %s", i, description(e.summary("a")), step.want)
	}
	for i, step := range detailSteps {
		_, err := e.open("b", &pb.OpenTrajectoryRequest{Description: step.set})
		e.ok(err, "OpenTrajectory")
		e.that(sameDetails(e.details("b"), step.want), "after step %d of the details the trajectory holds %v, want %v", i, e.details("b").GetDescription(), step.want)
	}
}

func checkAppendRequired(e *env) {
	token := e.writer("open", "v1")
	e.mustRegister("pending", nil)
	finishedToken := e.writer("finished", "v1")
	e.mustFinish("finished", completed)
	for _, id := range []string{"open", "pending", "finished", "unknown"} {
		_, err := e.append(id, "", turn(1, ""))
		e.code(err, fmt.Sprintf("AppendTurn without a write token on the trajectory %q", id), codes.InvalidArgument)
	}
	for id, tok := range map[string]string{"open": token, "pending": "token", "finished": finishedToken, "unknown": "token"} {
		_, err := e.append(id, tok, nil)
		e.code(err, fmt.Sprintf("AppendTurn without a turn on the trajectory %q", id), codes.InvalidArgument)
		for _, index := range []int{-1, -2, -1 << 31} {
			_, err = e.append(id, tok, turn(index, ""))
			e.code(err, fmt.Sprintf("AppendTurn with index %d on the trajectory %q", index, id), codes.InvalidArgument)
		}
	}
	// A turn that breaks a rule of TS-120 to TS-126 is refused the same way,
	// whatever the state of the trajectory. The checks of those requirements
	// cover each rule.
	for id, tok := range map[string]string{"open": token, "pending": "token", "finished": finishedToken, "unknown": "token"} {
		_, err := e.append(id, tok, &pb.Turn{Index: 1})
		e.code(err, fmt.Sprintf("AppendTurn with a turn that holds nothing on the trajectory %q", id), codes.InvalidArgument)
	}
	e.that(e.summary("open").GetNumTurns() == 1, "a rejected AppendTurn changed the number of turns")
}

func checkAppendNotFound(e *env) {
	_, err := e.append("unknown", "token", turn(0, ""))
	e.code(err, "AppendTurn on an unknown trajectory", codes.NotFound)
	// The same trajectory id in another run does not count.
	token := e.writer("a")
	_, err = e.c.AppendTurn(e.ctx, &pb.AppendTurnRequest{RunId: e.run + "-other", TrajectoryId: "a", WriteToken: token, Turn: turn(0, "")})
	e.code(err, "AppendTurn on a trajectory id that exists only in another run", codes.NotFound)
}

func checkAppendFinished(e *env) {
	for i, st := range []pb.TrajectoryStatus{completed, truncated, infraFailed, cancelled} {
		id := fmt.Sprint("t", i)
		token := e.writer(id, "v1")
		e.mustFinish(id, st)
		_, err := e.append(id, token, turn(1, "v1"))
		e.code(err, fmt.Sprintf("AppendTurn on a trajectory finished as %s", st), codes.FailedPrecondition)
		_, err = e.append(id, token, turn(0, "v1"))
		e.code(err, fmt.Sprintf("AppendTurn that replaces the last turn of a trajectory finished as %s", st), codes.FailedPrecondition)
		e.that(e.summary(id).GetNumTurns() == 1, "a finished trajectory gained a turn")
	}
}

func checkAppendStaleToken(e *env) {
	stale := e.writer("a", "v1")
	current := e.writer("a")
	// Tokens are opaque, so the suite does not look inside one. The current
	// token with anything after it is not the current token, whatever
	// tokens look like.
	for what, token := range map[string]string{
		"a stale token": stale,
		"the current token with a token after it": current + stale,
		"the current token with a character more": current + "x",
	} {
		_, err := e.append("a", token, turn(1, "v1"))
		e.code(err, "AppendTurn with "+what, codes.Aborted)
		_, err = e.append("a", token, turn(0, "v2"))
		e.code(err, "AppendTurn that replaces the last turn with "+what, codes.Aborted)
	}
	e.that(e.summary("a").GetNumTurns() == 1 && e.summary("a").GetLastPolicyVersion() == "v1", "an AppendTurn that gave ABORTED changed the trajectory")
	e.mustAppend("a", current, turn(1, "v1"))
	// A trajectory that was never opened has no current token.
	e.mustRegister("pending", nil)
	_, err := e.append("pending", stale, turn(0, ""))
	e.code(err, "AppendTurn on a trajectory that was never opened", codes.Aborted)
}

func checkAppend(e *env) {
	token := e.writer("a")
	for i := 0; i < 5; i++ {
		t := turn(i, "v1")
		n := e.mustAppend("a", token, t)
		e.that(int(n) == i+1, "AppendTurn of turn %d returned num_turns %d, want %d", i, n, i+1)
		e.that(int(e.summary("a").GetNumTurns()) == i+1, "after turn %d the summary has num_turns %d, want %d", i, e.summary("a").GetNumTurns(), i+1)
	}
	turns := e.turns("a")
	e.that(len(turns) == 5, "5 turns were appended and %d are stored", len(turns))
	for i, t := range turns {
		e.that(sameTurn(t, turn(i, "v1")), "turn %d is not the turn that was appended", i)
	}
}

func checkAppendReplacesLast(e *env) {
	token := e.writer("a", "v1", "v1", "v1")
	for n, ref := range []string{"at-0", "at-1", "at-2", "at-3"} {
		e.ok(e.checkpoint("a", token, int32(n), ref), "RecordCheckpoint")
	}
	replacement := turn(2, "v2")
	reply(replacement).Message = text("replaced")
	n := e.mustAppend("a", token, replacement)
	e.that(n == 3, "AppendTurn that replaces the last turn returned num_turns %d, want 3", n)
	turns := e.turns("a")
	e.that(len(turns) == 3, "the trajectory holds %d turns after its last turn was replaced, want 3", len(turns))
	e.that(sameTurn(turns[2], replacement), "the last turn is not the replacement")
	e.that(sameTurn(turns[0], turn(0, "v1")) && sameTurn(turns[1], turn(1, "v1")), "replacing the last turn changed an earlier turn")
	var kept []string
	for _, cp := range e.summary("a").GetCheckpoints() {
		kept = append(kept, cp.GetReference())
	}
	e.that(fmt.Sprint(kept) == "[at-0 at-1 at-2]", "after the last of 3 turns was replaced the checkpoints are %v, want [at-0 at-1 at-2]", kept)
	// The replaced turn can be replaced again, and the trajectory goes on.
	e.mustAppend("a", token, turn(2, "v3"))
	e.that(e.mustAppend("a", token, turn(3, "v3")) == 4, "AppendTurn after a replacement did not append")
	// A single turn is the last turn too.
	token = e.writer("b", "v1")
	e.that(e.mustAppend("b", token, turn(0, "v2")) == 1, "replacing the only turn changed the number of turns")
}

func checkAppendOutOfRange(e *env) {
	token := e.writer("a")
	for _, index := range []int{1, 7} {
		_, err := e.append("a", token, turn(index, ""))
		e.code(err, fmt.Sprintf("AppendTurn with index %d on a trajectory with no turns", index), codes.OutOfRange)
	}
	for i := 0; i < 4; i++ {
		e.mustAppend("a", token, turn(i, "v1"))
	}
	for _, index := range []int{5, 2, 0, 1 << 30} {
		_, err := e.append("a", token, turn(index, "v2"))
		e.code(err, fmt.Sprintf("AppendTurn with index %d on a trajectory with 4 turns", index), codes.OutOfRange)
	}
	turns := e.turns("a")
	e.that(len(turns) == 4, "a rejected AppendTurn changed the number of turns to %d", len(turns))
	for i, t := range turns {
		e.that(sameTurn(t, turn(i, "v1")), "a rejected AppendTurn changed turn %d", i)
	}
}

func checkTurnTime(e *env) {
	// The suite does not know the store's clock. It checks that the store
	// sets a time of its own, and that only writing a turn changes its time.
	callers := timestamppb.New(time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC))
	stamped := func(index int, version string) *pb.Turn {
		t := turn(index, version)
		t.CreateTime = callers
		return t
	}
	storeSet := func(t *pb.Turn, when string) {
		e.that(t.GetCreateTime().IsValid() && t.GetCreateTime().AsTime().Unix() > 0 && !t.GetCreateTime().AsTime().Equal(callers.AsTime()),
			"turn %d %s carries the create_time %v, which the store did not set", t.GetIndex(), when, t.GetCreateTime())
	}
	token := e.writer("a")
	e.mustAppend("a", token, stamped(0, "v1"))
	e.mustAppend("a", token, stamped(1, "v1"))
	turns := e.turns("a")
	storeSet(turns[0], "after it was appended")
	storeSet(turns[1], "after it was appended")
	first := turns[0].GetCreateTime()
	e.mustAppend("a", token, stamped(1, "v2"))
	e.mustAppend("a", token, stamped(2, "v2"))
	turns = e.turns("a")
	storeSet(turns[1], "after it was replaced")
	e.that(proto.Equal(turns[0].GetCreateTime(), first), "writing turns 1 and 2 changed the create_time of turn 0")
}

func checkConcurrentWriters(e *env) {
	const workers, rounds = 8, 15
	// Every call takes a ticket when it starts and when it returns. The
	// tickets order the calls well enough to tell which token was current.
	type opened struct {
		start, end int64
		token      string
	}
	type written struct {
		start int64
		token string
		index int32 // -1 for a truncation
	}
	var (
		clock    atomic.Int64
		wg       sync.WaitGroup
		mu       sync.Mutex
		opens    []opened
		writes   []written
		problems []string
	)
	problem := func(format string, args ...any) {
		mu.Lock()
		problems = append(problems, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				start := clock.Add(1)
				resp, err := e.open("a", nil)
				end := clock.Add(1)
				if err != nil {
					problem("OpenTrajectory: %v", err)
					return
				}
				token := resp.GetWriteToken()
				mu.Lock()
				opens = append(opens, opened{start, end, token})
				mu.Unlock()
				// While its token is current, a writer is alone, so it
				// knows the number of turns. It appends twice, replaces the
				// last turn, drops it, and appends again.
				n := resp.GetSummary().GetNumTurns()
				for step := 0; step < 5; step++ {
					t := turn(int(n), "v1")
					reply(t).ModelName = token
					start := clock.Add(1)
					done := written{start, token, n}
					switch step {
					case 2:
						t.Index, done.index = n-1, n-1
						_, err = e.append("a", token, t)
					case 3:
						done.index = -1
						if _, err = e.truncate("a", token, n-1); err == nil {
							n--
						}
					default:
						if _, err = e.append("a", token, t); err == nil {
							n++
						}
					}
					if status.Code(err) == codes.Aborted {
						break // Another writer took over.
					}
					if err != nil {
						problem("a write with a token that should be current or stale, step %d: %v", step, err)
						return
					}
					mu.Lock()
					writes = append(writes, done)
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	e.that(len(problems) == 0, "%d problems, the first: %s", len(problems), fmt.Sprint(problems))

	// No write succeeded with a token after a later OpenTrajectory returned.
	byToken := map[string]opened{}
	for _, o := range opens {
		_, twice := byToken[o.token]
		e.that(!twice && o.token != "", "a write token was empty or issued twice")
		byToken[o.token] = o
	}
	for _, w := range writes {
		own := byToken[w.token]
		for _, later := range opens {
			e.that(!(later.start > own.end && later.end < w.start),
				"a write succeeded with a token after a later OpenTrajectory had returned another")
		}
	}
	// The stored turns are 0 to n-1, and each is one that a writer was told
	// had been stored.
	sum, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "a"})
	e.ok(err, "GetTrajectory")
	e.that(int(sum.GetNumTurns()) == len(turns), "the summary counts %d turns and %d are stored", sum.GetNumTurns(), len(turns))
	acknowledged := map[string]bool{}
	for _, w := range writes {
		acknowledged[fmt.Sprint(w.index, " ", w.token)] = true
	}
	for i, t := range turns {
		e.that(int(t.GetIndex()) == i, "position %d holds the turn with index %d: the turns are not contiguous", i, t.GetIndex())
		e.that(acknowledged[fmt.Sprint(t.GetIndex(), " ", reply(t).GetModelName())], "turn %d is stored but its write was never acknowledged", i)
	}
	e.that(int(sum.GetNumSteps()) == 2*len(turns), "the summary counts %d steps and %d turns of 2 steps are stored", sum.GetNumSteps(), len(turns))
	for i, t := range turns {
		for j, step := range t.GetSteps() {
			e.that(int(step.GetStepId()) == 2*i+j+1, "step %d of turn %d has the step_id %d: the steps are not numbered from 1 with none missing", j, i, step.GetStepId())
		}
	}
	e.that(int(sum.GetTakeovers()) == workers*rounds-1, "%d OpenTrajectory calls gave %d takeovers", workers*rounds, sum.GetTakeovers())
}

func checkTruncateErrors(e *env) {
	stale := e.writer("a", "v1", "v1")
	token := e.writer("a")
	e.mustRegister("pending", nil)
	finishedToken := e.writer("finished", "v1")
	e.mustFinish("finished", completed)

	for _, id := range []string{"a", "pending", "finished", "unknown"} {
		_, err := e.truncate(id, "", 0)
		e.code(err, fmt.Sprintf("TruncateTrajectory without a write token on the trajectory %q", id), codes.InvalidArgument)
	}
	for id, tok := range map[string]string{"a": token, "pending": "token", "finished": finishedToken, "unknown": "token"} {
		_, err := e.truncate(id, tok, -1)
		e.code(err, fmt.Sprintf("TruncateTrajectory with a negative num_turns_to_keep on the trajectory %q", id), codes.InvalidArgument)
	}
	_, err := e.truncate("unknown", "token", 0)
	e.code(err, "TruncateTrajectory on an unknown trajectory", codes.NotFound)
	_, err = e.truncate("finished", finishedToken, 0)
	e.code(err, "TruncateTrajectory on a finished trajectory", codes.FailedPrecondition)
	for what, tok := range map[string]string{"a stale token": stale, "a string that was never a token": token + stale} {
		_, err = e.truncate("a", tok, 0)
		e.code(err, "TruncateTrajectory with "+what, codes.Aborted)
	}
	_, err = e.truncate("pending", "token", 0)
	e.code(err, "TruncateTrajectory on a trajectory that was never opened", codes.Aborted)
	e.that(e.summary("a").GetNumTurns() == 2 && e.summary("finished").GetNumTurns() == 1, "a rejected TruncateTrajectory dropped turns")
}

func checkTruncate(e *env) {
	token := e.writer("a", "v1", "v1", "v1", "v1", "v1")
	keep := func(keep, want int32) {
		resp, err := e.truncate("a", token, keep)
		e.ok(err, "TruncateTrajectory")
		e.that(resp.GetNumTurns() == want, "TruncateTrajectory keeping %d returned num_turns %d, want %d", keep, resp.GetNumTurns(), want)
		turns := e.turns("a")
		e.that(int32(len(turns)) == want && e.summary("a").GetNumTurns() == want, "after TruncateTrajectory keeping %d, %d turns are stored and the summary counts %d, want %d",
			keep, len(turns), e.summary("a").GetNumTurns(), want)
		for i, t := range turns {
			e.that(sameTurn(t, turn(i, "v1")), "TruncateTrajectory changed turn %d, which it kept", i)
		}
	}
	keep(3, 3)
	// At or above the number stored, nothing changes.
	before := e.summary("a")
	keep(3, 3)
	keep(4, 3)
	keep(1<<30, 3)
	e.that(proto.Equal(e.summary("a"), before), "a TruncateTrajectory at or above the number of turns stored changed the trajectory")
	// The trajectory goes on from the turns that are kept.
	e.that(e.mustAppend("a", token, turn(3, "v1")) == 4, "AppendTurn after a truncation did not append at the new end")
	keep(0, 0)
	e.that(e.mustAppend("a", token, turn(0, "v1")) == 1, "AppendTurn after a truncation to no turns did not append turn 0")
}

func checkTruncateCheckpoints(e *env) {
	token := e.writer("a", "v1", "v1", "v1", "v1", "v1")
	for _, n := range []int32{0, 1, 3, 4, 5} {
		e.ok(e.checkpoint("a", token, n, fmt.Sprint("at-", n)), "RecordCheckpoint")
	}
	references := func() string {
		var refs []string
		for _, cp := range e.summary("a").GetCheckpoints() {
			refs = append(refs, cp.GetReference())
		}
		return fmt.Sprint(refs)
	}
	_, err := e.truncate("a", token, 5)
	e.ok(err, "TruncateTrajectory")
	e.that(references() == "[at-0 at-1 at-3 at-4 at-5]", "a TruncateTrajectory that kept every turn left the checkpoints %s", references())
	_, err = e.truncate("a", token, 3)
	e.ok(err, "TruncateTrajectory")
	e.that(references() == "[at-0 at-1 at-3]", "after TruncateTrajectory keeping 3 turns the checkpoints are %s, want [at-0 at-1 at-3]", references())
	_, err = e.truncate("a", token, 0)
	e.ok(err, "TruncateTrajectory")
	e.that(references() == "[at-0]", "after TruncateTrajectory keeping no turns the checkpoints are %s, want [at-0]", references())
}

// versions fails the check unless the summary's policy version fields are
// as given.
func (e *env) versions(id, when, first, last string, mixed bool) {
	sum := e.summary(id)
	e.that(sum.GetFirstPolicyVersion() == first && sum.GetLastPolicyVersion() == last && sum.GetMixedPolicyVersions() == mixed,
		"%s: first %q, last %q, mixed %v, want first %q, last %q, mixed %v", when,
		sum.GetFirstPolicyVersion(), sum.GetLastPolicyVersion(), sum.GetMixedPolicyVersions(), first, last, mixed)
}

func checkPolicyVersions(e *env) {
	token := e.writer("a")
	e.versions("a", "with no turns", "", "", false)
	e.mustAppend("a", token, turn(0, "a"))
	e.versions("a", "with one turn of version a", "a", "a", false)
	e.mustAppend("a", token, turn(1, "b"))
	e.mustAppend("a", token, turn(2, "c"))
	e.versions("a", "with turns of versions a, b, c", "a", "c", true)
	e.writer("b", "", "v1")
	e.versions("b", "with turns of an empty version and v1", "", "v1", true)
	// Only agent steps count. Turns without one change nothing, wherever
	// they are.
	token = e.writer("c")
	only := func(i int, source pb.StepSource) *pb.Turn {
		return &pb.Turn{Index: int32(i), Steps: []*pb.Step{{Source: source, Message: text("no reply")}}}
	}
	e.mustAppend("c", token, only(0, system))
	e.versions("c", "with a system step and no agent step", "", "", false)
	e.mustAppend("c", token, turn(1, "v1"))
	e.mustAppend("c", token, only(2, user))
	e.versions("c", "with a v1 agent step between turns without one", "v1", "v1", false)
	e.mustAppend("c", token, turn(3, "v2"))
	e.mustAppend("c", token, only(4, user))
	e.versions("c", "with agent steps of v1 and v2, and a last turn without one", "v1", "v2", true)
}

func checkMixedPolicyVersions(e *env) {
	for i, tc := range []struct {
		versions []string
		mixed    bool
	}{
		{nil, false},
		{[]string{"v1"}, false},
		{[]string{"v1", "v1", "v1"}, false},
		{[]string{"v1", "v1", "v2"}, true},
		{[]string{"v1", "v2", "v1"}, true},
		{[]string{"", ""}, false},
		{[]string{"", "v1"}, true},
		{[]string{"v1", ""}, true},
		{[]string{"v1", "", "v1"}, true},
	} {
		id := fmt.Sprint("t", i)
		e.writer(id, tc.versions...)
		got := e.summary(id).GetMixedPolicyVersions()
		e.that(got == tc.mixed, "with turns of versions %q mixed_policy_versions is %v, want %v", tc.versions, got, tc.mixed)
	}
}

func checkPolicyVersionsAfterChange(e *env) {
	token := e.writer("a", "v1", "v1", "v2")
	e.versions("a", "with versions v1, v1, v2", "v1", "v2", true)
	_, err := e.truncate("a", token, 2)
	e.ok(err, "TruncateTrajectory")
	e.versions("a", "after dropping the only v2 turn", "v1", "v1", false)
	e.mustAppend("a", token, turn(1, "v2"))
	e.versions("a", "after replacing the last turn with a v2 turn", "v1", "v2", true)
	e.mustAppend("a", token, turn(1, "v1"))
	e.versions("a", "after replacing the last turn with a v1 turn", "v1", "v1", false)
	e.mustAppend("a", token, turn(2, "v3"))
	e.mustAppend("a", token, turn(3, "v1"))
	e.versions("a", "with versions v1, v1, v3, v1", "v1", "v1", true)
	_, err = e.truncate("a", token, 3)
	e.ok(err, "TruncateTrajectory")
	e.versions("a", "after dropping the last turn of v1, v1, v3, v1", "v1", "v3", true)
	_, err = e.truncate("a", token, 0)
	e.ok(err, "TruncateTrajectory")
	e.versions("a", "after dropping every turn", "", "", false)
	e.mustAppend("a", token, turn(0, "v4"))
	e.versions("a", "after starting over with a v4 turn", "v4", "v4", false)
	e.mustAppend("a", token, turn(0, "v5"))
	e.versions("a", "after replacing the only turn with a v5 turn", "v5", "v5", false)

	// Dropping turns of a trajectory with several versions, down to a point
	// after the first change of version and then to one before it.
	token = e.writer("b", "v1", "v1", "v2", "v3", "v2", "v1")
	for _, tc := range []struct {
		keep        int32
		first, last string
		mixed       bool
	}{
		{5, "v1", "v2", true},
		{4, "v1", "v3", true},
		{3, "v1", "v2", true},
		{2, "v1", "v1", false},
		{1, "v1", "v1", false},
	} {
		_, err = e.truncate("b", token, tc.keep)
		e.ok(err, "TruncateTrajectory")
		e.versions("b", fmt.Sprintf("after keeping %d turns of v1, v1, v2, v3, v2, v1", tc.keep), tc.first, tc.last, tc.mixed)
	}
	// Replacing the turn that was the first to differ.
	token = e.writer("c", "v1", "v2")
	e.mustAppend("c", token, turn(1, "v3"))
	e.versions("c", "after replacing the v2 turn of v1, v2 with a v3 turn", "v1", "v3", true)
	e.mustAppend("c", token, turn(2, "v1"))
	e.versions("c", "with versions v1, v3, v1", "v1", "v1", true)
	e.mustAppend("c", token, turn(2, "v3"))
	_, err = e.truncate("c", token, 2)
	e.ok(err, "TruncateTrajectory")
	e.versions("c", "after keeping 2 turns of v1, v3, v3", "v1", "v3", true)
	e.mustAppend("c", token, turn(1, "v1"))
	e.versions("c", "after replacing the v3 turn of v1, v3 with a v1 turn", "v1", "v1", false)

	// Turns without an agent step, replaced and dropped around agent steps.
	only := func(i int) *pb.Turn {
		return &pb.Turn{Index: int32(i), Steps: []*pb.Step{{Source: user, Message: text("no reply")}}}
	}
	token = e.writer("d", "v1")
	e.mustAppend("d", token, only(1))
	e.mustAppend("d", token, turn(2, "v2"))
	e.mustAppend("d", token, only(2))
	e.versions("d", "after replacing the only v2 turn with a turn that has no agent step", "v1", "v1", false)
	e.mustAppend("d", token, turn(2, "v2"))
	e.mustAppend("d", token, only(3))
	e.versions("d", "with v1, a turn without an agent step, v2 and another such turn", "v1", "v2", true)
	_, err = e.truncate("d", token, 3)
	e.ok(err, "TruncateTrajectory")
	e.versions("d", "after dropping a last turn that has no agent step", "v1", "v2", true)
	_, err = e.truncate("d", token, 2)
	e.ok(err, "TruncateTrajectory")
	e.versions("d", "after dropping the v2 turn", "v1", "v1", false)
	e.mustAppend("d", token, only(0+2))
	_, err = e.truncate("d", token, 0)
	e.ok(err, "TruncateTrajectory")
	e.mustAppend("d", token, only(0))
	e.versions("d", "after starting over with a turn that has no agent step", "", "", false)
}

func checkCheckpoint(e *env) {
	token := e.writer("a", "v1", "v1", "v1")
	// Recorded out of order, with and without the token.
	e.ok(e.checkpoint("a", "", 3, "at-3"), "RecordCheckpoint")
	e.ok(e.checkpoint("a", token, 0, "at-0"), "RecordCheckpoint for no turns")
	e.ok(e.checkpoint("a", "", 2, "at-2"), "RecordCheckpoint")
	list := func() string {
		var refs []string
		for _, cp := range e.summary("a").GetCheckpoints() {
			e.that(cp.GetCreateTime().IsValid() && cp.GetCreateTime().AsTime().Unix() > 0, "the checkpoint for %d turns has no create_time", cp.GetNumTurns())
			refs = append(refs, fmt.Sprint(cp.GetNumTurns(), "=", cp.GetReference()))
		}
		return fmt.Sprint(refs)
	}
	e.that(list() == "[0=at-0 2=at-2 3=at-3]", "the checkpoints are %s, want [0=at-0 2=at-2 3=at-3]", list())
	untouched := e.summary("a").GetCheckpoints()[0].GetCreateTime()
	e.ok(e.checkpoint("a", "", 2, "at-2-again"), "RecordCheckpoint for the same num_turns")
	e.that(list() == "[0=at-0 2=at-2-again 3=at-3]", "after recording again for 2 turns the checkpoints are %s, want [0=at-0 2=at-2-again 3=at-3]", list())
	e.that(proto.Equal(e.summary("a").GetCheckpoints()[0].GetCreateTime(), untouched), "recording again for 2 turns changed the create_time of the checkpoint for no turns")
	// Checkpoints are part of every summary.
	found, err := e.summaries(&pb.GetSummariesRequest{TrajectoryIds: []string{"a"}})
	e.ok(err, "GetSummaries")
	e.that(len(found.GetSummaries()) == 1 && len(found.GetSummaries()[0].GetCheckpoints()) == 3, "GetSummaries does not return the 3 checkpoints")
	listed := e.listAll(&pb.ListTrajectoriesRequest{})
	e.that(len(listed) == 1 && len(listed[0].GetCheckpoints()) == 3, "ListTrajectories does not return the 3 checkpoints")
	e.that(len(e.mustOpen("a").GetSummary().GetCheckpoints()) == 3, "OpenTrajectory does not return the 3 checkpoints")
}

func checkCheckpointErrors(e *env) {
	e.writer("a", "v1", "v1")
	e.writer("finished", "v1")
	e.mustFinish("finished", completed)
	e.code(e.checkpoint("a", "", 1, ""), "RecordCheckpoint without a reference", codes.InvalidArgument)
	e.code(e.checkpoint("a", "", -1, "ref"), "RecordCheckpoint with a negative num_turns", codes.InvalidArgument)
	e.code(e.checkpoint("unknown", "", 0, "ref"), "RecordCheckpoint on an unknown trajectory", codes.NotFound)
	e.code(e.checkpoint("finished", "", 1, "ref"), "RecordCheckpoint on a finished trajectory", codes.FailedPrecondition)
	e.code(e.checkpoint("a", "", 3, "ref"), "RecordCheckpoint for 3 turns on a trajectory with 2", codes.OutOfRange)
	e.that(len(e.summary("a").GetCheckpoints()) == 0 && len(e.summary("finished").GetCheckpoints()) == 0, "a rejected RecordCheckpoint was stored")
	e.ok(e.checkpoint("a", "", 2, "ref"), "RecordCheckpoint for as many turns as are stored")
	e.mustRegister("pending", nil)
	e.ok(e.checkpoint("pending", "", 0, "ref"), "RecordCheckpoint for no turns on a PENDING trajectory")
}

func checkCheckpointToken(e *env) {
	stale := e.writer("a", "v1")
	current := e.writer("a")
	e.ok(e.checkpoint("a", "", 0, "no-token"), "RecordCheckpoint without a write token")
	e.ok(e.checkpoint("a", current, 1, "current-token"), "RecordCheckpoint with the current write token")
	e.code(e.checkpoint("a", stale, 1, "stale-token"), "RecordCheckpoint with a stale write token", codes.Aborted)
	e.code(e.checkpoint("a", current+stale, 1, "bad-token"), "RecordCheckpoint with a string that was never a token", codes.Aborted)
	cps := e.summary("a").GetCheckpoints()
	e.that(len(cps) == 2 && cps[0].GetReference() == "no-token" && cps[1].GetReference() == "current-token", "the checkpoints are %v, want no-token and current-token", cps)
	e.mustRegister("pending", nil)
	e.code(e.checkpoint("pending", stale, 0, "ref"), "RecordCheckpoint with a token on a trajectory that was never opened", codes.Aborted)
}

func checkFinishErrors(e *env) {
	e.writer("a", "v1")
	for _, st := range []pb.TrajectoryStatus{0, pending, running, 7, 99, -1} {
		for _, id := range []string{"a", "unknown"} {
			_, err := e.finish(id, &pb.FinishTrajectoryRequest{Status: st})
			e.code(err, fmt.Sprintf("FinishTrajectory with status %d on the trajectory %q", st, id), codes.InvalidArgument)
		}
	}
	e.that(e.summary("a").GetStatus() == running, "a rejected FinishTrajectory changed the status")
	for _, st := range []pb.TrajectoryStatus{completed, truncated, infraFailed, cancelled} {
		_, err := e.finish("unknown", &pb.FinishTrajectoryRequest{Status: st})
		e.code(err, fmt.Sprintf("FinishTrajectory as %s on an unknown trajectory", st), codes.NotFound)
	}
	_, _, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "unknown"})
	e.code(err, "GetTrajectory after FinishTrajectory on an unknown trajectory", codes.NotFound)
}

func checkFinish(e *env) {
	reward := 0.25
	extra := object(map[string]any{"sample": "opaque", "more": []any{0.0, 1.0, 2.0}})
	for i, st := range []pb.TrajectoryStatus{completed, truncated, infraFailed, cancelled} {
		id := fmt.Sprint("t", i)
		e.mustRegister(id, describe(&pb.TrajectoryDescription{Notes: "note", Extra: object(map[string]any{"sample": "from register", "kept": true})}))
		token := e.writer(id, "v1", "v2")
		if i%2 == 1 {
			token = "" // The owner of an episode finishes without a token.
		}
		resp, err := e.finish(id, &pb.FinishTrajectoryRequest{Status: st, WriteToken: token, TotalReward: &reward, Outcome: "the reason", Extra: extra})
		e.ok(err, fmt.Sprintf("FinishTrajectory as %s", st))
		e.that(!resp.GetAlreadyFinished(), "the first FinishTrajectory reports already_finished")
		sum := e.details(id)
		e.that(sum.GetStatus() == st && sum.TotalReward != nil && sum.GetTotalReward() == reward && sum.GetOutcome() == "the reason" && sum.GetNumTurns() == 2,
			"after FinishTrajectory as %s the summary is %v", st, sum)
		e.that(sum.GetFinishTime().IsValid(), "finish_time is not set on a finished trajectory")
		// Each key of the request is set in the extra data, and the others stay.
		e.that(sameDetails(sum, &pb.TrajectoryDescription{Notes: "note", Extra: object(map[string]any{"sample": "opaque", "more": []any{0.0, 1.0, 2.0}, "kept": true})}),
			"the extra data of FinishTrajectory was not merged into the trajectory's: %v", sum.GetDescription())
		e.that(proto.Equal(resp.GetSummary(), e.summary(id)), "FinishTrajectory returned %v, and the stored summary is %v", resp.GetSummary(), e.summary(id))
	}
	// Without a total reward, an outcome or extra data, on a trajectory that was never opened.
	e.mustRegister("pending", nil)
	sum := e.mustFinish("pending", cancelled).GetSummary()
	e.that(sum.GetStatus() == cancelled && sum.TotalReward == nil && sum.GetOutcome() == "" && sum.GetFinishTime().IsValid(), "FinishTrajectory on a PENDING trajectory returned %v", sum)
	e.writer("open", "v1")
	e.that(e.summary("pending").GetFinishTime() != nil && e.summary("open").GetFinishTime() == nil, "finish_time is not set exactly on the finished trajectories")
	// A total reward of 0 is a total reward.
	zero := 0.0
	_, err := e.finish("open", &pb.FinishTrajectoryRequest{Status: completed, TotalReward: &zero})
	e.ok(err, "FinishTrajectory with a total reward of 0")
	e.that(e.summary("open").TotalReward != nil && e.summary("open").GetTotalReward() == 0, "a total reward of 0 was not stored as one")
}

func checkFinishRepeat(e *env) {
	stale := e.writer("a", "v1")
	token := e.writer("a")
	// A token that is not current stops the first finish.
	for what, tok := range map[string]string{"a stale token": stale, "a string that was never a token": token + stale} {
		_, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, WriteToken: tok})
		e.code(err, "the first FinishTrajectory with "+what, codes.Aborted)
	}
	e.that(e.summary("a").GetStatus() == running, "a FinishTrajectory that gave ABORTED changed the status")
	score, other := 1.0, 2.0
	first, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, WriteToken: token, TotalReward: &score, Outcome: "first", Extra: object(map[string]any{"k": "first"})})
	e.ok(err, "FinishTrajectory")
	e.that(!first.GetAlreadyFinished(), "the first FinishTrajectory reports already_finished")
	stored := e.details("a")
	// The same status again, whatever else the request holds and whoever sends it.
	for what, tok := range map[string]string{"no token": "", "the current token": token, "a stale token": stale, "a string that was never a token": token + stale} {
		again, err := e.finish("a", &pb.FinishTrajectoryRequest{Status: completed, WriteToken: tok, TotalReward: &other, Outcome: "second", Extra: object(map[string]any{"k": "second", "new": 1.0})})
		e.ok(err, "FinishTrajectory with the same status and "+what)
		e.that(again.GetAlreadyFinished(), "FinishTrajectory with the same status and %s does not report already_finished", what)
		e.that(proto.Equal(again.GetSummary(), first.GetSummary()), "FinishTrajectory with the same status and %s returned %v, and the stored summary is %v", what, again.GetSummary(), first.GetSummary())
		e.that(proto.Equal(e.details("a"), stored), "FinishTrajectory with the same status and %s changed the trajectory", what)
	}
}

func checkFinishConflict(e *env) {
	all := []pb.TrajectoryStatus{completed, truncated, infraFailed, cancelled}
	for i, st := range all {
		id := fmt.Sprint("t", i)
		token := e.writer(id, "v1")
		e.mustFinish(id, st)
		before := e.summary(id)
		for _, other := range all {
			if other == st {
				continue
			}
			for _, tok := range []string{"", token, token + token} {
				_, err := e.finish(id, &pb.FinishTrajectoryRequest{Status: other, WriteToken: tok, Outcome: "other"})
				e.code(err, fmt.Sprintf("FinishTrajectory as %s on a trajectory finished as %s", other, st), codes.FailedPrecondition)
			}
		}
		e.that(proto.Equal(e.summary(id), before), "a FinishTrajectory with another status changed the trajectory")
	}
}
