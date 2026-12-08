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

"""The episode owner side: sample keys, the reuse rule, finishing, and cleanup after a dead job attempt."""

from __future__ import annotations

import asyncio
import enum
import os
import sys
import time
import types
from types import SimpleNamespace

import pytest

from rl_blocks import trajectory_store as ts
from rl_blocks_miles import agent, config, rollout


class Sample(SimpleNamespace):
    def to_dict(self):
        return {"index": self.index, "group_index": self.group_index, "tokens": self.tokens, "metadata": self.metadata}


def episodes(store, attempt, base_version="0"):
    e = rollout.EpisodeStore(store, run_id=store.run, metrics=config.Metrics("", keep_events=True), job_attempt=attempt)
    e.base_version = base_version
    return e


def identity(store, e, key, version, rollout_id=0, group="g"):
    return {"run_id": store.run, "sample_key": key, "task_id": "task", "group_id": f"r{rollout_id}_{group}",
            "labels": e.labels(rollout_id=rollout_id, version=version, attempt=1)}


def finished(store, e, session_id, sample, version, status="completed", rollout_id=0, versions=None):
    """One episode as the session server and the rollout manager leave it in the store."""
    key = e.key(rollout_id, sample)
    writer = store.open(store.run, session_id)
    for i, v in enumerate(versions or [version]):
        writer.append(ts.Turn(index=i, policy_version=v))
    e.finish(session_id, identity(store, e, key, version, rollout_id, f"g{sample.group_index}"), sample, status)
    return key


def test_reuse_rule(store):
    first = episodes(store, "attempt-1")
    sample = Sample(index=5, group_index=2, tokens=[1, 2], metadata={"reward": 1.0, "exit_status": "Submitted"})
    key = finished(store, first, "sess-a", sample, "0")
    assert key == "ep_r0_g2_s5"
    summary = first.lookup(key)[0]
    assert summary.status == ts.COMPLETED and summary.score == 1.0 and summary.outcome == "Submitted"
    assert not summary.extra  # lookups stay small: the sample is read only for the episode that is reused
    assert rollout.decode_sample(first.load_sample(summary))["tokens"] == [1, 2]

    assert first.reusable(summary, "0") is None and first.reusable(summary, "0", "task") is None
    assert first.reusable(summary, "0", "another-task") == "different_task"
    assert first.reusable(summary, "1") == "stale_version"
    assert first.reusable(summary, None) == "stale_version"

    # A resubmitted job: reuse only while the engines serve the version the new attempt started with.
    second = episodes(store, "attempt-2", base_version="0")
    assert second.reusable(summary, "0") is None
    key1 = finished(store, first, "sess-b", Sample(index=37, group_index=9, tokens=[3], metadata={}), "1", rollout_id=1)
    later = second.lookup(key1)[0]
    assert second.reusable(later, "1") == "stale_attempt"  # same number, retrained weights
    assert first.reusable(later, "1") is None

    # An episode whose turns span two policy versions is never reused.
    key_m = finished(store, first, "sess-m", Sample(index=40, group_index=10, tokens=[4], metadata={}), "2",
                     rollout_id=2, versions=["1", "2"])
    assert first.reusable(first.lookup(key_m)[0], "2") == "stale_version"

    # An episode whose turns never reached the store is not reused: their policy versions are not known.
    key_n = first.key(3, Sample(index=41, group_index=10, tokens=[5], metadata={}))
    first.finish("sess-n", identity(store, first, key_n, "0", 3), Sample(index=41, group_index=10, tokens=[5], metadata={}),
                 "completed")
    assert first.reusable(first.lookup(key_n)[0], "0") == "no_turns"

    # Not finished, or finished without a usable result.
    store.open(store.run, "sess-c")
    store.register(store.run, "sess-c", sample_key="ep_r0_g2_s6")
    assert second.reusable(second.lookup("ep_r0_g2_s6")[0], "0") == "not_done"
    key_failed = finished(store, first, "sess-d", Sample(index=7, group_index=2, tokens=[], metadata={}), "0", "aborted")
    failed = second.lookup(key_failed)[0]
    assert failed.status == ts.INFRA_FAILED and second.reusable(failed, "0") == "not_done"


def test_episode_given_up_without_a_session_id_closes_the_session_trajectory(store):
    e = episodes(store, "attempt-1")
    store.open(store.run, "sess-x")
    # What the agent wrapper does at dispatch.
    store.register(store.run, "sess-x", sample_key="ep_r0_g0_s2", labels={rollout.LABEL_JOB_ATTEMPT: "attempt-1"})
    # An earlier attempt's trajectory under the same key is left alone.
    store.open(store.run, "sess-earlier")
    store.register(store.run, "sess-earlier", sample_key="ep_r0_g0_s2", labels={rollout.LABEL_JOB_ATTEMPT: "attempt-0"})
    assert e.close_unfinished("ep_r0_g0_s2", "aborted") == 1
    assert store.summary("sess-x").status == ts.INFRA_FAILED
    assert e.close_unfinished("ep_r0_g0_s2", "aborted") == 0
    assert store.summary("sess-earlier").status == ts.RUNNING


