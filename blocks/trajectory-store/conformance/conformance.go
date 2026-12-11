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

// Package conformance checks an implementation of the Trajectory Store
// against the numbered requirements of its specification. It talks to the
// implementation through the generated client only, so it works on any
// implementation in any language.
package conformance

import (
	"context"
	"fmt"
	"io"
	"sort"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// SpecVersion is the version of the specification that this suite checks.
const SpecVersion = "v1alpha1"

// Profiles of the specification.
const (
	ProfileCore    = "core"
	ProfileDurable = "durable"
)

// Phases of the restart check. The implementation is restarted between them.
const (
	PhaseWrite  = "write"
	PhaseVerify = "verify"
)

// restartID is the requirement that Run checks across the two restart
// phases. It has no check function in the requirements table.
const restartID = "TS-2"

// Statuses of a result.
const (
	StatusPass = "pass"
	StatusFail = "fail"
	// StatusSkip marks a requirement that this run did not check. The detail
	// says why.
	StatusSkip = "skip"
)

// MaxMessageBytes is the message size the suite asks of its own client on
// every call. It is well above the 32 MiB that TS-10 asks of an
// implementation, so that the client is never the one to refuse a message.
const MaxMessageBytes = 1 << 30

// Options selects what Run checks.
type Options struct {
	// Profile is ProfileCore or ProfileDurable. Empty means core. A restart
	// phase selects the durable profile.
	Profile string
	// RestartPhase is empty, PhaseWrite or PhaseVerify. The write phase only
	// stores the data of the restart check (TS-2). The verify phase runs
	// every check, and checks that data after the restart.
	RestartPhase string
	// RunID is the run id that the two restart phases share. The other
	// checks write under run ids derived from it. Empty means a new one.
	RunID string
}

// Result is the outcome of the check of one requirement.
type Result struct {
	// ID is the requirement number, such as "TS-43".
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Report is the outcome of one run of the suite.
type Report struct {
	SpecVersion string   `json:"spec_version"`
	Profile     string   `json:"profile"`
	Results     []Result `json:"results"`
	Passed      int      `json:"passed"`
	Failed      int      `json:"failed"`
	Skipped     int      `json:"skipped"`
}

// OK reports whether no check failed.
func (r *Report) OK() bool { return r.Failed == 0 }

// requirement is one numbered requirement of the specification. check is nil
// when the specification says the suite does not check it.
type requirement struct {
	id    string
	title string
	check func(e *env)
}

// requirements lists every requirement of the specification that is not
// retired. A test compares it with the tables of the specification.
var requirements = []requirement{
	{"TS-1", "Empty ids, empty label keys and NUL characters in names give INVALID_ARGUMENT", checkIDs},
	{"TS-2", "A write survives a restart", nil}, // Run handles it by phase.
	{"TS-3", "A read sees every write that returned before it", checkReadYourWrites},
	{"TS-4", "Every field comes back exactly as written", checkExactRoundTrip},
	{"TS-5", "Errors are reported in the specified order", checkErrorOrder},
	{"TS-6", "A call that fails changes nothing", checkFailureChangesNothing},
	{"TS-8", "The store sets all times and never moves them back", checkTimes},
	{"TS-9", "Details are returned only to reads that ask for them", checkDetailsOnlyOnRequest},
	{"TS-151", "Calls at the same time that set different labels and keys all take effect", checkConcurrentMerges},
	{"TS-10", "A response of nearly 32 MiB is returned", checkMessageSize},
	{"TS-11", "A turn of 16 MiB is accepted", checkTurnSize},
	{"TS-13", "Ids, sample keys, labels, policy versions and model names of 256 bytes are accepted", checkNameLength},
	{"TS-14", "10,000 turns in one trajectory are accepted", nil},
	{"TS-15", "32 labels on one trajectory are accepted", checkLabelCount},
	{"TS-16", "1000 non-empty ids and sample keys in one GetSummaries call are accepted", checkLookupCount},
	{"TS-17", "A checkpoint reference, a continuation reference and an outcome of 4096 bytes are accepted", checkTextLength},
	{"TS-18", "100 checkpoints on one trajectory are accepted", checkCheckpointCount},
	{"TS-19", "Details of 16 MiB are accepted", checkDetailsSize},
	{"TS-150", "Metrics of 64 KiB are accepted", checkMetricsSize},
	{"TS-20", "RegisterTrajectory creates a PENDING trajectory", checkRegisterCreates},
	{"TS-21", "Fields of the description are replaced when given and never cleared", checkRegisterMerges},
	{"TS-22", "Repeating RegisterTrajectory changes nothing", checkRegisterRepeat},
	{"TS-23", "RegisterTrajectory leaves a finished trajectory unchanged", checkRegisterFinished},
	{"TS-30", "OpenTrajectory creates, returns a token and sets RUNNING", checkOpen},
	{"TS-31", "OpenTrajectory stops every earlier token", checkOpenFences},
	{"TS-32", "A token is never issued twice", checkTokensUnique},
	{"TS-33", "OpenTrajectory reports stored turns and steps and counts takeovers", checkOpenSummary},
	{"TS-34", "OpenTrajectory on a finished trajectory returns no token", checkOpenFinished},
	{"TS-35", "OpenTrajectory applies the description", checkOpenDescribes},
	{"TS-40", "AppendTurn without a token or a turn, with a negative index or with a turn that breaks a rule gives INVALID_ARGUMENT", checkAppendRequired},
	{"TS-41", "AppendTurn on an unknown trajectory gives NOT_FOUND", checkAppendNotFound},
	{"TS-42", "AppendTurn on a finished trajectory gives FAILED_PRECONDITION", checkAppendFinished},
	{"TS-43", "A token that is not current gives ABORTED", checkAppendStaleToken},
	{"TS-44", "A turn at the next index is appended", checkAppend},
	{"TS-45", "A turn at the last index replaces that turn", checkAppendReplacesLast},
	{"TS-46", "Any other index that is not negative gives OUT_OF_RANGE", checkAppendOutOfRange},
	{"TS-47", "A turn carries a time that the store set when it wrote the turn", checkTurnTime},
	{"TS-48", "Turns stay contiguous and fenced under concurrent writers", checkConcurrentWriters},
	{"TS-49", "The store numbers the steps from 1 and counts them", checkStepIDs},
	{"TS-120", "A turn holds a result or a step, and at most one agent step, at its end", checkTurnShape},
	{"TS-121", "The source of a step is SYSTEM, USER or AGENT", checkStepSource},
	{"TS-122", "Only an agent step carries the fields of a model call", checkAgentOnlyFields},
	{"TS-123", "A content sets its text or its parts, and every part has a kind", checkContentShape},
	{"TS-124", "No two results of a turn answer one tool call, a prefix is not negative and a timestamp is a valid time", checkTurnResultsDistinct},
	{"TS-125", "A number that is NaN or infinite gives INVALID_ARGUMENT", checkFiniteNumbers},
	{"TS-126", "The key rl_blocks is reserved in the extra data of a step and of a trajectory", checkReservedKey},
	{"TS-127", "Results answer open tool calls of the last agent step", checkResultsFit},
	{"TS-128", "A prefix is not longer than the sequence before it", checkPrefixFits},
	{"TS-50", "TruncateTrajectory applies the checks of AppendTurn", checkTruncateErrors},
	{"TS-51", "TruncateTrajectory drops turns from the given index on", checkTruncate},
	{"TS-52", "TruncateTrajectory drops later checkpoints", checkTruncateCheckpoints},
	{"TS-63", "First and last policy version follow the stored agent steps", checkPolicyVersions},
	{"TS-64", "mixed_policy_versions is true exactly for more than one version", checkMixedPolicyVersions},
	{"TS-65", "Policy version fields hold after replacing and dropping turns", checkPolicyVersionsAfterChange},
	{"TS-70", "RecordCheckpoint stores references in order of num_turns", checkCheckpoint},
	{"TS-71", "RecordCheckpoint reports its error conditions", checkCheckpointErrors},
	{"TS-72", "RecordCheckpoint checks a write token only when given", checkCheckpointToken},
	{"TS-80", "FinishTrajectory rejects a status that is not finished, and an unknown trajectory", checkFinishErrors},
	{"TS-81", "FinishTrajectory stores the result", checkFinish},
	{"TS-82", "Finishing again with the same status changes nothing", checkFinishRepeat},
	{"TS-83", "Finishing again with another status gives FAILED_PRECONDITION", checkFinishConflict},
	{"TS-140", "UpdateMetrics sets keys and keeps the others", checkMetrics},
	{"TS-141", "UpdateMetrics works in every status and changes nothing else", checkMetricsAnyStatus},
	{"TS-142", "UpdateMetrics without a key, or on an unknown trajectory, is refused", checkMetricsErrors},
	{"TS-90", "GetTrajectory streams the summary, then the turns in order", checkGet},
	{"TS-91", "GetTrajectory on an unknown trajectory gives NOT_FOUND", checkGetNotFound},
	{"TS-92", "A read that overlaps a change never succeeds with a mixture", nil},
	{"TS-130", "Every stored trajectory with a step maps to a valid ATIF document", checkATIF},
	{"TS-100", "GetSummaries returns each match once, in order", checkSummaries},
	{"TS-101", "GetSummaries lists what matched nothing", checkSummariesMissing},
	{"TS-102", "A bad status filter gives INVALID_ARGUMENT", checkStatusFilter},
	{"TS-110", "ListTrajectories applies every filter", checkListFilters},
	{"TS-111", "ListTrajectories honors page_size", checkListPageSize},
	{"TS-112", "Page tokens walk every match exactly once", checkListPaging},
}

// Run checks the implementation behind client and returns one result per
// requirement of the specification. It leaves its data behind, since the
// interface has no delete call.
func Run(ctx context.Context, client pb.TrajectoryStoreClient, opts Options) *Report {
	report := &Report{SpecVersion: SpecVersion, Profile: opts.Profile}
	if report.Profile == "" {
		report.Profile = ProfileCore
	}
	if opts.RestartPhase != "" {
		report.Profile = ProfileDurable
	}
	nonce := time.Now().UnixNano()
	base := opts.RunID
	if base == "" {
		base = fmt.Sprintf("conformance-%d", nonce)
	}
	for _, req := range requirements {
		res := Result{ID: req.id, Title: req.title, Status: StatusSkip}
		// Each check writes under a run id of its own, new on every run.
		e := &env{ctx: ctx, c: client, run: fmt.Sprintf("%s-%d-%s", base, nonce, req.id)}
		switch {
		case req.id == restartID:
			e.run = base
			switch {
			case opts.RestartPhase == PhaseWrite:
				if res.Detail = attempt(e, restartWrite); res.Detail != "" {
					res.Status = StatusFail
				} else {
					res.Detail = fmt.Sprintf("data written under run id %q: restart the implementation, then run the verify phase", base)
				}
			case opts.RestartPhase == PhaseVerify:
				res.Status, res.Detail = outcome(attempt(e, restartVerify))
			case report.Profile == ProfileDurable:
				res.Status, res.Detail = StatusFail, "the durable profile needs the write and verify restart phases"
			default:
				res.Detail = "not part of the core profile"
			}
		case req.check == nil:
			res.Detail = "the specification marks this requirement as not checked"
		case opts.RestartPhase == PhaseWrite:
			res.Detail = "checked in the verify phase"
		default:
			res.Status, res.Detail = outcome(attempt(e, req.check))
		}
		switch res.Status {
		case StatusPass:
			report.Passed++
		case StatusFail:
			report.Failed++
		default:
			report.Skipped++
		}
		report.Results = append(report.Results, res)
	}
	return report
}

func outcome(failure string) (result, detail string) {
	if failure != "" {
		return StatusFail, failure
	}
	return StatusPass, ""
}

// env is what one check works with: the client, and a run id of its own.
type env struct {
	ctx context.Context
	c   pb.TrajectoryStoreClient
	run string
}

// callOptions go on every call, so that the suite works with a client that
// was created with the default message sizes.
var callOptions = []grpc.CallOption{grpc.MaxCallRecvMsgSize(MaxMessageBytes), grpc.MaxCallSendMsgSize(MaxMessageBytes)}

// failed is the panic value that ends a check at its first failure. It keeps
// the checks free of error plumbing.
type failed string

// attempt runs one check and returns what failed, or an empty string.
func attempt(e *env, check func(e *env)) (failure string) {
	defer func() {
		switch r := recover().(type) {
		case nil:
		case failed:
			failure = string(r)
		default:
			// A response that lacks what the check reads, for example.
			failure = fmt.Sprintf("the check panicked: %v", r)
		}
	}()
	check(e)
	return ""
}

func (e *env) failf(format string, args ...any) {
	panic(failed(fmt.Sprintf(format, args...)))
}

// that fails the check unless cond holds.
func (e *env) that(cond bool, format string, args ...any) {
	if !cond {
		e.failf(format, args...)
	}
}

// ok fails the check if a call that must succeed did not.
func (e *env) ok(err error, what string) {
	if err != nil {
		e.failf("%s: %v", what, err)
	}
}

// code fails the check unless err carries one of the wanted codes.
func (e *env) code(err error, what string, want ...codes.Code) {
	got := status.Code(err)
	for _, w := range want {
		if got == w {
			return
		}
	}
	if len(want) == 1 {
		e.failf("%s: got %s, want %s (%v)", what, got, want[0], err)
	}
	e.failf("%s: got %s, want one of %v (%v)", what, got, want, err)
}

const (
	pending     = pb.TrajectoryStatus_TRAJECTORY_STATUS_PENDING
	running     = pb.TrajectoryStatus_TRAJECTORY_STATUS_RUNNING
	completed   = pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED
	truncated   = pb.TrajectoryStatus_TRAJECTORY_STATUS_TRUNCATED
	infraFailed = pb.TrajectoryStatus_TRAJECTORY_STATUS_INFRA_FAILED
	cancelled   = pb.TrajectoryStatus_TRAJECTORY_STATUS_CANCELLED
)

const (
	system = pb.StepSource_STEP_SOURCE_SYSTEM
	user   = pb.StepSource_STEP_SOURCE_USER
	agent  = pb.StepSource_STEP_SOURCE_AGENT
)

// text is a content that is text only.
func text(s string) *pb.Content { return &pb.Content{Text: s} }

// object builds a JSON object for extra data and metrics.
func object(fields map[string]any) *structpb.Struct {
	s, err := structpb.NewStruct(fields)
	if err != nil {
		panic(fmt.Sprintf("the suite built a JSON object that is not one: %v", err))
	}
	return s
}

// turn is a small turn at an index, as a turn writer stores one for a model
// call: a user step, then an agent step generated by a policy version.
func turn(index int, version string) *pb.Turn {
	return &pb.Turn{
		Index: int32(index),
		Steps: []*pb.Step{
			{Source: user, Message: text(fmt.Sprintf("input %d", index))},
			{Source: agent, Message: text(fmt.Sprintf("reply %d", index)), PolicyVersion: version},
		},
	}
}

// reply is the agent step of a turn made by turn.
func reply(t *pb.Turn) *pb.Step { return t.GetSteps()[len(t.GetSteps())-1] }

// agentTurn is a turn that holds one agent step and nothing else.
func agentTurn(index int, step *pb.Step) *pb.Turn {
	step.Source = agent
	return &pb.Turn{Index: int32(index), Steps: []*pb.Step{step}}
}

// sameTurn compares two turns apart from what the store sets: the time of
// the turn and the ids of its steps.
func sameTurn(a, b *pb.Turn) bool {
	a, b = proto.Clone(a).(*pb.Turn), proto.Clone(b).(*pb.Turn)
	a.CreateTime, b.CreateTime = nil, nil
	for _, t := range []*pb.Turn{a, b} {
		for _, step := range t.GetSteps() {
			step.StepId = 0
		}
	}
	return proto.Equal(a, b)
}

// sameSummary compares two summaries apart from update_time.
func sameSummary(a, b *pb.TrajectorySummary) bool {
	a, b = proto.Clone(a).(*pb.TrajectorySummary), proto.Clone(b).(*pb.TrajectorySummary)
	a.UpdateTime, b.UpdateTime = nil, nil
	return proto.Equal(a, b)
}

// The helpers below make one call each under the check's run id. Those
// named must* fail the check when the call fails.

func (e *env) register(id string, req *pb.RegisterTrajectoryRequest) (*pb.TrajectorySummary, error) {
	if req == nil {
		req = &pb.RegisterTrajectoryRequest{}
	}
	req.RunId, req.TrajectoryId = e.run, id
	resp, err := e.c.RegisterTrajectory(e.ctx, req, callOptions...)
	return resp.GetSummary(), err
}

func (e *env) mustRegister(id string, req *pb.RegisterTrajectoryRequest) *pb.TrajectorySummary {
	sum, err := e.register(id, req)
	e.ok(err, "RegisterTrajectory")
	e.that(sum != nil, "RegisterTrajectory returned no summary")
	return sum
}

func (e *env) open(id string, req *pb.OpenTrajectoryRequest) (*pb.OpenTrajectoryResponse, error) {
	if req == nil {
		req = &pb.OpenTrajectoryRequest{}
	}
	req.RunId, req.TrajectoryId = e.run, id
	return e.c.OpenTrajectory(e.ctx, req, callOptions...)
}

func (e *env) mustOpen(id string) *pb.OpenTrajectoryResponse {
	resp, err := e.open(id, nil)
	e.ok(err, "OpenTrajectory")
	e.that(resp.GetSummary() != nil, "OpenTrajectory returned no summary")
	return resp
}

// writer opens a trajectory, appends one turn per given policy version and
// returns the write token.
func (e *env) writer(id string, versions ...string) string {
	token := e.mustOpen(id).GetWriteToken()
	e.that(token != "", "OpenTrajectory returned no write token for trajectory %q", id)
	for i, version := range versions {
		e.mustAppend(id, token, turn(i, version))
	}
	return token
}

func (e *env) append(id, token string, t *pb.Turn) (*pb.AppendTurnResponse, error) {
	return e.c.AppendTurn(e.ctx, &pb.AppendTurnRequest{RunId: e.run, TrajectoryId: id, WriteToken: token, Turn: t}, callOptions...)
}

func (e *env) mustAppend(id, token string, t *pb.Turn) int32 {
	resp, err := e.append(id, token, t)
	e.ok(err, fmt.Sprintf("AppendTurn of turn %d", t.GetIndex()))
	return resp.GetNumTurns()
}

func (e *env) truncate(id, token string, keep int32) (*pb.TruncateTrajectoryResponse, error) {
	return e.c.TruncateTrajectory(e.ctx, &pb.TruncateTrajectoryRequest{RunId: e.run, TrajectoryId: id, WriteToken: token, NumTurnsToKeep: keep}, callOptions...)
}

func (e *env) checkpoint(id, token string, numTurns int32, reference string) error {
	_, err := e.c.RecordCheckpoint(e.ctx, &pb.RecordCheckpointRequest{RunId: e.run, TrajectoryId: id, WriteToken: token, NumTurns: numTurns, Reference: reference}, callOptions...)
	return err
}

func (e *env) finish(id string, req *pb.FinishTrajectoryRequest) (*pb.FinishTrajectoryResponse, error) {
	req.RunId, req.TrajectoryId = e.run, id
	return e.c.FinishTrajectory(e.ctx, req, callOptions...)
}

// describe is a RegisterTrajectory request with a description.
func describe(d *pb.TrajectoryDescription) *pb.RegisterTrajectoryRequest {
	return &pb.RegisterTrajectoryRequest{Description: d}
}

func (e *env) metrics(id string, metrics *structpb.Struct) (*pb.TrajectorySummary, error) {
	resp, err := e.c.UpdateMetrics(e.ctx, &pb.UpdateMetricsRequest{RunId: e.run, TrajectoryId: id, Metrics: metrics}, callOptions...)
	return resp.GetSummary(), err
}

// details reads the summary of one trajectory with its details.
func (e *env) details(id string) *pb.TrajectorySummary {
	sum, _, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: id, SummaryOnly: true, IncludeDetails: true})
	e.ok(err, "GetTrajectory with summary_only and include_details")
	return sum
}

