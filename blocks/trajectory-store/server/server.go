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
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// The limits of this implementation. Each is the minimum that the
// specification asks for (TS-11 to TS-18), so that a caller tested against
// this store works with any other. A request beyond one of them gets
// RESOURCE_EXHAUSTED. The size of a request message (TS-10) is enforced by
// the gRPC server that the core is registered on.
const (
	maxTurnBytes   = 16 << 20
	maxExtraBytes  = 16 << 20
	maxNameBytes   = 256
	maxTextBytes   = 4096
	maxLabels      = 32
	maxCheckpoints = 100
	maxLookups     = 1000

	// defaultMaxResponseBytes is the response size that TS-10 asks every
	// implementation to be able to send.
	defaultMaxResponseBytes = 32 << 20

	defaultPageSize = 100
	maxPageSize     = 1000
)

// maxTurns is the largest number of turns in one trajectory. It is well
// above the 10,000 that TS-14 asks for. A variable so that a test can lower
// it, and atomic because calls read it while a test sets it.
var maxTurns atomic.Int32

// GetTrajectory reads turns from the backend in batches of at most
// turnBatchSize turns and about turnBatchBytes bytes, so that one reader
// holds little memory however long the trajectory is. Variables so that
// tests can lower them.
var (
	turnBatchSize  atomic.Int64
	turnBatchBytes atomic.Int64
)

func init() {
	maxTurns.Store(100000)
	turnBatchSize.Store(32)
	turnBatchBytes.Store(8 << 20)
}

// defaultMaxConcurrentReads is how many GetSummaries and ListTrajectories
// calls build a response at one time unless MaxConcurrentReads says
// otherwise.
const defaultMaxConcurrentReads = 8

type core struct {
	pb.UnimplementedTrajectoryStoreServer
	backend          Backend
	maxResponseBytes int64
	// reads holds a slot for every GetSummaries or ListTrajectories call
	// that is building a response. Each such call can hold a response of
	// maxResponseBytes several times over, so their number bounds the
	// memory that reads take.
	reads chan struct{}
}

// Option changes how New builds the service.
type Option func(*core)

// MaxResponseBytes tells the core the largest message the gRPC server it is
// registered on can send. The core gives it to the backend as the budget of
// GetSummaries, which is refused when what it found would not fit, and of
// ListTrajectories, whose page is cut short. Neither loads what it does not
// send. The default is 32 MiB.
func MaxResponseBytes(n int64) Option {
	return func(c *core) { c.maxResponseBytes = n }
}

// New returns the TrajectoryStore service on top of a backend. The caller
// registers it on a gRPC server and owns the backend.
// MaxConcurrentReads sets how many GetSummaries and ListTrajectories calls
// build a response at one time. Further calls wait their turn, for as long
// as their context allows. The default is 8.
func MaxConcurrentReads(n int) Option {
	return func(c *core) { c.reads = make(chan struct{}, max(n, 1)) }
}

// startRead waits for a slot to build a response in, and returns the
// function that gives the slot back.
func (c *core) startRead(ctx context.Context) (done func(), err error) {
	select {
	case c.reads <- struct{}{}:
		return func() { <-c.reads }, nil
	case <-ctx.Done():
		return nil, toStatus(ctx.Err())
	}
}

