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

"""The backend of Miles' session persistence hook, on stand-ins for Miles' objects and a real store."""

from __future__ import annotations

import threading
from types import SimpleNamespace

from fakes import FakeSample, FakeSession, Record, Status, commit_turn
from rl_blocks import trajectory_store as ts
from rl_blocks_miles import hook
from rl_blocks_miles.config import Metrics, Settings

ARGS = SimpleNamespace(custom_agent_function_path="my_agent.run", hf_checkpoint="model")


def _settings(store, attempt: str, run_id: str | None = "") -> Settings:
    return Settings(
        run_id=store.run if run_id == "" else run_id, store=store.target, write_mode="sync", metrics_dir=None,
        job_attempt=attempt, session_workers=None, session_port=None, rpc_timeout=10.0, read_timeout=60.0,
    )


def _backend(store, attempt: str = "a1", *, session_server: bool = True, **kwargs) -> hook.HookBackend:
    """The backend of one process: a session server, or the rollout process of a job attempt."""
    backend = hook.HookBackend(
        SimpleNamespace(output_store_backend_config=None) if session_server else None,
        settings=_settings(store, attempt, **kwargs), client=store, metrics=Metrics(keep_events=True),
        record_factory=Record, session_factory=lambda settings: FakeSession(**settings),
    )
    return backend


def _input(sample: FakeSample, evaluation: bool = False):
    return SimpleNamespace(sample=sample, evaluation=evaluation, args=ARGS)


def _rollout(version) -> SimpleNamespace:
    return SimpleNamespace(rollout_id=0, weight_version=version)


def _episode(store, owner: hook.HookBackend, server: hook.HookBackend, sample: FakeSample, session_id: str,
             *, turns: int = 2, version: str = "7", end: bool = True) -> FakeSample:
    """One episode as Miles runs it with the hook: the calls of both processes, in Miles' order."""
    assert owner.find_result(_input(sample)) is None
    session = FakeSession()
    server.on_create(session_id, session)
    owner.on_episode_start(session_id, _input(sample))
    for _ in range(turns):
        commit_turn(session, version=version)
        assert server.on_commit(session_id, session) is None
    assert server.before_collect(session_id, session) is None
    server.on_delete(session_id, session)
    result = FakeSample(**{**sample.__dict__, "response": "done", "reward": 1.0, "non_generation_time": 4.0})
    if end:
        owner.on_episode_end(session_id, _input(sample), SimpleNamespace(samples=result))
    return result


def test_a_session_server_saves_every_change_of_a_session(store):
    server = _backend(store)
    session = FakeSession(sampling_defaults={"top_k": 40})
    server.on_create("sid", session)
    assert store.summary("sid").description.session_id == "sid"
    for expected in (1, 2, 3):
        commit_turn(session)
        assert server.on_commit("sid", session) is None
        assert store.summary("sid").num_turns == expected
    session.rollback()
    assert server.before_collect("sid", session) is None
    assert store.summary("sid").num_turns == 2
    server.on_delete("sid", session)
    assert server.restore("sid") is None  # a deleted session is not rebuilt

    evaluation = FakeSession(evaluation=True)
    server.on_create("eval", evaluation)
    commit_turn(evaluation)
    assert server.on_commit("eval", evaluation) is None
    assert [s.trajectory_id for s in store.all()] == ["sid"]


def test_a_restarted_session_server_restores_a_session(store):
    first = _backend(store)
    session = FakeSession(sampling_defaults={"top_k": 40}, priority=2)
    first.on_create("sid", session)
    for _ in range(2):
        commit_turn(session)
        first.on_commit("sid", session)

    second = _backend(store)
    restored = second.restore("sid")
    assert restored.state() == session.state()
    assert second.restore("unknown") is None
    commit_turn(restored)
    assert second.on_commit("sid", restored) is None
    assert (store.summary("sid").num_turns, store.summary("sid").takeovers) == (3, 1)

    # The process that held the session before must stop serving it.
    commit_turn(session)
    assert first.on_commit("sid", session) is False
    assert store.summary("sid").num_turns == 3

    store.finish(store.run, "sid", ts.COMPLETED)
    assert _backend(store).restore("sid") is None
    with_output_store = hook.HookBackend(
        SimpleNamespace(output_store_backend_config={"kind": "x"}), settings=_settings(store, "a1"), client=store,
        metrics=Metrics(keep_events=True),
    )
    assert with_output_store.restore("sid") is None


def test_a_restore_that_fails_is_not_tried_again(store):
    first = _backend(store)
    session = FakeSession()
    first.on_create("sid", session)
    commit_turn(session)
    first.on_commit("sid", session)

    def broken(settings):
        raise RuntimeError("the stored turn does not replay")

    second = hook.HookBackend(
        SimpleNamespace(output_store_backend_config=None), settings=_settings(store, "a1"), client=store,
        metrics=Metrics(keep_events=True), record_factory=Record, session_factory=broken,
    )
    for _ in range(3):
        assert second.restore("sid") is None
    assert len(second.metrics.named("rehydrate")) == 1 and store.summary("sid").takeovers == 1


