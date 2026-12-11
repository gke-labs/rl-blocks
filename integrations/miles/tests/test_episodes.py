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

"""The episode owner against a real store: identity, finish, reuse after a restart, and the engine version."""

from __future__ import annotations

import http.server
import json
import threading

from fakes import FakeSample, FakeSession, Status, commit_turn
from rl_blocks import trajectory_store as ts
from rl_blocks_miles import miles_seam, turns
from rl_blocks_miles.config import Metrics
from rl_blocks_miles.episodes import EpisodeStore
from rl_blocks_miles.miles_seam import EngineVersion


def _attempt(store, name: str, version: str | None = "7") -> EpisodeStore:
    episodes = EpisodeStore(store, run_id=store.run, job_attempt=name, metrics=Metrics(keep_events=True),
                            engine_version=lambda: version, orphan_retry_s=0.2)
    episodes._cooldown_s = 0.0
    episodes.start()
    assert episodes.orphans_done.wait(30)  # the cancelling of an earlier attempt's episodes runs in the background
    return episodes


def _run_episode(store, episodes: EpisodeStore, sample: FakeSample, *, turn_versions=("7", "7"),
                 status: str = "completed") -> str:
    """One episode as the generate function and a session process record it."""
    identity = episodes.identity(sample)
    trajectory_id = f"{identity['sample_key']}-a{identity['attempt']}-{episodes.job_attempt}"
    assert episodes.register(trajectory_id, identity)
    writer = store.open(store.run, trajectory_id)
    session = FakeSession()
    for version in turn_versions:
        commit_turn(session, version=version)
        writer.append(turns.to_turn(miles_seam.turn_view(session, len(session.records) - 1)))
    episodes.finish(trajectory_id, sample, status)
    return trajectory_id


def test_an_episode_is_registered_and_finished_with_its_identity(store):
    episodes = _attempt(store, "a1")
    sample = FakeSample(group_index=4, index=17, reward=0.5, metadata={"instance_id": "task-9", "exit_status": "Submitted"})
    trajectory_id = _run_episode(store, episodes, sample)

    summary = store.summary(trajectory_id, details=True)
    d = summary.description
    assert (d.sample_key, d.task_id, d.group_id, d.attempt) == ("g4_s17", "task-9", "g4", 1)
    assert d.labels["miles.job_attempt"] == "a1"
    assert (summary.status, summary.total_reward, summary.outcome) == (ts.COMPLETED, 0.5, "Submitted")
    assert "miles.sample" in d.extra.fields


def test_the_outcome_tells_an_agent_failure_from_a_lost_episode(store):
    episodes = _attempt(store, "a1")

    def end(name: str, sample, ended=None, turns=0) -> tuple:
        episodes.register(name, episodes.identity(sample or FakeSample(index=9)))
        writer = store.open(store.run, name)
        session = FakeSession()
        for _ in range(turns):
            commit_turn(session)
            writer.append(turns_of(session))
        episodes.finish(name, sample, ended)
        summary = store.summary(name)
        return summary.status, summary.outcome

    def turns_of(session):
        return turns.to_turn(miles_seam.turn_view(session, len(session.records) - 1))

    assert end("done", FakeSample(index=0), turns=1) == (ts.COMPLETED, "completed")
    assert end("agent-failed", FakeSample(index=1, status=Status.FAILED), turns=1) == (ts.INFRA_FAILED, "agent_failed")
    aborted = FakeSample(index=2, status=Status.ABORTED)
    assert end("no-call", aborted) == (ts.INFRA_FAILED, "agent_made_no_model_call")
    assert end("lost", aborted, turns=2) == (ts.INFRA_FAILED, "samples_not_collected")
    assert end("raised", None, "raised: RuntimeError") == (ts.INFRA_FAILED, "generate_raised: RuntimeError")
    assert end("cancelled", None, "cancelled") == (ts.CANCELLED, "cancelled")


