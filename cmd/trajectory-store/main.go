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

// Command trajectory-store serves the TrajectoryStore gRPC API. It is the
// server core on one of the backends of this repository.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/backends/memory"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/backends/postgres"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/server"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// openPostgres connects to the database and sets up its schema. The database
// may still be starting when the store starts, so it retries until wait is over.
func openPostgres(ctx context.Context, url, schema string, wait time.Duration) server.Backend {
	if url == "" {
		log.Fatal("the postgres backend needs a PostgreSQL URL: set --postgres-url or TRAJECTORY_STORE_POSTGRES_URL")
	}
	deadline := time.Now().Add(wait)
	for {
		// Each attempt is bounded, so one connection or lock that hangs does
		// not use up the whole startup timeout.
		attemptCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		backend, err := postgres.Open(attemptCtx, url, schema)
		cancel()
		if err == nil {
			return backend
		}
		// Waiting does not help when the tables are from another version.
		if errors.Is(err, postgres.ErrSchemaMismatch) || ctx.Err() != nil || time.Now().After(deadline) {
			log.Fatalf("cannot set up the database: %v", err)
		}
		log.Printf("database not ready, retrying: %v", err)
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

func main() {
	var (
		listen      = flag.String("listen", envOr("TRAJECTORY_STORE_LISTEN", ":9090"), "address to serve gRPC on")
		backendName = flag.String("backend", envOr("TRAJECTORY_STORE_BACKEND", "postgres"), "where trajectories are kept: postgres, or memory, which loses them when the process stops")
		postgresURL = flag.String("postgres-url", os.Getenv("TRAJECTORY_STORE_POSTGRES_URL"), "PostgreSQL connection URL (or TRAJECTORY_STORE_POSTGRES_URL)")
		schema      = flag.String("postgres-schema", envOr("TRAJECTORY_STORE_POSTGRES_SCHEMA", postgres.DefaultSchema), "PostgreSQL schema that holds the store's tables")
		maxMsgMB    = flag.Int("max-message-mb", 32, "largest gRPC message accepted or sent, in MiB. The specification asks for at least 32")
		maxReads    = flag.Int("max-concurrent-reads", 8, "how many GetSummaries and ListTrajectories calls build a response at one time. Each can hold a few times --max-message-mb of memory")
		startupWait = flag.Duration("startup-timeout", 2*time.Minute, "how long to keep retrying the database at startup")
	)
	flag.Parse()
	if *maxReads < 1 {
		log.Fatalf("--max-concurrent-reads %d is below 1", *maxReads)
	}
	if *maxMsgMB < 32 {
		log.Fatalf("--max-message-mb %d is below 32: the specification asks every implementation for messages of at least 32 MiB (TS-10)", *maxMsgMB)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var backend server.Backend
	switch *backendName {
	case "postgres":
		backend = openPostgres(ctx, *postgresURL, *schema, *startupWait)
	case "memory":
		backend = memory.New()
	default:
		log.Fatalf("unknown --backend %q: use postgres or memory", *backendName)
	}
	defer backend.Close()

	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen on %s: %v", *listen, err)
	}
	maxBytes := *maxMsgMB << 20
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(maxBytes), grpc.MaxSendMsgSize(maxBytes))
	pb.RegisterTrajectoryStoreServer(srv, server.New(backend, server.MaxResponseBytes(int64(maxBytes)), server.MaxConcurrentReads(*maxReads)))
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	reflection.Register(srv)
	// "liveness" answers SERVING for as long as the process runs. The default
	// service and the TrajectoryStore service follow the backend, for readiness.
	healthSrv.SetServingStatus("liveness", healthpb.HealthCheckResponse_SERVING)

	// Report the service as unhealthy while the backend is unreachable.
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			state := healthpb.HealthCheckResponse_SERVING
			pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if err := backend.Ping(pingCtx); err != nil {
				state = healthpb.HealthCheckResponse_NOT_SERVING
			}
			cancel()
			healthSrv.SetServingStatus("", state)
			healthSrv.SetServingStatus(pb.TrajectoryStore_ServiceDesc.ServiceName, state)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	go func() {
		<-ctx.Done()
		log.Print("shutting down")
		healthSrv.Shutdown()
		// Give open calls a moment to finish, then close what is left.
		timer := time.AfterFunc(20*time.Second, srv.Stop)
		defer timer.Stop()
		srv.GracefulStop()
	}()

	log.Printf("trajectory store serving on %s (backend %s)", *listen, *backendName)
	if err := srv.Serve(lis); err != nil {
		log.Fatalf("serve: %v", err)
	}
}
