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

package trajectorystore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// schemaLockKey serializes schema setup between store replicas that start at
// the same time.
const schemaLockKey int64 = 0x726c626c6f636b73 // "rlblocks"

// schemaStatements create the tables when they do not exist. Each statement
// is safe to repeat.
var schemaStatements = []string{
	// One row per trajectory. write_token is the fencing counter: it grows by
	// one on every OpenTrajectory, and turn writes must present its value.
	// revision grows whenever stored turns are replaced or dropped.
	`CREATE TABLE IF NOT EXISTS trajectories (
		run_id              text NOT NULL,
		trajectory_id       text NOT NULL,
		sample_key          text NOT NULL DEFAULT '',
		task_id             text NOT NULL DEFAULT '',
		group_id            text NOT NULL DEFAULT '',
		labels              jsonb NOT NULL DEFAULT '{}'::jsonb,
		status              smallint NOT NULL DEFAULT 1,
		score               double precision,
		outcome             text NOT NULL DEFAULT '',
		num_turns           integer NOT NULL DEFAULT 0,
		first_policy_version  text NOT NULL DEFAULT '',
		last_policy_version   text NOT NULL DEFAULT '',
		mixed_policy_versions boolean NOT NULL DEFAULT false,
		write_token         bigint NOT NULL DEFAULT 0,
		revision            bigint NOT NULL DEFAULT 0,
		extra               bytea,
		create_time         timestamptz NOT NULL DEFAULT now(),
		update_time         timestamptz NOT NULL DEFAULT now(),
		finish_time         timestamptz,
		PRIMARY KEY (run_id, trajectory_id)
	)`,
	`CREATE INDEX IF NOT EXISTS trajectories_sample_key ON trajectories (run_id, sample_key) WHERE sample_key <> ''`,
	`CREATE INDEX IF NOT EXISTS trajectories_group ON trajectories (run_id, group_id) WHERE group_id <> ''`,
	`CREATE INDEX IF NOT EXISTS trajectories_task ON trajectories (run_id, task_id) WHERE task_id <> ''`,
	// One row per turn. payload is the serialized Turn message.
	`CREATE TABLE IF NOT EXISTS turns (
		run_id         text NOT NULL,
		trajectory_id  text NOT NULL,
		turn_index     integer NOT NULL,
		policy_version text NOT NULL DEFAULT '',
		payload        bytea NOT NULL,
		create_time    timestamptz NOT NULL DEFAULT now(),
		PRIMARY KEY (run_id, trajectory_id, turn_index)
	)`,
	// One row per sandbox snapshot reference.
	`CREATE TABLE IF NOT EXISTS checkpoints (
		run_id        text NOT NULL,
		trajectory_id text NOT NULL,
		num_turns     integer NOT NULL,
		reference     text NOT NULL,
		create_time   timestamptz NOT NULL DEFAULT now(),
		PRIMARY KEY (run_id, trajectory_id, num_turns)
	)`,
}

// ensureSchema creates the PostgreSQL schema and tables. It holds an advisory
// lock so that replicas starting together do not race.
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
	for _, stmt := range schemaStatements {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
	}
	return nil
}
