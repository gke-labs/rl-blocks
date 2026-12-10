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

package server_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/backends/memory"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/backends/postgres"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/conformance/conformancetest"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/server"
)

// eachBackend runs a test once per backend of this repository. The memory
// backend always runs. The PostgreSQL backend runs when TEST_POSTGRES_URL is
// set, and must run when REQUIRE_POSTGRES is.
func eachBackend(t *testing.T, test func(t *testing.T, backend server.Backend)) {
	t.Run("memory", func(t *testing.T) {
		test(t, memory.New())
	})
	t.Run("postgres", func(t *testing.T) {
		url := os.Getenv("TEST_POSTGRES_URL")
		if url == "" {
			if os.Getenv("REQUIRE_POSTGRES") != "" {
				t.Fatal("TEST_POSTGRES_URL is not set and REQUIRE_POSTGRES is")
			}
			t.Skip("TEST_POSTGRES_URL is not set")
		}
		backend, err := postgres.Open(context.Background(), url, "rl_blocks_test")
		if err != nil {
			t.Fatalf("open the PostgreSQL backend: %v", err)
		}
		t.Cleanup(backend.Close)
		test(t, backend)
	})
}

// The server core on each backend passes the conformance suite. This is the
// test of everything a caller can observe.
func TestConformance(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend server.Backend) {
		conformancetest.Run(t, conformancetest.Start(t, server.New(backend)))
	})
}

// Turns bounds a batch by count and by bytes, always returns a turn when one
// remains, and skips none.
func TestTurnBatches(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend server.Backend) {
		ctx := context.Background()
		key := server.Key{RunID: fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano()), TrajectoryID: "a"}
		// Three small turns, one far over the byte bound, two small ones.
		sizes := []int{1100, 1100, 1100, 10000, 1100, 1100}
		err := backend.Update(ctx, key, func(tx server.Tx) error {
			tx.Put(&server.Record{Key: key, Status: 1, CreateTime: time.Now(), Blob: []byte("{}")})
			for i, size := range sizes {
				payload := make([]byte, size)
				payload[0] = byte(i)
				tx.PutTurn(int32(i), payload)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		batches := func(from int32, maxTurns int, maxBytes int64) string {
			var counts []int
			for next := from; ; {
				turns, err := backend.Turns(ctx, key, next, maxTurns, maxBytes)
				if err != nil {
					t.Fatal(err)
				}
				if len(turns) == 0 {
					return fmt.Sprint(counts)
				}
				for _, payload := range turns {
					if len(payload) != sizes[next] || payload[0] != byte(next) {
						t.Fatalf("position %d does not hold turn %d", next, next)
					}
					next++
				}
				counts = append(counts, len(turns))
			}
		}
		for _, tc := range []struct {
			from     int32
			maxTurns int
			maxBytes int64
			want     string
		}{
			// A batch closes with the turn that takes it past the bound.
			{0, 32, 3000, "[3 1 2]"},
			{0, 2, 1 << 20, "[2 2 2]"},
			{0, 32, 1 << 20, "[6]"},
			{0, 32, 1, "[1 1 1 1 1 1]"},
			{4, 32, 3000, "[2]"},
			{6, 32, 3000, "[]"},
		} {
			if got := batches(tc.from, tc.maxTurns, tc.maxBytes); got != tc.want {
				t.Errorf("from %d, at most %d turns and %d bytes: batches of %s, want %s", tc.from, tc.maxTurns, tc.maxBytes, got, tc.want)
			}
		}
	})
}

// interrupted is a backend that runs a function after the first batch of
// turns of a read, which is when a change can split a read in two.
type interrupted struct {
	server.Backend
	batches atomic.Int32
	// afterFirstRead is set by the test and called by the server.
	afterFirstRead atomic.Pointer[func()]
}

func (b *interrupted) Turns(ctx context.Context, key server.Key, from int32, maxTurns int, maxBytes int64) ([][]byte, error) {
	turns, err := b.Backend.Turns(ctx, key, from, maxTurns, maxBytes)
	if change := b.afterFirstRead.Load(); b.batches.Add(1) == 1 && change != nil && *change != nil {
		(*change)()
	}
	return turns, err
}

