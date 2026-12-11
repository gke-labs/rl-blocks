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

// Package postgres is a backend of the Trajectory Store server core that
// keeps trajectories in PostgreSQL.
package postgres

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/server"
)

// DefaultSchema is the PostgreSQL schema the backend keeps its tables in.
const DefaultSchema = "rl_blocks"

// Backend implements server.Backend.
type Backend struct {
	pool *pgxpool.Pool
}

// Open connects to PostgreSQL, creates the schema and tables when there are
// none and returns a ready backend. It returns an error that wraps
// ErrSchemaMismatch when the tables it finds are from another version. The
// caller owns Close.
func Open(ctx context.Context, postgresURL, schema string) (*Backend, error) {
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
	return &Backend{pool: pool}, nil
}

// Close implements server.Backend.
func (b *Backend) Close() { b.pool.Close() }

// Ping implements server.Backend.
func (b *Backend) Ping(ctx context.Context) error { return b.pool.Ping(ctx) }

// mapError turns a PostgreSQL error into what the server core expects from a
// backend.
func mapError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// The caller went away or ran out of time. The core reports which.
		return err
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case strings.HasPrefix(pgErr.Code, "08"), strings.HasPrefix(pgErr.Code, "40"), strings.HasPrefix(pgErr.Code, "53"), strings.HasPrefix(pgErr.Code, "57"):
			// Connection loss, a serialization failure or deadlock, out of
			// resources, or shutdown. A retry may get past each of them.
			return server.Unavailable(err)
		default:
			// Everything else, including data that the database rejects. The
			// core checks every input before it calls the backend, so
			// rejected data is a fault of the store and not of the caller.
			return fmt.Errorf("%s (%s)", pgErr.Message, pgErr.Code)
		}
	}
	// Anything else did not come from the database itself, and is most often
	// a failure to reach it. It is reported as retryable: treating an outage
	// as permanent would drop turns, while retrying a permanent error only
	// costs the caller its retries.
	return server.Unavailable(err)
}

// noDetails and storedDetails are what recordColumns takes for the details.
// They can be large, so they are read only when the caller asked for them.
const (
	noDetails     = "NULL::bytea"
	storedDetails = "t.details"
)

func detailsColumn(with bool) string {
	if with {
		return storedDetails
	}
	return noDetails
}

// recordColumns lists what scanRecord reads from "trajectories t", with the
// given expression for the details. The checkpoints come along as three
// arrays, which saves a second query.
func recordColumns(details string) string {
	const checkpoint = `ARRAY(SELECT c.%s FROM checkpoints c
		WHERE c.run_id = t.run_id AND c.trajectory_id = t.trajectory_id ORDER BY c.num_turns)`
	return `t.run_id, t.trajectory_id, t.sample_key, t.task_id, t.group_id, t.labels::text, t.status, t.create_time, t.blob, ` +
		details + `, ` + fmt.Sprintf(checkpoint, "num_turns") + `, ` + fmt.Sprintf(checkpoint, "reference") + `, ` +
		fmt.Sprintf(checkpoint, "create_time")
}

type scanner interface {
	Scan(dest ...any) error
}

// scanRecord reads the columns of recordColumns, and then any that the query
// added after them into more.
func scanRecord(row scanner, more ...any) (*server.Record, error) {
	var (
		rec      server.Record
		labels   string
		st       int16
		numTurns []int32
		refs     []string
		times    []time.Time
	)
	dest := append([]any{&rec.RunID, &rec.TrajectoryID, &rec.SampleKey, &rec.TaskID, &rec.GroupID, &labels, &st,
		&rec.CreateTime, &rec.Blob, &rec.Details, &numTurns, &refs, &times}, more...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(labels), &rec.Labels); err != nil {
		return nil, status.Errorf(codes.DataLoss, "stored labels cannot be decoded: %v", err)
	}
	rec.Status = int32(st)
	for i := range numTurns {
		rec.Checkpoints = append(rec.Checkpoints, server.Checkpoint{NumTurns: numTurns[i], Reference: refs[i], CreateTime: times[i]})
	}
	return &rec, nil
}

