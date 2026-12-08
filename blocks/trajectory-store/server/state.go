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
	// FirstVersion and LastVersion are the policy versions of the first and
	// of the last stored turn. ChangeAt is the index of the first turn whose
	// version differs from the first turn's, or nil when every turn shares
	// one version. These three answer the policy version fields of the
	// summary, and they keep the state the same size however long the
	// trajectory is and however often its version changes.
	FirstVersion string `json:"first_version,omitempty"`
	LastVersion  string `json:"last_version,omitempty"`
	ChangeAt     *int32 `json:"change_at,omitempty"`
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

func decodeState(blob []byte) (*state, error) {
	st := &state{}
	if err := json.Unmarshal(blob, st); err != nil {
		return nil, status.Errorf(codes.DataLoss, "stored trajectory state cannot be decoded: %v", err)
	}
	return st, nil
}

// setTurnVersion records the policy version of the turn written at index,
// which is the last turn afterwards: either a new turn or a replacement of
// the last one. NumTurns already counts it.
func (st *state) setTurnVersion(index int32, version string) {
	if index == 0 {
		st.FirstVersion, st.LastVersion, st.ChangeAt = version, version, nil
		return
	}
	// A replaced turn may have been the first to differ. The turns before
	// it all share the first version, so the question starts over.
	if st.ChangeAt != nil && *st.ChangeAt == index {
		st.ChangeAt = nil
	}
	if st.ChangeAt == nil && version != st.FirstVersion {
		st.ChangeAt = &index
	}
	st.LastVersion = version
}

// keepVersions updates the policy versions for a truncation to keep turns.
// lastKept returns the policy version of the last turn that is kept. It is
// called only when the kept turns hold more than one version, because only
// then does the state not know it.
func (st *state) keepVersions(keep int32, lastKept func() (string, error)) error {
	switch {
	case keep == 0:
		st.FirstVersion, st.LastVersion, st.ChangeAt = "", "", nil
	case st.ChangeAt == nil || *st.ChangeAt >= keep:
		st.LastVersion, st.ChangeAt = st.FirstVersion, nil
	default:
		version, err := lastKept()
		if err != nil {
			return err
		}
		st.LastVersion = version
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
		FirstPolicyVersion:  st.FirstVersion,
		LastPolicyVersion:   st.LastVersion,
		MixedPolicyVersions: st.ChangeAt != nil,
		Takeovers:           st.Takeovers,
		CreateTime:          timestamppb.New(rec.CreateTime),
		UpdateTime:          timestamppb.New(time.UnixMicro(st.UpdateTime)),
	}
	if st.ScoreBits != nil {
		score := math.Float64frombits(*st.ScoreBits)
		sum.Score = &score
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
