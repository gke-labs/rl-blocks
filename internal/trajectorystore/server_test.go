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
	"io"
	"net"
	"os"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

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
	return pb.NewTrajectoryStoreClient(conn)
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
	if open.WriteToken != 1 || open.Summary.Status != pb.TrajectoryStatus_TRAJECTORY_STATUS_RUNNING {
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
		resp, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.WriteToken, Turn: turn(i, "v1")})
		if err != nil {
			t.Fatal(err)
		}
		if int(resp.NumTurns) != i+1 {
			t.Fatalf("num_turns = %d after turn %d", resp.NumTurns, i)
		}
	}
	// Repeating a turn index replaces the turn and does not add one.
	replaced := turn(1, "v2")
	replaced.Output.Content = "replaced"
	resp, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.WriteToken, Turn: replaced})
	if err != nil || resp.NumTurns != 3 {
		t.Fatalf("overwrite: %v %v", resp, err)
	}
	// A gap is rejected.
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.WriteToken, Turn: turn(7, "v1")})
	wantCode(t, err, codes.OutOfRange)

	if _, err := c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", NumTurns: 2, Reference: "snap-2"}); err != nil {
		t.Fatal(err)
	}

	sum, turns := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if len(turns) != 3 || turns[1].Output.Content != "replaced" || turns[2].Tokens.OutputTokenIds[0] != 2 || turns[0].CreateTime == nil {
		t.Fatalf("turns: %v", turns)
	}
	if sum.NumTurns != 3 || sum.LastPolicyVersion != "v1" || len(sum.Checkpoints) != 1 {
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
	if fin.Summary.GetScore() != 0.5 || fin.Summary.FinishTime == nil || string(fin.Summary.Extra["sample"]) != "x" {
		t.Fatalf("finish: %v", fin.Summary)
	}
	// A finished trajectory accepts no turns and hands out no token.
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.WriteToken, Turn: turn(3, "v1")})
	wantCode(t, err, codes.FailedPrecondition)
	reopen, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil || reopen.WriteToken != 0 || reopen.Summary.Status != pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED {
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
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: first.WriteToken, Turn: turn(0, "v1")}); err != nil {
		t.Fatal(err)
	}
	// A second writer takes over, as a restarted session server would.
	second, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if second.WriteToken <= first.WriteToken || second.Summary.NumTurns != 1 || second.Summary.Takeovers != 1 {
		t.Fatalf("take over: %v", second)
	}
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: first.WriteToken, Turn: turn(1, "v1")})
	wantCode(t, err, codes.FailedPrecondition)
	_, err = c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: first.WriteToken})
	wantCode(t, err, codes.FailedPrecondition)
	_, err = c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", WriteToken: first.WriteToken, NumTurns: 1, Reference: "s"})
	wantCode(t, err, codes.FailedPrecondition)
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: second.WriteToken, Turn: turn(1, "v1")}); err != nil {
		t.Fatalf("current writer rejected: %v", err)
	}

	// A new store instance on the same database keeps the same rule.
	c2 := startStore(t)
	_, err = c2.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: first.WriteToken, Turn: turn(2, "v1")})
	wantCode(t, err, codes.FailedPrecondition)
	if _, err := c2.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: second.WriteToken, Turn: turn(2, "v1")}); err != nil {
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
		if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.WriteToken, Turn: turn(i, fmt.Sprintf("v%d", i))}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int32{2, 4} {
		if _, err := c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: run, TrajectoryId: "a", NumTurns: n, Reference: fmt.Sprintf("snap-%d", n)}); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: run, TrajectoryId: "a", WriteToken: open.WriteToken, NumTurnsToKeep: 3})
	if err != nil || tr.NumTurns != 3 {
		t.Fatalf("truncate: %v %v", tr, err)
	}
	sum, turns := readAll(t, c, &pb.GetTrajectoryRequest{RunId: run, TrajectoryId: "a"})
	if len(turns) != 3 || sum.NumTurns != 3 || sum.LastPolicyVersion != "v2" {
		t.Fatalf("after truncate: %d turns, summary %v", len(turns), sum)
	}
	if len(sum.Checkpoints) != 1 || sum.Checkpoints[0].NumTurns != 2 {
		t.Fatalf("checkpoints after truncate: %v", sum.Checkpoints)
	}
	// The trajectory continues from the kept turns.
	if _, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: run, TrajectoryId: "a", WriteToken: open.WriteToken, Turn: turn(3, "v9")}); err != nil {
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

	sums, err := c.GetSummaries(ctx, &pb.GetSummariesRequest{RunId: run, TrajectoryIds: []string{"t1", "nope"}, SampleKeys: []string{"r0_g0_s0", "r9"}, OmitExtra: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(sums.Summaries) != 3 || len(sums.MissingTrajectoryIds) != 1 || len(sums.MissingSampleKeys) != 1 {
		t.Fatalf("GetSummaries: %d found, missing %v %v", len(sums.Summaries), sums.MissingTrajectoryIds, sums.MissingSampleKeys)
	}
	for _, s := range sums.Summaries {
		if len(s.Extra) != 0 {
			t.Fatalf("omit_extra returned extra for %s", s.TrajectoryId)
		}
	}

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
