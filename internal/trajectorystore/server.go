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

// Package trajectorystore implements the TrajectoryStore gRPC service on
// PostgreSQL.
package trajectorystore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

const (
	// DefaultSchema is the PostgreSQL schema the store keeps its tables in.
	DefaultSchema = "rl_blocks"

	defaultPageSize = 100
	maxPageSize     = 1000

	// maxSummaryLookups bounds the ids and sample keys in one GetSummaries call.
	maxSummaryLookups = 1000
)

// GetTrajectory reads turns from the database in batches of at most
// turnBatchSize turns and about turnBatchBytes bytes, so that one reader holds
// neither a connection nor much memory for long. Variables so that tests can
// lower them.
var (
	turnBatchSize        = 32
	turnBatchBytes int64 = 8 << 20
)

// Server implements pb.TrajectoryStoreServer.
type Server struct {
	pb.UnimplementedTrajectoryStoreServer
	pool *pgxpool.Pool
}

// New connects to PostgreSQL, creates the schema when needed and returns a
// ready server. The caller owns Close.
func New(ctx context.Context, postgresURL, schema string) (*Server, error) {
	if schema == "" {
		schema = DefaultSchema
	}
	cfg, err := pgxpool.ParseConfig(postgresURL)
	if err != nil {
		return nil, fmt.Errorf("parse PostgreSQL URL: %w", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	if err := ensureSchema(ctx, pool, schema); err != nil {
		pool.Close()
		return nil, err
	}
	return &Server{pool: pool}, nil
}

// Close releases the database connections.
func (s *Server) Close() { s.pool.Close() }

// Ping reports whether the database is reachable.
func (s *Server) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// querier is the part of pgx shared by a pool and a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type scanner interface {
	Scan(dest ...any) error
}

// terminalStatuses are the statuses a finished trajectory can have.
var terminalStatuses = []int16{
	int16(pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED),
	int16(pb.TrajectoryStatus_TRAJECTORY_STATUS_TRUNCATED),
	int16(pb.TrajectoryStatus_TRAJECTORY_STATUS_INFRA_FAILED),
	int16(pb.TrajectoryStatus_TRAJECTORY_STATUS_CANCELLED),
}

func isTerminal(st pb.TrajectoryStatus) bool {
	for _, t := range terminalStatuses {
		if int16(st) == t {
			return true
		}
	}
	return false
}

// summaryColumns lists the columns scanRecord reads. The opaque extra data
// can be large, so it is read only when the caller asked for it.
func summaryColumns(withExtra bool) string {
	extra := "NULL::bytea"
	if withExtra {
		extra = "extra"
	}
	return `run_id, trajectory_id, sample_key, task_id, group_id, labels::text, status, score, outcome, num_turns,
		first_policy_version, last_policy_version, mixed_policy_versions, write_token, revision, ` + extra + `,
		create_time, update_time, finish_time`
}

// record is one row of the trajectories table.
type record struct {
	summary *pb.TrajectorySummary
	// writeToken is the token of the current writer. 0 until the first open.
	writeToken int64
	// revision grows whenever stored turns are replaced or dropped.
	revision int64
}

func scanRecord(row scanner) (*record, error) {
	var (
		labels     string
		st         int16
		score      *float64
		extra      []byte
		createTime time.Time
		updateTime time.Time
		finishTime *time.Time
	)
	rec := &record{summary: &pb.TrajectorySummary{}}
	sum := rec.summary
	if err := row.Scan(&sum.RunId, &sum.TrajectoryId, &sum.SampleKey, &sum.TaskId, &sum.GroupId, &labels, &st, &score,
		&sum.Outcome, &sum.NumTurns, &sum.FirstPolicyVersion, &sum.LastPolicyVersion, &sum.MixedPolicyVersions,
		&rec.writeToken, &rec.revision, &extra, &createTime, &updateTime, &finishTime); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(labels), &sum.Labels); err != nil {
		return nil, status.Errorf(codes.DataLoss, "stored labels cannot be decoded: %v", err)
	}
	sum.Status = pb.TrajectoryStatus(st)
	sum.Score = score
	if rec.writeToken > 1 {
		sum.Takeovers = int32(rec.writeToken - 1)
	}
	if len(extra) > 0 {
		// Stored as a TrajectorySummary that has only its extra field set.
		var w pb.TrajectorySummary
		if err := proto.Unmarshal(extra, &w); err != nil {
			return nil, status.Errorf(codes.DataLoss, "stored extra data cannot be decoded: %v", err)
		}
		sum.Extra = w.Extra
	}
	sum.CreateTime = timestamppb.New(createTime)
	sum.UpdateTime = timestamppb.New(updateTime)
	if finishTime != nil {
		sum.FinishTime = timestamppb.New(*finishTime)
	}
	return rec, nil
}

