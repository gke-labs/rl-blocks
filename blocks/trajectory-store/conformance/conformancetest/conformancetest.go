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

// Package conformancetest runs the conformance suite from a Go test. It is
// apart from package conformance so that the conformance command does not
// link the testing package.
package conformancetest

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/conformance"
)

// Run runs the core profile as subtests of t, one per requirement.
func Run(t *testing.T, client pb.TrajectoryStoreClient) {
	t.Helper()
	report := conformance.Run(context.Background(), client, conformance.Options{})
	for _, res := range report.Results {
		t.Run(res.ID, func(t *testing.T) {
			switch res.Status {
			case conformance.StatusFail:
				t.Errorf("%s: %s", res.Title, res.Detail)
			case conformance.StatusSkip:
				t.Skipf("%s: %s", res.Title, res.Detail)
			}
		})
	}
}

// Start serves impl on a local port for the length of the test and returns
// a client for it. The server accepts and sends messages of 32 MiB, the
// size that TS-10 asks of every implementation.
func Start(t *testing.T, impl pb.TrajectoryStoreServer) pb.TrajectoryStoreClient {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(32<<20), grpc.MaxSendMsgSize(32<<20))
	pb.RegisterTrajectoryStoreServer(srv, impl)
	go func() { _ = srv.Serve(lis) }()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		srv.Stop()
	})
	return pb.NewTrajectoryStoreClient(conn)
}
