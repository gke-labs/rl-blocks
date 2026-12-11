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

package server

import (
	"encoding/json"
	"math"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// state is everything the core keeps about a trajectory that a backend does
// not index and that is small. Record.Blob is the JSON encoding of this
// struct. JSON keeps the blob readable when someone inspects the storage by
// hand.
type state struct {
	// Token is the current write token. Empty until the first open.
	Token string `json:"token,omitempty"`
	// Opens counts the tokens issued. It is part of every token, which is
	// what keeps a token from being issued twice.
	Opens     int64 `json:"opens,omitempty"`
	Takeovers int32 `json:"takeovers,omitempty"`
	NumTurns  int32 `json:"num_turns,omitempty"`
	// NumSteps is the step_id of the last stored step.
	NumSteps int32 `json:"num_steps,omitempty"`
	// AgentTurn is the index of the turn that holds the last stored agent
	// step, or nil when there is none. SeqLen is the length of that step's
	// full sequence: its model input and its reply, in tokens. The next turn
	// is checked against both (TS-127, TS-128).
	AgentTurn *int32 `json:"agent_turn,omitempty"`
	SeqLen    int64  `json:"seq_len,omitempty"`
	// FirstVersion and LastVersion are the policy versions of the first and
	// of the last stored agent step. ChangeAt is the index of the turn of
	// the first agent step whose version differs from the first one's, or
	// nil when every agent step shares one version. These three answer the
	// policy version fields of the summary, and they keep the state the same
	// size however long the trajectory is and however often its version
	// changes.
	FirstVersion string `json:"first_version,omitempty"`
	LastVersion  string `json:"last_version,omitempty"`
	ChangeAt     *int32 `json:"change_at,omitempty"`
	// Revision grows whenever stored turns are replaced or dropped. A read
	// compares it before and after to learn whether it saw one state.
	Revision int64 `json:"revision,omitempty"`
	// RewardBits is the IEEE 754 bit pattern of the total reward, so that
	// every value comes back exactly. Nil when none was given.
	RewardBits *uint64 `json:"reward_bits,omitempty"`
	Outcome    string  `json:"outcome,omitempty"`
	// The small fields of the description that no backend indexes.
	SessionID    string `json:"session_id,omitempty"`
	GroupIndex   *int32 `json:"group_index,omitempty"`
	Attempt      int32  `json:"attempt,omitempty"`
	ContinuedRef string `json:"continued_ref,omitempty"`
	// Metrics is the protobuf encoding of the metrics of the trajectory. It
	// is at most maxMetricsBytes long.
	Metrics []byte `json:"metrics,omitempty"`
	// Times are in microseconds since the Unix epoch. 0 means not set.
	UpdateTime int64 `json:"update_time,omitempty"`
	FinishTime int64 `json:"finish_time,omitempty"`
}

func decodeState(blob []byte) (*state, error) {
	st := &state{}
	if err := json.Unmarshal(blob, st); err != nil {
		return nil, status.Errorf(codes.DataLoss, "stored trajectory state cannot be decoded: %v", err)
	}
	return st, nil
}

// agentStep returns the agent step of a turn, which is its last step, or nil
// when the turn has none.
func agentStep(turn *pb.Turn) *pb.Step {
	steps := turn.GetSteps()
	if n := len(steps); n > 0 && steps[n-1].GetSource() == pb.StepSource_STEP_SOURCE_AGENT {
		return steps[n-1]
	}
	return nil
}

// sequenceLen is the length of the full sequence of an agent step: the
// prefix it shares with the step before, the rest of its input, and its
// reply.
func sequenceLen(agent *pb.Step) int64 {
	return int64(agent.GetPromptPrefixLen()) + int64(len(agent.GetPromptSuffixTokenIds())) + int64(len(agent.GetMetrics().GetCompletionTokenIds()))
}

// addTurn records a turn written at index, which is the last turn
// afterwards. The state describes the turns before it. It numbers the steps
// of the turn.
func (st *state) addTurn(turn *pb.Turn) {
	index := turn.GetIndex()
	st.NumTurns = index + 1
	for _, step := range turn.GetSteps() {
		st.NumSteps++
		step.StepId = st.NumSteps
	}
	agent := agentStep(turn)
	if agent == nil {
		return
	}
	version := agent.GetPolicyVersion()
	if st.AgentTurn == nil {
		st.FirstVersion, st.LastVersion, st.ChangeAt = version, version, nil
	} else {
		if st.ChangeAt == nil && version != st.FirstVersion {
			st.ChangeAt = &index
		}
		st.LastVersion = version
	}
	st.AgentTurn, st.SeqLen = &index, sequenceLen(agent)
}

// rewind makes the state describe the first keep turns only. turn reads a
// stored turn. It is called for as few turns as it takes to find the last
// step and the last agent step that are kept: none when the last agent step
// is kept and the last kept turn has steps.
func (st *state) rewind(keep int32, turn func(index int32) (*pb.Turn, error)) error {
	st.NumTurns = keep
	// The last agent step of the whole trajectory is also the last one of
	// the kept turns when it is among them.
	findAgent := st.AgentTurn != nil && *st.AgentTurn >= keep
	if findAgent {
		st.AgentTurn, st.SeqLen = nil, 0
	}
	foundSteps, lastVersion := false, ""
	st.NumSteps = 0
	for i := keep - 1; i >= 0 && (!foundSteps || (findAgent && st.AgentTurn == nil)); i-- {
		t, err := turn(i)
		if err != nil {
			return err
		}
		steps := t.GetSteps()
		if len(steps) == 0 {
			continue
		}
		if !foundSteps {
			st.NumSteps, foundSteps = steps[len(steps)-1].GetStepId(), true
		}
		if agent := agentStep(t); agent != nil && findAgent {
			index := i
			st.AgentTurn, st.SeqLen, lastVersion = &index, sequenceLen(agent), agent.GetPolicyVersion()
		}
	}
	if !findAgent {
		return nil
	}
	switch {
	case st.AgentTurn == nil:
		st.FirstVersion, st.LastVersion, st.ChangeAt = "", "", nil
	case st.ChangeAt == nil || *st.ChangeAt > *st.AgentTurn:
		// Every agent step that is kept has the first version.
		st.LastVersion, st.ChangeAt = st.FirstVersion, nil
	default:
		st.LastVersion = lastVersion
	}
	return nil
}

// now is the time the core stamps on what it writes. Microseconds are the
// finest unit every backend is expected to keep, so nothing finer is produced.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// touch moves the update time forward to t. It never moves it back, which
// could otherwise happen between replicas whose clocks differ.
func (st *state) touch(t time.Time) {
	if us := t.UnixMicro(); us > st.UpdateTime {
		st.UpdateTime = us
	}
}

// decodeDetails reads the details a backend stores: a serialized
// TrajectoryDescription with only its agent, notes and extra data set.
func decodeDetails(payload []byte) (*pb.TrajectoryDescription, error) {
	details := &pb.TrajectoryDescription{}
	if err := proto.Unmarshal(payload, details); err != nil {
		return nil, status.Errorf(codes.DataLoss, "stored details cannot be decoded: %v", err)
	}
	return details, nil
}

// decodeMetrics reads the metrics kept in the state, or returns nil when
// there are none.
func (st *state) decodeMetrics() (*structpb.Struct, error) {
	if len(st.Metrics) == 0 {
		return nil, nil
	}
	metrics := &structpb.Struct{}
	if err := proto.Unmarshal(st.Metrics, metrics); err != nil {
		return nil, status.Errorf(codes.DataLoss, "stored metrics cannot be decoded: %v", err)
	}
	return metrics, nil
}

// summary builds the summary of a record. It includes the details when the
// backend returned them with the record.
func summary(rec *Record, st *state) (*pb.TrajectorySummary, error) {
	description := &pb.TrajectoryDescription{
		SessionId:              st.SessionID,
		SampleKey:              rec.SampleKey,
		TaskId:                 rec.TaskID,
		GroupId:                rec.GroupID,
		GroupIndex:             st.GroupIndex,
		Attempt:                st.Attempt,
		Labels:                 rec.Labels,
		ContinuedTrajectoryRef: st.ContinuedRef,
	}
	if len(rec.Details) > 0 {
		details, err := decodeDetails(rec.Details)
		if err != nil {
			return nil, err
		}
		description.Agent, description.Notes, description.Extra = details.GetAgent(), details.GetNotes(), details.GetExtra()
	}
	metrics, err := st.decodeMetrics()
	if err != nil {
		return nil, err
	}
	sum := &pb.TrajectorySummary{
		RunId:               rec.RunID,
		TrajectoryId:        rec.TrajectoryID,
		Description:         description,
		Status:              pb.TrajectoryStatus(rec.Status),
		Outcome:             st.Outcome,
		NumTurns:            st.NumTurns,
		NumSteps:            st.NumSteps,
		FirstPolicyVersion:  st.FirstVersion,
		LastPolicyVersion:   st.LastVersion,
		MixedPolicyVersions: st.ChangeAt != nil,
		Takeovers:           st.Takeovers,
		Metrics:             metrics,
		CreateTime:          timestamppb.New(rec.CreateTime),
		UpdateTime:          timestamppb.New(time.UnixMicro(st.UpdateTime)),
	}
	if st.RewardBits != nil {
		reward := math.Float64frombits(*st.RewardBits)
		sum.TotalReward = &reward
	}
	if st.FinishTime != 0 {
		sum.FinishTime = timestamppb.New(time.UnixMicro(st.FinishTime))
	}
	for _, cp := range rec.Checkpoints {
		sum.Checkpoints = append(sum.Checkpoints, &pb.Checkpoint{
			NumTurns: cp.NumTurns, Reference: cp.Reference, CreateTime: timestamppb.New(cp.CreateTime),
		})
	}
	return sum, nil
}

// readSummary builds the summary of a record that a backend returned.
func readSummary(rec *Record) (*pb.TrajectorySummary, *state, error) {
	st, err := decodeState(rec.Blob)
	if err != nil {
		return nil, nil, err
	}
	sum, err := summary(rec, st)
	return sum, st, err
}