// A read that overlaps a replaced or dropped turn ends with ABORTED (TS-92).
// A read that overlaps only appended turns succeeds. The conformance suite
// cannot time a change to fall inside a read, so this is tested here.
func TestReadNoticesChangedTurns(t *testing.T) {
	defer server.SetTurnBatch(2, 1<<20)()
	eachBackend(t, func(t *testing.T, inner server.Backend) {
		backend := &interrupted{Backend: inner}
		client := conformancetest.Start(t, server.New(backend))
		ctx := context.Background()
		run := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())

		open, err := client.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
		if err != nil {
			t.Fatal(err)
		}
		appendTurn := func(index int32, version string) {
			_, err := client.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(),
				Turn: agentTurn(index, version)})
			if err != nil {
				t.Error(err)
			}
		}
		for i := int32(0); i < 5; i++ {
			appendTurn(i, "v1")
		}
		// read reads the whole trajectory, with change run after the first batch.
		read := func(change func()) (int, error) {
			backend.afterFirstRead.Store(&change)
			backend.batches.Store(0)
			stream, err := client.GetTrajectory(ctx, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a"})
			if err != nil {
				return 0, err
			}
			turns := 0
			for {
				item, err := stream.Recv()
				if err == io.EOF {
					return turns, nil
				}
				if err != nil {
					return turns, err
				}
				if item.GetTurn() != nil {
					turns++
				}
			}
		}

		if n, err := read(nil); err != nil || n != 5 {
			t.Fatalf("an undisturbed read returned %d turns and %v, want 5 turns", n, err)
		}
		if n, err := read(func() { appendTurn(5, "v1") }); err != nil || n < 5 {
			t.Fatalf("a read that overlapped an append returned %d turns and %v, want success", n, err)
		}
		if _, err := read(func() { appendTurn(5, "v2") }); status.Code(err) != codes.Aborted {
			t.Fatalf("a read that overlapped a replaced turn returned %v, want ABORTED", err)
		}
		truncate := func() {
			if _, err := client.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), NumTurnsToKeep: 1}); err != nil {
				t.Error(err)
			}
		}
		if _, err := read(truncate); status.Code(err) != codes.Aborted {
			t.Fatalf("a read that overlapped a truncation returned %v, want ABORTED", err)
		}
		if n, err := read(nil); err != nil || n != 1 {
			t.Fatalf("a read after the changes returned %d turns and %v, want 1 turn", n, err)
		}
	})
}

// The core never gets more from a backend than it can send: GetSummaries is
// refused before anything is loaded, and a ListTrajectories page is cut
// short. The suite cannot see what a store loads, and making the real limit
// overflow takes more data than a test should write.
func TestResponsesAreBoundedBeforeLoading(t *testing.T) {
	eachBackend(t, func(t *testing.T, inner server.Backend) {
		const budget = 5000
		backend := &measured{Backend: inner}
		client := conformancetest.Start(t, server.New(backend, server.MaxResponseBytes(budget)))
		ctx := context.Background()
		run := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
		// Trajectories of 3000 to 4000 bytes each: a and b in their details,
		// c, d and e in a checkpoint reference, which every summary carries.
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			if _, err := client.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: id}); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{"c", "d", "e"} {
			if _, err := client.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: id, Reference: strings.Repeat("r", 4000)}); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{"a", "b"} {
			_, err := client.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: id,
				Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED, Extra: &structpb.Struct{Fields: map[string]*structpb.Value{"k": structpb.NewStringValue(strings.Repeat("x", 3000))}}})
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct {
			ids            []string
			includeDetails bool
			want           codes.Code
		}{
			{[]string{"a", "c"}, false, codes.OK},
			{[]string{"a", "b"}, false, codes.OK},
			{[]string{"a"}, true, codes.OK},
			{[]string{"a", "b"}, true, codes.ResourceExhausted},
			{[]string{"c", "d"}, false, codes.ResourceExhausted},
			{[]string{"a", "c"}, true, codes.ResourceExhausted},
		} {
			_, err := client.GetSummaries(ctx, &pb.GetSummariesRequest{RunId: run, TrajectoryIds: tc.ids, IncludeDetails: tc.includeDetails})
			if status.Code(err) != tc.want {
				t.Errorf("GetSummaries of %v with include_details %v: got %v, want %v", tc.ids, tc.includeDetails, err, tc.want)
			}
			if tc.want == codes.ResourceExhausted && backend.bytes.Load() != 0 {
				t.Errorf("GetSummaries of %v: the backend returned %d bytes with its refusal", tc.ids, backend.bytes.Load())
			}
		}
		// A listing still returns everything, in pages that each stop after
		// the record that takes them past the budget.
		seen, token := map[string]bool{}, ""
		for {
			page, err := client.ListTrajectories(ctx, &pb.ListTrajectoriesRequest{RunId: run, PageToken: token})
			if err != nil {
				t.Fatal(err)
			}
			if backend.bytes.Load() > budget+4000 {
				t.Errorf("the backend returned a page of %d bytes for a budget of %d", backend.bytes.Load(), budget)
			}
			for _, sum := range page.GetSummaries() {
				seen[sum.GetTrajectoryId()] = true
			}
			if token = page.GetNextPageToken(); token == "" {
				break
			}
		}
		if len(seen) != 5 {
			t.Errorf("the listing returned %d of 5 trajectories", len(seen))
		}
		// c, d and e cannot share a page, so the listing took more than one.
		if backend.lists.Load() < 2 {
			t.Errorf("the listing took %d page, want more than one", backend.lists.Load())
		}
	})
}

