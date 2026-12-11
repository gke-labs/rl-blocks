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

# Runs every test of the Miles adapter (integrations/miles) in a Miles image,
# against the store image on PostgreSQL. It is not part of "make ci": the
# Miles image is tens of gigabytes.
#
# The tests on Miles itself start Miles' session server code, a fake engine
# and the adapter's session processes inside the container. They need no GPU
# and no inference engine. They download the tokenizer files of a small public
# model, at the revision pinned in hack/versions.env. Miles, its dependencies
# and pytest come from the image, which is pinned by digest.
#
# MILES_IMAGE_OVERRIDE names another Miles image to test. Set MILES_TEST_OUT to
# a directory to keep the ATIF documents of the episodes that the tests record.
#
# The tests of hook mode need a Miles that carries the session persistence
# hook, which upstream Miles does not. They are skipped on a Miles without it.
# To run them, set MILES_OVERLAY to a directory with the source files of such a
# Miles, laid out as in its repository (miles/rollout/session/persistence.py
# and the files that call it). The files are copied over the Miles of the test
# container, and the hook tests must then run.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

trap network_down EXIT
network_down
network_up
stores_up

MILES_IMAGE=${MILES_IMAGE_OVERRIDE:-$MILES_IMAGE}
out=()
if [ -n "${MILES_TEST_OUT:-}" ]; then
  mkdir -p "$MILES_TEST_OUT"
  out=(-v "$(cd "$MILES_TEST_OUT" && pwd):/out" -e MILES_TEST_OUT=/out)
fi
if [ -n "${MILES_OVERLAY:-}" ]; then
  out+=(-v "$(cd "$MILES_OVERLAY" && pwd):/overlay:ro" -e MILES_HOOK_REQUIRED=1)
fi
echo "-- on Miles, in $MILES_IMAGE"
# Miles and its dependencies come from the image. Nothing is installed: the
# client and the adapter are imported from the repository.
docker run --rm --network "$NETWORK" -v "$PWD:/src:ro" ${out[@]+"${out[@]}"} \
  -e TRAJECTORY_STORE_TARGET=store:9090 -e MILES_REQUIRED=1 -e PYTHONDONTWRITEBYTECODE=1 \
  -e MILES_TEST_TOKENIZER="$MILES_TEST_TOKENIZER" -e MILES_TEST_TOKENIZER_REVISION="$MILES_TEST_TOKENIZER_REVISION" \
  --entrypoint bash "$MILES_IMAGE" -ceu '
  export PYTHONPATH=/src/python:/src/integrations/miles${PYTHONPATH:+:$PYTHONPATH}
  if [ -d /overlay ]; then
    target=$(python -c "import importlib.util as u, pathlib; print(pathlib.Path(u.find_spec(\"miles.rollout\").origin).parents[2])" | tail -1)
    cp -r /overlay/. "$target/"
    echo "overlay: $(find /overlay -type f | wc -l) files copied over $target"
  fi
  cd /src/integrations/miles
  python -c "import miles, subprocess; print(\"miles\", subprocess.run([\"git\", \"-C\", miles.__path__[0], \"rev-parse\", \"HEAD\"], capture_output=True, text=True).stdout.strip() or \"version unknown\")"
  python -m pytest -q -rs -p no:cacheprovider tests
'
echo "miles-test: ok"
