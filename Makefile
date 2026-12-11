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

# The single entry point for building and checking this repository. It needs
# only make, bash and Docker: every other tool runs in a container. The tool
# versions are in hack/versions.env.
#
#   make ci        everything below, in order
#   make generate  write the Go and Python code generated from the proto files
#   make verify    license headers, gofmt, go vet, go.mod, suite imports and the generated files
#   make test      the Go tests with the race detector, against a PostgreSQL started for them
#   make image     build the image, tagged $(IMAGE)
#   make conformance   the conformance suite against the image on both backends
#   make python-check  the Python client against both stores
#   make miles-unit    the tests of the Miles adapter that need no Miles
#   make miles-test    every test of the Miles adapter, in a Miles image. Not part of ci
#   make clean     remove the containers, the network and the caches

# The tag of the image. Override it to build for a registry:
#   make image IMAGE=registry.example/trajectory-store:v1
IMAGE ?= trajectory-store:dev
export IMAGE

.PHONY: ci generate verify test image conformance python-check miles-unit miles-test clean

ci:
	hack/ci.sh

generate:
	hack/generate.sh

verify:
	hack/verify.sh

test:
	hack/test.sh

image:
	hack/image.sh

conformance:
	hack/conformance.sh

python-check:
	hack/python-check.sh

miles-unit:
	hack/miles-unit.sh

miles-test:
	hack/miles-test.sh

clean:
	hack/clean.sh
