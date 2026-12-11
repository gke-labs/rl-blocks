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

# Runs the tests of the Miles adapter (integrations/miles) against the store
# image, twice:
#
#   1. In a plain Python image, without Miles, on the in-memory backend. The
#      tests that need Miles are skipped there.
#   2. In the Miles image, on PostgreSQL. Every test runs. The tests on Miles
#      itself start Miles' session server code, a fake engine and the
#      adapter's session processes inside the container. They need no GPU and
#      no inference engine. They fetch the tokenizer of a small public model.
#
# MILES_IMAGE names the Miles image, by default the one in hack/versions.env.
# Set MILES_TEST_OUT to a directory to keep the ATIF documents of the episodes
# that the tests on Miles record.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

trap network_down EXIT
network_down
network_up
stores_up

# The packages are copied before they are installed, so that nothing is
# written into the repository, which is mounted read-only.
echo "-- without Miles, in $PYTHON_IMAGE"
docker run --rm --network "$NETWORK" -v "$PWD:/src:ro" -e TRAJECTORY_STORE_TARGET=store-memory:9090 \
  -e PYTEST_VERSION="$PYTEST_VERSION" "$PYTHON_IMAGE" bash -ceu '
  cp -r /src/python /tmp/python
  cp -r /src/integrations/miles /tmp/miles
  pip install -q /tmp/python /tmp/miles "pytest==$PYTEST_VERSION"
  cd /tmp/miles
  python -m pytest -q -rs -p no:cacheprovider tests
'

MILES_IMAGE=${MILES_IMAGE_OVERRIDE:-$MILES_IMAGE}
out=()
if [ -n "${MILES_TEST_OUT:-}" ]; then
  mkdir -p "$MILES_TEST_OUT"
  out=(-v "$(cd "$MILES_TEST_OUT" && pwd):/out" -e MILES_TEST_OUT=/out)
fi
echo "-- on Miles, in $MILES_IMAGE"
# Miles and its dependencies come from the image. Nothing is installed: the
# client and the adapter are imported from the repository.
docker run --rm --network "$NETWORK" -v "$PWD:/src:ro" ${out[@]+"${out[@]}"} \
  -e TRAJECTORY_STORE_TARGET=store:9090 -e MILES_REQUIRED=1 -e PYTHONDONTWRITEBYTECODE=1 \
  --entrypoint bash "$MILES_IMAGE" -ceu '
  export PYTHONPATH=/src/python:/src/integrations/miles${PYTHONPATH:+:$PYTHONPATH}
  cd /src/integrations/miles
  python -c "import miles, subprocess; print(\"miles\", subprocess.run([\"git\", \"-C\", miles.__path__[0], \"rev-parse\", \"HEAD\"], capture_output=True, text=True).stdout.strip() or \"version unknown\")"
  python -m pytest -q -rs -p no:cacheprovider tests
'
echo "miles-test: ok"