func scanRecords(rows pgx.Rows, more ...any) ([]*server.Record, error) {
	defer rows.Close()
	var recs []*server.Record
	for rows.Next() {
		rec, err := scanRecord(rows, more...)
		if err != nil {
			return nil, err
		}
		recs = append(recs, rec)
	}
	return recs, rows.Err()
}

func statusArray(statuses []int32) []int16 {
	out := make([]int16, 0, len(statuses))
	for _, st := range statuses {
		out = append(out, int16(st))
	}
	return out
}

// errCreateConflict means another transaction created the trajectory between
// the read and the insert of this one.
var errCreateConflict = errors.New("trajectory was created concurrently")

// fnError carries the error of an Update callback out of the transaction,
// apart from the database's own errors.
type fnError struct{ err error }

func (e *fnError) Error() string { return e.err.Error() }

// tx implements server.Tx. It collects the changes, and Update applies them
// after the callback returns.
type tx struct {
	ctx  context.Context
	dbtx pgx.Tx
	key  server.Key
	rec  *server.Record
	put  *server.Record
	ops  []statement
}

// Details reads inside the transaction that holds the trajectory's row lock.
func (t *tx) Details() ([]byte, error) {
	var details []byte
	err := t.dbtx.QueryRow(t.ctx, `SELECT details FROM trajectories WHERE run_id = $1 AND trajectory_id = $2`,
		t.key.RunID, t.key.TrajectoryID).Scan(&details)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	// The error goes back to the caller through the callback, so it is
	// mapped here: a lost connection must reach the caller as one to retry.
	return details, mapError(err)
}

// Turns reads inside the transaction that holds the trajectory's row lock.
// Nothing the callback changed has been sent yet, so it sees what is stored.
// One query returns the whole range.
func (t *tx) Turns(from, to int32) ([][]byte, error) {
	rows, err := t.dbtx.Query(t.ctx, `SELECT payload FROM turns
		WHERE run_id = $1 AND trajectory_id = $2 AND turn_index >= $3 AND turn_index < $4 ORDER BY turn_index`,
		t.key.RunID, t.key.TrajectoryID, from, to)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var turns [][]byte
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, mapError(err)
		}
		turns = append(turns, payload)
	}
	return turns, mapError(rows.Err())
}

type statement struct {
	sql  string
	args []any
}

func (t *tx) Record() *server.Record { return t.rec }

// Put copies the record, so that it holds what the callback gave at this
// call whatever the callback does to the record afterwards.
func (t *tx) Put(rec *server.Record) {
	put := *rec
	put.Labels = maps.Clone(rec.Labels)
	put.Blob = bytes.Clone(rec.Blob)
	t.put = &put
}

// exec queues a statement whose first two parameters are the trajectory's key.
func (t *tx) exec(sql string, args ...any) {
	t.ops = append(t.ops, statement{sql: sql, args: append([]any{t.key.RunID, t.key.TrajectoryID}, args...)})
}

func (t *tx) SetDetails(details []byte) {
	t.exec(`UPDATE trajectories SET details = $3 WHERE run_id = $1 AND trajectory_id = $2`, details)
}

func (t *tx) PutTurn(index int32, payload []byte) {
	t.exec(`INSERT INTO turns (run_id, trajectory_id, turn_index, payload) VALUES ($1, $2, $3, $4)
		ON CONFLICT (run_id, trajectory_id, turn_index) DO UPDATE SET payload = EXCLUDED.payload`, index, payload)
}

func (t *tx) DeleteTurnsFrom(index int32) {
	t.exec(`DELETE FROM turns WHERE run_id = $1 AND trajectory_id = $2 AND turn_index >= $3`, index)
}

func (t *tx) PutCheckpoint(numTurns int32, reference string, createTime time.Time) {
	t.exec(`INSERT INTO checkpoints (run_id, trajectory_id, num_turns, reference, create_time) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (run_id, trajectory_id, num_turns) DO UPDATE SET
			reference = EXCLUDED.reference, create_time = EXCLUDED.create_time`, numTurns, reference, createTime)
}

