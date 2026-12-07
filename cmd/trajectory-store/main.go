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

// Command trajectory-store serves the TrajectoryStore gRPC API on PostgreSQL.
package main

import (
	"context"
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
	"github.com/gke-labs/rl-blocks/internal/trajectorystore"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	var (
		listen      = flag.String("listen", envOr("TRAJECTORY_STORE_LISTEN", ":9090"), "address to serve gRPC on")
		postgresURL = flag.String("postgres-url", os.Getenv("TRAJECTORY_STORE_POSTGRES_URL"), "PostgreSQL connection URL (or TRAJECTORY_STORE_POSTGRES_URL)")
		schema      = flag.String("postgres-schema", envOr("TRAJECTORY_STORE_POSTGRES_SCHEMA", trajectorystore.DefaultSchema), "PostgreSQL schema that holds the store's tables")
		maxMsgMB    = flag.Int("max-message-mb", 64, "largest gRPC message accepted or sent, in MiB")
		startupWait = flag.Duration("startup-timeout", 2*time.Minute, "how long to keep retrying the database at startup")
	)
	flag.Parse()
	if *postgresURL == "" {
		log.Fatal("a PostgreSQL URL is required: set --postgres-url or TRAJECTORY_STORE_POSTGRES_URL")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The database may still be starting when the store starts.
	var (
		store *trajectorystore.Server
		err   error
	)
	deadline := time.Now().Add(*startupWait)
	for {
		// Each attempt is bounded, so one connection or lock that hangs does
		// not use up the whole startup timeout.
		attemptCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		store, err = trajectorystore.New(attemptCtx, *postgresURL, *schema)
		cancel()
		if err == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			log.Fatalf("cannot set up the database: %v", err)
		}
		log.Printf("database not ready, retrying: %v", err)
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	defer store.Close()

	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen on %s: %v", *listen, err)
	}
	maxBytes := *maxMsgMB << 20
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(maxBytes), grpc.MaxSendMsgSize(maxBytes))
	pb.RegisterTrajectoryStoreServer(srv, store)
	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	reflection.Register(srv)
	// "liveness" answers SERVING for as long as the process runs. The default
	// service and the TrajectoryStore service follow the database, for readiness.
	healthSrv.SetServingStatus("liveness", healthpb.HealthCheckResponse_SERVING)

	// Report the service as unhealthy while the database is unreachable.
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			state := healthpb.HealthCheckResponse_SERVING
			pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if err := store.Ping(pingCtx); err != nil {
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

	log.Printf("trajectory store serving on %s (schema %q)", *listen, *schema)
	if err := srv.Serve(lis); err != nil {
		log.Fatalf("serve: %v", err)
	}
}
