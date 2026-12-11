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

// Package memory is a backend of the Trajectory Store server core that keeps
// everything in the process. Nothing survives a restart, so a store built on
// it conforms to the core profile only. It is meant for tests and small
// setups, and it is the shortest complete backend to read.
package memory

import (
	"bytes"
	"context"
	"encoding/base64"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/server"
)

// Backend implements server.Backend.
type Backend struct {
	// mu guards everything. One lock for all trajectories is more than the
	// interface asks for, and it keeps every operation trivially atomic.
	mu           sync.Mutex
	trajectories map[server.Key]*trajectory
}

// trajectory is everything stored under one key.
type trajectory struct {
	record      server.Record // without Details and Checkpoints
	details     []byte
	turns       [][]byte
	checkpoints []server.Checkpoint // in order of NumTurns
}

// New returns an empty backend.
func New() *Backend {
	return &Backend{trajectories: map[server.Key]*trajectory{}}
}

// Ping implements server.Backend.
func (b *Backend) Ping(context.Context) error { return nil }

// Close implements server.Backend.
func (b *Backend) Close() {}

// read returns a copy of what is stored, so that neither side can change the
// other's data afterwards.
func (t *trajectory) read(withDetails bool) *server.Record {
	rec := t.record
	rec.Labels = maps.Clone(t.record.Labels)
	rec.Blob = bytes.Clone(t.record.Blob)
	rec.Checkpoints = slices.Clone(t.checkpoints)
	if withDetails {
		rec.Details = bytes.Clone(t.details)
	}
	return &rec
}

// tx implements server.Tx. It collects the changes, and Update applies them
// only when the callback succeeds.
type tx struct {
	record  *server.Record
	details []byte   // as stored before the update
	turns   [][]byte // as stored before the update
	changes []func(t *trajectory)
}

func (x *tx) Record() *server.Record { return x.record }

func (x *tx) Details() ([]byte, error) { return bytes.Clone(x.details), nil }

func (x *tx) Turns(from, to int32) ([][]byte, error) {
	var out [][]byte
	for i := max(from, 0); i < to && int(i) < len(x.turns); i++ {
		out = append(out, bytes.Clone(x.turns[i]))
	}
	return out, nil
}

func (x *tx) Put(rec *server.Record) {
	stored := *rec
	stored.Labels = maps.Clone(rec.Labels)
	stored.Blob = bytes.Clone(rec.Blob)
	stored.Details, stored.Checkpoints = nil, nil
	x.changes = append(x.changes, func(t *trajectory) { t.record = stored })
}

func (x *tx) SetDetails(details []byte) {
	details = bytes.Clone(details)
	x.changes = append(x.changes, func(t *trajectory) { t.details = details })
}

func (x *tx) PutTurn(index int32, payload []byte) {
	payload = bytes.Clone(payload)
	x.changes = append(x.changes, func(t *trajectory) {
		for len(t.turns) <= int(index) {
			t.turns = append(t.turns, nil)
		}
		t.turns[index] = payload
	})
}

func (x *tx) DeleteTurnsFrom(index int32) {
	x.changes = append(x.changes, func(t *trajectory) {
		if int(index) < len(t.turns) {
			t.turns = t.turns[:max(index, 0)]
		}
	})
}

func (x *tx) PutCheckpoint(numTurns int32, reference string, createTime time.Time) {
	cp := server.Checkpoint{NumTurns: numTurns, Reference: reference, CreateTime: createTime}
	x.changes = append(x.changes, func(t *trajectory) {
		i := sort.Search(len(t.checkpoints), func(i int) bool { return t.checkpoints[i].NumTurns >= numTurns })
		if i < len(t.checkpoints) && t.checkpoints[i].NumTurns == numTurns {
			t.checkpoints[i] = cp
		} else {
			t.checkpoints = slices.Insert(t.checkpoints, i, cp)
		}
	})
}

func (x *tx) DeleteCheckpointsFrom(numTurns int32) {
	x.changes = append(x.changes, func(t *trajectory) {
		i := sort.Search(len(t.checkpoints), func(i int) bool { return t.checkpoints[i].NumTurns >= numTurns })
		t.checkpoints = t.checkpoints[:i]
	})
}

// Update implements server.Backend.
func (b *Backend) Update(_ context.Context, key server.Key, fn func(server.Tx) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.trajectories[key]
	x := &tx{}
	if t != nil {
		x.record, x.details, x.turns = t.read(false), t.details, t.turns
	}
	if err := fn(x); err != nil {
		return err
	}
	if len(x.changes) == 0 {
		return nil
	}
	if t == nil {
		t = &trajectory{}
		b.trajectories[key] = t
	}
	for _, change := range x.changes {
		change(t)
	}
	return nil
}

// Get implements server.Backend.
func (b *Backend) Get(_ context.Context, key server.Key, withDetails bool) (*server.Record, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.trajectories[key]
	if t == nil {
		return nil, server.ErrNotFound
	}
	return t.read(withDetails), nil
}