func (t *tx) DeleteCheckpointsFrom(numTurns int32) {
	t.exec(`DELETE FROM checkpoints WHERE run_id = $1 AND trajectory_id = $2 AND num_turns >= $3`, numTurns)
}

// Update implements server.Backend. The row lock taken by the first read
// makes updates of one trajectory wait for each other.
func (b *Backend) Update(ctx context.Context, key server.Key, fn func(server.Tx) error) error {
	for attempt := 0; ; attempt++ {
		err := pgx.BeginFunc(ctx, b.pool, func(dbtx pgx.Tx) error {
			return update(ctx, dbtx, key, fn)
		})
		var fromFn *fnError
		switch {
		case errors.As(err, &fromFn):
			return fromFn.err
		case errors.Is(err, errCreateConflict) && attempt < 3:
			// The trajectory exists now. The next attempt locks its row.
			continue
		}
		return mapError(err)
	}
}

// lockRecord reads a trajectory and locks its row until the transaction
// ends. It returns nil when the trajectory does not exist.
func lockRecord(ctx context.Context, dbtx pgx.Tx, key server.Key) (*server.Record, error) {
	// The checkpoints are read by a second statement, sent along with the
	// first. A statement that waited for the row lock still sees other
	// tables as they were when it started, so checkpoints read by the
	// locking statement itself could be out of date.
	batch := &pgx.Batch{}
	batch.Queue(`SELECT `+recordColumns(noDetails)+`
		FROM trajectories t WHERE t.run_id = $1 AND t.trajectory_id = $2 FOR UPDATE OF t`, key.RunID, key.TrajectoryID)
	batch.Queue(`SELECT num_turns, reference, create_time FROM checkpoints
		WHERE run_id = $1 AND trajectory_id = $2 ORDER BY num_turns`, key.RunID, key.TrajectoryID)
	results := dbtx.SendBatch(ctx, batch)
	defer results.Close()
	rec, err := scanRecord(results.QueryRow())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, results.Close()
	}
	if err != nil {
		return nil, err
	}
	rows, err := results.Query()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rec.Checkpoints = nil
	for rows.Next() {
		var cp server.Checkpoint
		if err := rows.Scan(&cp.NumTurns, &cp.Reference, &cp.CreateTime); err != nil {
			return nil, err
		}
		rec.Checkpoints = append(rec.Checkpoints, cp)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return rec, results.Close()
}

func update(ctx context.Context, dbtx pgx.Tx, key server.Key, fn func(server.Tx) error) error {
	rec, err := lockRecord(ctx, dbtx, key)
	if err != nil {
		return err
	}
	t := &tx{ctx: ctx, dbtx: dbtx, key: key, rec: rec}
	if err := fn(t); err != nil {
		return &fnError{err: err}
	}
	// Everything the callback changed goes to the database in one round trip.
	batch := &pgx.Batch{}
	if put := t.put; put != nil {
		labels := put.Labels
		if labels == nil {
			labels = map[string]string{}
		}
		labelJSON, err := json.Marshal(labels)
		if err != nil {
			return fmt.Errorf("encode labels: %w", err)
		}
		// The last parameter says whether the row existed, and so is locked.
		// A row that did not exist cannot be locked, and two transactions may
		// both get here for a new trajectory. The second insert waits for the
		// first to commit and then affects no row, and Update starts over.
		batch.Queue(`
			INSERT INTO trajectories (run_id, trajectory_id, sample_key, task_id, group_id, labels, status, create_time, blob)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9)
			ON CONFLICT (run_id, trajectory_id) DO UPDATE SET
				sample_key = EXCLUDED.sample_key, task_id = EXCLUDED.task_id, group_id = EXCLUDED.group_id,
				labels = EXCLUDED.labels, status = EXCLUDED.status, create_time = EXCLUDED.create_time, blob = EXCLUDED.blob
			WHERE $10::boolean`,
			key.RunID, key.TrajectoryID, put.SampleKey, put.TaskID, put.GroupID, string(labelJSON), int16(put.Status),
			put.CreateTime, put.Blob, rec != nil)
	}
	for _, op := range t.ops {
		batch.Queue(op.sql, op.args...)
	}
	if batch.Len() == 0 {
		return nil
	}
	results := dbtx.SendBatch(ctx, batch)
	defer results.Close()
	for i := 0; i < batch.Len(); i++ {
		tag, err := results.Exec()
		if err != nil {
			return err
		}
		if i == 0 && t.put != nil && tag.RowsAffected() == 0 {
			return errCreateConflict
		}
	}
	return results.Close()
}

