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

"""The turn writer against a real store: writes, a store that is down, fencing, and reading a session back."""

from __future__ import annotations

import pytest

from fakes import FakeSession, commit_turn
from rl_blocks import trajectory_store as ts
from rl_blocks_miles import miles_seam, turns
from rl_blocks_miles.config import Metrics
from rl_blocks_miles.persistence import SessionPersistence

SETTINGS = {"evaluation": False, "sampling_defaults": {"top_k": 40}, "sampling_support_replay": False, "priority": None}


def _persistence(store, mode="sync") -> SessionPersistence:
    p = SessionPersistence(store, run_id=store.run, mode=mode, metrics=Metrics(keep_events=True), job_attempt="a1")
    p._cooldown_s = 0.0
    return p


def _built(session: FakeSession, first: int) -> list:
    return [turns.to_turn(miles_seam.turn_view(session, k)) for k in range(first, len(session.records))]


def _commit_and_write(p, state, session) -> str:
    commit_turn(session)
    i = len(session.records) - 1
    return p.write("t", state, _built(session, p.first_needed(state, i)))


@pytest.mark.parametrize("mode", ["sync", "async"])
def test_turns_are_written_and_a_rolled_back_turn_is_replaced(store, mode):
    p = _persistence(store, mode)
    session = FakeSession()
    state = p.open("t", "sid", SETTINGS)
    for _ in range(3):
        _commit_and_write(p, state, session)
    session.rollback()
    commit_turn(session, timestamp=500.0)  # the agent retried its last step
    p.write("t", state, _built(session, 2))
    p.flush("t", state, 3)

    summary = store.summary("t", details=True)
    assert summary.num_turns == 3 and summary.status == ts.RUNNING
    assert summary.description.session_id == "sid"
    assert summary.description.labels["miles.job_attempt"] == "a1"
    assert turns.session_settings(summary.description.extra) == SETTINGS
    plan, _ = turns.replay_plan(store.turns("t"))
    assert [t["record"]["timestamp"] for t in plan] == [100.0, 101.0, 502.0]


def test_a_rollback_that_commits_nothing_is_truncated_before_the_collect(store):
    p = _persistence(store)
    session = FakeSession()
    state = p.open("t", "sid", SETTINGS)
    for _ in range(3):
        _commit_and_write(p, state, session)
    session.rollback()
    p.flush("t", state, 2)
    assert store.summary("t").num_turns == 2
    assert p.metrics.named("truncate_rolled_back")


def test_turns_wait_while_the_store_is_down_and_go_out_later(store):
    p = _persistence(store)
    session = FakeSession()
    store.down = True
    assert p.open("t", "sid", SETTINGS) is None  # the caller serves the session anyway
    commit_turn(session)
    store.down = False
    state = p.open("t", "sid", SETTINGS)
    state.backfill = True  # opened late: the first turn is not in the store yet
    _commit_and_write(p, state, session)
    assert store.summary("t").num_turns == 2

    store.down = True
    assert _commit_and_write(p, state, session) == "ok"
    assert len(state.pending) == 1 and p.metrics.named("write_error")
    store.down = False
    _commit_and_write(p, state, session)
    assert store.summary("t").num_turns == 4 and not state.pending


def test_a_session_stops_writing_when_its_owner_finished_the_trajectory(store):
    p = _persistence(store)
    session = FakeSession()
    state = p.open("t", "sid", SETTINGS)
    _commit_and_write(p, state, session)
    store.finish(store.run, "t", ts.CANCELLED)
    _commit_and_write(p, state, session)
    assert state.fenced and not state.usable
    assert store.summary("t").num_turns == 1
    assert p.open("t2", "sid", SETTINGS) is not None


def test_a_record_that_diverged_is_rewritten_once(store):
    p = _persistence(store)
    session = FakeSession()
    state = p.open("t", "sid", SETTINGS)
    for _ in range(2):
        _commit_and_write(p, state, session)
    state.writer.truncate(0)  # the stored record is no longer where the session is
    assert _commit_and_write(p, state, session) == "resync"
    assert p.first_needed(state, 2) == 0
    assert p.write("t", state, _built(session, 0)) == "ok"
    assert store.summary("t").num_turns == 3 and p.metrics.named("out_of_range")


def test_a_restarted_process_reads_the_session_and_takes_the_trajectory_over(store):
    first = _persistence(store)
    session = FakeSession(sampling_defaults={"top_k": 40})
    state = first.open("t", "sid", SETTINGS)
    for _ in range(2):
        _commit_and_write(first, state, session)

    second = _persistence(store)
    assert second.load("t", "another-session") == "other_session"
    assert second.load("unknown", "sid") == "not_found"
    settings, plan, new_state = second.load("t", "sid")
    assert settings == SETTINGS and len(plan) == 2 and new_state.stored == 2 and new_state.rebuilt
    assert plan[1]["prompt_token_ids"] == session.records[1].request["input_ids"]
    read = second.metrics.named("rehydrate")[-1]
    assert read["outcome"] == "read" and read["takeovers"] == 1

    # The process that held the session before can no longer add turns.
    _commit_and_write(first, state, session)
    assert state.fenced and store.summary("t").num_turns == 2

    store.finish(store.run, "t", ts.COMPLETED)
    assert second.load("t", "sid") == "finished"


def test_a_session_of_another_job_attempt_is_not_taken_over(store):
    dead = _persistence(store)  # the session process of the attempt "a1"
    session = FakeSession()
    state = dead.open("t", "sid", SETTINGS)
    _commit_and_write(dead, state, session)

    restarted = SessionPersistence(store, run_id=store.run, metrics=Metrics(keep_events=True), job_attempt="a2")
    assert restarted.load("t", "sid") == "other_attempt"
    summary = store.summary("t")
    assert (summary.takeovers, summary.status) == (0, ts.RUNNING)
    # The attempt that owns the episode still rebuilds it after its own session process died.
    assert not isinstance(_persistence(store).load("t", "sid"), str)


def test_the_background_writer_catches_up_after_an_outage(store):
    import time

    p = _persistence(store, "async")
    sessions = []
    for k in range(60):
        sessions.append((f"t{k}", FakeSession(), p.open(f"t{k}", f"sid{k}", SETTINGS)))
    store.down = True
    for _ in range(8):
        for name, session, state in sessions:
            commit_turn(session)
            assert p.write(name, state, _built(session, len(session.records) - 1)) == "queued"
    assert len(p._waiting) <= len(sessions)  # one entry per session, not one per turn
    time.sleep(1.0)  # several failed passes
    store.down = False
    t0 = time.monotonic()
    for name, session, state in sessions:
        p.flush(name, state, 8, timeout=10.0)
    assert time.monotonic() - t0 < 10.0
    assert [store.summary(name).num_turns for name, _, _ in sessions] == [8] * len(sessions)
    assert not p.metrics.named("flush_timeout")
