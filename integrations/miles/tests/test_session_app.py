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

"""The wrapper around the session app, on a stand-in for Miles' app and a real store."""

from __future__ import annotations

import asyncio

from fakes import FakeSessionApp, Record, call
from rl_blocks import trajectory_store as ts
from rl_blocks_miles.config import Metrics
from rl_blocks_miles.persistence import SessionPersistence
from rl_blocks_miles.session_server import DurableApp, SessionHooks, _PrefixOnly


def _process(store, **kwargs) -> tuple[DurableApp, FakeSessionApp]:
    """One session process: a new, empty session app inside the wrapper."""
    inner = FakeSessionApp()
    persistence = SessionPersistence(store, run_id=store.run, metrics=Metrics(keep_events=True), job_attempt="a1")
    persistence._cooldown_s = 0.0
    return DurableApp(inner, SessionHooks(inner.registry, persistence, record_factory=Record, **kwargs)), inner


async def _episode(app, trajectory_id: str, turns: int) -> str:
    status, body = await call(app, "POST", f"/ep/{trajectory_id}/sessions")
    assert status == 200
    for _ in range(turns):
        status, _ = await call(app, "POST", f"/ep/{trajectory_id}/sessions/{body['session_id']}/v1/chat/completions")
        assert status == 200
    return body["session_id"]


def test_every_turn_is_in_the_store_when_its_reply_leaves(store):
    async def scenario():
        app, inner = _process(store)
        status, body = await call(app, "POST", "/ep/t1/sessions")
        session_id = body["session_id"]
        assert store.summary("t1").description.session_id == session_id
        for expected in (1, 2):
            await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
            assert store.summary("t1").num_turns == expected
        await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/messages")
        assert store.summary("t1").num_turns == 3
        # Miles' app saw its usual paths.
        assert inner.paths[0] == "POST /sessions" and inner.paths[1] == f"POST /sessions/{session_id}/v1/chat/completions"

        inner.registry.sessions[session_id].rollback()
        status, body = await call(app, "POST", f"/ep/t1/sessions/{session_id}/samples")
        assert (status, body) == (200, {"turns": 2}) and store.summary("t1").num_turns == 2
        status, _ = await call(app, "DELETE", f"/ep/t1/sessions/{session_id}")
        assert status == 204
        # A deleted session is not rebuilt.
        status, _ = await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert status == 404

    asyncio.run(scenario())


def test_a_new_process_rebuilds_a_session_it_does_not_know(store):
    async def scenario():
        app, inner = _process(store)
        session_id = await _episode(app, "t1", turns=2)
        before = inner.registry.sessions[session_id].state()

        restarted, new_inner = _process(store)
        # Two requests at once for the unknown session: it is rebuilt once.
        replies = await asyncio.gather(
            call(restarted, "GET", f"/ep/t1/sessions/{session_id}"),
            call(restarted, "GET", f"/ep/t1/sessions/{session_id}"),
        )
        assert len(new_inner.registry.sessions) == 1
        (miles_id, rebuilt), = new_inner.registry.sessions.items()
        assert miles_id != session_id and rebuilt.state() == before
        assert len(restarted._hooks.metrics.named("rebuilt")) == 1

        # The agent goes on with the id it has. Miles sees the id of the rebuilt session.
        status, _ = await call(restarted, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert status == 200 and new_inner.paths[-1] == f"POST /sessions/{miles_id}/v1/chat/completions"
        summary = store.summary("t1")
        assert (summary.num_turns, summary.takeovers, summary.description.session_id) == (3, 1, session_id)

        # The process that held the session before is fenced: it stops serving the session.
        status, _ = await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert status == 200  # this reply was produced before the write was refused
        status, body = await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert status == 404 and "session not found" in body["error"]
        assert session_id not in inner.registry.sessions
        assert store.summary("t1").num_turns == 3

        # A session of another trajectory, or one that the store does not hold, is not rebuilt.
        status, _ = await call(restarted, "POST", f"/ep/t2/sessions/{session_id}/v1/chat/completions")
        assert status == 404
        status, _ = await call(restarted, "POST", "/ep/t1/sessions/unknown/v1/chat/completions")
        assert status == 404

    asyncio.run(scenario())


def test_a_finished_trajectory_is_neither_rebuilt_nor_served(store):
    async def scenario():
        app, inner = _process(store)
        session_id = await _episode(app, "t1", turns=1)
        store.finish(store.run, "t1", ts.CANCELLED)
        await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        status, _ = await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert status == 404
        restarted, _ = _process(store)
        status, _ = await call(restarted, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert status == 404

    asyncio.run(scenario())


def test_a_session_is_not_rebuilt_when_the_run_uses_the_output_store(store):
    async def scenario():
        app, _ = _process(store)
        session_id = await _episode(app, "t1", turns=1)
        restarted, _ = _process(store, output_store=True)
        status, _ = await call(restarted, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert status == 404

    asyncio.run(scenario())


def test_the_store_never_fails_a_request(store):
    async def scenario():
        app, inner = _process(store)
        store.down = True
        session_id = await _episode(app, "t1", turns=2)  # served while nothing can be written
        store.down = False
        await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert store.summary("t1").num_turns == 3  # the earlier turns went out with this one

        # An error in the wrapper's own code does not reach the request either.
        def broken(*args, **kwargs):
            raise RuntimeError("bug in the wrapper")

        app._hooks._persistence.write = broken
        status, _ = await call(app, "POST", f"/ep/t1/sessions/{session_id}/v1/chat/completions")
        assert status == 200 and app.metrics.named("wrapper_error")

    asyncio.run(scenario())


def test_paths_without_an_episode_pass_through():
    async def scenario():
        inner = FakeSessionApp()
        for app in (DurableApp(inner, SessionHooks(inner.registry, _NoStore())), _PrefixOnly(inner)):
            assert (await call(app, "GET", "/health"))[0] == 200
            status, body = await call(app, "POST", "/sessions")
            assert status == 200 and body["session_id"] in inner.registry.sessions
        # Without the store side, the episode paths still reach Miles' app.
        status, body = await call(_PrefixOnly(inner), "POST", "/ep/t9/sessions")
        assert status == 200 and inner.paths[-1] == "POST /sessions"

    asyncio.run(scenario())


class _NoStore:
    metrics = Metrics(keep_events=True)
