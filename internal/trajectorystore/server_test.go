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
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// The tests need a real PostgreSQL. Set TEST_POSTGRES_URL to run them.
func postgresURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_POSTGRES_URL")
	if url == "" {
		if os.Getenv("REQUIRE_POSTGRES") != "" {
			t.Fatal("TEST_POSTGRES_URL is not set and REQUIRE_POSTGRES is")
		}
		t.Skip("TEST_POSTGRES_URL is not set")
	}
	return url
}

// startStore serves a new store instance over gRPC and returns a client.
func startStore(t *testing.T) pb.TrajectoryStoreClient {
	t.Helper()
	_, c := startStoreServer(t)
	return c
}

// startStoreServer is startStore that also returns the server, for tests
// that call its internals.
func startStoreServer(t *testing.T) (*Server, pb.TrajectoryStoreClient) {
	t.Helper()
	ctx := context.Background()
	store, err := New(ctx, postgresURL(t), "rl_blocks_test")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterTrajectoryStoreServer(srv, store)
	go func() { _ = srv.Serve(lis) }()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		srv.Stop()
		store.Close()
	})
	return store, pb.NewTrajectoryStoreClient(conn)
}

func newRun(t *testing.T) string {
	return fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
}

func turn(i int, version string) *pb.Turn {
	return &pb.Turn{
		Index:         int32(i),
		InputMessages: []*pb.Message{{Role: "user", Content: fmt.Sprintf("input %d", i)}},
		Output:        &pb.Message{Role: "assistant", Content: fmt.Sprintf("reply %d", i)},
		Tokens:        &pb.TokenRecord{OutputTokenIds: []int32{int32(i), 2, 3}, OutputLogprobs: []float32{-0.1, -0.2, -0.3}},
		PolicyVersion: version,
	}
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("got error %v, want code %v", err, want)
	}
}

func readAll(t *testing.T, c pb.TrajectoryStoreClient, req *pb.GetTrajectoryRequest) (*pb.TrajectorySummary, []*pb.Turn) {
	t.Helper()
	stream, err := c.GetTrajectory(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var (
		sum   *pb.TrajectorySummary
		turns []*pb.Turn
	)
	for {
		item, err := stream.Recv()
		if err == io.EOF {
			return sum, turns
		}
		if err != nil {
			t.Fatalf("GetTrajectory: %v", err)
		}
		if s := item.GetSummary(); s != nil {
			sum = s
		} else {
			turns = append(turns, item.GetTurn())
		}
	}
}

func TestLifecycle(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	// The rollout manager registers the episode. The turn writer opens it.
	// Either may come first.
	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if open.GetWriteToken() != 1 || open.Summary.Status != pb.TrajectoryStatus_TRAJECTORY_STATUS_RUNNING {
		t.Fatalf("open: %v", open)
	}
	reg, err := c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: "a",
		SampleKey: "r0_g0_s0", TaskId: "task", GroupId: "g0", Labels: map[string]string{"training_step": "0"}})
	if err != nil {
		t.Fatal(err)
	}
	if reg.Summary.SampleKey != "r0_g0_s0" || reg.Summary.Status != pb.TrajectoryStatus_TRAJECTORY_STATUS_RUNNING {
		t.Fatalf("register: %v", reg.Summary)
	}
	// A registration with empty fields keeps the stored values and merges labels.
	reg, err = c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: "a", Labels: map[string]string{"extra": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if reg.Summary.TaskId != "task" || len(reg.Summary.Labels) != 2 {
		t.Fatalf("merge: %v", reg.Summary)
	}

	for i := 0; i < 3; i++ {
		resp, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(i, "v1")})
		if err != nil {
			t.Fatal(err)
		}
		if int(resp.NumTurns) != i+1 {
			t.Fatalf("num_turns = %d after turn %d", resp.NumTurns, i)
		}
	}
	// Sending the last turn again replaces it and does not add one.
	replaced := turn(2, "v2")
	replaced.Output.Content = "replaced"
	resp, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: replaced})
	if err != nil || resp.NumTurns != 3 {
		t.Fatalf("overwrite: %v %v", resp, err)
	}
	// A gap is rejected, and so is rewriting a turn before the last one.
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(7, "v1")})
	wantCode(t, err, codes.OutOfRange)
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(0, "v1")})
	wantCode(t, err, codes.OutOfRange)

	if _, err := c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", NumTurns: 2, Reference: "snap-2"}); err != nil {
		t.Fatal(err)
	}

	sum, turns := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if len(turns) != 3 || turns[2].Output.Content != "replaced" || turns[1].Tokens.OutputTokenIds[0] != 1 || turns[0].CreateTime == nil {
		t.Fatalf("turns: %v", turns)
	}
	if sum.NumTurns != 3 || sum.FirstPolicyVersion != "v1" || sum.LastPolicyVersion != "v2" || !sum.MixedPolicyVersions || len(sum.Checkpoints) != 1 {
		t.Fatalf("summary: %v", sum)
	}
	_, turns = readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a", FromTurn: 2})
	if len(turns) != 1 || turns[0].Index != 2 {
		t.Fatalf("from_turn: %v", turns)
	}
	_, turns = readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a", SummaryOnly: true})
	if len(turns) != 0 {
		t.Fatalf("summary_only returned turns")
	}

	score := 0.5
	fin, err := c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: "a",
		Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED, Score: &score, Outcome: "done", Extra: map[string][]byte{"sample": []byte("x")}})
	if err != nil {
		t.Fatal(err)
	}
	if fin.AlreadyFinished || fin.Summary.GetScore() != 0.5 || fin.Summary.FinishTime == nil || len(fin.Summary.Extra) != 0 {
		t.Fatalf("finish: %v", fin)
	}
	// The opaque payload comes back only when a read asks for it.
	sum, _ = readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a", SummaryOnly: true})
	if len(sum.Extra) != 0 {
		t.Fatalf("extra returned without include_extra")
	}
	sum, _ = readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a", SummaryOnly: true, IncludeExtra: true})
	if string(sum.Extra["sample"]) != "x" {
		t.Fatalf("extra: %v", sum.Extra)
	}
	// A finished trajectory accepts no turns and hands out no token.
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(3, "v1")})
	wantCode(t, err, codes.FailedPrecondition)
	reopen, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil || reopen.WriteToken != nil || reopen.Summary.Status != pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED {
		t.Fatalf("reopen finished: %v %v", reopen, err)
	}
	_, err = c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: "a", Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_RUNNING})
	wantCode(t, err, codes.InvalidArgument)

	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "missing", WriteToken: 1, Turn: turn(0, "v1")})
	wantCode(t, err, codes.NotFound)
}