func hasStatus(statuses []int32, st int32) bool {
	return len(statuses) == 0 || slices.Contains(statuses, st)
}

// size is the bytes that a record of this trajectory carries, as the budgets
// of Find and List count them.
func (t *trajectory) size(withDetails bool) int64 {
	rec := &t.record
	n := len(rec.RunID) + len(rec.TrajectoryID) + len(rec.SampleKey) + len(rec.TaskID) + len(rec.GroupID) + len(rec.Blob)
	for k, v := range rec.Labels {
		n += len(k) + len(v)
	}
	for _, cp := range t.checkpoints {
		n += len(cp.Reference) + 16
	}
	if withDetails {
		n += len(t.details)
	}
	return int64(n)
}

// Find implements server.Backend.
func (b *Backend) Find(_ context.Context, runID string, q server.Query) ([]*server.Record, error) {
	// Sets, built before the lock is taken, so that the scan under the lock
	// costs one lookup per trajectory however many ids the query holds.
	ids := make(map[string]bool, len(q.IDs))
	for _, id := range q.IDs {
		ids[id] = true
	}
	keys := make(map[string]bool, len(q.SampleKeys))
	for _, key := range q.SampleKeys {
		keys[key] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var (
		found []*trajectory
		total int64
	)
	for key, t := range b.trajectories {
		byID := ids[key.TrajectoryID]
		byKey := t.record.SampleKey != "" && keys[t.record.SampleKey]
		if key.RunID == runID && (byID || byKey) && hasStatus(q.Statuses, t.record.Status) {
			found = append(found, t)
			total += t.size(q.WithDetails)
		}
	}
	// Refused before anything is copied.
	if total > q.MaxBytes {
		return nil, server.ErrTooLarge
	}
	recs := make([]*server.Record, 0, len(found))
	for _, t := range found {
		recs = append(recs, t.read(q.WithDetails))
	}
	sort.Slice(recs, func(i, j int) bool {
		if !recs[i].CreateTime.Equal(recs[j].CreateTime) {
			return recs[i].CreateTime.Before(recs[j].CreateTime)
		}
		return recs[i].TrajectoryID < recs[j].TrajectoryID
	})
	return recs, nil
}

// The cursor of List is the last trajectory id of the previous page, encoded
// so that callers do not take it for an id.
const cursorPrefix = "v1."

func decodeCursor(cursor string) (string, error) {
	encoded, ok := strings.CutPrefix(cursor, cursorPrefix)
	lastID, err := base64.RawURLEncoding.DecodeString(encoded)
	// An id is never empty and is valid UTF-8 without NUL, so nothing else
	// is a cursor that this backend issued.
	if !ok || err != nil || len(lastID) == 0 || !utf8.Valid(lastID) || bytes.IndexByte(lastID, 0) >= 0 {
		return "", server.ErrBadCursor
	}
	return string(lastID), nil
}

// List implements server.Backend. It returns records in order of the bytes
// of the trajectory id.
func (b *Backend) List(_ context.Context, runID string, f server.Filter, cursor string, limit int, maxBytes int64) ([]*server.Record, string, error) {
	after := ""
	if cursor != "" {
		var err error
		if after, err = decodeCursor(cursor); err != nil {
			return nil, "", err
		}
	}
	matches := func(rec *server.Record) bool {
		if rec.RunID != runID || rec.TrajectoryID <= after || !hasStatus(f.Statuses, rec.Status) {
			return false
		}
		if (f.TaskID != "" && rec.TaskID != f.TaskID) || (f.GroupID != "" && rec.GroupID != f.GroupID) {
			return false
		}
		for k, v := range f.Labels {
			if got, ok := rec.Labels[k]; !ok || got != v {
				return false
			}
		}
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var found []*trajectory
	for _, t := range b.trajectories {
		if matches(&t.record) {
			found = append(found, t)
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].record.TrajectoryID < found[j].record.TrajectoryID })
	// Records are copied only while the page has room, in count and in bytes.
	var (
		recs  []*server.Record
		total int64
	)
	for _, t := range found {
		if len(recs) == limit || total > maxBytes {
			return recs, cursorPrefix + base64.RawURLEncoding.EncodeToString([]byte(recs[len(recs)-1].TrajectoryID)), nil
		}
		recs = append(recs, t.read(false))
		total += t.size(false)
	}
	return recs, "", nil
}

// Turns implements server.Backend.
func (b *Backend) Turns(_ context.Context, key server.Key, from int32, maxTurns int, maxBytes int64) ([][]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.trajectories[key]
	if t == nil {
		return nil, nil
	}
	var (
		out   [][]byte
		total int64
	)
	for i := int(max(from, 0)); i < len(t.turns) && len(out) < maxTurns; i++ {
		out = append(out, bytes.Clone(t.turns[i]))
		if total += int64(len(t.turns[i])); total > maxBytes {
			break
		}
	}
	return out, nil
}