def test_a_finished_episode_is_reused_by_a_later_attempt_only(store):
    first = _attempt(store, "a1")
    sample = FakeSample(group_index=0, index=0, tokens=[1, 2, 3], response="done", reward=1.0,
                        metadata={"instance_id": "task-1"})
    _run_episode(store, first, sample)
    # Within one attempt Miles asks again because it rejected the first result.
    assert first.reuse(sample) is None

    second = _attempt(store, "a2")
    stored = second.reuse(FakeSample(group_index=0, index=0, metadata={"instance_id": "task-1"}))
    assert FakeSample.from_dict(stored) == sample
    assert second.metrics.named("reuse")
    # Miles asks again for a sample when it rejected the result: the same stored episode is not offered twice.
    assert second.reuse(FakeSample(group_index=0, index=0, metadata={"instance_id": "task-1"})) is None
    assert second.reuse(FakeSample(group_index=0, index=1)) is None  # another sample
    # The same indexes with another task or another prompt are another sample.
    assert second.reuse(FakeSample(metadata={"instance_id": "task-2"})) is None
    assert second.reuse(FakeSample(prompt=[{"role": "user", "content": "other"}], metadata={"instance_id": "task-1"})) is None
    assert second.identity(FakeSample())["attempt"] == 2


def test_nothing_is_reused_under_other_weights(store):
    first = _attempt(store, "a1")
    _run_episode(store, first, FakeSample(index=0))
    _run_episode(store, first, FakeSample(index=1), turn_versions=("7", "8"))
    _run_episode(store, first, FakeSample(index=2), status="aborted")

    assert _attempt(store, "a2", version="8").reuse(FakeSample(index=0)) is None
    # An attempt that cannot read the version at its start reuses nothing, also when it can read it later:
    # by then the weights may have been updated.
    version = {"now": None}
    late = EpisodeStore(store, run_id=store.run, job_attempt="a3", engine_version=lambda: version["now"])
    late.start()
    version["now"] = "7"
    assert late.reuse(FakeSample(index=0)) is None
    same = _attempt(store, "a4", version="7")
    assert same.reuse(FakeSample(index=1)) is None  # its turns span two versions
    assert same.reuse(FakeSample(index=2)) is None  # it did not finish
    assert same.reuse(FakeSample(index=0)) is not None

    # Once the engines left the version the attempt started with, nothing is reused any more.
    current = {"version": "7"}
    moving = EpisodeStore(store, run_id=store.run, job_attempt="a5", metrics=Metrics(keep_events=True),
                          engine_version=lambda: current["version"])
    moving.start()
    current["version"] = None
    assert moving.reuse(FakeSample(index=0)) is None  # not readable right now: asked again next time
    current["version"] = "8"
    assert moving.reuse(FakeSample(index=0)) is None
    current["version"] = "7"
    assert moving.reuse(FakeSample(index=0)) is None
    assert moving.metrics.named("reuse_closed")


def test_a_new_attempt_cancels_what_earlier_attempts_left_unfinished(store):
    first = _attempt(store, "a1")
    identity = first.identity(FakeSample(index=0))
    assert identity["attempt"] == 1
    first.register("left-running", identity)
    store.open(store.run, "left-running")
    done = _run_episode(store, first, FakeSample(index=1))
    store.open(store.run, "not-registered-yet")  # a session whose episode has no job attempt label yet

    second = _attempt(store, "a2")
    mine = second.identity(FakeSample(index=2))
    second.register("mine", mine)
    assert second.cancel_orphans() == 0
    assert store.summary("left-running").status == ts.CANCELLED
    assert store.summary(done).status == ts.COMPLETED
    assert store.summary("mine").status == ts.PENDING
    assert store.summary("not-registered-yet").status == ts.RUNNING
    # The first finish wins: a late result from the dead attempt does not replace it.
    first.finish("left-running", FakeSample(index=0), "completed")
    assert store.summary("left-running").status == ts.CANCELLED

    # The attempt number counts every earlier episode of the sample, whatever became of it.
    again = second.identity(FakeSample(index=0))
    assert again["attempt"] == 2
    second.register("second-try", again)
    assert second.identity(FakeSample(index=0))["attempt"] == 3
    assert second.identity(FakeSample(index=1))["attempt"] == 2


def test_orphans_are_cancelled_once_the_store_is_back(store):
    first = _attempt(store, "a1")
    first.register("left-running", first.identity(FakeSample(index=0)))
    store.down = True
    second = EpisodeStore(store, run_id=store.run, job_attempt="a2", metrics=Metrics(keep_events=True),
                          engine_version=lambda: "7", orphan_retry_s=0.2)
    second.start()  # returns at once: the store is not asked on this path
    assert not second.orphans_done.wait(1) and second.metrics.named("cancel_orphans_error")
    store.down = False
    assert second.orphans_done.wait(30)
    assert store.summary("left-running").status == ts.CANCELLED