func TestStaleWriterIsRejected(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	first, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: first.GetWriteToken(), Turn: turn(0, "v1")}); err != nil {
		t.Fatal(err)
	}
	// A second writer takes over, as a restarted session server would.
	second, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if second.GetWriteToken() <= first.GetWriteToken() || second.Summary.NumTurns != 1 || second.Summary.Takeovers != 1 {
		t.Fatalf("take over: %v", second)
	}
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: first.GetWriteToken(), Turn: turn(1, "v1")})
	wantCode(t, err, codes.Aborted)
	_, err = c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: first.GetWriteToken()})
	wantCode(t, err, codes.Aborted)
	_, err = c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", WriteToken: first.WriteToken, NumTurns: 1, Reference: "s"})
	wantCode(t, err, codes.Aborted)
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: second.GetWriteToken(), Turn: turn(1, "v1")}); err != nil {
		t.Fatalf("current writer rejected: %v", err)
	}

	// A new store instance on the same database keeps the same rule.
	c2 := startStore(t)
	_, err = c2.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: first.GetWriteToken(), Turn: turn(2, "v1")})
	wantCode(t, err, codes.Aborted)
	if _, err := c2.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: second.GetWriteToken(), Turn: turn(2, "v1")}); err != nil {
		t.Fatalf("current writer rejected by a new instance: %v", err)
	}
}

func TestTruncate(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(i, fmt.Sprintf("v%d", i))}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int32{2, 4} {
		if _, err := c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", NumTurns: n, Reference: fmt.Sprintf("snap-%d", n)}); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), NumTurnsToKeep: 3})
	if err != nil || tr.NumTurns != 3 {
		t.Fatalf("truncate: %v %v", tr, err)
	}
	sum, turns := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if len(turns) != 3 || sum.NumTurns != 3 || sum.FirstPolicyVersion != "v0" || sum.LastPolicyVersion != "v2" || !sum.MixedPolicyVersions {
		t.Fatalf("after truncate: %d turns, summary %v", len(turns), sum)
	}
	if len(sum.Checkpoints) != 1 || sum.Checkpoints[0].NumTurns != 2 {
		t.Fatalf("checkpoints after truncate: %v", sum.Checkpoints)
	}
	// The trajectory continues from the kept turns.
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(3, "v9")}); err != nil {
		t.Fatal(err)
	}
}

