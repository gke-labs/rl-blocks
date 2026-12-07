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
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// state is everything the core keeps about a trajectory that a backend does
// not index. Record.Blob is the JSON encoding of this struct. JSON keeps the
// blob readable when someone inspects the storage by hand.
type state struct {
	// Token is the current write token. Empty until the first open.
	Token string `json:"token,omitempty"`
	// Opens counts the tokens issued. It is part of every token, which is
	// what keeps a token from being issued twice.
	Opens     int64 `json:"opens,omitempty"`
	Takeovers int32 `json:"takeovers,omitempty"`
	NumTurns  int32 `json:"num_turns,omitempty"`
	// Versions holds the policy version of every stored turn, in turn order,
	// as runs of equal versions. It answers the policy version fields of the
	// summary without reading turns back.
	Versions []versionRun `json:"versions,omitempty"`
	// Revision grows whenever stored turns are replaced or dropped. A read
	// compares it before and after to learn whether it saw one state.
	Revision int64 `json:"revision,omitempty"`
	// ScoreBits is the IEEE 754 bit pattern of the score, so that every
	// value comes back exactly, including NaN. Nil when no score was given.
	ScoreBits *uint64 `json:"score_bits,omitempty"`
	Outcome   string  `json:"outcome,omitempty"`
	// Times are in microseconds since the Unix epoch. 0 means not set.
	UpdateTime int64 `json:"update_time,omitempty"`
	FinishTime int64 `json:"finish_time,omitempty"`
}

// versionRun is Count consecutive turns that share one policy version.
type versionRun struct {
	Version string `json:"v"`
	Count   int32  `json:"n"`
}

func decodeState(blob []byte) (*state, error) {
	st := &state{}
	if err := json.Unmarshal(blob, st); err != nil {
		return nil, status.Errorf(codes.DataLoss, "stored trajectory state cannot be decoded: %v", err)
	}
	return st, nil
}

// pushVersion records the policy version of a turn added at the end.
func (st *state) pushVersion(version string) {
	if n := len(st.Versions); n > 0 && st.Versions[n-1].Version == version {
		st.Versions[n-1].Count++
		return
	}
	st.Versions = append(st.Versions, versionRun{Version: version, Count: 1})
}

// keepVersions forgets the policy versions of every turn at or after keep.
func (st *state) keepVersions(keep int32) {
	var kept []versionRun
	for _, run := range st.Versions {
		if keep <= 0 {
			break
		}
		if run.Count > keep {
			run.Count = keep
		}
		keep -= run.Count
		kept = append(kept, run)
	}
	st.Versions = kept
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

// encodeExtra turns a trajectory's extra data into the bytes a backend
// stores: a serialized TrajectorySummary with only its extra field set.
func encodeExtra(extra map[string][]byte) ([]byte, error) {
	if len(extra) == 0 {
		return nil, nil
	}
	return proto.Marshal(&pb.TrajectorySummary{Extra: extra})
}

// summary builds the summary of a record. It includes the extra data when
// the backend returned it with the record.
func summary(rec *Record, st *state) (*pb.TrajectorySummary, error) {
	sum := &pb.TrajectorySummary{
		RunId:               rec.RunID,
		TrajectoryId:        rec.TrajectoryID,
		SampleKey:           rec.SampleKey,
		TaskId:              rec.TaskID,
		GroupId:             rec.GroupID,
		Labels:              rec.Labels,
		Status:              pb.TrajectoryStatus(rec.Status),
		Outcome:             st.Outcome,
		NumTurns:            st.NumTurns,
		MixedPolicyVersions: len(st.Versions) > 1,
		Takeovers:           st.Takeovers,
		CreateTime:          timestamppb.New(rec.CreateTime),
		UpdateTime:          timestamppb.New(time.UnixMicro(st.UpdateTime)),
	}
	if st.ScoreBits != nil {
		score := math.Float64frombits(*st.ScoreBits)
		sum.Score = &score
	}
	if n := len(st.Versions); n > 0 {
		sum.FirstPolicyVersion = st.Versions[0].Version
		sum.LastPolicyVersion = st.Versions[n-1].Version
	}
	if st.FinishTime != 0 {
		sum.FinishTime = timestamppb.New(time.UnixMicro(st.FinishTime))
	}
	for _, cp := range rec.Checkpoints {
		sum.Checkpoints = append(sum.Checkpoints, &pb.Checkpoint{
			NumTurns: cp.NumTurns, Reference: cp.Reference, CreateTime: timestamppb.New(cp.CreateTime),
		})
	}
	if len(rec.Extra) > 0 {
		var holder pb.TrajectorySummary
		if err := proto.Unmarshal(rec.Extra, &holder); err != nil {
			return nil, status.Errorf(codes.DataLoss, "stored extra data cannot be decoded: %v", err)
		}
		sum.Extra = holder.Extra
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
