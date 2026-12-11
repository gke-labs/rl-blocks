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

// Package server implements the rules of the Trajectory Store specification
// on top of a Backend. A backend stores and returns data. Every rule of the
// specification lives in this package.
package server

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Key identifies one trajectory.
type Key struct {
	RunID        string
	TrajectoryID string
}

// Record is what a backend holds about a trajectory apart from its turns.
type Record struct {
	Key
	// Indexed fields. The backend filters and orders on these.
	SampleKey  string
	TaskID     string
	GroupID    string
	Labels     map[string]string
	Status     int32
	CreateTime time.Time
	// Blob is owned by the core. Store it and return it unchanged.
	Blob []byte
	// Details is owned by the core, and can be large. It is filled in only
	// by reads that ask for it.
	Details []byte
	// Checkpoints is filled in by every read, in order of NumTurns.
	Checkpoints []Checkpoint
}

// Checkpoint is a reference to a snapshot that matches the state after
// NumTurns turns.
type Checkpoint struct {
	NumTurns   int32
	Reference  string
	CreateTime time.Time
}

// Query selects records of one run for Find.
type Query struct {
	// IDs and SampleKeys hold no empty string. They may hold duplicates.
	IDs        []string
	SampleKeys []string
	Statuses   []int32 // empty means any status
	// WithDetails asks for the details of every record found.
	WithDetails bool
	// MaxBytes bounds the size of the records that Find may return in total.
	MaxBytes int64
}

// Filter selects records of one run for List. Every field that is set must match.
type Filter struct {
	TaskID   string
	GroupID  string
	Statuses []int32
	Labels   map[string]string // every one of these must be on the record
}

// Backend stores trajectories for the server core. It applies no rule of
// the specification.
//
// Who owns what is passed: a backend never changes what it is given, and
// keeps no reference to it after the call that received it returns. For a
// Tx that call is Update. To keep something longer, it copies. What a
// backend returns belongs to the caller, who may change it.
//
// Times are kept to the microsecond. The core produces none finer.
//
// Find and List take a budget in bytes, so that the core never holds more
// than it can send. The size of a record is what it carries: its ids and
// other indexed strings, its labels, its blob, its checkpoints, and its
// details when they are asked for. A backend works the size out from what
// it has stored, before it loads the record, and may round it up.
type Backend interface {
	// Update applies fn to one trajectory. What fn changes through tx takes
	// effect all together when Update returns nil, and is durable then.
	// Updates of one trajectory are serializable: each sees the full effect
	// of every Update that completed before it. A backend may run fn more
	// than once, for example after a conflict, so fn has no effects outside tx.
	// If fn returns an error, nothing is changed and Update returns it.
	// If Update returns any other error, the changes may or may not have been applied.
	Update(ctx context.Context, key Key, fn func(tx Tx) error) error

	// Get returns one record, or ErrNotFound.
	Get(ctx context.Context, key Key, withDetails bool) (*Record, error)

	// Find returns the records of a run whose trajectory id is in q.IDs or
	// whose non-empty sample key is in q.SampleKeys, limited to q.Statuses.
	// Each record once, ordered by CreateTime and then by the bytes of the
	// trajectory id. When those records add up to more than q.MaxBytes, Find
	// returns ErrTooLarge and loads none of them.
	Find(ctx context.Context, runID string, q Query) ([]*Record, error)

	// List returns up to limit records of a run that match f, and a cursor
	// for the records after them, or an empty cursor at the end. It also
	// ends the page after the record that takes its size past maxBytes, and
	// loads none beyond it. A page holds at least one record when any
	// matches. The order and the content of the cursor are the backend's
	// choice. A cursor that is not well-formed gives ErrBadCursor, whatever
	// the filter. A backend need not tell a well-formed cursor that it did
	// not issue from one that it did.
	List(ctx context.Context, runID string, f Filter, cursor string, limit int, maxBytes int64) (records []*Record, next string, err error)

	// Turns returns stored turns in index order, starting at index from. It
	// returns at most maxTurns, stops after the turn that takes the total
	// past maxBytes, and returns at least one turn when any remain. It
	// returns no turn and no error when none remain or the trajectory does
	// not exist.
	Turns(ctx context.Context, key Key, from int32, maxTurns int, maxBytes int64) ([][]byte, error)

	// Ping reports whether the storage is reachable.
	Ping(ctx context.Context) error
	// Close releases what the backend holds. No call follows it.
	Close()
}

// Tx is one trajectory during Update. Record, Details and Turns read what
// is stored.
// The other methods only record changes, which is why they return no error.
// The changes apply in the order of the calls when the callback returns
// nil. A callback that changes a trajectory that does not exist calls Put
// before anything else.
type Tx interface {
	// Record returns the stored record with its checkpoints and without its
	// details, or nil when the trajectory does not exist. It returns the
	// state from before the Update, whatever the callback has changed.
	Record() *Record
	// Details returns the stored details, as they were before the Update, or
	// nil when there are none. The core calls it only for a call that
	// changes them.
	Details() ([]byte, error)
	// Turns returns the stored payloads of the turns with an index from
	// from up to, and not including, to, in order of index, as they were
	// before the Update. It returns fewer when not all of them are stored.
	// The core calls it when a turn carries results, and when turns are
	// replaced or dropped.
	Turns(from, to int32) ([][]byte, error)
	// Put creates the record or replaces its indexed fields and blob.
	// Details and Checkpoints of the record are ignored.
	Put(rec *Record)
	// SetDetails replaces the details. Nil or empty clears them.
	SetDetails(details []byte)
	// PutTurn stores the turn at index, replacing one that is there.
	PutTurn(index int32, payload []byte)
	// DeleteTurnsFrom drops every turn at or after index.
	DeleteTurnsFrom(index int32)
	// PutCheckpoint stores the checkpoint for numTurns, replacing one that
	// is there.
	PutCheckpoint(numTurns int32, reference string, createTime time.Time)
	// DeleteCheckpointsFrom drops every checkpoint at or above numTurns.
	DeleteCheckpointsFrom(numTurns int32)
}

var (
	// ErrNotFound is what Get returns for a trajectory that does not exist.
	ErrNotFound = errors.New("trajectory not found")
	// ErrBadCursor is what List returns for a cursor that is not well-formed.
	ErrBadCursor = errors.New("not a well-formed cursor of this backend")
	// ErrTooLarge is what Find returns when the records found are larger
	// than Query.MaxBytes.
	ErrTooLarge = errors.New("the records found are larger than the limit")
)

// unavailableError marks a storage failure that a retry may get past.
type unavailableError struct{ err error }

func (e *unavailableError) Error() string { return e.err.Error() }
func (e *unavailableError) Unwrap() error { return e.err }

// GRPCStatus makes the error one that carries a status, which the core
// passes on to the caller.
func (e *unavailableError) GRPCStatus() *status.Status {
	return status.New(codes.Unavailable, "storage: "+e.err.Error())
}

// Unavailable wraps a backend error that means the storage cannot be reached
// right now, such as a lost connection or a timeout. The core reports it as
// UNAVAILABLE, which tells callers to retry.
func Unavailable(err error) error {
	if err == nil {
		return nil
	}
	return &unavailableError{err: err}
}