def test_sample_that_cannot_be_stored_faithfully_is_not_stored(store):
    e = episodes(store, "attempt-1")
    sample = Sample(index=9, group_index=3, tokens=[object()], metadata={})
    key = finished(store, e, "sess-o", sample, "0")
    summary = e.lookup(key)[0]
    assert summary.status == ts.COMPLETED and not store.summary("sess-o", extra=True).extra
    assert e.pick([summary], "0") == (None, None, ["no_sample"])
    assert any(ev["event"] == "sample_not_stored" for ev in e.metrics.events)


def test_sample_above_the_store_limit_is_finished_without_it(store):
    e = episodes(store, "attempt-1")
    sample = Sample(index=11, group_index=3, tokens=[1], metadata={"blob": os.urandom(20 << 20).hex()})
    key = finished(store, e, "sess-big", sample, "0")
    summary = e.lookup(key)[0]
    assert summary.status == ts.COMPLETED and e.load_sample(summary) is None
    assert any(ev["event"] == "sample_not_stored" for ev in e.metrics.events)


def test_outcome_is_cut_to_the_store_limit(store):
    e = episodes(store, "attempt-1")
    sample = Sample(index=12, group_index=3, tokens=[1], metadata={"exit_status": "e\x00" + "x" * 5000})
    key = finished(store, e, "sess-out", sample, "0")
    outcome = e.lookup(key)[0].outcome
    assert len(outcome.encode()) == 4096 and "\x00" not in outcome


def test_pick_takes_the_newest_reusable_trajectory(store):
    e = episodes(store, "attempt-1")
    sample = Sample(index=1, group_index=0, tokens=[1], metadata={})
    key = finished(store, e, "old-failed", sample, "0", status="aborted")
    finished(store, e, "good", sample, "0")
    chosen, payload, reasons = e.pick(e.lookup(key), "0")
    assert chosen.trajectory_id == "good" and reasons == [] and rollout.decode_sample(payload)["tokens"] == [1]
    chosen, payload, reasons = e.pick(e.lookup(key), "1")
    assert chosen is None and payload is None and reasons == ["stale_version", "not_done"]


def test_new_attempt_cancels_what_a_dead_attempt_left_running(store):
    dead = episodes(store, "attempt-1")
    finished(store, dead, "done", Sample(index=0, group_index=0, tokens=[1], metadata={}), "0")
    store.open(store.run, "in-flight")
    store.register(store.run, "in-flight", sample_key="ep_r0_g0_s1", labels={rollout.LABEL_JOB_ATTEMPT: "attempt-1"})
    store.open(store.run, "unregistered")  # a session whose agent never started

    new = episodes(store, "attempt-2")
    store.open(store.run, "mine")
    store.register(store.run, "mine", labels={rollout.LABEL_JOB_ATTEMPT: "attempt-2"})
    assert new.cancel_orphans() == 2
    status = {t: store.summary(t).status for t in ("done", "in-flight", "unregistered", "mine")}
    assert status == {"done": ts.COMPLETED, "in-flight": ts.CANCELLED, "unregistered": ts.CANCELLED, "mine": ts.RUNNING}
    # The first finish wins: the dead attempt's late result does not replace the cancellation.
    dead.finish("in-flight", identity(store, dead, "ep_r0_g0_s1", "0"), Sample(index=1, group_index=0, tokens=[1], metadata={}),
                "completed")
    assert any(e["event"] == "finish_error" for e in dead.metrics.events)
    assert store.summary("in-flight").status == ts.CANCELLED
    # A cancelled trajectory opens without a write token, so the session server does not rebuild it.
    assert store.open(store.run, "in-flight").finished


def test_agent_wrapper_registers_the_session_under_the_sample_key(store):
    ident = {"run_id": store.run, "sample_key": "ep_r0_g0_s0", "task_id": "t", "group_id": "r0_g0", "labels": {"a": "b"}}
    assert agent.register("http://10.0.0.1:30004/sessions/abc123", ident, client=store) == "abc123"
    s = store.summary("abc123")
    assert (s.sample_key, s.task_id, s.group_id, s.labels["a"]) == ("ep_r0_g0_s0", "t", "r0_g0", "b")
    assert agent.session_id_from_url("http://h/sessions/abc123/v1") == "abc123"


class _FakeStatus(enum.Enum):
    PENDING = "pending"
    COMPLETED = "completed"
    ABORTED = "aborted"


class _FakeSample(SimpleNamespace):
    Status = _FakeStatus

    def to_dict(self):
        return {**vars(self), "status": self.status.value}

    @staticmethod
    def from_dict(d):
        return _FakeSample(**{**d, "status": _FakeStatus(d["status"])})


