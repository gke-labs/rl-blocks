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

# The image that "make generate" runs: the protoc compiler with the Go and
# Python generators, each at the version that hack/versions.env gives.
ARG GO_IMAGE
ARG PYTHON_IMAGE

FROM ${GO_IMAGE} AS plugins
ARG PROTOC_GEN_GO_VERSION
ARG PROTOC_GEN_GO_GRPC_VERSION
RUN CGO_ENABLED=0 GOBIN=/out go install google.golang.org/protobuf/cmd/protoc-gen-go@${PROTOC_GEN_GO_VERSION} \
 && CGO_ENABLED=0 GOBIN=/out go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@${PROTOC_GEN_GO_GRPC_VERSION}

FROM ${PYTHON_IMAGE}
ARG GRPCIO_TOOLS_VERSION
RUN pip install --no-cache-dir grpcio-tools==${GRPCIO_TOOLS_VERSION}
COPY --from=plugins /out/ /usr/local/bin/
