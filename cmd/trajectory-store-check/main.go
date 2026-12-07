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

// Command trajectory-store-check exercises a running trajectory store.
//
// It has two phases so that the store can be restarted in between:
//
//	--phase write   records trajectories, checks the stale-writer rejection,
//	                and reports append latency.
//	--phase verify  reads the same trajectories back and checks that every
//	                turn is there and that the write token still holds.
//
// --phase all runs both in one go.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"sort"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

var (
	target       = flag.String("target", "localhost:9090", "address of the trajectory store")
	phase        = flag.String("phase", "all", "write, verify or all")
	runID        = flag.String("run-id", "check", "run id to write under. Use the same value for write and verify")
	trajectories = flag.Int("trajectories", 8, "number of trajectories")
	turns        = flag.Int("turns", 60, "turns per trajectory")
	tokens       = flag.Int("tokens-per-turn", 4000, "new input tokens per turn, to give turns a realistic size")
)

func trajectoryID(i int) string { return fmt.Sprintf("traj-%03d", i) }

func makeTurn(i, t int) *pb.Turn {
	in := make([]int32, *tokens)
	for k := range in {
		in[k] = int32((i*131 + t*17 + k) % 50000)
	}
	out := make([]int32, 256)
	lp := make([]float32, 256)
	for k := range out {
		out[k] = int32((i + t + k) % 50000)
		lp[k] = -0.01 * float32(k%7)
	}
	return &pb.Turn{
		Index:         int32(t),
		InputMessages: []*pb.Message{{Role: "tool", Content: fmt.Sprintf("output of tool call %d", t), ToolCallId: fmt.Sprintf("call-%d", t)}},
		Output: &pb.Message{Role: "assistant", Content: fmt.Sprintf("reply %d of trajectory %d", t, i),
			ToolCalls: []*pb.ToolCall{{Id: fmt.Sprintf("call-%d", t+1), Name: "bash", Arguments: `{"command":"ls"}`}}},
		Model:         "check-model",
		Usage:         &pb.Usage{PromptTokens: int32(*tokens), CompletionTokens: 256, LatencyMs: 1200},
		Tokens:        &pb.TokenRecord{InputPrefixLen: int32(t * *tokens), InputTokenIds: in, OutputTokenIds: out, OutputLogprobs: lp},
		PolicyVersion: "v1",
	}
}

func must(err error, what string) {
	if err != nil {
		log.Fatalf("FAIL %s: %v", what, err)
	}
}

func expectCode(err error, want codes.Code, what string) {
	if status.Code(err) != want {
		log.Fatalf("FAIL %s: got %v, want code %v", what, err, want)
	}
	log.Printf("ok   %s: rejected with %v", what, want)
}

