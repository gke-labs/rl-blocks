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

package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// schemaLockKey serializes schema setup between store replicas that start at
// the same time.
const schemaLockKey int64 = 0x726c626c6f636b73 // "rlblocks"

// schemaVersion names the layout of the tables below. It changes whenever
// the tables or the meaning of what they hold change. There are no
// migrations: a backend that finds another version refuses to start.
const schemaVersion = 1

// ErrSchemaMismatch means the PostgreSQL schema holds tables from another
// version of the store. Trying again cannot help. The schema must be
// dropped, or the store pointed at an empty one.
var ErrSchemaMismatch = errors.New("the tables are from another version of the store")

// schemaStatements create the tables. They run only in a schema that holds
// none of them.
var schemaStatements = []string{
	// One row per trajectory: the fields that queries filter and order on,
	// and two opaque values that belong to the server core. The ids compare
	// by their bytes, which is the order the specification gives trajectory
	// ids, whatever the collation of the database.
	`CREATE TABLE trajectories (
		run_id        text COLLATE "C" NOT NULL,
		trajectory_id text COLLATE "C" NOT NULL,
		sample_key    text NOT NULL,
		task_id       text NOT NULL,
		group_id      text NOT NULL,
		labels        jsonb NOT NULL,
		status        smallint NOT NULL,
		create_time   timestamptz NOT NULL,
		blob          bytea NOT NULL,
		extra         bytea,
		PRIMARY KEY (run_id, trajectory_id)
	)`,
	`CREATE INDEX trajectories_sample_key ON trajectories (run_id, sample_key) WHERE sample_key <> ''`,
	`CREATE INDEX trajectories_group ON trajectories (run_id, group_id) WHERE group_id <> ''`,
	`CREATE INDEX trajectories_task ON trajectories (run_id, task_id) WHERE task_id <> ''`,
	// One row per turn. payload is opaque.
	`CREATE TABLE turns (
		run_id        text NOT NULL,
		trajectory_id text NOT NULL,
		turn_index    integer NOT NULL,
		payload       bytea NOT NULL,
		PRIMARY KEY (run_id, trajectory_id, turn_index)
	)`,
	// One row per snapshot reference.
	`CREATE TABLE checkpoints (
		run_id        text NOT NULL,
		trajectory_id text NOT NULL,
		num_turns     integer NOT NULL,
		reference     text NOT NULL,
		create_time   timestamptz NOT NULL,
		PRIMARY KEY (run_id, trajectory_id, num_turns)
	)`,
	// One row: the version of this layout.
	`CREATE TABLE schema_version (version integer NOT NULL)`,
}

// ensureSchema creates the PostgreSQL schema and its tables when the schema
// holds none of them, and otherwise checks that they are of this version.
// It holds an advisory lock so that replicas starting together do not race.
func ensureSchema(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", schemaLockKey); err != nil {
		return fmt.Errorf("take schema lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", schemaLockKey)
	}()

	if _, err := conn.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{schema}.Sanitize()); err != nil {
		return fmt.Errorf("create schema %q: %w", schema, err)
	}
	// The connection's search path is the schema, so the names resolve there.
	var trajectories, turns, checkpoints, hasVersion bool
	err = conn.QueryRow(ctx, `SELECT to_regclass('trajectories') IS NOT NULL, to_regclass('turns') IS NOT NULL,
		to_regclass('checkpoints') IS NOT NULL, to_regclass('schema_version') IS NOT NULL`).
		Scan(&trajectories, &turns, &checkpoints, &hasVersion)
	if err != nil {
		return fmt.Errorf("look for existing tables: %w", err)
	}
	if !trajectories && !turns && !checkpoints && !hasVersion {
		// All or nothing, so that a start that is cut short leaves no tables
		// without a version.
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			for _, stmt := range schemaStatements {
				if _, err := tx.Exec(ctx, stmt); err != nil {
					return fmt.Errorf("create tables: %w", err)
				}
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_version (version) VALUES ($1)`, schemaVersion)
			return err
		})
	}
	found := "no version"
	if hasVersion {
		var version *int32
		if err := conn.QueryRow(ctx, `SELECT max(version) FROM schema_version`).Scan(&version); err != nil {
			return fmt.Errorf("read the schema version: %w", err)
		}
		switch {
		case version == nil:
		case *version != schemaVersion:
			found = fmt.Sprintf("version %d", *version)
		case trajectories && turns && checkpoints:
			return nil
		default:
			found = fmt.Sprintf("version %d but not all of its tables", *version)
		}
	}
	return fmt.Errorf("%w: schema %q holds tables with %s and this build uses version %d. There are no migrations: drop the schema, or point the store at an empty one",
		ErrSchemaMismatch, schema, found, schemaVersion)
}