func encodeExtra(m map[string][]byte) ([]byte, error) {
	if len(m) == 0 {
		return nil, nil
	}
	return proto.Marshal(&pb.TrajectorySummary{Extra: m})
}

func checkIDs(runID, trajectoryID string) error {
	if runID == "" {
		return status.Error(codes.InvalidArgument, "run_id is required")
	}
	if trajectoryID == "" {
		return status.Error(codes.InvalidArgument, "trajectory_id is required")
	}
	return nil
}

// toStatus turns a database error into a gRPC status. Errors that already
// carry a status pass through.
func toStatus(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return status.Error(codes.Canceled, err.Error())
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case strings.HasPrefix(pgErr.Code, "22"), strings.HasPrefix(pgErr.Code, "23"):
			// The database rejected the data itself, for example a NUL
			// character in a string. Retrying cannot help.
			return status.Errorf(codes.InvalidArgument, "storage rejected the request: %s", pgErr.Message)
		case strings.HasPrefix(pgErr.Code, "08"), strings.HasPrefix(pgErr.Code, "53"), strings.HasPrefix(pgErr.Code, "57"):
			// Connection loss, out of resources, or shutdown.
			return status.Errorf(codes.Unavailable, "storage: %s", pgErr.Message)
		default:
			return status.Errorf(codes.Internal, "storage: %s (%s)", pgErr.Message, pgErr.Code)
		}
	}
	// Anything else did not come from the database itself, and is most often
	// a failure to reach it. It is reported as retryable: treating an outage
	// as permanent would drop turns, while retrying a permanent error only
	// costs the caller its retries.
	return status.Errorf(codes.Unavailable, "storage: %v", err)
}

// inTx runs fn in one transaction.
func (s *Server) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return toStatus(pgx.BeginFunc(ctx, s.pool, fn))
}

func notFound(runID, trajectoryID string) error {
	return status.Errorf(codes.NotFound, "trajectory %q not found in run %q", trajectoryID, runID)
}

