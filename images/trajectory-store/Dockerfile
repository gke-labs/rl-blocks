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

# Image for the trajectory store. It also carries the conformance command.
# Build from the repository root:
#   docker build -f images/trajectory-store/Dockerfile -t trajectory-store .
ARG GO_VERSION=1.27
FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api/ api/
COPY cmd/ cmd/
COPY blocks/ blocks/
RUN CGO_ENABLED=0 go build -trimpath -o /out/trajectory-store ./cmd/trajectory-store \
 && CGO_ENABLED=0 go build -trimpath -o /out/trajectory-store-conformance ./cmd/trajectory-store-conformance

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/trajectory-store /out/trajectory-store-conformance /
ENTRYPOINT ["/trajectory-store"]
