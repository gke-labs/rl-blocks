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

# Runs the Python client check against both stores, once with the oldest
# runtime the client supports and once with the latest.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

trap network_down EXIT
network_down
network_up
stores_up

# The package is copied before it is installed, so that nothing is written
# into the repository, which is mounted read-only.
docker run --rm --network "$NETWORK" -v "$PWD:/src:ro" -e FLOOR="$GRPCIO_TOOLS_VERSION" "$PYTHON_IMAGE" bash -ceu '
  cp -r /src/python /tmp/python
  python -m venv /venv-floor
  /venv-floor/bin/pip install -q /tmp/python "grpcio==$FLOOR" "protobuf<7"
  python -m venv /venv-latest
  /venv-latest/bin/pip install -q --upgrade /tmp/python grpcio protobuf
  cd /
  for venv in /venv-floor /venv-latest; do
    $venv/bin/pip freeze | grep -iE "^(grpcio|protobuf)=="
    for target in store:9090 store-memory:9090; do
      $venv/bin/python /src/hack/python_client_check.py $target
    done
  done
'
