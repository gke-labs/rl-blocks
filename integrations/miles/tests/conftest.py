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

The tests run against a store at ``TRAJECTORY_STORE_TARGET``, which ``make miles-test`` starts. Each test gets
a run id of its own. The tests fail when the variable is not set, so that a run never passes by skipping.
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

    def __init__(self, client, run, target):
        self._client, self.run, self.target, self.down = client, run, target, False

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

    def summary(self, trajectory_id, details=False):
        return self._client.get(self.run, trajectory_id, summary_only=True, include_details=details)[0]

    def turns(self, trajectory_id):
        return self._client.get(self.run, trajectory_id)[1]

    def all(self):
        return list(self._client.list(self.run, page_size=1000))


@pytest.fixture
def store():
    target = os.environ.get("TRAJECTORY_STORE_TARGET")
    if not target:
        pytest.fail("set TRAJECTORY_STORE_TARGET to the address of a Trajectory Store, or run make miles-test")
    with ts.TrajectoryStoreClient(target) as client:
        grpc.channel_ready_future(client._channel).result(timeout=60)  # the store may still be starting
        yield Store(client, f"miles-test-{uuid.uuid4().hex}", target)


def require_miles() -> None:
    """Skips a test where Miles is not installed. Fails instead when the run says that Miles must be there."""
    try:
        import miles  # noqa: F401
    except ImportError:
        if os.environ.get("MILES_REQUIRED") == "1":
            pytest.fail("MILES_REQUIRED=1 and Miles cannot be imported")
        pytest.skip("Miles is not installed: make miles-test runs this test in the Miles image")


@pytest.fixture(scope="session")
def miles_env(tmp_path_factory):
    """Miles' args and generate state on a fake engine. Built once: parsing Miles' args takes a while."""
    require_miles()
    import miles_env as environment

    target = os.environ.get("TRAJECTORY_STORE_TARGET")
    if not target:
        pytest.fail("set TRAJECTORY_STORE_TARGET to the address of a Trajectory Store, or run make miles-test")
    env = environment.build(target, str(tmp_path_factory.mktemp("metrics")))
    yield env
    env.close()