func (e *env) mustFinish(id string, st pb.TrajectoryStatus) *pb.FinishTrajectoryResponse {
	resp, err := e.finish(id, &pb.FinishTrajectoryRequest{Status: st})
	e.ok(err, "FinishTrajectory")
	return resp
}

// get reads one trajectory. It fails the check when the stream does not
// have the shape that TS-90 gives it: one summary, first, then turns.
func (e *env) get(req *pb.GetTrajectoryRequest) (*pb.TrajectorySummary, []*pb.Turn, error) {
	stream, err := e.c.GetTrajectory(e.ctx, req, callOptions...)
	if err != nil {
		return nil, nil, err
	}
	var (
		sum   *pb.TrajectorySummary
		turns []*pb.Turn
	)
	for n := 0; ; n++ {
		item, err := stream.Recv()
		if err == io.EOF {
			e.that(sum != nil, "GetTrajectory ended without a summary")
			return sum, turns, nil
		}
		if err != nil {
			return nil, nil, err
		}
		switch {
		case n == 0:
			sum = item.GetSummary()
			e.that(sum != nil, "the first item of GetTrajectory is not the summary")
		case item.GetTurn() == nil:
			e.failf("item %d of GetTrajectory is not a turn", n)
		default:
			turns = append(turns, item.GetTurn())
		}
	}
}

