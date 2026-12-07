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

// Command trajectory-store-conformance checks a running implementation of
// the Trajectory Store against its specification and reports the result per
// requirement. It exits with a status other than 0 when a check fails.
//
// The durable profile takes two runs, with a restart of the implementation
// in between:
//
//	trajectory-store-conformance --target HOST:PORT --restart-phase write --run-id R
//	trajectory-store-conformance --target HOST:PORT --restart-phase verify --run-id R
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
	"github.com/gke-labs/rl-blocks/blocks/trajectory-store/conformance"
)

func main() {
	var (
		target  = flag.String("target", "localhost:9090", "address of the implementation")
		profile = flag.String("profile", conformance.ProfileCore, "core or durable. The durable profile needs --restart-phase")
		asJSON  = flag.Bool("json", false, "print the report as JSON")
		phase   = flag.String("restart-phase", "", "write or verify, for the restart check. It selects the durable profile")
		runID   = flag.String("run-id", "", "the run id the two restart phases share")
		timeout = flag.Duration("timeout", 30*time.Minute, "how long the whole run may take")
	)
	flag.Parse()
	log.SetFlags(0)
	switch {
	case *profile != conformance.ProfileCore && *profile != conformance.ProfileDurable:
		log.Fatalf("unknown --profile %q: use core or durable", *profile)
	case *phase != "" && *phase != conformance.PhaseWrite && *phase != conformance.PhaseVerify:
		log.Fatalf("unknown --restart-phase %q: use write or verify", *phase)
	case *phase != "" && *runID == "":
		log.Fatal("--restart-phase needs --run-id, with the same value for both phases")
	case *phase == "" && *profile == conformance.ProfileDurable:
		log.Fatal("the durable profile takes two runs: one with --restart-phase write, then, after a restart of the implementation, one with --restart-phase verify")
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	conn, err := grpc.NewClient(*target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatalf("connect to %s: %v", *target, err)
	}
	defer conn.Close()
	report := conformance.Run(ctx, pb.NewTrajectoryStoreClient(conn), conformance.Options{Profile: *profile, RestartPhase: *phase, RunID: *runID})

	if *asJSON {
		out, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(string(out))
	} else {
		printReport(report)
	}
	if !report.OK() {
		os.Exit(1)
	}
}

func printReport(report *conformance.Report) {
	labels := map[string]string{conformance.StatusPass: "PASS", conformance.StatusFail: "FAIL", conformance.StatusSkip: "not checked"}
	var skipped []string
	for _, res := range report.Results {
		line := fmt.Sprintf("%-11s %-7s %s", labels[res.Status], res.ID, res.Title)
		if res.Detail != "" {
			line += ": " + res.Detail
		}
		fmt.Println(line)
		if res.Status == conformance.StatusSkip {
			skipped = append(skipped, res.ID)
		}
	}
	fmt.Printf("\nTrajectory Store %s, profile %s: %d checked, %d passed, %d failed, %d not checked",
		report.SpecVersion, report.Profile, report.Passed+report.Failed, report.Passed, report.Failed, report.Skipped)
	if len(skipped) > 0 {
		fmt.Printf(" (%s)", strings.Join(skipped, ", "))
	}
	fmt.Println()
}
