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

"""A real Trajectory Store for the tests.

The tests run against a store at ``TRAJECTORY_STORE_TARGET``, for example the in-memory backend started by
``make miles-test``. Each test gets a run id of its own. The tests are skipped when the variable is not set.
"""

from __future__ import annotations

import os
import uuid

import grpc
import pytest

from rl_blocks import trajectory_store as ts


class _Writer:
    """A writer whose calls fail while the store is marked down."""

    def __init__(self, store, writer):
        self._store, self._writer = store, writer
        self.write_token, self.summary, self.finished = writer.write_token, writer.summary, writer.finished

    def append(self, turn):
        self._store.maybe_fail()
        return self._writer.append(turn)

    def truncate(self, keep):
        self._store.maybe_fail()
        return self._writer.truncate(keep)


class Store:
    """The store client, with one run id, a switch that makes every call fail, and short read helpers."""

    def __init__(self, client, run):
        self._client, self.run, self.down = client, run, False

    def maybe_fail(self):
        if self.down:
            raise ConnectionError("store unreachable")

    def __getattr__(self, name):
        call = getattr(self._client, name)

        def guarded(*args, **kwargs):
            self.maybe_fail()
            result = call(*args, **kwargs)
            return _Writer(self, result) if name == "open" else result

        return guarded

    def summary(self, trajectory_id, extra=False):
        return self._client.get(self.run, trajectory_id, summary_only=True, include_extra=extra)[0]

    def turns(self, trajectory_id):
        return self._client.get(self.run, trajectory_id)[1]

    def exists(self, trajectory_id):
        return bool(self._client.get_summaries(self.run, trajectory_ids=[trajectory_id]).summaries)


@pytest.fixture
def store():
    target = os.environ.get("TRAJECTORY_STORE_TARGET")
    if not target:
        pytest.skip("set TRAJECTORY_STORE_TARGET to the address of a Trajectory Store, or run make miles-test")
    with ts.TrajectoryStoreClient(target) as client:
        grpc.channel_ready_future(client._channel).result(timeout=60)  # the store may still be starting
        yield Store(client, f"miles-test-{uuid.uuid4().hex}")