// lockRecord reads a trajectory row and locks it until the transaction ends.
func lockRecord(ctx context.Context, tx pgx.Tx, runID, trajectoryID string) (*record, error) {
	rec, err := scanRecord(tx.QueryRow(ctx,
		`SELECT `+summaryColumns(false)+` FROM trajectories WHERE run_id = $1 AND trajectory_id = $2 FOR UPDATE`,
		runID, trajectoryID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound(runID, trajectoryID)
	}
	return rec, err
}

// checkWritable rejects a write to a finished trajectory or by a writer that
// has been replaced.
func checkWritable(rec *record, token int64) error {
	if isTerminal(rec.summary.Status) {
		return status.Errorf(codes.FailedPrecondition, "trajectory %q is finished", rec.summary.TrajectoryId)
	}
	return checkToken(rec, token)
}

func checkToken(rec *record, token int64) error {
	if token != rec.writeToken {
		return status.Errorf(codes.Aborted,
			"stale write token for trajectory %q: another writer has taken it over", rec.summary.TrajectoryId)
	}
	return nil
}

// checkOptionalToken validates a token that the request may leave out.
func checkOptionalToken(token *int64) error {
	if token != nil && *token <= 0 {
		return status.Error(codes.InvalidArgument, "write_token, when set, must be a token returned by OpenTrajectory")
	}
	return nil
}

// upsertDescription creates the row when missing and merges the descriptive
// fields: a non-empty value replaces the stored one, labels are merged. A
// finished trajectory is left as it is.
func upsertDescription(ctx context.Context, tx pgx.Tx, runID, trajectoryID, sampleKey, taskID, groupID string, labels map[string]string) error {
	if labels == nil {
		labels = map[string]string{}
	}
	labelJSON, err := json.Marshal(labels)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "labels: %v", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO trajectories (run_id, trajectory_id, sample_key, task_id, group_id, labels)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)
		ON CONFLICT (run_id, trajectory_id) DO UPDATE SET
			sample_key = CASE WHEN EXCLUDED.sample_key <> '' THEN EXCLUDED.sample_key ELSE trajectories.sample_key END,
			task_id    = CASE WHEN EXCLUDED.task_id <> '' THEN EXCLUDED.task_id ELSE trajectories.task_id END,
			group_id   = CASE WHEN EXCLUDED.group_id <> '' THEN EXCLUDED.group_id ELSE trajectories.group_id END,
			labels     = trajectories.labels || EXCLUDED.labels,
			update_time = now()
		WHERE NOT (trajectories.status = ANY($7::smallint[]))`,
		runID, trajectoryID, sampleKey, taskID, groupID, string(labelJSON), terminalStatuses)
	return err
}

// refreshTurnFacts recomputes what the trajectory row records about its
// turns, after turns were replaced or dropped, and bumps the revision so
// that open readers notice.
func refreshTurnFacts(ctx context.Context, tx pgx.Tx, runID, trajectoryID string) error {
	_, err := tx.Exec(ctx, `
		UPDATE trajectories SET
			num_turns = (SELECT count(*) FROM turns WHERE run_id = $1 AND trajectory_id = $2),
			first_policy_version = COALESCE((SELECT policy_version FROM turns
				WHERE run_id = $1 AND trajectory_id = $2 ORDER BY turn_index LIMIT 1), ''),
			last_policy_version = COALESCE((SELECT policy_version FROM turns
				WHERE run_id = $1 AND trajectory_id = $2 ORDER BY turn_index DESC LIMIT 1), ''),
			mixed_policy_versions = (SELECT count(DISTINCT policy_version) > 1 FROM turns
				WHERE run_id = $1 AND trajectory_id = $2),
			revision = revision + 1,
			update_time = now()
		WHERE run_id = $1 AND trajectory_id = $2`, runID, trajectoryID)
	return err
}

// loadCheckpoints fills in the checkpoint lists of the given summaries.
func loadCheckpoints(ctx context.Context, q querier, runID string, sums []*pb.TrajectorySummary) error {
	if len(sums) == 0 {
		return nil
	}
	byID := make(map[string]*pb.TrajectorySummary, len(sums))
	ids := make([]string, 0, len(sums))
	for _, sum := range sums {
		byID[sum.TrajectoryId] = sum
		ids = append(ids, sum.TrajectoryId)
	}
	rows, err := q.Query(ctx, `
		SELECT trajectory_id, num_turns, reference, create_time FROM checkpoints
		WHERE run_id = $1 AND trajectory_id = ANY($2::text[]) ORDER BY trajectory_id, num_turns`, runID, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id string
			cp pb.Checkpoint
			ct time.Time
		)
		if err := rows.Scan(&id, &cp.NumTurns, &cp.Reference, &ct); err != nil {
			return err
		}
		cp.CreateTime = timestamppb.New(ct)
		if sum := byID[id]; sum != nil {
			sum.Checkpoints = append(sum.Checkpoints, &cp)
		}
	}
	return rows.Err()
}

// readSummary reads one trajectory's summary with its checkpoints.
func readSummary(ctx context.Context, q querier, runID, trajectoryID string, withExtra bool) (*record, error) {
	rec, err := scanRecord(q.QueryRow(ctx,
		`SELECT `+summaryColumns(withExtra)+` FROM trajectories WHERE run_id = $1 AND trajectory_id = $2`,
		runID, trajectoryID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound(runID, trajectoryID)
	}
	if err != nil {
		return nil, err
	}
	return rec, loadCheckpoints(ctx, q, runID, []*pb.TrajectorySummary{rec.summary})
}

// RegisterTrajectory implements pb.TrajectoryStoreServer.
func (s *Server) RegisterTrajectory(ctx context.Context, req *pb.RegisterTrajectoryRequest) (*pb.RegisterTrajectoryResponse, error) {
	if err := checkIDs(req.GetRunId(), req.GetTrajectoryId()); err != nil {
		return nil, err
	}
	var rec *record
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := upsertDescription(ctx, tx, req.GetRunId(), req.GetTrajectoryId(), req.GetSampleKey(), req.GetTaskId(), req.GetGroupId(), req.GetLabels()); err != nil {
			return err
		}
		var err error
		rec, err = readSummary(ctx, tx, req.GetRunId(), req.GetTrajectoryId(), false)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &pb.RegisterTrajectoryResponse{Summary: rec.summary}, nil
}

// OpenTrajectory implements pb.TrajectoryStoreServer.
func (s *Server) OpenTrajectory(ctx context.Context, req *pb.OpenTrajectoryRequest) (*pb.OpenTrajectoryResponse, error) {
	if err := checkIDs(req.GetRunId(), req.GetTrajectoryId()); err != nil {
		return nil, err
	}
	resp := &pb.OpenTrajectoryResponse{}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := upsertDescription(ctx, tx, req.GetRunId(), req.GetTrajectoryId(), req.GetSampleKey(), req.GetTaskId(), req.GetGroupId(), req.GetLabels()); err != nil {
			return err
		}
		rec, err := lockRecord(ctx, tx, req.GetRunId(), req.GetTrajectoryId())
		if err != nil {
			return err
		}
		if !isTerminal(rec.summary.Status) {
			// Hand out the next token. Every earlier token stops working.
			token := rec.writeToken + 1
			if _, err := tx.Exec(ctx, `
				UPDATE trajectories SET write_token = $3, status = $4, update_time = now()
				WHERE run_id = $1 AND trajectory_id = $2`,
				req.GetRunId(), req.GetTrajectoryId(), token, int16(pb.TrajectoryStatus_TRAJECTORY_STATUS_RUNNING)); err != nil {
				return err
			}
			resp.WriteToken = &token
		}
		if rec, err = readSummary(ctx, tx, req.GetRunId(), req.GetTrajectoryId(), false); err != nil {
			return err
		}
		resp.Summary = rec.summary
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// AppendTurn implements pb.TrajectoryStoreServer.
func (s *Server) AppendTurn(ctx context.Context, req *pb.AppendTurnRequest) (*pb.AppendTurnResponse, error) {
	if err := checkIDs(req.GetRunId(), req.GetTrajectoryId()); err != nil {
		return nil, err
	}
	if req.GetWriteToken() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "write_token is required: call OpenTrajectory first")
	}
	turn := req.GetTurn()
	if turn == nil {
		return nil, status.Error(codes.InvalidArgument, "turn is required")
	}
	var numTurns int32
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		rec, err := lockRecord(ctx, tx, req.GetRunId(), req.GetTrajectoryId())
		if err != nil {
			return err
		}
		if err := checkWritable(rec, req.GetWriteToken()); err != nil {
			return err
		}
		numTurns = rec.summary.NumTurns
		appending := turn.GetIndex() == numTurns
		replacingLast := numTurns > 0 && turn.GetIndex() == numTurns-1
		if !appending && !replacingLast {
			return status.Errorf(codes.OutOfRange,
				"turn index %d is neither the next turn (%d) nor the last one: trajectory %q has %d turns",
				turn.GetIndex(), numTurns, req.GetTrajectoryId(), numTurns)
		}
		stored := proto.Clone(turn).(*pb.Turn)
		stored.CreateTime = timestamppb.Now()
		payload, err := proto.Marshal(stored)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "turn: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO turns (run_id, trajectory_id, turn_index, policy_version, payload)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (run_id, trajectory_id, turn_index) DO UPDATE SET
				policy_version = EXCLUDED.policy_version, payload = EXCLUDED.payload, create_time = now()`,
			req.GetRunId(), req.GetTrajectoryId(), turn.GetIndex(), turn.GetPolicyVersion(), payload); err != nil {
			return err
		}
		if replacingLast {
			// This also bumps the revision, so a read that is open across the
			// replacement is told to start again.
			return refreshTurnFacts(ctx, tx, req.GetRunId(), req.GetTrajectoryId())
		}
		numTurns++
		first := rec.summary.FirstPolicyVersion
		mixed := rec.summary.MixedPolicyVersions
		if turn.GetIndex() == 0 {
			first = turn.GetPolicyVersion()
		} else if turn.GetPolicyVersion() != rec.summary.LastPolicyVersion {
			mixed = true
		}
		_, err = tx.Exec(ctx, `
			UPDATE trajectories SET num_turns = $3, first_policy_version = $4, last_policy_version = $5,
				mixed_policy_versions = $6, update_time = now()
			WHERE run_id = $1 AND trajectory_id = $2`,
			req.GetRunId(), req.GetTrajectoryId(), numTurns, first, turn.GetPolicyVersion(), mixed)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &pb.AppendTurnResponse{NumTurns: numTurns}, nil
}