// summary reads the summary of one trajectory, without details.
func (e *env) summary(id string) *pb.TrajectorySummary {
	sum, _, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: id, SummaryOnly: true})
	e.ok(err, "GetTrajectory with summary_only")
	return sum
}

// turns reads every turn of one trajectory and checks their order.
func (e *env) turns(id string) []*pb.Turn {
	_, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: id})
	e.ok(err, "GetTrajectory")
	for i, t := range turns {
		e.that(int(t.GetIndex()) == i, "position %d of trajectory %q holds the turn with index %d", i, id, t.GetIndex())
	}
	return turns
}

func (e *env) summaries(req *pb.GetSummariesRequest) (*pb.GetSummariesResponse, error) {
	req.RunId = e.run
	return e.c.GetSummaries(e.ctx, req, callOptions...)
}

func (e *env) list(req *pb.ListTrajectoriesRequest) (*pb.ListTrajectoriesResponse, error) {
	req.RunId = e.run
	return e.c.ListTrajectories(e.ctx, req, callOptions...)
}

// listAll follows the page tokens of a listing to the end and returns every
// summary. It is the only way the suite lists, because a page may hold
// fewer summaries than page_size without being the last one (TS-111). It
// fails the check when a page holds more than the request allows, or when a
// trajectory comes twice (TS-112).
func (e *env) listAll(req *pb.ListTrajectoriesRequest) []*pb.TrajectorySummary {
	limit := int(req.GetPageSize())
	switch {
	case limit == 0:
		limit = 100
	case limit > 1000:
		limit = 1000
	}
	var all []*pb.TrajectorySummary
	seen := map[string]bool{}
	for page := 0; ; page++ {
		e.that(page < 100000, "ListTrajectories did not reach a last page")
		resp, err := e.list(req)
		e.ok(err, fmt.Sprintf("ListTrajectories with page_size %d", req.GetPageSize()))
		e.that(len(resp.GetSummaries()) <= limit, "ListTrajectories with page_size %d returned a page of %d, want at most %d", req.GetPageSize(), len(resp.GetSummaries()), limit)
		for _, sum := range resp.GetSummaries() {
			e.that(!seen[sum.GetTrajectoryId()], "ListTrajectories returned %q twice", sum.GetTrajectoryId())
			seen[sum.GetTrajectoryId()] = true
			all = append(all, sum)
		}
		if req.PageToken = resp.GetNextPageToken(); req.PageToken == "" {
			return all
		}
	}
}

// listIDs is listAll that returns the sorted ids, as printed by fmt.
func (e *env) listIDs(req *pb.ListTrajectoriesRequest) string {
	var ids []string
	for _, sum := range e.listAll(req) {
		ids = append(ids, sum.GetTrajectoryId())
	}
	sort.Strings(ids)
	return fmt.Sprint(ids)
}