func New(backend Backend, opts ...Option) pb.TrajectoryStoreServer {
	c := &core{backend: backend, maxResponseBytes: defaultMaxResponseBytes, reads: make(chan struct{}, defaultMaxConcurrentReads)}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// checker collects what is wrong with a request before any storage is
// touched. It keeps the first problem of each kind, because the
// specification orders them: INVALID_ARGUMENT comes before
// RESOURCE_EXHAUSTED whatever order the fields are looked at in (TS-5).
type checker struct {
	invalid   error
	exhausted error
}

func (c *checker) invalidf(format string, args ...any) {
	if c.invalid == nil {
		c.invalid = status.Errorf(codes.InvalidArgument, format, args...)
	}
}

func (c *checker) exhaustedf(format string, args ...any) {
	if c.exhausted == nil {
		c.exhausted = status.Errorf(codes.ResourceExhausted, format, args...)
	}
}

func (c *checker) err() error {
	if c.invalid != nil {
		return c.invalid
	}
	return c.exhausted
}

// noNUL rejects a NUL character in one of the strings that TS-1 lists. Some
// storage cannot hold one, and the answer must not depend on the backend.
func (c *checker) noNUL(field, value string) {
	if strings.IndexByte(value, 0) >= 0 {
		c.invalidf("%s must not contain a NUL character", field)
	}
}

// limited checks a string that is free of NUL and has a largest length.
func (c *checker) limited(field, value string, limit int) {
	c.noNUL(field, value)
	if len(value) > limit {
		c.exhaustedf("%s is %d bytes long: the limit is %d", field, len(value), limit)
	}
}

// name checks one of the short strings of TS-13.
func (c *checker) name(field, value string) {
	c.limited(field, value, maxNameBytes)
}

// turn checks the three fields of a turn that the store reads. Messages,
// tokens, the error text and extra data may hold anything, and are not
// looked at (TS-4).
func (c *checker) turn(turn *pb.Turn) {
	if turn.GetIndex() < 0 {
		c.invalidf("the turn index must not be negative")
	}
	c.name("the turn's policy_version", turn.GetPolicyVersion())
	c.name("the turn's model", turn.GetModel())
	if size := proto.Size(turn); size > maxTurnBytes {
		c.exhaustedf("the turn is %d bytes: the limit is %d", size, maxTurnBytes)
	}
}

func (c *checker) runID(runID string) {
	if runID == "" {
		c.invalidf("run_id is required")
	}
	c.name("run_id", runID)
}

type trajectoryRequest interface {
	GetRunId() string
	GetTrajectoryId() string
}

// key checks the ids of a call on one trajectory.
func (c *checker) key(req trajectoryRequest) Key {
	c.runID(req.GetRunId())
	if req.GetTrajectoryId() == "" {
		c.invalidf("trajectory_id is required")
	}
	c.name("trajectory_id", req.GetTrajectoryId())
	return Key{RunID: req.GetRunId(), TrajectoryID: req.GetTrajectoryId()}
}

// labels checks labels that a request sets on a trajectory.
func (c *checker) labels(labels map[string]string) {
	if len(labels) > maxLabels {
		c.exhaustedf("%d labels: the limit is %d on one trajectory", len(labels), maxLabels)
	}
	c.labelNames(labels)
}

// labelNames checks the keys and values of labels. A filter gets only this:
// TS-15 limits the labels on a trajectory, and a filter with more than a
// trajectory can carry matches nothing.
func (c *checker) labelNames(labels map[string]string) {
	for k, v := range labels {
		if k == "" {
			c.invalidf("a label key must not be empty")
		}
		c.name("a label key", k)
		c.name("a label value", v)
	}
}

// description is the descriptive fields that RegisterTrajectory and
// OpenTrajectory both carry.
type description interface {
	GetSampleKey() string
	GetTaskId() string
	GetGroupId() string
	GetLabels() map[string]string
}

func (c *checker) description(d description) {
	c.name("sample_key", d.GetSampleKey())
	c.name("task_id", d.GetTaskId())
	c.name("group_id", d.GetGroupId())
	c.labels(d.GetLabels())
}

// statuses checks a status filter (TS-102) and returns it for a backend.
func (c *checker) statuses(filter []pb.TrajectoryStatus) []int32 {
	out := make([]int32, 0, len(filter))
	for _, st := range filter {
		if _, known := pb.TrajectoryStatus_name[int32(st)]; !known || st == pb.TrajectoryStatus_TRAJECTORY_STATUS_UNSPECIFIED {
			c.invalidf("statuses holds %d, which is not a trajectory status", int32(st))
		}
		out = append(out, int32(st))
	}
	return out
}

func finished(st int32) bool {
	switch pb.TrajectoryStatus(st) {
	case pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED,
		pb.TrajectoryStatus_TRAJECTORY_STATUS_TRUNCATED,
		pb.TrajectoryStatus_TRAJECTORY_STATUS_INFRA_FAILED,
		pb.TrajectoryStatus_TRAJECTORY_STATUS_CANCELLED:
		return true
	}
	return false
}

func notFound(key Key) error {
	return status.Errorf(codes.NotFound, "trajectory %q not found in run %q", key.TrajectoryID, key.RunID)
}

// toStatus turns a backend error into the status a caller sees. Errors that
// already carry a status pass through, and those made by Unavailable do.
func toStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrBadCursor):
		return status.Error(codes.InvalidArgument, "page_token is not a page token of this store")
	case errors.Is(err, ErrTooLarge):
		return status.Error(codes.ResourceExhausted, "the trajectories found are larger than a response can be: ask for fewer per call, or without extra data")
	case errors.Is(err, context.Canceled):
		// The caller gave up. That is not a storage outage, even when the
		// backend saw it as a failed operation.
		return status.Error(codes.Canceled, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	return status.Errorf(codes.Internal, "storage: %v", err)
}