// TruncateTrajectory implements pb.TrajectoryStoreServer.
func (s *Server) TruncateTrajectory(ctx context.Context, req *pb.TruncateTrajectoryRequest) (*pb.TruncateTrajectoryResponse, error) {
	if err := checkIDs(req.GetRunId(), req.GetTrajectoryId()); err != nil {
		return nil, err
	}
	if req.GetWriteToken() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "write_token is required: call OpenTrajectory first")
	}
	keep := req.GetNumTurnsToKeep()
	if keep < 0 {
		return nil, status.Error(codes.InvalidArgument, "num_turns_to_keep must not be negative")
	}
	var numTurns int32
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		rec, err := lockRecord(ctx, tx, req.GetRunId(), req.GetTrajectoryId())
		if err != nil {
			return err
		}
		if err := checkWritable(rec, req.GetWriteToken()); err != nil {
			return err
		}
		numTurns = rec.summary.NumTurns
		if keep >= numTurns {
			return nil
		}
		numTurns = keep
		if _, err := tx.Exec(ctx, `DELETE FROM turns WHERE run_id = $1 AND trajectory_id = $2 AND turn_index >= $3`,
			req.GetRunId(), req.GetTrajectoryId(), keep); err != nil {
			return err
		}
		// A snapshot taken after the kept turns no longer matches the record.
		if _, err := tx.Exec(ctx, `DELETE FROM checkpoints WHERE run_id = $1 AND trajectory_id = $2 AND num_turns > $3`,
			req.GetRunId(), req.GetTrajectoryId(), keep); err != nil {
			return err
		}
		return refreshTurnFacts(ctx, tx, req.GetRunId(), req.GetTrajectoryId())
	})
	if err != nil {
		return nil, err
	}
	return &pb.TruncateTrajectoryResponse{NumTurns: numTurns}, nil
}

