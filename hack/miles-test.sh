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

# Runs the unit tests of the Miles adapter (integrations/miles) against the
# store image on its in-memory backend. The tests that need Miles itself are
# skipped here: run them inside a Miles install, see docs/miles.md.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

trap network_down EXIT
network_down
network_up
if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
  echo "image $IMAGE not found: run \"make image\" first" >&2
  exit 1
fi
docker run -d --network "$NETWORK" --network-alias store-memory --name "$NETWORK-store-memory" \
  "$IMAGE" --backend memory >/dev/null

docker run --rm --network "$NETWORK" -v "$PWD:/src:ro" -e TRAJECTORY_STORE_TARGET=store-memory:9090 \
  -e PYTEST_VERSION="$PYTEST_VERSION" "$PYTHON_IMAGE" bash -ceu '
  cp -r /src/python /tmp/python
  cp -r /src/integrations/miles /tmp/miles
  pip install -q /tmp/python /tmp/miles "pytest==$PYTEST_VERSION"
  cd /tmp/miles
  python -m pytest -q -rs -p no:cacheprovider tests
'
