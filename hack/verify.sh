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

# Checks what needs no running service: formatting, go vet, that go.mod is
# tidy, and that the generated files in the tree are what the proto files
# generate.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

unformatted=$(go_run -- gofmt -l api cmd blocks internal)
if [ -n "$unformatted" ]; then
  echo "gofmt would change these files:" >&2
  echo "$unformatted" >&2
  exit 1
fi
go_run -- go vet ./...
go_run -- go mod tidy -diff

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