func write(ctx context.Context, c pb.TrajectoryStoreClient) {
	var latencies []time.Duration
	for i := 0; i < *trajectories; i++ {
		id := trajectoryID(i)
		_, err := c.RegisterTrajectory(ctx, &pb.RegisterTrajectoryRequest{
			RunId: *runID, TrajectoryId: id, SampleKey: fmt.Sprintf("r0_g%d_s%d", i/4, i%4),
			TaskId: fmt.Sprintf("task-%d", i/4), GroupId: fmt.Sprintf("group-%d", i/4), Labels: map[string]string{"training_step": "0"},
		})
		must(err, "RegisterTrajectory")

		// A first writer opens the trajectory and is then replaced.
		first, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: *runID, TrajectoryId: id})
		must(err, "OpenTrajectory")
		_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: *runID, TrajectoryId: id, WriteToken: first.GetWriteToken(), Turn: makeTurn(i, 0)})
		must(err, "AppendTurn by the first writer")
		second, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: *runID, TrajectoryId: id})
		must(err, "OpenTrajectory (take over)")
		if second.Summary.NumTurns != 1 || second.GetWriteToken() <= first.GetWriteToken() {
			log.Fatalf("FAIL take over: num_turns=%d tokens %d/%d", second.Summary.NumTurns, first.GetWriteToken(), second.GetWriteToken())
		}
		_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: *runID, TrajectoryId: id, WriteToken: first.GetWriteToken(), Turn: makeTurn(i, 1)})
		if i == 0 {
			expectCode(err, codes.Aborted, "append by the replaced writer")
		} else if status.Code(err) != codes.Aborted {
			log.Fatalf("FAIL append by the replaced writer: %v", err)
		}

		for t := 1; t < *turns; t++ {
			start := time.Now()
			_, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: *runID, TrajectoryId: id, WriteToken: second.GetWriteToken(), Turn: makeTurn(i, t)})
			must(err, "AppendTurn")
			latencies = append(latencies, time.Since(start))
		}
		must2(c.RecordCheckpoint(ctx, &pb.RecordCheckpointRequest{RunId: *runID, TrajectoryId: id, WriteToken: second.WriteToken,
			NumTurns: int32(*turns / 2), Reference: "snapshot://" + id}))
	}

	// A gap is rejected, and truncation drops the tail.
	id := trajectoryID(0)
	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: *runID, TrajectoryId: id})
	must(err, "OpenTrajectory")
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: *runID, TrajectoryId: id, WriteToken: open.GetWriteToken(), Turn: makeTurn(0, *turns+5)})
	expectCode(err, codes.OutOfRange, "append that would leave a gap")
	tr, err := c.TruncateTrajectory(ctx, &pb.TruncateTrajectoryRequest{RunId: *runID, TrajectoryId: id, WriteToken: open.GetWriteToken(), NumTurnsToKeep: int32(*turns - 2)})
	must(err, "TruncateTrajectory")
	if int(tr.NumTurns) != *turns-2 {
		log.Fatalf("FAIL truncate: num_turns=%d", tr.NumTurns)
	}
	for t := *turns - 2; t < *turns; t++ {
		_, err := c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: *runID, TrajectoryId: id, WriteToken: open.GetWriteToken(), Turn: makeTurn(0, t)})
		must(err, "AppendTurn after truncate")
	}
	log.Printf("ok   truncate and re-append")

	// The last trajectory is finished. The others stay open across a restart.
	last := trajectoryID(*trajectories - 1)
	score := 1.0
	_, err = c.FinishTrajectory(ctx, &pb.FinishTrajectoryRequest{RunId: *runID, TrajectoryId: last,
		Status: pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED, Score: &score, Outcome: "tests passed",
		Extra: map[string][]byte{"sample": []byte("opaque finished sample")}})
	must(err, "FinishTrajectory")

	sort.Slice(latencies, func(a, b int) bool { return latencies[a] < latencies[b] })
	pct := func(p float64) time.Duration { return latencies[int(float64(len(latencies)-1)*p)] }
	log.Printf("ok   wrote %d trajectories x %d turns. AppendTurn latency over %d calls: p50 %v, p90 %v, p99 %v, max %v",
		*trajectories, *turns, len(latencies), pct(0.5), pct(0.9), pct(0.99), latencies[len(latencies)-1])
}

func must2(_ any, err error) { must(err, "RecordCheckpoint") }