func TestSummariesAndList(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("t%d", i)
		if _, err := c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: id,
			SampleKey: fmt.Sprintf("r0_g%d_s%d", i/2, i%2), TaskId: fmt.Sprintf("task%d", i/2), GroupId: fmt.Sprintf("g%d", i/2),
			Labels: map[string]string{"training_step": "0"}}); err != nil {
			t.Fatal(err)
		}
	}
	// t0 was dispatched a second time under a new trajectory id.
	if _, err := c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: "t0-retry", SampleKey: "r0_g0_s0", GroupId: "g0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: "t1", Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_INFRA_FAILED,
		Extra: map[string][]byte{"big": make([]byte, 1024)}}); err != nil {
		t.Fatal(err)
	}

	sums, err := c.GetSummaries(ctx, &pb.GetSummariesRequest{RunId: run, TrajectoryIds: []string{"t1", "nope"}, SampleKeys: []string{"r0_g0_s0", "r9"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(sums.Summaries) != 3 || len(sums.MissingTrajectoryIds) != 1 || len(sums.MissingSampleKeys) != 1 {
		t.Fatalf("GetSummaries: %d found, missing %v %v", len(sums.Summaries), sums.MissingTrajectoryIds, sums.MissingSampleKeys)
	}
	for _, s := range sums.Summaries {
		if len(s.Extra) != 0 {
			t.Fatalf("extra returned without include_extra for %s", s.TrajectoryId)
		}
	}
	// With a status filter and include_extra, only the failed one comes back, with its payload.
	sums, err = c.GetSummaries(ctx, &pb.GetSummariesRequest{RunId: run, TrajectoryIds: []string{"t0", "t1", "t1"}, SampleKeys: []string{"", "r0_g0_s0"},
		Statuses: []pb.TrajectoryStatus{pb.TrajectoryStatus_TRAJECTORY_STATUS_INFRA_FAILED}, IncludeExtra: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(sums.Summaries) != 1 || sums.Summaries[0].TrajectoryId != "t1" || len(sums.Summaries[0].Extra["big"]) != 1024 {
		t.Fatalf("GetSummaries with status filter: %v", sums.Summaries)
	}
	if len(sums.MissingTrajectoryIds) != 1 || sums.MissingTrajectoryIds[0] != "t0" || len(sums.MissingSampleKeys) != 1 {
		t.Fatalf("missing lists: %v %v", sums.MissingTrajectoryIds, sums.MissingSampleKeys)
	}
	tooMany := make([]string, maxSummaryLookups+1)
	_, err = c.GetSummaries(ctx, &pb.GetSummariesRequest{RunId: run, TrajectoryIds: tooMany})
	wantCode(t, err, codes.InvalidArgument)

	list, err := c.ListTrajectories(ctx, &pb.ListTrajectoriesRequest{RunId: run, GroupId: "g0"})
	if err != nil || len(list.Summaries) != 3 {
		t.Fatalf("list by group: %v %v", list, err)
	}
	list, err = c.ListTrajectories(ctx, &pb.ListTrajectoriesRequest{RunId: run, Statuses: []pb.TrajectoryStatus{pb.TrajectoryStatus_TRAJECTORY_STATUS_INFRA_FAILED}})
	if err != nil || len(list.Summaries) != 1 || list.Summaries[0].TrajectoryId != "t1" {
		t.Fatalf("list by status: %v %v", list, err)
	}
	list, err = c.ListTrajectories(ctx, &pb.ListTrajectoriesRequest{RunId: run, Labels: map[string]string{"training_step": "0"}, TaskId: "task1"})
	if err != nil || len(list.Summaries) != 2 {
		t.Fatalf("list by label and task: %v %v", list, err)
	}

	// Paging walks every trajectory exactly once.
	seen := map[string]bool{}
	token := ""
	for {
		page, err := c.ListTrajectories(ctx, &pb.ListTrajectoriesRequest{RunId: run, PageSize: 4, PageToken: token})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range page.Summaries {
			if seen[s.TrajectoryId] {
				t.Fatalf("%s listed twice", s.TrajectoryId)
			}
			seen[s.TrajectoryId] = true
		}
		if token = page.NextPageToken; token == "" {
			break
		}
	}
	if len(seen) != 6 {
		t.Fatalf("paging saw %d trajectories, want 6", len(seen))
	}
}

func TestTurnWritesNeedAToken(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	// A turn write without a token is invalid whatever the state of the record.
	_, err0 := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "missing", Turn: turn(0, "v1")})
	wantCode(t, err0, codes.InvalidArgument)

	// Registered and never opened: there is no writer, so nothing can be appended.
	if _, err := c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: "a", SampleKey: "k"}); err != nil {
		t.Fatal(err)
	}
	_, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", Turn: turn(0, "v1")})
	wantCode(t, err, codes.InvalidArgument)
	_, err = c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	wantCode(t, err, codes.InvalidArgument)

	// Opening after registering keeps the registered fields and issues token 1.
	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil || open.GetWriteToken() != 1 || open.Summary.SampleKey != "k" {
		t.Fatalf("open after register: %v %v", open, err)
	}
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", Turn: turn(0, "v1")})
	wantCode(t, err, codes.InvalidArgument)
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: 1, Turn: turn(0, "v1")}); err != nil {
		t.Fatal(err)
	}
	// A token that was never issued is stale.
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: 5, Turn: turn(1, "v1")})
	wantCode(t, err, codes.Aborted)
	// A checkpoint cannot be ahead of the turns stored, and may be level with them.
	_, err = c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", NumTurns: 9, Reference: "s"})
	wantCode(t, err, codes.OutOfRange)
	if _, err := c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", NumTurns: 1, Reference: "s"}); err != nil {
		t.Fatal(err)
	}
	_, err = c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", WriteToken: proto.Int64(0), NumTurns: 1, Reference: "s"})
	wantCode(t, err, codes.InvalidArgument)

	_, err = c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: "missing", Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED})
	wantCode(t, err, codes.NotFound)
	_, err = c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: proto.Int64(7), Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED})
	wantCode(t, err, codes.Aborted)
}