// measured is a backend that notes how many bytes of checkpoint references
// and details Find or List returned last, and how often List was called.
// The server writes the counters and the test reads them, so they are atomic.
type measured struct {
	server.Backend
	bytes atomic.Int64
	lists atomic.Int64
}

func (b *measured) measure(recs []*server.Record) {
	n := 0
	for _, rec := range recs {
		n += len(rec.Details)
		for _, cp := range rec.Checkpoints {
			n += len(cp.Reference)
		}
	}
	b.bytes.Store(int64(n))
}

func (b *measured) Find(ctx context.Context, runID string, q server.Query) ([]*server.Record, error) {
	recs, err := b.Backend.Find(ctx, runID, q)
	b.measure(recs)
	return recs, err
}

func (b *measured) List(ctx context.Context, runID string, f server.Filter, cursor string, limit int, maxBytes int64) ([]*server.Record, string, error) {
	recs, next, err := b.Backend.List(ctx, runID, f, cursor, limit, maxBytes)
	b.measure(recs)
	b.lists.Add(1)
	return recs, next, err
}

// Find decides from one view of the data whether what it found fits the
// budget. A record that grows and shrinks around the budget while Find runs
// is either returned or refused. It is never left out of a successful
// answer, which the core would report as a trajectory that does not exist.
func TestFindNeverLosesARecordAtTheBudget(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend server.Backend) {
		ctx := context.Background()
		key := server.Key{RunID: fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano()), TrajectoryID: "a"}
		// setReference gives the trajectory one checkpoint reference of n bytes.
		setReference := func(n int) error {
			return backend.Update(ctx, key, func(tx server.Tx) error {
				tx.Put(&server.Record{Key: key, Status: 1, CreateTime: time.Now(), Blob: []byte("{}")})
				tx.PutCheckpoint(0, strings.Repeat("r", n), time.Now())
				return nil
			})
		}
		if err := setReference(10); err != nil {
			t.Fatal(err)
		}
		stop := make(chan struct{})
		writer := make(chan error, 1)
		go func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					writer <- nil
					return
				default:
				}
				// Under the budget of 2000 bytes, then over it.
				if err := setReference(10 + 4000*(i%2)); err != nil {
					writer <- err
					return
				}
			}
		}()
		found, refused := 0, 0
		for i := 0; i < 400; i++ {
			recs, err := backend.Find(ctx, key.RunID, server.Query{IDs: []string{"a"}, MaxBytes: 2000})
			switch {
			case errors.Is(err, server.ErrTooLarge):
				refused++
			case err != nil:
				t.Fatal(err)
			case len(recs) != 1:
				t.Fatalf("Find returned %d records and no error for a trajectory that exists", len(recs))
			case len(recs[0].Checkpoints) != 1 || len(recs[0].Checkpoints[0].Reference) != 10:
				t.Fatalf("Find returned a record over its budget")
			default:
				found++
			}
		}
		close(stop)
		if err := <-writer; err != nil {
			t.Fatal(err)
		}
		t.Logf("returned %d times, refused %d times", found, refused)
	})
}