func verify(ctx context.Context, c pb.TrajectoryStoreClient) {
	for i := 0; i < *trajectories; i++ {
		id := trajectoryID(i)
		stream, err := c.GetTrajectory(ctx, &pb.GetTrajectoryRequest{RunId: *runID, TrajectoryId: id})
		must(err, "GetTrajectory")
		var (
			sum *pb.TrajectorySummary
			n   int
		)
		for {
			item, err := stream.Recv()
			if err == io.EOF {
				break
			}
			must(err, "GetTrajectory stream")
			if s := item.GetSummary(); s != nil {
				sum = s
				continue
			}
			turn := item.GetTurn()
			want := makeTurn(i, n)
			if int(turn.Index) != n || turn.Output.Content != want.Output.Content ||
				len(turn.Tokens.InputTokenIds) != *tokens || turn.Tokens.InputTokenIds[7] != want.Tokens.InputTokenIds[7] ||
				turn.Tokens.OutputLogprobs[5] != want.Tokens.OutputLogprobs[5] {
				log.Fatalf("FAIL trajectory %s turn %d does not match what was written", id, n)
			}
			n++
		}
		if sum == nil || n != *turns || int(sum.NumTurns) != *turns {
			log.Fatalf("FAIL trajectory %s: read %d turns, summary %v, want %d", id, n, sum, *turns)
		}
		if len(sum.Checkpoints) != 1 || sum.Checkpoints[0].Reference != "snapshot://"+id {
			log.Fatalf("FAIL trajectory %s: checkpoints %v", id, sum.Checkpoints)
		}
	}
	log.Printf("ok   read back %d trajectories x %d turns, contents match", *trajectories, *turns)

	keys := []string{"r0_g0_s0", "r0_g0_s1", "no-such-key"}
	sums, err := c.GetSummaries(ctx, &pb.GetSummariesRequest{RunId: *runID, SampleKeys: keys})
	must(err, "GetSummaries")
	if len(sums.Summaries) != 2 || len(sums.MissingSampleKeys) != 1 {
		log.Fatalf("FAIL GetSummaries: %d found, missing %v", len(sums.Summaries), sums.MissingSampleKeys)
	}
	list, err := c.ListTrajectories(ctx, &pb.ListTrajectoriesRequest{RunId: *runID,
		Statuses: []pb.TrajectoryStatus{pb.TrajectoryStatus_TRAJECTORY_STATUS_COMPLETED}, Labels: map[string]string{"training_step": "0"}})
	must(err, "ListTrajectories")
	if len(list.Summaries) != 1 || list.Summaries[0].GetScore() != 1.0 {
		log.Fatalf("FAIL ListTrajectories: %v", list.Summaries)
	}
	log.Printf("ok   GetSummaries by sample key and ListTrajectories by status and label")

	// A finished trajectory cannot be written. An open one still accepts its
	// current writer and still rejects a replaced one.
	last := trajectoryID(*trajectories - 1)
	open, err := c.OpenTrajectory(ctx, &pb.OpenTrajectoryRequest{RunId: *runID, TrajectoryId: last})
	must(err, "OpenTrajectory on a finished trajectory")
	if open.WriteToken != nil {
		log.Fatalf("FAIL finished trajectory handed out token %d", open.GetWriteToken())
	}
	sums, err = c.GetSummaries(ctx, &pb.GetSummariesRequest{RunId: *runID, TrajectoryIds: []string{last}, IncludeExtra: true})
	must(err, "GetSummaries with extra")
	if len(sums.Summaries) != 1 || string(sums.Summaries[0].Extra["sample"]) != "opaque finished sample" {
		log.Fatalf("FAIL finished trajectory lost its payload: %v", sums.Summaries)
	}
	id := trajectoryID(1)
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: *runID, TrajectoryId: id, WriteToken: 1, Turn: makeTurn(1, *turns)})
	expectCode(err, codes.Aborted, "append by a writer replaced before the restart")
	_, err = c.AppendTurn(ctx, &pb.AppendTurnRequest{RunId: *runID, TrajectoryId: id, WriteToken: 2, Turn: makeTurn(1, *turns-1)})
	must(err, "AppendTurn by the current writer")
	log.Printf("ok   current writer accepted, finished trajectory is read-only")
}

func main() {
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	conn, err := grpc.NewClient(*target, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20), grpc.MaxCallSendMsgSize(64<<20)))
	must(err, "connect")
	defer conn.Close()
	c := pb.NewTrajectoryStoreClient(conn)

	switch *phase {
	case "write":
		write(ctx, c)
	case "verify":
		verify(ctx, c)
	case "all":
		write(ctx, c)
		verify(ctx, c)
	default:
		log.Fatalf("unknown phase %q", *phase)
	}
	log.Printf("PASS phase=%s", *phase)
}