func TestFinishedTrajectoryIsNotChanged(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a", SampleKey: "k", Labels: map[string]string{"x": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(0, "v1")}); err != nil {
		t.Fatal(err)
	}
	score := 1.0
	fin, err := c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: "a", Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED, Score: &score})
	if err != nil {
		t.Fatal(err)
	}

	// Register and Open leave the record as it is.
	if _, err := c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: run, TrajectoryId: "a", SampleKey: "other", Labels: map[string]string{"y": "2"}}); err != nil {
		t.Fatal(err)
	}
	reopen, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a", SampleKey: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if reopen.WriteToken != nil || reopen.Summary.SampleKey != "k" || len(reopen.Summary.Labels) != 1 || reopen.Summary.GetScore() != 1.0 {
		t.Fatalf("finished trajectory was changed: %v", reopen)
	}
	_, err = c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", NumTurns: 1, Reference: "s"})
	wantCode(t, err, codes.FailedPrecondition)
	_, err = c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken()})
	wantCode(t, err, codes.FailedPrecondition)

	// The first finish wins. The same status again changes nothing, even with
	// another score. A different status is refused.
	other := 0.0
	again, err := c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: "a", Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED, Score: &other, Outcome: "late"})
	if err != nil || !again.AlreadyFinished || again.Summary.GetScore() != 1.0 || again.Summary.Outcome != "" ||
		!again.Summary.FinishTime.AsTime().Equal(fin.Summary.FinishTime.AsTime()) {
		t.Fatalf("second finish: %v %v", again, err)
	}
	_, err = c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: run, TrajectoryId: "a", Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_INFRA_FAILED})
	wantCode(t, err, codes.FailedPrecondition)
}