// RecordCheckpoint implements pb.TrajectoryStoreServer.
func (s *Server) RecordCheckpoint(ctx context.Context, req *pb.RecordCheckpointRequest) (*pb.RecordCheckpointResponse, error) {
	if err := checkIDs(req.GetRunId(), req.GetTrajectoryId()); err != nil {
		return nil, err
	}
	if err := checkOptionalToken(req.WriteToken); err != nil {
		return nil, err
	}
	if req.GetReference() == "" {
		return nil, status.Error(codes.InvalidArgument, "reference is required")
	}
	if req.GetNumTurns() < 0 {
		return nil, status.Error(codes.InvalidArgument, "num_turns must not be negative")
	}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		rec, err := lockRecord(ctx, tx, req.GetRunId(), req.GetTrajectoryId())
		if err != nil {
			return err
		}
		if isTerminal(rec.summary.Status) {
			return status.Errorf(codes.FailedPrecondition, "trajectory %q is finished", req.GetTrajectoryId())
		}
		if req.WriteToken != nil {
			if err := checkToken(rec, req.GetWriteToken()); err != nil {
				return err
			}
		}
		if req.GetNumTurns() > rec.summary.NumTurns {
			return status.Errorf(codes.OutOfRange, "checkpoint at %d turns is past the %d turns stored for trajectory %q",
				req.GetNumTurns(), rec.summary.NumTurns, req.GetTrajectoryId())
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO checkpoints (run_id, trajectory_id, num_turns, reference) VALUES ($1, $2, $3, $4)
			ON CONFLICT (run_id, trajectory_id, num_turns) DO UPDATE SET
				reference = EXCLUDED.reference, create_time = now()`,
			req.GetRunId(), req.GetTrajectoryId(), req.GetNumTurns(), req.GetReference())
		return err
	})
	if err != nil {
		return nil, err
	}
	return &pb.RecordCheckpointResponse{}, nil
}

// FinishTrajectory implements pb.TrajectoryStoreServer.
func (s *Server) FinishTrajectory(ctx context.Context, req *pb.FinishTrajectoryRequest) (*pb.FinishTrajectoryResponse, error) {
	if err := checkIDs(req.GetRunId(), req.GetTrajectoryId()); err != nil {
		return nil, err
	}
	if err := checkOptionalToken(req.WriteToken); err != nil {
		return nil, err
	}
	if !isTerminal(req.GetStatus()) {
		return nil, status.Error(codes.InvalidArgument, "status must be COMPLETED, TRUNCATED, INFRA_FAILED or CANCELLED")
	}
	extraBytes, err := encodeExtra(req.GetExtra())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "extra: %v", err)
	}
	resp := &pb.FinishTrajectoryResponse{}
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		rec, err := lockRecord(ctx, tx, req.GetRunId(), req.GetTrajectoryId())
		if err != nil {
			return err
		}
		switch {
		case rec.summary.Status == req.GetStatus():
			// The first finish wins. A repeat changes nothing.
			resp.AlreadyFinished = true
		case isTerminal(rec.summary.Status):
			return status.Errorf(codes.FailedPrecondition, "trajectory %q is already finished as %s",
				req.GetTrajectoryId(), rec.summary.Status)
		default:
			if req.WriteToken != nil {
				if err := checkToken(rec, req.GetWriteToken()); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `
				UPDATE trajectories SET status = $3, score = $4, outcome = $5, extra = $6,
					update_time = now(), finish_time = now()
				WHERE run_id = $1 AND trajectory_id = $2`,
				req.GetRunId(), req.GetTrajectoryId(), int16(req.GetStatus()), req.Score, req.GetOutcome(), extraBytes); err != nil {
				return err
			}
		}
		if rec, err = readSummary(ctx, tx, req.GetRunId(), req.GetTrajectoryId(), false); err != nil {
			return err
		}
		resp.Summary = rec.summary
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// GetTrajectory implements pb.TrajectoryStoreServer.
func (s *Server) GetTrajectory(req *pb.GetTrajectoryRequest, stream pb.TrajectoryStore_GetTrajectoryServer) error {
	if err := checkIDs(req.GetRunId(), req.GetTrajectoryId()); err != nil {
		return err
	}
	ctx := stream.Context()
	rec, err := readSummary(ctx, s.pool, req.GetRunId(), req.GetTrajectoryId(), req.GetIncludeExtra())
	if err != nil {
		return toStatus(err)
	}
	if err := stream.Send(&pb.GetTrajectoryResponse{Item: &pb.GetTrajectoryResponse_Summary{Summary: rec.summary}}); err != nil {
		return err
	}
	if req.GetSummaryOnly() {
		return nil
	}
	// Turns are read in batches. Each batch is fetched in full before it is
	// sent, so a slow reader never holds a database connection.
	next := req.GetFromTurn()
	for {
		turns, err := s.readTurns(ctx, req.GetRunId(), req.GetTrajectoryId(), next)
		if err != nil {
			return err
		}
		if len(turns) == 0 {
			break
		}
		for _, turn := range turns {
			if err := stream.Send(&pb.GetTrajectoryResponse{Item: &pb.GetTrajectoryResponse_Turn{Turn: turn}}); err != nil {
				return err
			}
			next = turn.GetIndex() + 1
		}
	}
	return s.checkUnchanged(ctx, rec)
}

// checkUnchanged reports ABORTED when turns of the trajectory were replaced
// or dropped since rec was read. The batches of a read are separate queries,
// so after such a change what was sent may be a mix of two histories.
func (s *Server) checkUnchanged(ctx context.Context, rec *record) error {
	var revision int64
	err := s.pool.QueryRow(ctx, `SELECT revision FROM trajectories WHERE run_id = $1 AND trajectory_id = $2`,
		rec.summary.RunId, rec.summary.TrajectoryId).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound(rec.summary.RunId, rec.summary.TrajectoryId)
	}
	if err != nil {
		return toStatus(err)
	}
	if revision != rec.revision {
		return status.Errorf(codes.Aborted, "trajectory %q changed while it was being read: read it again", rec.summary.TrajectoryId)
	}
	return nil
}

// readTurns returns the next batch of turns starting at index from, in order.
// A batch always holds at least one turn when any remain.
func (s *Server) readTurns(ctx context.Context, runID, trajectoryID string, from int32) ([]*pb.Turn, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT payload FROM (
			SELECT turn_index, payload,
				sum(octet_length(payload)) OVER (ORDER BY turn_index) - octet_length(payload) AS bytes_before
			FROM turns WHERE run_id = $1 AND trajectory_id = $2 AND turn_index >= $3
			ORDER BY turn_index LIMIT $4
		) batch WHERE bytes_before < $5 ORDER BY turn_index`,
		runID, trajectoryID, from, turnBatchSize, turnBatchBytes)
	if err != nil {
		return nil, toStatus(err)
	}
	defer rows.Close()
	var turns []*pb.Turn
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, toStatus(err)
		}
		turn := &pb.Turn{}
		if err := proto.Unmarshal(payload, turn); err != nil {
			return nil, status.Errorf(codes.DataLoss, "stored turn cannot be decoded: %v", err)
		}
		turns = append(turns, turn)
	}
	return turns, toStatus(rows.Err())
}

