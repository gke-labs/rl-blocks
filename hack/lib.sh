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

# Shared by the scripts in this directory. Every tool runs in a container
# with the repository mounted, so the scripts need only bash and Docker.

set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
# shellcheck source=hack/versions.env
. hack/versions.env

# The image that "make image" builds and the other targets run.
IMAGE=${IMAGE:-trajectory-store:dev}
# The Docker network that the containers of one run share. The scripts
# create it and remove it, with every container on it.
NETWORK=${NETWORK:-rl-blocks-dev}
TOOLS_IMAGE=rl-blocks-tools:dev
POSTGRES_URL=postgres://postgres:test@pg:5432/postgres

# Caches and scratch files live here. Git and the image build ignore it.
mkdir -p .build/home

# run starts a container with the repository mounted at /src, as the user
# who runs the script, so that files it writes belong to that user.
run() {
  docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/src" -w /src -e HOME=/src/.build/home "$@"
}

# go_run is run with the Go caches kept between runs. Usage:
#   go_run [docker run options] -- command...
go_run() {
  local opts=()
  while [ "$1" != "--" ]; do
    opts+=("$1")
    shift
  done
  shift
  run -e GOCACHE=/src/.build/go-cache -e GOMODCACHE=/src/.build/go-mod -e GOFLAGS=-modcacherw \
    ${opts[@]+"${opts[@]}"} "$GO_IMAGE" "$@"
}

network_up() {
  docker network inspect "$NETWORK" >/dev/null 2>&1 || docker network create "$NETWORK" >/dev/null
}

# network_down removes the network and every container on it. Scripts call
# it when they exit, whether they passed or failed.
network_down() {
  local ids
  ids=$(docker ps -aq --filter "network=$NETWORK")
  if [ -n "$ids" ]; then
    # shellcheck disable=SC2086
    docker rm -f -v $ids >/dev/null
  fi
  docker network rm "$NETWORK" >/dev/null 2>&1 || true
}

# postgres_wait returns when PostgreSQL accepts connections over the
# network. The check is over TCP because the image first runs a setup server
# that listens only on a local socket.
postgres_wait() {
  local i
  for i in $(seq 120); do
    if docker exec "$NETWORK-pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  echo "PostgreSQL did not accept connections within 120 seconds" >&2
  docker logs "$NETWORK-pg" >&2 || true
  return 1
}

# postgres_up starts a PostgreSQL that other containers reach as "pg".
postgres_up() {
  docker run -d --network "$NETWORK" --network-alias pg --name "$NETWORK-pg" \
    -e POSTGRES_PASSWORD=test "$POSTGRES_IMAGE" >/dev/null
  postgres_wait
}

# stores_up starts PostgreSQL and two stores: "store" on PostgreSQL and
# "store-memory" on the in-memory backend. Callers wait for the stores with
# their first call.
stores_up() {
  if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
    echo "image $IMAGE not found: run \"make image\" first" >&2
    return 1
  fi
  postgres_up
  docker run -d --network "$NETWORK" --network-alias store --name "$NETWORK-store" \
    -e TRAJECTORY_STORE_POSTGRES_URL="$POSTGRES_URL" "$IMAGE" >/dev/null
  docker run -d --network "$NETWORK" --network-alias store-memory --name "$NETWORK-store-memory" \
    "$IMAGE" --backend memory >/dev/null
}