// Many writers open the same trajectory and append at once. Only writes that
// carry the token current at that moment may land, and the stored turns must
// be contiguous.
func TestConcurrentWriters(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	const writers = 8
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		accepted int
		tokens   = map[int64]bool{}
	)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
			if err != nil {
				t.Errorf("open: %v", err)
				return
			}
			mu.Lock()
			if tokens[open.GetWriteToken()] {
				t.Errorf("token %d was issued twice", open.GetWriteToken())
			}
			tokens[open.GetWriteToken()] = true
			mu.Unlock()
			for i := 0; i < 20; i++ {
				_, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(),
					Turn: turn(int(open.Summary.NumTurns)+i, fmt.Sprintf("w%d", open.GetWriteToken()))})
				switch status.Code(err) {
				case codes.OK:
					mu.Lock()
					accepted++
					mu.Unlock()
				case codes.Aborted, codes.OutOfRange:
					// Replaced by a later writer, or behind the record.
				default:
					t.Errorf("append: %v", err)
				}
			}
		}()
	}
	wg.Wait()

	if len(tokens) != writers {
		t.Fatalf("issued %d distinct tokens, want %d", len(tokens), writers)
	}
	sum, turns := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if int(sum.NumTurns) != len(turns) || int(sum.Takeovers) != writers-1 {
		t.Fatalf("summary %d turns and %d takeovers, read %d turns", sum.NumTurns, sum.Takeovers, len(turns))
	}
	for i, tr := range turns {
		if int(tr.Index) != i {
			t.Fatalf("turn %d has index %d: turns are not contiguous", i, tr.Index)
		}
	}
	// Once the dust settles only the last token works.
	var last int64
	for tok := range tokens {
		if tok > last {
			last = tok
		}
	}
	for tok := range tokens {
		_, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: tok, Turn: turn(len(turns), "final")})
		if tok == last && err != nil {
			t.Fatalf("current writer rejected: %v", err)
		}
		if tok != last {
			wantCode(t, err, codes.Aborted)
		}
	}
	// Every stored turn came from an accepted append.
	if accepted < len(turns) {
		t.Fatalf("%d turns stored from only %d accepted appends", len(turns), accepted)
	}
}

// A long trajectory is read back across several batches, including one that
// ends exactly on a batch boundary.
func TestManyTurnsAreReadInOrder(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	n := 3*turnBatchSize + 5
	for i := 0; i < n; i++ {
		if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(i, "v1")}); err != nil {
			t.Fatal(err)
		}
	}
	_, exact := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a", FromTurn: int32(n - 2*turnBatchSize)})
	if len(exact) != 2*turnBatchSize {
		t.Fatalf("read %d turns, want %d", len(exact), 2*turnBatchSize)
	}
	_, turns := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a", FromTurn: 3})
	if len(turns) != n-3 {
		t.Fatalf("read %d turns, want %d", len(turns), n-3)
	}
	for i, tr := range turns {
		if int(tr.Index) != i+3 {
			t.Fatalf("position %d has index %d", i, tr.Index)
		}
	}
}

func TestBadDataIsNotRetryable(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	// PostgreSQL cannot store a NUL character in text.
	_, err := c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{RunId: newRun(t), TrajectoryId: "a\x00b"})
	wantCode(t, err, codes.InvalidArgument)
}

// Database errors are mapped by kind, so that a client can tell what to retry.
func TestErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want codes.Code
	}{
		{"bad data", &pgconn.PgError{Code: "22021"}, codes.InvalidArgument},
		{"constraint", &pgconn.PgError{Code: "23505"}, codes.InvalidArgument},
		{"connection lost", &pgconn.PgError{Code: "08006"}, codes.Unavailable},
		{"out of resources", &pgconn.PgError{Code: "53300"}, codes.Unavailable},
		{"shutting down", &pgconn.PgError{Code: "57P01"}, codes.Unavailable},
		{"other database error", &pgconn.PgError{Code: "42P01"}, codes.Internal},
		{"cannot connect", errors.New("dial tcp: connection refused"), codes.Unavailable},
		{"cancelled", context.Canceled, codes.Canceled},
		{"deadline", context.DeadlineExceeded, codes.DeadlineExceeded},
		{"already a status", status.Error(codes.NotFound, "x"), codes.NotFound},
	} {
		if got := status.Code(toStatus(tc.err)); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if toStatus(nil) != nil {
		t.Error("nil error was mapped to a status")
	}
}

