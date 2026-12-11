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
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/server"
)

// PostgreSQL errors are mapped by kind, so that a caller can tell what to
// retry. The server core reports an error without a status as INTERNAL.
func TestMapError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want codes.Code
	}{
		// The core validates every input, so data that the database rejects
		// is a fault of the store. Without a status the core says INTERNAL.
		{"bad data", &pgconn.PgError{Code: "22021"}, codes.Unknown},
		{"constraint", &pgconn.PgError{Code: "23505"}, codes.Unknown},
		{"connection lost", &pgconn.PgError{Code: "08006"}, codes.Unavailable},
		{"out of resources", &pgconn.PgError{Code: "53300"}, codes.Unavailable},
		{"serialization failure", &pgconn.PgError{Code: "40001"}, codes.Unavailable},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, codes.Unavailable},
		{"shutting down", fmt.Errorf("exec: %w", &pgconn.PgError{Code: "57P01"}), codes.Unavailable},
		{"other database error", &pgconn.PgError{Code: "42P01"}, codes.Unknown},
		{"cannot connect", errors.New("dial tcp: connection refused"), codes.Unavailable},
		{"already a status", status.Error(codes.DataLoss, "x"), codes.DataLoss},
	} {
		if got := status.Code(mapError(tc.err)); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if mapError(nil) != nil {
		t.Error("no error was mapped to an error")
	}
	// The core tells a caller that gave up from an outage, so these pass as they are.
	for _, err := range []error{context.Canceled, fmt.Errorf("query: %w", context.DeadlineExceeded)} {
		if got := mapError(err); got != err {
			t.Errorf("%v was mapped to %v", err, got)
		}
	}
}

// A read inside an update that the storage fails reaches the core as an
// error to retry. The core passes the error of its callback on as it is, so
// the read must map it. A transaction that has ended stands in for a lost
// connection.
func TestReadsInsideUpdateMapErrors(t *testing.T) {
	url := os.Getenv("TEST_POSTGRES_URL")
	if url == "" {
		if os.Getenv("REQUIRE_POSTGRES") != "" {
			t.Fatal("TEST_POSTGRES_URL is not set and REQUIRE_POSTGRES is")
		}
		t.Skip("TEST_POSTGRES_URL is not set")
	}
	ctx := context.Background()
	backend, err := Open(ctx, url, "rl_blocks_test")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	dbtx, err := backend.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbtx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	ended := &tx{ctx: ctx, dbtx: dbtx, key: server.Key{RunID: "run", TrajectoryID: "a"}}
	if _, err := ended.Details(); status.Code(err) != codes.Unavailable {
		t.Errorf("Details on a failed transaction: got %v, want an error that the core reports as UNAVAILABLE", err)
	}
	if _, err := ended.Turns(0, 1); status.Code(err) != codes.Unavailable {
		t.Errorf("Turns on a failed transaction: got %v, want an error that the core reports as UNAVAILABLE", err)
	}
}

// Tables from another version of the store are refused at startup, not
// served. There are no migrations.
func TestSchemaVersion(t *testing.T) {
	url := os.Getenv("TEST_POSTGRES_URL")
	if url == "" {
		if os.Getenv("REQUIRE_POSTGRES") != "" {
			t.Fatal("TEST_POSTGRES_URL is not set and REQUIRE_POSTGRES is")
		}
		t.Skip("TEST_POSTGRES_URL is not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("schema_version_test_%d", time.Now().UnixNano())
	first, err := Open(ctx, url, schema)
	if err != nil {
		t.Fatalf("open on an empty schema: %v", err)
	}
	defer first.Close()
	defer first.pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	// reopen opens a second backend on the same schema and returns the error.
	reopen := func() error {
		again, err := Open(ctx, url, schema)
		if err == nil {
			again.Close()
		}
		return err
	}
	if err := reopen(); err != nil {
		t.Fatalf("open on a schema of this version: %v", err)
	}
	if _, err := first.pool.Exec(ctx, "UPDATE schema_version SET version = version + 1"); err != nil {
		t.Fatal(err)
	}
	if err := reopen(); !errors.Is(err, ErrSchemaMismatch) {
		t.Errorf("open on a schema of another version: got %v, want ErrSchemaMismatch", err)
	}
	if _, err := first.pool.Exec(ctx, "UPDATE schema_version SET version = version - 1"); err != nil {
		t.Fatal(err)
	}
	if err := reopen(); err != nil {
		t.Fatalf("open after the version was put back: %v", err)
	}
	// The right version with a table missing is not a schema of this version.
	if _, err := first.pool.Exec(ctx, "DROP TABLE turns"); err != nil {
		t.Fatal(err)
	}
	if err := reopen(); !errors.Is(err, ErrSchemaMismatch) {
		t.Errorf("open on a schema with a table missing: got %v, want ErrSchemaMismatch", err)
	}
	// Tables without a version are what a build from before versions leaves.
	if _, err := first.pool.Exec(ctx, "DROP TABLE schema_version"); err != nil {
		t.Fatal(err)
	}
	if err := reopen(); !errors.Is(err, ErrSchemaMismatch) {
		t.Errorf("open on tables without a version: got %v, want ErrSchemaMismatch", err)
	}
}
