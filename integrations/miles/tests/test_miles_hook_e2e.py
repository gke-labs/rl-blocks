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

"""The hook backend on a Miles that carries the session persistence hook, with a fake engine and a real store.

Miles' own agentic generate function and Miles' own session server run here, unchanged. The session server is
a process of its own, as in a real run, so that it can be killed. The only adapter code in the path is the
backend that ``--session-persistence-path`` names.

The tests are skipped when the Miles under test has no ``miles/rollout/session/persistence.py``: the hook is
not in upstream Miles.
"""

from __future__ import annotations

import json
import os
import sys
import time
from pathlib import Path

import pytest

import miles_env as environment
from conftest import require_miles
from rl_blocks import trajectory_store as ts
from rl_blocks.trajectory_store import atif
from rl_blocks_miles import config
from rl_blocks_miles.supervisor import SessionPool, SessionProcess


@pytest.fixture(scope="module")
def hook_env(tmp_path_factory):
    require_miles()
    try:
        import miles.rollout.session.persistence  # noqa: F401
    except ImportError:
        if os.environ.get("MILES_HOOK_REQUIRED") == "1":
            pytest.fail("MILES_HOOK_REQUIRED=1 and this Miles has no miles/rollout/session/persistence.py")
        pytest.skip("this Miles does not carry the session persistence hook, which is not in upstream Miles")
    env = environment.build(os.environ["TRAJECTORY_STORE_TARGET"], str(tmp_path_factory.mktemp("hook-metrics")), hook=True)
    yield env
    env.close()


@pytest.fixture
def run(hook_env, store, monkeypatch):
    """One job with a run id of its own, and Miles' session server as a process that is started again when it dies."""
    from miles.rollout.session.persistence import load_rollout_persistence

    monkeypatch.setenv(config.ENV_RUN_ID, store.run)
    monkeypatch.setenv(config.ENV_STORE, store.target)
    monkeypatch.setenv(config.ENV_METRICS_DIR, hook_env.metrics_dir)
    hook_env.before_reply, hook_env.version = None, "7"
    process = SessionProcess("miles-session-server", "127.0.0.1", hook_env.session_port, hook_env.session_command)
    pool = SessionPool([process], env={**os.environ, "PYTHONPATH": os.pathsep.join(p for p in sys.path if p)})
    assert pool.start()
    hook_env.pool = pool
    load_rollout_persistence.cache_clear()  # a new job attempt builds its backend anew
    yield hook_env
    pool.stop()
    load_rollout_persistence.cache_clear()
    hook_env.before_reply = None


def _rollout_starts(env, weight_version: int = 7) -> None:
    """What Miles' rollout executor does before it asks the rollout function for a step."""
    from miles.rollout.base_types import RolloutFnTrainInput
    from miles.rollout.session.persistence import load_rollout_persistence

    load_rollout_persistence(env.args.session_persistence_path).on_rollout_start(
        RolloutFnTrainInput(rollout_id=0, weight_version=weight_version)
    )


def _events(env, name: str) -> list[dict]:
    found = []
    for path in Path(env.metrics_dir).glob("*.jsonl"):
        found += [e for e in map(json.loads, path.read_text().splitlines()) if e["event"] == name]
    return sorted(found, key=lambda e: e["t"])


def _training_fields(sample) -> dict:
    return {
        "tokens": sample.tokens, "response": sample.response, "response_length": sample.response_length,
        "loss_mask": sample.loss_mask, "rollout_log_probs": sample.rollout_log_probs, "status": sample.status,
    }


def _dump(name: str, document: dict) -> None:
    out = os.environ.get("MILES_TEST_OUT")
    if out:
        Path(out, f"{name}.json").write_text(json.dumps(document))


def test_an_episode_is_saved_through_the_hook(run, store):
    assert run.args.session_persistence_path == "rl_blocks_miles.hook.make_persistence"
    _rollout_starts(run)
    start = len(run.engine.request_log)
    sample = run.generate(environment.MILES_OWN, run.sample())
    assert sample.status.value == "completed" and len(run.engine.request_log) == start + 3

    (summary,) = store.all()
    d = summary.description
    # The trajectory is the Miles session.
    assert summary.trajectory_id == d.session_id == sample.metadata["session_id"]
    assert summary.status == ts.COMPLETED and summary.total_reward == 1.0 and summary.outcome == "Submitted"
    assert (d.sample_key, d.task_id, d.group_id, d.attempt) == ("g0_s0", "task-1", "g0", 1)
    assert (summary.num_turns, summary.first_policy_version, summary.mixed_policy_versions) == (3, "7", False)

    document = atif.to_atif(*store.get_for_atif(store.run, summary.trajectory_id))
    _dump("hook-episode", document)
    agents = [s for s in document["steps"] if s["source"] == "agent"]
    assert [s["source"] for s in document["steps"]] == ["user", "agent", "agent", "agent"]
    assert document["agent"]["name"] == "miles_test_agent.run"
    last = agents[-1]["metrics"]
    assert last["prompt_token_ids"] + last["completion_token_ids"] == sample.metadata["accumulated_token_ids"]
    for step, request in zip(agents, run.engine.request_log[start:]):
        assert step["metrics"]["prompt_token_ids"] == request["input_ids"]
    for step in agents[:2]:
        (call,) = step["tool_calls"]
        assert step["observation"]["results"] == [{"source_call_id": call["tool_call_id"], "content": environment.TOOL_RESULT}]


def test_a_killed_session_server_restores_its_session_through_the_hook(run, store):
    _rollout_starts(run)
    reference = run.generate(environment.MILES_OWN, run.sample(index=0))
    process = run.pool.processes[0]
    killed = []

    def kill_during_the_second_model_call(answered: int) -> None:
        if answered == 1 and not killed:
            killed.append(process.proc.pid)
            environment.kill(process.proc.pid)

    run.before_reply = kill_during_the_second_model_call
    sample = run.generate(environment.MILES_OWN, run.sample(index=1))

    assert process.launches == 2 and process.proc.pid != killed[0]
    assert sample.status.value == "completed"
    assert _training_fields(sample) == _training_fields(reference)
    summary = store.summary(sample.metadata["session_id"])
    assert (summary.status, summary.num_turns, summary.takeovers) == (ts.COMPLETED, 3, 1)
    (rebuilt,) = [e for e in _events(run, "rebuilt") if e["trajectory"] == summary.trajectory_id]
    assert rebuilt["turns"] == 1
    _dump("hook-episode-after-kill", atif.to_atif(*store.get_for_atif(store.run, summary.trajectory_id)))


def test_a_resubmitted_job_gets_the_finished_episode_from_the_hook(run, store):
    from miles.rollout.session.persistence import load_rollout_persistence

    _rollout_starts(run)
    log = run.engine.request_log
    start = len(log)
    first = run.generate(environment.MILES_OWN, run.sample(index=0))
    assert len(log) == start + 3

    load_rollout_persistence.cache_clear()  # the job died and was submitted again, with the same run id
    _rollout_starts(run)
    again = run.generate(environment.MILES_OWN, run.sample(index=0))
    assert again.to_dict() == first.to_dict()
    assert len(log) == start + 3 and len(store.all()) == 1  # no model call, no session

    other = run.generate(environment.MILES_OWN, run.sample(index=1))
    assert other.status.value == "completed" and len(log) == start + 6

    # Under other weights nothing is reused.
    load_rollout_persistence.cache_clear()
    run.version = "8"
    _rollout_starts(run, weight_version=8)
    fresh = run.generate(environment.MILES_OWN, run.sample(index=0))
    assert fresh.status.value == "completed" and len(log) == start + 9