// Truncating and replacing recompute what the summary says about policy versions.
func TestPolicyVersionsFollowTheTurns(t *testing.T) {
	c := startStore(t)
	ctx := context.Background()
	run := newRun(t)

	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	appendTurn := func(i int, version string) {
		t.Helper()
		if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(i, version)}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, turns int32, first, last string, mixed bool) {
		t.Helper()
		sum, _ := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a", SummaryOnly: true})
		if sum.NumTurns != turns || sum.FirstPolicyVersion != first || sum.LastPolicyVersion != last || sum.MixedPolicyVersions != mixed {
			t.Fatalf("%s: got %d turns, first %q, last %q, mixed %v", what, sum.NumTurns, sum.FirstPolicyVersion, sum.LastPolicyVersion, sum.MixedPolicyVersions)
		}
	}

	appendTurn(0, "v1")
	appendTurn(1, "v1")
	check("one version", 2, "v1", "v1", false)
	appendTurn(2, "v2")
	check("a weight update landed", 3, "v1", "v2", true)
	// Dropping the v2 turn leaves a single version again.
	if _, err := c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), NumTurnsToKeep: 2}); err != nil {
		t.Fatal(err)
	}
	check("after truncate", 2, "v1", "v1", false)
	// Replacing the last turn with another version makes it mixed, and back.
	appendTurn(1, "v2")
	check("last turn replaced", 2, "v1", "v2", true)
	appendTurn(1, "v1")
	check("last turn replaced back", 2, "v1", "v1", false)
	// Dropping everything, then starting over under a new version.
	if _, err := c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), NumTurnsToKeep: 0}); err != nil {
		t.Fatal(err)
	}
	check("emptied", 0, "", "", false)
	appendTurn(0, "v3")
	check("started over", 1, "v3", "v3", false)
}

// A read that overlaps a replaced or dropped turn is told to start again. A
// read that overlaps only appended turns is not.
func TestReadNoticesChangedTurns(t *testing.T) {
	store, c := startStoreServer(t)
	ctx := context.Background()
	run := newRun(t)

	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(i, "v1")}); err != nil {
			t.Fatal(err)
		}
	}
	// What a read holds after sending the summary.
	started := func() *record {
		t.Helper()
		rec, err := readSummary(ctx, store.pool, run, "a", false)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}

	rec := started()
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(3, "v1")}); err != nil {
		t.Fatal(err)
	}
	if err := store.checkUnchanged(ctx, rec); err != nil {
		t.Fatalf("an append aborted the read: %v", err)
	}

	rec = started()
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: turn(3, "v2")}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, store.checkUnchanged(ctx, rec), codes.Aborted)

	rec = started()
	if _, err := c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), NumTurnsToKeep: 1}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, store.checkUnchanged(ctx, rec), codes.Aborted)

	// With nothing changed, a full read through the API succeeds.
	if _, turns := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a"}); len(turns) != 1 {
		t.Fatalf("read %d turns, want 1", len(turns))
	}
}

// Batches are also bounded by size. A turn larger than the bound still comes
// back, alone in its batch, and no turn is skipped.
func TestReadBatchesAreBoundedByBytes(t *testing.T) {
	store, c := startStoreServer(t)
	ctx := context.Background()
	run := newRun(t)

	oldBytes := turnBatchBytes
	turnBatchBytes = 3000
	t.Cleanup(func() { turnBatchBytes = oldBytes })

	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	// Sizes in bytes of the turn contents: three small, one far over the bound, two small.
	sizes := []int{1000, 1000, 1000, 10000, 1000, 1000}
	for i, size := range sizes {
		tr := turn(i, "v1")
		tr.Output.Content = string(make([]byte, size))
		if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.GetWriteToken(), Turn: tr}); err != nil {
			t.Fatal(err)
		}
	}
	var batches []int
	next := int32(0)
	for {
		turns, err := store.readTurns(ctx, run, "a", next)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) == 0 {
			break
		}
		for _, tr := range turns {
			if tr.Index != next {
				t.Fatalf("got turn %d, want %d", tr.Index, next)
			}
			next++
		}
		batches = append(batches, len(turns))
	}
	if int(next) != len(sizes) {
		t.Fatalf("read %d turns, want %d", next, len(sizes))
	}
	// A batch closes with the turn that crosses the bound: the three small
	// turns, then the large one alone, then the last two.
	if fmt.Sprint(batches) != "[3 1 2]" {
		t.Fatalf("batch sizes %v, want [3 1 2]", batches)
	}
}
