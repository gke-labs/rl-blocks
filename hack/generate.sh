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

# Generates the Go and Python code from the proto files. With no argument it
# writes into the tree. With a directory as argument it writes there, which
# is how hack/verify.sh checks that the tree is up to date.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

out=${1:-.}
mkdir -p "$out/python"

docker build -q -t "$TOOLS_IMAGE" \
  --build-arg GO_IMAGE="$GO_IMAGE" \
  --build-arg PYTHON_IMAGE="$PYTHON_IMAGE" \
  --build-arg PROTOC_GEN_GO_VERSION="$PROTOC_GEN_GO_VERSION" \
  --build-arg PROTOC_GEN_GO_GRPC_VERSION="$PROTOC_GEN_GO_GRPC_VERSION" \
  --build-arg GRPCIO_TOOLS_VERSION="$GRPCIO_TOOLS_VERSION" \
  hack/tools >/dev/null

# shellcheck disable=SC2046
run "$TOOLS_IMAGE" python -m grpc_tools.protoc -I proto \
  --go_out="$out" --go_opt=module=github.com/gke-labs/rl-blocks \
  --go-grpc_out="$out" --go-grpc_opt=module=github.com/gke-labs/rl-blocks \
  --python_out="$out/python" --pyi_out="$out/python" --grpc_python_out="$out/python" \
  $(find proto -name '*.proto' | sort)