def test_the_rollout_process_registers_finishes_and_reuses_episodes(store):
    server = _backend(store)
    owner = _backend(store, "a1", session_server=False)
    owner.on_rollout_start(_rollout(7))
    sample = FakeSample(group_index=3, index=11, metadata={"instance_id": "task-1"})
    result = _episode(store, owner, server, sample, "sid-1")

    summary = store.summary("sid-1", details=True)
    d = summary.description
    assert (d.sample_key, d.task_id, d.group_id, d.attempt, d.agent.name) == ("g3_s11", "task-1", "g3", 1, "my_agent.run")
    assert d.labels["miles.job_attempt"] == "a1"
    assert (summary.status, summary.total_reward, summary.num_turns) == (ts.COMPLETED, 1.0, 2)
    # Within one attempt Miles asks again because it rejected the first result, as a fully async retry does.
    assert owner.find_result(_input(sample)) is None

    again = _backend(store, "a2", session_server=False)
    again.on_rollout_start(_rollout(7))
    found = again.find_result(_input(FakeSample(group_index=3, index=11, metadata={"instance_id": "task-1"})))
    assert found == FakeSample(**{**result.__dict__, "non_generation_time": 0.0})
    assert again.find_result(_input(sample)) is None  # the same stored episode is not offered twice
    assert again.find_result(_input(sample, evaluation=True)) is None
    assert again.find_result(_input(FakeSample(group_index=3, index=12))) is None
    # The attempt of an episode is counted here: Miles has no counter.
    _episode(store, again, server, FakeSample(group_index=3, index=11, prompt=[{"role": "user", "content": "x"}]), "sid-2")
    assert store.summary("sid-2").description.attempt == 2

    other_weights = _backend(store, "a3", session_server=False)
    other_weights.on_rollout_start(_rollout(8))
    assert other_weights.find_result(_input(sample)) is None
    unknown_weights = _backend(store, "a4", session_server=False)
    assert unknown_weights.find_result(_input(sample)) is None  # no rollout start was reported


def test_an_episode_without_an_end_is_cleaned_up_by_the_next_attempt(store):
    server = _backend(store)
    owner = _backend(store, "a1", session_server=False)
    owner.on_rollout_start(_rollout(7))
    _episode(store, owner, server, FakeSample(index=0), "sid", end=False)  # cancelled: Miles reports no end
    assert store.summary("sid").status == ts.RUNNING

    again = _backend(store, "a2", session_server=False)
    again.on_rollout_start(_rollout(7))
    assert again._owner().orphans_done.wait(30)  # cancelled in the background
    assert store.summary("sid").status == ts.CANCELLED
    assert again.find_result(_input(FakeSample(index=0))) is None


def test_an_aborted_episode_and_a_sample_in_the_output_store_are_not_reused(store):
    server = _backend(store)
    owner = _backend(store, "a1", session_server=False)
    owner.on_rollout_start(_rollout(7))
    aborted = FakeSample(index=0, status=Status.ABORTED)
    owner.on_episode_start("s0", _input(aborted))
    owner.on_episode_end("s0", _input(aborted), SimpleNamespace(samples=aborted))
    assert store.summary("s0").status == ts.INFRA_FAILED
    in_store = FakeSample(index=1, rollout_store_plan={"objects": 1})
    _episode(store, owner, server, in_store, "s1")

    again = _backend(store, "a2", session_server=False)
    again.on_rollout_start(_rollout(7))
    assert again.find_result(_input(FakeSample(index=0))) is None
    assert again.find_result(_input(FakeSample(index=1))) is None


def test_no_call_raises_when_the_store_is_down_or_the_backend_is_off(store):
    for backend_of in (lambda server: _backend(store, session_server=server),
                       lambda server: _backend(store, session_server=server, run_id=None)):
        server, owner = backend_of(True), backend_of(False)
        store.down = True
        session = FakeSession()
        sample = FakeSample()
        server.on_create("sid", session)
        commit_turn(session)
        assert server.on_commit("sid", session) is None
        assert server.before_collect("sid", session) is None
        assert server.restore("other") is None
        server.on_delete("sid", session)
        owner.on_rollout_start(_rollout(7))
        assert owner.find_result(_input(sample)) is None
        owner.on_episode_start("sid", _input(sample))
        owner.on_episode_end("sid", _input(sample), SimpleNamespace(samples=sample))
        store.down = False
    assert store.all() == []

    def broken(*args, **kwargs):
        raise RuntimeError("bug in the backend")

    server = _backend(store)
    server._writer = broken
    assert server.on_commit("sid", FakeSession()) is None and server.restore("sid") is None
    assert server.metrics.named("hook_error")


def test_the_rollout_side_takes_calls_from_many_threads(store):
    owner = _backend(store, "a1", session_server=False)
    owner.on_rollout_start(_rollout(7))

    def one(i: int) -> None:
        sample = FakeSample(group_index=i // 4, index=i)
        assert owner.find_result(_input(sample)) is None
        owner.on_episode_start(f"sid-{i}", _input(sample))
        owner.on_episode_end(f"sid-{i}", _input(sample), SimpleNamespace(samples=sample))

    threads = [threading.Thread(target=one, args=(i,)) for i in range(32)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    summaries = store.all()
    assert sorted(s.description.sample_key for s in summaries) == sorted(f"g{i // 4}_s{i}" for i in range(32))
    assert {s.status for s in summaries} == {ts.COMPLETED} and {s.description.attempt for s in summaries} == {1}
    assert not owner.metrics.named("hook_error")