// Get implements server.Backend.
func (b *Backend) Get(ctx context.Context, key server.Key, withDetails bool) (*server.Record, error) {
	rec, err := scanRecord(b.pool.QueryRow(ctx, `SELECT `+recordColumns(detailsColumn(withDetails))+`
		FROM trajectories t WHERE t.run_id = $1 AND t.trajectory_id = $2`, key.RunID, key.TrajectoryID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, server.ErrNotFound
	}
	return rec, mapError(err)
}

// recordSize is the SQL for the bytes that a record of "trajectories t"
// carries, as the budgets of Find and List count them. It reads lengths
// only: the size of a large value is known without fetching the value.
func recordSize(withDetails bool) string {
	size := `octet_length(t.run_id) + octet_length(t.trajectory_id) + octet_length(t.sample_key) + octet_length(t.task_id)
		+ octet_length(t.group_id) + octet_length(t.labels::text) + octet_length(t.blob)
		+ coalesce((SELECT sum(octet_length(c.reference) + 16) FROM checkpoints c
			WHERE c.run_id = t.run_id AND c.trajectory_id = t.trajectory_id), 0)`
	if withDetails {
		size += ` + coalesce(octet_length(t.details), 0)`
	}
	return `(` + size + `)::bigint`
}

// Find implements server.Backend.
func (b *Backend) Find(ctx context.Context, runID string, q server.Query) ([]*server.Record, error) {
	// pgx sends a nil slice as NULL, which matches nothing and makes
	// cardinality NULL. Empty arrays behave as intended.
	args := []any{runID, append([]string{}, q.IDs...), append([]string{}, q.SampleKeys...), statusArray(q.Statuses)}
	const match = `t.run_id = $1 AND (t.trajectory_id = ANY($2::text[]) OR (t.sample_key <> '' AND t.sample_key = ANY($3::text[])))
		AND (cardinality($4::smallint[]) = 0 OR t.status = ANY($4::smallint[]))`
	total := `SELECT coalesce(sum(` + recordSize(q.WithDetails) + `), 0)::bigint FROM trajectories t WHERE ` + match
	// The two statements run in one transaction that reads one snapshot, so
	// the total is that of the very records the second one returns. The
	// second returns no record at all when they are over the budget.
	var (
		size int64
		recs []*server.Record
	)
	snapshot := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := pgx.BeginTxFunc(ctx, b.pool, snapshot, func(dbtx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(total, args...)
		batch.Queue(`SELECT `+recordColumns(detailsColumn(q.WithDetails))+` FROM trajectories t
			WHERE `+match+` AND (`+total+`) <= $5::bigint
			ORDER BY t.create_time, t.trajectory_id COLLATE "C"`, append(args[:len(args):len(args)], q.MaxBytes)...)
		results := dbtx.SendBatch(ctx, batch)
		defer results.Close()
		if err := results.QueryRow().Scan(&size); err != nil {
			return err
		}
		rows, err := results.Query()
		if err != nil {
			return err
		}
		if recs, err = scanRecords(rows); err != nil {
			return err
		}
		return results.Close()
	})
	if err != nil {
		return nil, mapError(err)
	}
	if size > q.MaxBytes {
		return nil, server.ErrTooLarge
	}
	return recs, nil
}

// The cursor of List is the last trajectory id of the previous page, encoded
// so that callers do not take it for an id.
const cursorPrefix = "v1."

func encodeCursor(lastID string) string {
	return cursorPrefix + base64.RawURLEncoding.EncodeToString([]byte(lastID))
}

func decodeCursor(cursor string) (string, error) {
	encoded, ok := strings.CutPrefix(cursor, cursorPrefix)
	lastID, err := base64.RawURLEncoding.DecodeString(encoded)
	// An id is never empty and is valid UTF-8 without NUL, so nothing else
	// is a cursor that this backend issued. PostgreSQL would also refuse it
	// as text.
	if !ok || err != nil || len(lastID) == 0 || !utf8.Valid(lastID) || bytes.IndexByte(lastID, 0) >= 0 {
		return "", server.ErrBadCursor
	}
	return string(lastID), nil
}

// List implements server.Backend. It returns records in order of the bytes
// of the trajectory id.
func (b *Backend) List(ctx context.Context, runID string, f server.Filter, cursor string, limit int, maxBytes int64) ([]*server.Record, string, error) {
	where := []string{"t.run_id = $1"}
	args := []any{runID}
	add := func(cond string, arg any) {
		args = append(args, arg)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.TaskID != "" {
		add("t.task_id = $%d", f.TaskID)
	}
	if f.GroupID != "" {
		add("t.group_id = $%d", f.GroupID)
	}
	if len(f.Statuses) > 0 {
		add("t.status = ANY($%d::smallint[])", statusArray(f.Statuses))
	}
	if len(f.Labels) > 0 {
		labelJSON, err := json.Marshal(f.Labels)
		if err != nil {
			return nil, "", fmt.Errorf("encode labels: %w", err)
		}
		add("t.labels @> $%d::jsonb", string(labelJSON))
	}
	if cursor != "" {
		lastID, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		add(`t.trajectory_id > $%d COLLATE "C"`, lastID)
	}
	// The page is chosen from ids and sizes alone: one more id than the
	// limit, which tells whether another page follows, and of those the ids
	// up to the one that takes the page past the budget. Only the records of
	// those ids are then read.
	args = append(args, limit+1, maxBytes)
	rows, err := b.pool.Query(ctx, fmt.Sprintf(`
		WITH page AS (
			SELECT s.run_id, s.trajectory_id, sum(s.size) OVER (ORDER BY s.trajectory_id COLLATE "C") - s.size AS bytes_before
			FROM (SELECT t.run_id, t.trajectory_id, %s AS size FROM trajectories t WHERE %s) s
			ORDER BY s.trajectory_id COLLATE "C" LIMIT $%d
		)
		SELECT %s, (SELECT count(*) FROM page)
		FROM page JOIN trajectories t ON t.run_id = page.run_id AND t.trajectory_id = page.trajectory_id
		WHERE page.bytes_before <= $%d::bigint
		ORDER BY t.trajectory_id COLLATE "C"`,
		recordSize(false), strings.Join(where, " AND "), len(args)-1, recordColumns(noDetails), len(args)), args...)
	if err != nil {
		return nil, "", mapError(err)
	}
	var chosen int64
	recs, err := scanRecords(rows, &chosen)
	if err != nil {
		return nil, "", mapError(err)
	}
	if len(recs) > limit {
		recs = recs[:limit]
	}
	next := ""
	if int64(len(recs)) < chosen {
		next = encodeCursor(recs[len(recs)-1].TrajectoryID)
	}
	return recs, next, nil
}

// Turns implements server.Backend.
func (b *Backend) Turns(ctx context.Context, key server.Key, from int32, maxTurns int, maxBytes int64) ([][]byte, error) {
	rows, err := b.pool.Query(ctx, `
		SELECT payload FROM (
			SELECT turn_index, payload,
				sum(octet_length(payload)) OVER (ORDER BY turn_index) - octet_length(payload) AS bytes_before
			FROM turns WHERE run_id = $1 AND trajectory_id = $2 AND turn_index >= $3
			ORDER BY turn_index LIMIT $4
		) batch WHERE bytes_before <= $5 ORDER BY turn_index`,
		key.RunID, key.TrajectoryID, from, maxTurns, maxBytes)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var turns [][]byte
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, mapError(err)
		}
		turns = append(turns, payload)
	}
	return turns, mapError(rows.Err())
}