// A trajectory takes turns up to the core's limit and no more, and replacing
// the last turn stays possible at the limit. The limit bounds the state the
// core keeps per trajectory.
func TestTurnLimit(t *testing.T) {
	defer server.SetMaxTurns(3)()
	client := conformancetest.Start(t, server.New(memory.New()))
	ctx := context.Background()
	open, err := client.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: "run", TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	appendTurn := func(index int32) (int32, error) {
		resp, err := client.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: "run", TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: agentTurn(index, "")})
		return resp.GetNumTurns(), err
	}
	for i := int32(0); i < 3; i++ {
		if _, err := appendTurn(i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := appendTurn(3); status.Code(err) != codes.ResourceExhausted {
		t.Errorf("a turn past the limit: got %v, want RESOURCE_EXHAUSTED", err)
	}
	if n, err := appendTurn(2); err != nil || n != 3 {
		t.Errorf("replacing the last turn at the limit: got %d turns and %v, want 3 turns", n, err)
	}
}

// The state that the core keeps per trajectory stays the same size however
// often the policy version changes and whatever the tool calls and token ids
// of its steps are, so a summary is always small enough to send and an
// append costs the same on turn 1000 as on turn 1.
func TestStateStaysSmall(t *testing.T) {
	backend := memory.New()
	client := conformancetest.Start(t, server.New(backend))
	ctx := context.Background()
	key := server.Key{RunID: "run", TrajectoryID: "a"}
	open, err := client.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: key.RunID, TrajectoryId: key.TrajectoryID})
	if err != nil {
		t.Fatal(err)
	}
	blobSize := func() int {
		rec, err := backend.Get(ctx, key, false)
		if err != nil {
			t.Fatal(err)
		}
		return len(rec.Blob)
	}
	var after10 int
	for i := int32(0); i < 300; i++ {
		// A version of its own on every turn, of a fixed length, tool calls
		// with long ids that the next turn answers, and token ids.
		turn := agentTurn(i, fmt.Sprintf("version-%04d", i))
		step := turn.GetSteps()[0]
		step.ToolCalls = []*pb.ToolCall{{ToolCallId: strings.Repeat("c", 500) + fmt.Sprint(i)}}
		step.PromptSuffixTokenIds = []int32{1, 2, 3}
		if i > 0 {
			turn.Results = []*pb.ObservationResult{{SourceCallId: strings.Repeat("c", 500) + fmt.Sprint(i-1)}}
		}
		_, err := client.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: key.RunID, TrajectoryId: key.TrajectoryID, WriteToken: open.GetWriteToken(), Turn: turn})
		if err != nil {
			t.Fatal(err)
		}
		if i == 9 {
			after10 = blobSize()
		}
	}
	// The counters gain a digit or two. Nothing else may grow.
	if after300 := blobSize(); after300 > after10+8 {
		t.Errorf("the state is %d bytes after 10 turns and %d after 300: it grows with the trajectory", after10, after300)
	}
}

// agentTurn is a turn of one agent step.
func agentTurn(index int32, version string) *pb.Turn {
	return &pb.Turn{Index: index, Steps: []*pb.Step{{Source: pb.StepSource_STEP_SOURCE_AGENT, PolicyVersion: version}}}
}

// The core turns what a backend returns into the status a caller sees.
func TestBackendErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want codes.Code
	}{
		{"marked unavailable", server.Unavailable(errors.New("connection refused")), codes.Unavailable},
		{"marked unavailable and wrapped", fmt.Errorf("read: %w", server.Unavailable(errors.New("connection reset"))), codes.Unavailable},
		{"a status", status.Error(codes.InvalidArgument, "bad data"), codes.InvalidArgument},
		{"anything else", errors.New("unexpected"), codes.Internal},
		{"a cursor of another backend", server.ErrBadCursor, codes.InvalidArgument},
		{"records over the budget", server.ErrTooLarge, codes.ResourceExhausted},
		{"cancelled", context.Canceled, codes.Canceled},
		{"cancelled, seen as an outage", server.Unavailable(fmt.Errorf("query: %w", context.Canceled)), codes.Canceled},
		{"deadline", server.Unavailable(context.DeadlineExceeded), codes.DeadlineExceeded},
	} {
		if got := status.Code(server.ToStatus(tc.err)); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if server.ToStatus(nil) != nil {
		t.Error("no error was turned into a status")
	}
	if server.Unavailable(nil) != nil {
		t.Error("Unavailable made an error out of none")
	}
}
