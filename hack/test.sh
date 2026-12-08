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

# Runs the Go tests, with the race detector, against a PostgreSQL started
# for them.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

trap network_down EXIT
network_down
network_up
postgres_up
# shellcheck disable=SC2086
go_run --network "$NETWORK" -e TEST_POSTGRES_URL="$POSTGRES_URL" -e REQUIRE_POSTGRES=1 -- \
  go test -race -count=1 ${GOTESTFLAGS:-} ./...
