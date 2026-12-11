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

"""The generate function, with a stand-in for Miles' generate function and a real store."""

from __future__ import annotations

import asyncio
import time
from dataclasses import dataclass, replace
from types import SimpleNamespace

import pytest

from fakes import FakeSample, FakeSession, Status, commit_turn
from rl_blocks import trajectory_store as ts
from rl_blocks_miles import generate as adapter
from rl_blocks_miles import miles_seam, turns
from rl_blocks_miles.config import Metrics
from rl_blocks_miles.episodes import EpisodeStore


@dataclass(frozen=True)
class Input:
    sample: FakeSample
    evaluation: bool = False
    args: object = None
    instance: str | None = None  # where the stand-in for Miles' generate function was sent


@dataclass
class Output:
    samples: object


class _Miles:
    """Stands for Miles' agentic generate function: runs an episode of two model calls on the instance."""

    def __init__(self, store):
        self.store = store
        self.calls: list[Input] = []
        self.fail: BaseException | None = None
        self.status = Status.COMPLETED

    async def __call__(self, input: Input) -> Output:
        self.calls.append(input)
        if input.instance is not None and not self.store.down:
            writer = self.store.open(self.store.run, input.instance)
            session = FakeSession()
            for _ in range(2):
                commit_turn(session)
                writer.append(turns.to_turn(miles_seam.turn_view(session, len(session.records) - 1)))
        if self.fail is not None:
            raise self.fail
        return Output(replace(input.sample, response="done", reward=1.0, status=self.status, non_generation_time=5.0))


@pytest.fixture
def miles(store, monkeypatch):
    fake = _Miles(store)
    monkeypatch.setattr(miles_seam, "miles_generate", lambda: fake)
    monkeypatch.setattr(miles_seam, "generate_output", Output)
    monkeypatch.setattr(miles_seam, "input_for_instance", lambda input, instance: replace(input, instance=instance))
    yield fake
    adapter._runtime, adapter._runtime_failed = None, False


def _attempt(store, name: str):
    """Puts the runtime of a job attempt in place, without session processes."""
    episodes = EpisodeStore(store, run_id=store.run, job_attempt=name, metrics=Metrics(keep_events=True),
                            engine_version=lambda: "7")
    episodes._cooldown_s = 0.0
    episodes.start()
    adapter._runtime = SimpleNamespace(episodes=episodes, instance_for=lambda trajectory_id: trajectory_id)
    adapter._runtime_failed = False
    return episodes


def _wait_for_status(store, trajectory_id: str, status) -> None:
    deadline = time.monotonic() + 10
    while store.summary(trajectory_id).status != status and time.monotonic() < deadline:
        time.sleep(0.05)
    assert store.summary(trajectory_id).status == status


def test_an_episode_is_registered_run_on_the_adapters_instance_and_finished(store, miles):
    _attempt(store, "a1")
    sample = FakeSample(group_index=2, index=5, metadata={"instance_id": "task-1"})
    output = asyncio.run(adapter.generate(Input(sample)))

    assert output.samples.response == "done"
    (call,) = miles.calls
    assert call.instance.startswith("g2_s5-a1-") and call.sample is sample
    summary = store.summary(call.instance)
    assert (summary.status, summary.total_reward, summary.num_turns) == (ts.COMPLETED, 1.0, 2)
    assert (summary.description.sample_key, summary.description.task_id) == ("g2_s5", "task-1")


def test_a_restarted_job_gets_a_finished_episode_from_the_store(store, miles):
    _attempt(store, "a1")
    sample = FakeSample(group_index=0, index=0)
    first = asyncio.run(adapter.generate(Input(sample)))

    _attempt(store, "a2")
    again = asyncio.run(adapter.generate(Input(FakeSample(group_index=0, index=0))))
    # The time the agent spent outside generation belongs to the step that ran the episode.
    assert again.samples == replace(first.samples, non_generation_time=0.0)
    assert len(miles.calls) == 1 and len(store.all()) == 1  # nothing was generated or recorded for it

    other = asyncio.run(adapter.generate(Input(FakeSample(group_index=0, index=1))))
    assert other.samples.response == "done" and len(miles.calls) == 2


def test_an_episode_that_miles_gives_up_is_finished_as_failed(store, miles):
    _attempt(store, "a1")
    miles.status = Status.ABORTED
    asyncio.run(adapter.generate(Input(FakeSample())))
    assert store.summary(miles.calls[0].instance).status == ts.INFRA_FAILED

    miles.fail = RuntimeError("the session contract broke")
    with pytest.raises(RuntimeError):
        asyncio.run(adapter.generate(Input(FakeSample(index=1))))
    _wait_for_status(store, miles.calls[1].instance, ts.INFRA_FAILED)

    miles.fail = asyncio.CancelledError()
    with pytest.raises(asyncio.CancelledError):
        asyncio.run(adapter.generate(Input(FakeSample(index=2))))
    _wait_for_status(store, miles.calls[2].instance, ts.CANCELLED)


def test_evaluation_and_samples_without_an_index_go_to_miles_unchanged(store, miles):
    _attempt(store, "a1")
    asyncio.run(adapter.generate(Input(FakeSample(), evaluation=True)))
    asyncio.run(adapter.generate(Input(FakeSample(index=None))))
    assert [c.instance for c in miles.calls] == [None, None] and store.all() == []


def test_the_run_goes_on_without_the_adapter_when_it_cannot_start(store, miles, monkeypatch):
    monkeypatch.delenv("RL_BLOCKS_RUN_ID", raising=False)
    args = SimpleNamespace(use_session_server=True)  # no run id
    for index in (0, 1):
        output = asyncio.run(adapter.generate(Input(FakeSample(index=index), args=args)))
        assert output.samples.response == "done"
    assert [c.instance for c in miles.calls] == [None, None] and adapter._runtime_failed


def test_the_run_goes_on_when_the_store_is_down(store, miles):
    episodes = _attempt(store, "a1")
    store.down = True
    output = asyncio.run(adapter.generate(Input(FakeSample())))
    assert output.samples.response == "done"
    assert episodes.metrics.named("register_error") and episodes.metrics.named("finish_error")


@pytest.mark.parametrize("flags, message", [
    ({"trajectory_store_session_workers": 0}, "at least 1"),
    ({"trajectory_store_session_workers": -2}, "at least 1"),
    ({"trajectory_store_session_port": 65530, "trajectory_store_session_workers": 8}, "are not ports"),
])
def test_bad_worker_counts_and_ports_turn_the_adapter_off_before_anything_starts(monkeypatch, flags, message):
    monkeypatch.setattr(miles_seam, "session_server_version", lambda args: "v1")
    monkeypatch.setattr(miles_seam, "miles_instance_ids", lambda args: ["i-0"])
    monkeypatch.setattr(miles_seam, "contract_problems", lambda: [])
    monkeypatch.setattr(miles_seam, "bind_and_advertise_hosts", lambda args: ("127.0.0.1", "127.0.0.1", "127.0.0.1"))
    args = SimpleNamespace(trajectory_store_run_id="r", **flags)
    with pytest.raises(ValueError, match=message):
        adapter._Runtime(args)
