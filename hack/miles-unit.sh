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

# Runs the tests of the Miles adapter (integrations/miles) that need no Miles,
# in a plain Python image, against the store image on its in-memory backend.
# They run the turn mapping, the turn writer, the episode owner, the session
# wrapper and the supervisor on stand-ins for Miles' classes. The tests that
# need Miles are skipped here: "make miles-test" runs them.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

trap network_down EXIT
network_down
network_up
stores_up

# The packages are copied before they are installed, so that nothing is
# written into the repository, which is mounted read-only.
docker run --rm --network "$NETWORK" -v "$PWD:/src:ro" -e TRAJECTORY_STORE_TARGET=store-memory:9090 \
  -e PYTEST_VERSION="$PYTEST_VERSION" -e ORJSON_VERSION="$ORJSON_VERSION" "$PYTHON_IMAGE" bash -ceu '
  cp -r /src/python /tmp/python
  cp -r /src/integrations/miles /tmp/miles
  pip install -q /tmp/python /tmp/miles "pytest==$PYTEST_VERSION" "orjson==$ORJSON_VERSION"
  cd /tmp/miles
  python -m pytest -q -rs -p no:cacheprovider tests
'
echo "miles-unit: ok"
