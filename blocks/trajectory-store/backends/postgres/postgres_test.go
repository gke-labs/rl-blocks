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
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PostgreSQL errors are mapped by kind, so that a caller can tell what to
// retry. The server core reports an error without a status as INTERNAL.
func TestMapError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want codes.Code
	}{
		{"bad data", &pgconn.PgError{Code: "22021"}, codes.InvalidArgument},
		{"constraint", &pgconn.PgError{Code: "23505"}, codes.InvalidArgument},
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