// GetSummaries implements pb.TrajectoryStoreServer.
func (s *Server) GetSummaries(ctx context.Context, req *pb.GetSummariesRequest) (*pb.GetSummariesResponse, error) {
	if req.GetRunId() == "" {
		return nil, status.Error(codes.InvalidArgument, "run_id is required")
	}
	ids := req.GetTrajectoryIds()
	keys := req.GetSampleKeys()
	if len(ids)+len(keys) > maxSummaryLookups {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d trajectory ids and sample keys per call", maxSummaryLookups)
	}
	if ids == nil {
		ids = []string{}
	}
	if keys == nil {
		keys = []string{}
	}
	statuses := make([]int16, 0, len(req.GetStatuses()))
	for _, st := range req.GetStatuses() {
		statuses = append(statuses, int16(st))
	}
	resp := &pb.GetSummariesResponse{}
	rows, err := s.pool.Query(ctx, `
		SELECT `+summaryColumns(req.GetIncludeExtra())+` FROM trajectories
		WHERE run_id = $1 AND (trajectory_id = ANY($2::text[]) OR (sample_key <> '' AND sample_key = ANY($3::text[])))
			AND (cardinality($4::smallint[]) = 0 OR status = ANY($4::smallint[]))
		ORDER BY create_time, trajectory_id`, req.GetRunId(), ids, keys, statuses)
	if err != nil {
		return nil, toStatus(err)
	}
	defer rows.Close()
	foundIDs := map[string]bool{}
	foundKeys := map[string]bool{}
	for rows.Next() {
		rec, err := scanRecord(rows)
		if err != nil {
			return nil, toStatus(err)
		}
		foundIDs[rec.summary.TrajectoryId] = true
		foundKeys[rec.summary.SampleKey] = true
		resp.Summaries = append(resp.Summaries, rec.summary)
	}
	if err := rows.Err(); err != nil {
		return nil, toStatus(err)
	}
	if err := loadCheckpoints(ctx, s.pool, req.GetRunId(), resp.Summaries); err != nil {
		return nil, toStatus(err)
	}
	// Each id or key that matched nothing is reported once.
	for _, id := range ids {
		if id != "" && !foundIDs[id] {
			foundIDs[id] = true
			resp.MissingTrajectoryIds = append(resp.MissingTrajectoryIds, id)
		}
	}
	for _, key := range keys {
		if key != "" && !foundKeys[key] {
			foundKeys[key] = true
			resp.MissingSampleKeys = append(resp.MissingSampleKeys, key)
		}
	}
	return resp, nil
}