def test_a_sample_that_json_cannot_carry_is_finished_without_it(store):
    episodes = _attempt(store, "a1")
    sample = FakeSample(metadata={"array": object()})
    trajectory_id = _run_episode(store, episodes, sample)
    assert store.summary(trajectory_id).status == ts.COMPLETED
    assert episodes.metrics.named("sample_not_stored")
    assert _attempt(store, "a2").reuse(FakeSample()) is None
    # A sample whose arrays live in the output store names objects that are deleted after training.
    in_store = _run_episode(store, episodes, FakeSample(index=1, rollout_store_plan={"objects": 1}))
    assert "miles.sample" not in store.summary(in_store, details=True).description.extra.fields


def test_store_failures_do_not_raise(store):
    episodes = _attempt(store, "a1")
    store.down = True
    sample = FakeSample(status=Status.ABORTED)
    assert episodes.register("t", episodes.identity(sample)) is False
    episodes.finish("t", sample, "aborted")
    assert episodes.reuse(sample) is None
    assert episodes.cancel_orphans() is None
    assert episodes.identity(sample)["attempt"] == 2  # counted here while the store cannot be asked
    assert episodes.metrics.named("register_error") and episodes.metrics.named("finish_error")


class _Engines(http.server.BaseHTTPRequestHandler):
    versions = [7, 7]

    def do_GET(self):
        port = self.server.server_address[1]
        if self.path == "/workers":
            body = {"workers": [{"url": f"http://127.0.0.1:{port}/e0@0"}, {"url": f"http://127.0.0.1:{port}/e0@1"},
                                {"url": f"http://127.0.0.1:{port}/e1"}]}
        elif self.path.endswith("/model_info"):
            body = {"weight_version": self.versions[int(self.path[2])]}
        else:
            self.send_error(404)
            return
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


def test_the_engine_version_is_read_through_the_router():
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _Engines)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        url = f"http://127.0.0.1:{server.server_address[1]}"
        assert EngineVersion(url, ttl=0).read() == "7"
        _Engines.versions = [7, 8]
        assert EngineVersion(url, ttl=0).read() is None  # the engines do not agree
        assert EngineVersion("http://127.0.0.1:1", ttl=0, timeout=0.5).read() is None
    finally:
        server.shutdown()


def test_a_stored_episode_that_could_not_be_read_is_offered_again(store):
    first = _attempt(store, "a1")
    _run_episode(store, first, FakeSample(index=0))
    second = _attempt(store, "a2")
    real_get = store._client.get
    store._client.get = lambda *args, **kwargs: (_ for _ in ()).throw(ConnectionError("read failed"))
    try:
        assert second.reuse(FakeSample(index=0)) is None
    finally:
        store._client.get = real_get
    assert second.reuse(FakeSample(index=0)) is not None


def test_a_store_that_never_answers_costs_an_episode_one_wait(store):
    import socket
    import time

    from rl_blocks import trajectory_store

    # Accepts connections and never answers, so every call runs into its time limit.
    silent = socket.socket()
    silent.bind(("127.0.0.1", 0))
    silent.listen(16)
    client = trajectory_store.TrajectoryStoreClient(f"127.0.0.1:{silent.getsockname()[1]}", timeout=1.0)
    try:
        episodes = EpisodeStore(client, run_id="r", job_attempt="a1", metrics=Metrics(keep_events=True),
                                engine_version=lambda: "7")
        episodes.start()
        sample = FakeSample(index=0)
        t0 = time.monotonic()
        assert episodes.reuse(sample) is None  # the one call that waits for the time limit
        identity = episodes.identity(sample)
        assert episodes.register("t", identity) is False
        episodes.finish("t", sample)
        waited = time.monotonic() - t0
        assert identity["attempt"] == 1 and waited < 2.5, waited
        errors = [e["error"] for e in episodes.metrics.named("lookup_error")]
        assert len(errors) == 2 and "did not answer a moment ago" in errors[1]
    finally:
        client.close()
        silent.close()
