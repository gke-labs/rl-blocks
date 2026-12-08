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
# Build it with "make image", which passes the Go image that
# hack/versions.env names.
ARG GO_IMAGE
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api/ api/
COPY cmd/ cmd/
COPY blocks/ blocks/
RUN CGO_ENABLED=0 go build -trimpath -o /out/trajectory-store ./cmd/trajectory-store \
 && CGO_ENABLED=0 go build -trimpath -o /out/trajectory-store-conformance ./cmd/trajectory-store-conformance

# The binaries are static, so the image holds nothing else but the root
# certificates, for a PostgreSQL that is reached over TLS. It runs as a user
# that is not root.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/trajectory-store /out/trajectory-store-conformance /
USER 65532:65532
ENTRYPOINT ["/trajectory-store"]