// ListTrajectories implements pb.TrajectoryStoreServer.
func (s *Server) ListTrajectories(ctx context.Context, req *pb.ListTrajectoriesRequest) (*pb.ListTrajectoriesResponse, error) {
	if req.GetRunId() == "" {
		return nil, status.Error(codes.InvalidArgument, "run_id is required")
	}
	pageSize := int(req.GetPageSize())
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}

	where := []string{"run_id = $1"}
	args := []any{req.GetRunId()}
	add := func(cond string, arg any) {
		args = append(args, arg)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if req.GetTaskId() != "" {
		add("task_id = $%d", req.GetTaskId())
	}
	if req.GetGroupId() != "" {
		add("group_id = $%d", req.GetGroupId())
	}
	if len(req.GetStatuses()) > 0 {
		statuses := make([]int16, 0, len(req.GetStatuses()))
		for _, st := range req.GetStatuses() {
			statuses = append(statuses, int16(st))
		}
		add("status = ANY($%d::smallint[])", statuses)
	}
	if len(req.GetLabels()) > 0 {
		labelJSON, err := json.Marshal(req.GetLabels())
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "labels: %v", err)
		}
		add("labels @> $%d::jsonb", string(labelJSON))
	}
	if req.GetPageToken() != "" {
		// The page token is the last trajectory id of the previous page.
		add("trajectory_id > $%d", req.GetPageToken())
	}
	args = append(args, pageSize+1)
	query := `SELECT ` + summaryColumns(false) + ` FROM trajectories WHERE ` + strings.Join(where, " AND ") +
		fmt.Sprintf(" ORDER BY trajectory_id LIMIT $%d", len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, toStatus(err)
	}
	defer rows.Close()
	resp := &pb.ListTrajectoriesResponse{}
	for rows.Next() {
		rec, err := scanRecord(rows)
		if err != nil {
			return nil, toStatus(err)
		}
		resp.Summaries = append(resp.Summaries, rec.summary)
	}
	if err := rows.Err(); err != nil {
		return nil, toStatus(err)
	}
	if len(resp.Summaries) > pageSize {
		resp.Summaries = resp.Summaries[:pageSize]
		resp.NextPageToken = resp.Summaries[pageSize-1].TrajectoryId
	}
	if err := loadCheckpoints(ctx, s.pool, req.GetRunId(), resp.Summaries); err != nil {
		return nil, toStatus(err)
	}
	return resp, nil
}