// update runs one write call as one Backend.Update. fn gets the stored
// record, or nil when the trajectory does not exist, and its decoded state.
// It may change both freely: nothing is stored until it saves them.
func (c *core) update(ctx context.Context, key Key, fn func(tx Tx, rec *Record, st *state, now time.Time) error) error {
	return toStatus(c.backend.Update(ctx, key, func(tx Tx) error {
		rec, st := tx.Record(), &state{}
		if rec != nil {
			var err error
			if st, err = decodeState(rec.Blob); err != nil {
				return err
			}
		}
		return fn(tx, rec, st, now())
	}))
}

// save writes the record and its state back, with the update time moved to now.
func save(tx Tx, rec *Record, st *state, now time.Time) error {
	st.touch(now)
	blob, err := json.Marshal(st)
	if err != nil {
		return status.Errorf(codes.Internal, "encode trajectory state: %v", err)
	}
	rec.Blob = blob
	tx.Put(rec)
	return nil
}

// newRecord is a trajectory that RegisterTrajectory or OpenTrajectory creates.
func newRecord(key Key, now time.Time) *Record {
	return &Record{Key: key, Labels: map[string]string{}, Status: int32(pb.TrajectoryStatus_TRAJECTORY_STATUS_PENDING), CreateTime: now}
}

// describe applies the descriptive fields of a request (TS-21): a non-empty
// value replaces the stored one, and each label is set.
func describe(rec *Record, d description) error {
	if v := d.GetSampleKey(); v != "" {
		rec.SampleKey = v
	}
	if v := d.GetTaskId(); v != "" {
		rec.TaskID = v
	}
	if v := d.GetGroupId(); v != "" {
		rec.GroupID = v
	}
	if rec.Labels == nil {
		rec.Labels = map[string]string{}
	}
	for k, v := range d.GetLabels() {
		rec.Labels[k] = v
	}
	if len(rec.Labels) > maxLabels {
		return status.Errorf(codes.ResourceExhausted, "the trajectory would carry %d labels: the limit is %d", len(rec.Labels), maxLabels)
	}
	return nil
}

// writable applies the checks that every write to an existing trajectory
// shares, in the order of TS-5. An empty token is not checked: the calls
// that require one have rejected an empty token already.
func writable(rec *Record, st *state, key Key, token string) error {
	if rec == nil {
		return notFound(key)
	}
	if finished(rec.Status) {
		return status.Errorf(codes.FailedPrecondition, "trajectory %q is finished", key.TrajectoryID)
	}
	if token != "" && token != st.Token {
		return status.Errorf(codes.Aborted, "write token is not the current token of trajectory %q: another writer has taken it over", key.TrajectoryID)
	}
	return nil
}

// newToken makes the token for the n-th open of a trajectory. The counter
// makes it unique for the trajectory. The random part keeps callers from
// guessing the next one or relying on the form.
func newToken(n int64) string {
	var random [8]byte
	_, _ = rand.Read(random[:]) // never fails
	return fmt.Sprintf("%d-%s", n, hex.EncodeToString(random[:]))
}

