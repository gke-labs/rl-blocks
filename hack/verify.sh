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

# Checks what needs no running service: license headers, formatting, go vet,
# that go.mod is tidy, that no conformance suite imports an implementation,
# and that the generated files in the tree are what the proto files generate.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

# sources prints the source files that carry the license header: the tracked
# ones in a git checkout, and every one in a tree without git. Generated
# Python is exempt: the generator writes no header.
sources() {
  if [ -e .git ] && command -v git >/dev/null; then
    git ls-files -z -- '*.go' '*.proto' '*.sh' '*.py' '*.yml' '*.yaml' '*Dockerfile' '*Makefile' ':(exclude)*_pb2*.py'
  else
    find . \( -name .git -o -name .build -o -name .venv \) -prune -o -type f \
      \( -name '*.go' -o -name '*.proto' -o -name '*.sh' -o -name '*.py' -o -name '*.yml' -o -name '*.yaml' \
      -o -name Dockerfile -o -name Makefile \) ! -name '*_pb2*.py' -print0
  fi
}
unlicensed=$(sources | xargs -0 grep -L 'Licensed under the Apache License' || true)
if [ -n "$unlicensed" ]; then
  echo "these files lack the Apache 2.0 license header:" >&2
  echo "$unlicensed" >&2
  exit 1
fi

unformatted=$(go_run -- gofmt -l api cmd blocks internal)
if [ -n "$unformatted" ]; then
  echo "gofmt would change these files:" >&2
  echo "$unformatted" >&2
  exit 1
fi
go_run -- go vet ./...
go_run -- go mod tidy -diff

# A suite works on any implementation, so it imports none of its block's.
# Its test files count.
for suite in blocks/*/conformance; do
  deps=$(go_run -- go list -deps -test "./$suite/...")
  if echo "$deps" | grep -E "/${suite%/conformance}/(server|backends)(/| |\$)" >&2; then
    echo "$suite imports the packages above: a suite may not import its block's server or backends" >&2
    exit 1
  fi
done

rm -rf .build/generated
hack/generate.sh .build/generated
stale=0
while IFS= read -r file; do
  if ! diff -q "$file" "${file#.build/generated/}" >/dev/null 2>&1; then
    echo "stale or missing generated file: ${file#.build/generated/}" >&2
    stale=1
  fi
done < <(find .build/generated -type f | sort)
if [ "$stale" -ne 0 ]; then
  echo "run \"make generate\" and commit the result" >&2
  exit 1
fi
echo "verify: ok"
