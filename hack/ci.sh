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

# Runs every check in order. Each step removes the containers and the
# network it used. The trap covers a run that is interrupted in between.

. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

trap network_down EXIT
for step in generate verify test image conformance python-check miles-unit; do
  echo "== $step"
  "hack/$step.sh"
done
echo "ci: ok"