// RegisterTrajectory implements pb.TrajectoryStoreServer.
func (c *core) RegisterTrajectory(ctx context.Context, req *pb.RegisterTrajectoryRequest) (*pb.RegisterTrajectoryResponse, error) {
	var chk checker
	key := chk.key(req)
	chk.description(req)
	if err := chk.err(); err != nil {
		return nil, err
	}
	var sum *pb.TrajectorySummary
	err := c.update(ctx, key, func(tx Tx, rec *Record, st *state, now time.Time) error {
		if rec == nil {
			rec = newRecord(key, now)
		}
		if !finished(rec.Status) {
			if err := describe(rec, req); err != nil {
				return err
			}
			if err := save(tx, rec, st, now); err != nil {
				return err
			}
		}
		var err error
		sum, err = summary(rec, st)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &pb.RegisterTrajectoryResponse{Summary: sum}, nil
}

// OpenTrajectory implements pb.TrajectoryStoreServer.
func (c *core) OpenTrajectory(ctx context.Context, req *pb.OpenTrajectoryRequest) (*pb.OpenTrajectoryResponse, error) {
	var chk checker
	key := chk.key(req)
	chk.description(req)
	if err := chk.err(); err != nil {
		return nil, err
	}
	var resp *pb.OpenTrajectoryResponse
	err := c.update(ctx, key, func(tx Tx, rec *Record, st *state, now time.Time) error {
		if rec == nil {
			rec = newRecord(key, now)
		}
		if !finished(rec.Status) {
			if err := describe(rec, req); err != nil {
				return err
			}
			// Replacing the token is what stops every earlier one (TS-31).
			if st.Token != "" {
				st.Takeovers++
			}
			st.Opens++
			st.Token = newToken(st.Opens)
			rec.Status = int32(pb.TrajectoryStatus_TRAJECTORY_STATUS_RUNNING)
			if err := save(tx, rec, st, now); err != nil {
				return err
			}
		}
		sum, err := summary(rec, st)
		if err != nil {
			return err
		}
		resp = &pb.OpenTrajectoryResponse{Summary: sum}
		if !finished(rec.Status) {
			resp.WriteToken = st.Token
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// AppendTurn implements pb.TrajectoryStoreServer.
func (c *core) AppendTurn(ctx context.Context, req *pb.AppendTurnRequest) (*pb.AppendTurnResponse, error) {
	var chk checker
	key := chk.key(req)
	if req.GetWriteToken() == "" {
		chk.invalidf("write_token is required: call OpenTrajectory first")
	}
	if req.GetTurn() == nil {
		chk.invalidf("turn is required")
	} else {
		chk.turn(req.GetTurn())
	}
	if err := chk.err(); err != nil {
		return nil, err
	}
	// The stored turn is the caller's turn with the store's time on it. The
	// copy keeps the request as the caller sent it.
	turn := proto.Clone(req.GetTurn()).(*pb.Turn)
	var numTurns int32
	err := c.update(ctx, key, func(tx Tx, rec *Record, st *state, now time.Time) error {
		// The limit comes before the state of the trajectory (TS-5).
		// Replacing the last turn adds none.
		if limit := maxTurns.Load(); rec != nil && turn.GetIndex() == st.NumTurns && st.NumTurns >= limit {
			return status.Errorf(codes.ResourceExhausted, "trajectory %q has %d turns: the limit is %d", key.TrajectoryID, st.NumTurns, limit)
		}
		if err := writable(rec, st, key, req.GetWriteToken()); err != nil {
			return err
		}
		switch index := turn.GetIndex(); {
		case index == st.NumTurns:
			st.NumTurns++
		case st.NumTurns > 0 && index == st.NumTurns-1:
			// The last turn is replaced. A reader that is part way through
			// must learn of it, and a snapshot taken after this turn no
			// longer matches the record (TS-45).
			st.Revision++
			tx.DeleteCheckpointsFrom(st.NumTurns)
		default:
			return status.Errorf(codes.OutOfRange,
				"turn index %d is neither the next turn nor the last one: trajectory %q has %d turns",
				index, key.TrajectoryID, st.NumTurns)
		}
		st.setTurnVersion(turn.GetIndex(), turn.GetPolicyVersion())
		turn.CreateTime = timestamppb.New(now)
		payload, err := proto.Marshal(turn)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "turn: %v", err)
		}
		tx.PutTurn(turn.GetIndex(), payload)
		numTurns = st.NumTurns
		return save(tx, rec, st, now)
	})
	if err != nil {
		return nil, err
	}
	return &pb.AppendTurnResponse{NumTurns: numTurns}, nil
}

// TruncateTrajectory implements pb.TrajectoryStoreServer.
func (c *core) TruncateTrajectory(ctx context.Context, req *pb.TruncateTrajectoryRequest) (*pb.TruncateTrajectoryResponse, error) {
	var chk checker
	key := chk.key(req)
	if req.GetWriteToken() == "" {
		chk.invalidf("write_token is required: call OpenTrajectory first")
	}
	keep := req.GetNumTurnsToKeep()
	if keep < 0 {
		chk.invalidf("num_turns_to_keep must not be negative")
	}
	if err := chk.err(); err != nil {
		return nil, err
	}
	var numTurns int32
	err := c.update(ctx, key, func(tx Tx, rec *Record, st *state, now time.Time) error {
		if err := writable(rec, st, key, req.GetWriteToken()); err != nil {
			return err
		}
		numTurns = st.NumTurns
		if keep >= st.NumTurns {
			return nil
		}
		tx.DeleteTurnsFrom(keep)
		// A snapshot taken after more turns than are kept no longer matches
		// the record.
		tx.DeleteCheckpointsFrom(keep + 1)
		// The state knows the version of the new last turn unless the kept
		// turns hold more than one. Then it is read from that turn.
		err := st.keepVersions(keep, func() (string, error) {
			payload, err := tx.Turn(keep - 1)
			if err != nil {
				return "", err
			}
			last := &pb.Turn{}
			if payload == nil || proto.Unmarshal(payload, last) != nil {
				return "", status.Errorf(codes.DataLoss, "stored turn %d of trajectory %q is missing or cannot be decoded", keep-1, key.TrajectoryID)
			}
			return last.GetPolicyVersion(), nil
		})
		if err != nil {
			return err
		}
		st.NumTurns = keep
		st.Revision++
		numTurns = keep
		return save(tx, rec, st, now)
	})
	if err != nil {
		return nil, err
	}
	return &pb.TruncateTrajectoryResponse{NumTurns: numTurns}, nil
}

// RecordCheckpoint implements pb.TrajectoryStoreServer.
func (c *core) RecordCheckpoint(ctx context.Context, req *pb.RecordCheckpointRequest) (*pb.RecordCheckpointResponse, error) {
	var chk checker
	key := chk.key(req)
	if req.GetReference() == "" {
		chk.invalidf("reference is required")
	}
	chk.limited("reference", req.GetReference(), maxTextBytes)
	if req.GetNumTurns() < 0 {
		chk.invalidf("num_turns must not be negative")
	}
	if err := chk.err(); err != nil {
		return nil, err
	}
	err := c.update(ctx, key, func(tx Tx, rec *Record, st *state, now time.Time) error {
		// The limit comes before the state of the trajectory (TS-5).
		// Recording again for a number of turns adds no checkpoint.
		if rec != nil && len(rec.Checkpoints) >= maxCheckpoints &&
			!slices.ContainsFunc(rec.Checkpoints, func(cp Checkpoint) bool { return cp.NumTurns == req.GetNumTurns() }) {
			return status.Errorf(codes.ResourceExhausted, "trajectory %q has %d checkpoints: the limit is %d", key.TrajectoryID, len(rec.Checkpoints), maxCheckpoints)
		}
		if err := writable(rec, st, key, req.GetWriteToken()); err != nil {
			return err
		}
		if req.GetNumTurns() > st.NumTurns {
			return status.Errorf(codes.OutOfRange, "checkpoint at %d turns is past the %d turns stored for trajectory %q",
				req.GetNumTurns(), st.NumTurns, key.TrajectoryID)
		}
		tx.PutCheckpoint(req.GetNumTurns(), req.GetReference(), now)
		return save(tx, rec, st, now)
	})
	if err != nil {
		return nil, err
	}
	return &pb.RecordCheckpointResponse{}, nil
}

// FinishTrajectory implements pb.TrajectoryStoreServer.
func (c *core) FinishTrajectory(ctx context.Context, req *pb.FinishTrajectoryRequest) (*pb.FinishTrajectoryResponse, error) {
	var chk checker
	key := chk.key(req)
	if !finished(int32(req.GetStatus())) {
		chk.invalidf("status must be COMPLETED, TRUNCATED, INFRA_FAILED or CANCELLED")
	}
	chk.limited("outcome", req.GetOutcome(), maxTextBytes)
	extraBytes := 0
	for k, v := range req.GetExtra() {
		extraBytes += len(k) + len(v)
	}
	if extraBytes > maxExtraBytes {
		chk.exhaustedf("the extra data is %d bytes: the limit is %d", extraBytes, maxExtraBytes)
	}
	if err := chk.err(); err != nil {
		return nil, err
	}
	extra, err := encodeExtra(req.GetExtra())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "extra: %v", err)
	}
	var resp *pb.FinishTrajectoryResponse
	err = c.update(ctx, key, func(tx Tx, rec *Record, st *state, now time.Time) error {
		if rec == nil {
			return notFound(key)
		}
		already := false
		switch {
		case rec.Status == int32(req.GetStatus()):
			// The first finish wins. A repeat changes nothing, and it is
			// answered whoever sends it, so the token is not looked at.
			already = true
		case finished(rec.Status):
			return status.Errorf(codes.FailedPrecondition, "trajectory %q is already finished as %s",
				key.TrajectoryID, pb.TrajectoryStatus(rec.Status))
		default:
			if err := writable(rec, st, key, req.GetWriteToken()); err != nil {
				return err
			}
			rec.Status = int32(req.GetStatus())
			if req.Score != nil {
				bits := math.Float64bits(req.GetScore())
				st.ScoreBits = &bits
			}
			st.Outcome = req.GetOutcome()
			st.touch(now)
			st.FinishTime = st.UpdateTime
			if err := save(tx, rec, st, now); err != nil {
				return err
			}
			tx.SetExtra(extra)
		}
		sum, err := summary(rec, st)
		if err != nil {
			return err
		}
		resp = &pb.FinishTrajectoryResponse{Summary: sum, AlreadyFinished: already}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// get reads one record and builds its summary.
func (c *core) get(ctx context.Context, key Key, withExtra bool) (*pb.TrajectorySummary, *state, error) {
	rec, err := c.backend.Get(ctx, key, withExtra)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, notFound(key)
	}
	if err != nil {
		return nil, nil, toStatus(err)
	}
	return readSummary(rec)
}

// GetTrajectory implements pb.TrajectoryStoreServer.
func (c *core) GetTrajectory(req *pb.GetTrajectoryRequest, stream pb.TrajectoryStore_GetTrajectoryServer) error {
	var chk checker
	key := chk.key(req)
	if req.GetFromTurn() < 0 {
		chk.invalidf("from_turn must not be negative")
	}
	if err := chk.err(); err != nil {
		return err
	}
	ctx := stream.Context()
	sum, before, err := c.get(ctx, key, req.GetIncludeExtra())
	if err != nil {
		return err
	}
	if err := stream.Send(&pb.GetTrajectoryResponse{Item: &pb.GetTrajectoryResponse_Summary{Summary: sum}}); err != nil {
		return err
	}
	if req.GetSummaryOnly() {
		return nil
	}
	// Each batch is fetched in full before it is sent, so a slow reader
	// holds nothing open in the backend.
	next := req.GetFromTurn()
	for {
		payloads, err := c.backend.Turns(ctx, key, next, int(turnBatchSize.Load()), turnBatchBytes.Load())
		if err != nil {
			return toStatus(err)
		}
		if len(payloads) == 0 {
			break
		}
		for _, payload := range payloads {
			turn := &pb.Turn{}
			if err := proto.Unmarshal(payload, turn); err != nil {
				return status.Errorf(codes.DataLoss, "stored turn cannot be decoded: %v", err)
			}
			if err := stream.Send(&pb.GetTrajectoryResponse{Item: &pb.GetTrajectoryResponse_Turn{Turn: turn}}); err != nil {
				return err
			}
		}
		next += int32(len(payloads))
	}
	// The batches are separate reads. If turns were replaced or dropped
	// since the first one, what was sent may mix two histories, and the
	// caller must not take it for one (TS-92).
	_, after, err := c.get(ctx, key, false)
	if err != nil {
		return err
	}
	if after.Revision != before.Revision {
		return status.Errorf(codes.Aborted, "trajectory %q changed while it was being read: read it again", key.TrajectoryID)
	}
	return nil
}

// summaries builds the summaries of the records a backend returned.
func summaries(recs []*Record) ([]*pb.TrajectorySummary, error) {
	out := make([]*pb.TrajectorySummary, 0, len(recs))
	for _, rec := range recs {
		sum, _, err := readSummary(rec)
		if err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	return out, nil
}

// GetSummaries implements pb.TrajectoryStoreServer.
func (c *core) GetSummaries(ctx context.Context, req *pb.GetSummariesRequest) (*pb.GetSummariesResponse, error) {
	var chk checker
	chk.runID(req.GetRunId())
	statuses := chk.statuses(req.GetStatuses())
	// Empty strings are ignored (TS-101), and do not count (TS-16).
	wanted := func(field string, values []string) []string {
		out := make([]string, 0, len(values))
		for _, v := range values {
			if v != "" {
				chk.name(field, v)
				out = append(out, v)
			}
		}
		return out
	}
	ids := wanted("a trajectory id", req.GetTrajectoryIds())
	keys := wanted("a sample key", req.GetSampleKeys())
	if n := len(ids) + len(keys); n > maxLookups {
		chk.exhaustedf("%d trajectory ids and sample keys: the limit is %d per call", n, maxLookups)
	}
	if err := chk.err(); err != nil {
		return nil, err
	}
	done, err := c.startRead(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	recs, err := c.backend.Find(ctx, req.GetRunId(), Query{IDs: ids, SampleKeys: keys, Statuses: statuses,
		WithExtra: req.GetIncludeExtra(), MaxBytes: c.maxResponseBytes})
	if err != nil {
		return nil, toStatus(err)
	}
	sums, err := summaries(recs)
	if err != nil {
		return nil, err
	}
	resp := &pb.GetSummariesResponse{Summaries: sums}
	// An id or key is missing when no returned trajectory carries it. Each
	// is reported once, in the order of the request.
	seenIDs := map[string]bool{}
	seenKeys := map[string]bool{}
	for _, sum := range sums {
		seenIDs[sum.GetTrajectoryId()] = true
		seenKeys[sum.GetSampleKey()] = true
	}
	for _, id := range ids {
		if !seenIDs[id] {
			seenIDs[id] = true
			resp.MissingTrajectoryIds = append(resp.MissingTrajectoryIds, id)
		}
	}
	for _, key := range keys {
		if !seenKeys[key] {
			seenKeys[key] = true
			resp.MissingSampleKeys = append(resp.MissingSampleKeys, key)
		}
	}
	return resp, nil
}

// ListTrajectories implements pb.TrajectoryStoreServer.
func (c *core) ListTrajectories(ctx context.Context, req *pb.ListTrajectoriesRequest) (*pb.ListTrajectoriesResponse, error) {
	var chk checker
	chk.runID(req.GetRunId())
	chk.name("task_id", req.GetTaskId())
	chk.name("group_id", req.GetGroupId())
	chk.labelNames(req.GetLabels())
	filter := Filter{TaskID: req.GetTaskId(), GroupID: req.GetGroupId(), Statuses: chk.statuses(req.GetStatuses()), Labels: req.GetLabels()}
	pageSize := int(req.GetPageSize())
	switch {
	case pageSize < 0:
		chk.invalidf("page_size must not be negative")
	case pageSize == 0:
		pageSize = defaultPageSize
	case pageSize > maxPageSize:
		pageSize = maxPageSize
	}
	done, err := c.startRead(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if chk.invalid == nil && chk.exhausted != nil && req.GetPageToken() != "" {
		// A page token that is not one is INVALID_ARGUMENT, which comes
		// before RESOURCE_EXHAUSTED (TS-5). Only the backend can tell, and
		// it is asked with a filter that is within every limit.
		if _, _, err := c.backend.List(ctx, "", Filter{}, req.GetPageToken(), 1, c.maxResponseBytes); errors.Is(err, ErrBadCursor) {
			return nil, toStatus(err)
		}
	}
	if err := chk.err(); err != nil {
		return nil, err
	}
	recs, next, err := c.backend.List(ctx, req.GetRunId(), filter, req.GetPageToken(), pageSize, c.maxResponseBytes)
	if err != nil {
		return nil, toStatus(err)
	}
	sums, err := summaries(recs)
	if err != nil {
		return nil, err
	}
	return &pb.ListTrajectoriesResponse{Summaries: sums, NextPageToken: next}, nil
}
