#!/usr/bin/env bash
# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Runs the conformance suite against the image: the durable profile against
# the store on PostgreSQL, and the core profile against the store on the
# in-memory backend.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

conformance() {
  docker run --rm --network "$NETWORK" --entrypoint /trajectory-store-conformance "$IMAGE" --wait 2m "$@"
}

trap network_down EXIT
network_down
network_up
stores_up
run_id="conformance-$(date +%s)"

conformance --target store:9090 --restart-phase write --run-id "$run_id"
# The restart that TS-2 asks for: the store and its PostgreSQL are both
# killed without a chance to shut down.
docker kill --signal KILL "$NETWORK-store" "$NETWORK-pg" >/dev/null
docker start "$NETWORK-pg" >/dev/null
postgres_wait
docker start "$NETWORK-store" >/dev/null
conformance --target store:9090 --restart-phase verify --run-id "$run_id"

conformance --target store-memory:9090 --profile core