@pytest.fixture
def fake_miles(monkeypatch):
    """Stand-ins for the two Miles modules that the generate wrapper imports."""
    base_types = types.ModuleType("miles.rollout.base_types")
    base_types.GenerateFnOutput = lambda samples: SimpleNamespace(samples=samples)
    miles_types = types.ModuleType("miles.utils.types")
    miles_types.Sample = _FakeSample
    for name, module in {"miles": types.ModuleType("miles"), "miles.rollout": types.ModuleType("miles.rollout"),
                         "miles.rollout.base_types": base_types, "miles.utils": types.ModuleType("miles.utils"),
                         "miles.utils.types": miles_types}.items():
        monkeypatch.setitem(sys.modules, name, module)


def _gin():
    args = SimpleNamespace(custom_agent_function_path=SimpleNamespace(path=rollout.AGENT_FUNCTION_PATH))
    sample = _FakeSample(index=3, group_index=1, tokens=[], status=_FakeStatus.PENDING, metadata={"instance_id": "task-1"})
    return SimpleNamespace(sample=sample, evaluation=False, args=args)


def test_generate_wrapper_finishes_reuses_and_handles_odd_outputs(store, fake_miles):
    calls = []

    def generate_with(result):
        async def orig(gin):
            assert rollout.METADATA_KEY in gin.sample.metadata  # the identity for the agent wrapper
            calls.append(gin.sample.index)
            session_id = f"sess-{len(calls)}"
            store.open(store.run, session_id).append(ts.Turn(index=0, policy_version="0"))
            ident = gin.sample.metadata[rollout.METADATA_KEY]
            store.register(store.run, session_id, sample_key=ident["sample_key"], labels=ident["labels"])
            return SimpleNamespace(samples=result(gin.sample, session_id))
        return orig

    def one(sample, session_id):
        return _FakeSample(**{**vars(sample), "tokens": [1, 2, 3], "status": _FakeStatus.COMPLETED,
                              "metadata": {"session_id": session_id, "reward": 1.0}})

    first = rollout.make_generate(generate_with(one), episodes(store, "attempt-1"), lambda: (0, "0"))
    out = asyncio.run(first(_gin()))
    assert calls == [3] and rollout.METADATA_KEY not in out.samples.metadata
    assert store.summary("sess-1").status == ts.COMPLETED and store.summary("sess-1").task_id == "task-1"

    # A resubmitted job under the same policy version gets the stored sample and generates nothing.
    second = rollout.make_generate(generate_with(one), episodes(store, "attempt-2"), lambda: (0, "0"))
    reused = asyncio.run(second(_gin())).samples
    assert calls == [3] and reused.tokens == [1, 2, 3] and reused.status == _FakeStatus.COMPLETED

    # A generate function that returns no sample, or several: the episode is closed and never reused.
    empty = rollout.make_generate(generate_with(lambda s, sid: []), episodes(store, "attempt-3"), lambda: (1, "0"))
    assert asyncio.run(empty(_gin())).samples == []
    assert store.summary("sess-2").status == ts.INFRA_FAILED
    several = rollout.make_generate(generate_with(lambda s, sid: [one(s, sid), one(s, sid)]), episodes(store, "attempt-3"),
                                    lambda: (2, "0"))
    assert len(asyncio.run(several(_gin())).samples) == 2
    assert store.summary("sess-3").status == ts.COMPLETED and not store.summary("sess-3", extra=True).extra


@pytest.mark.parametrize("error, session, status", [(asyncio.CancelledError, "sess-c", ts.CANCELLED),
                                                    (RuntimeError, "sess-f", ts.INFRA_FAILED)])
def test_cancelled_or_failed_episode_is_closed_in_the_store(store, fake_miles, error, session, status):
    async def orig(gin):
        ident = gin.sample.metadata[rollout.METADATA_KEY]
        store.open(store.run, session)
        store.register(store.run, session, sample_key=ident["sample_key"], labels=ident["labels"])
        raise error

    wrapped = rollout.make_generate(orig, episodes(store, "attempt-1"), lambda: (0, "0"))
    with pytest.raises(error):
        asyncio.run(wrapped(_gin()))
    for _ in range(50):
        if store.summary(session).status == status:
            break
        time.sleep(0.1)
    assert store.summary(session).status == status


def test_sample_that_json_would_change_is_not_stored(store):
    e = episodes(store, "attempt-1")
    for i, bad in enumerate(({"turn_rewards": {0: 1.0}}, {"pair": (1, 2)})):
        sample = Sample(index=20 + i, group_index=5, tokens=[1], metadata=bad)
        key = finished(store, e, f"sess-j{i}", sample, "0")
        assert e.pick(e.lookup(key), "0") == (None, None, ["no_sample"])
