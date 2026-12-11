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

"""The adapter on Miles itself, with a fake engine and a real store: no GPU and no inference engine.

Each test runs episodes through ``rl_blocks_miles.generate.generate`` the way Miles' rollout does: Miles' args
parsed from a vanilla agentic command line plus the adapter's switch, Miles' generate state, Miles' own agentic
generate function underneath, and the adapter's session process started as a child.
"""

from __future__ import annotations

import json
import os
import time
from dataclasses import replace
from pathlib import Path

import pytest

import miles_env as environment
from rl_blocks import trajectory_store as ts
from rl_blocks.trajectory_store import atif
from rl_blocks_miles import config
from rl_blocks_miles import generate as adapter


@pytest.fixture
def run(miles_env, store, monkeypatch):
    """One job with a run id of its own. Stops the adapter's session processes at the end."""
    monkeypatch.setenv(config.ENV_RUN_ID, store.run)
    miles_env.before_reply = None
    miles_env.version = "7"
    yield miles_env
    adapter.shutdown()
    miles_env.before_reply = None


def _events(env, name: str) -> list[dict]:
    """Events from the metrics files of this process and of the session processes."""
    found = []
    for path in Path(env.metrics_dir).glob("*.jsonl"):
        for line in path.read_text().splitlines():
            event = json.loads(line)
            if event["event"] == name:
                found.append(event)
    return sorted(found, key=lambda e: e["t"])


def _training_fields(sample) -> dict:
    return {
        "tokens": sample.tokens, "response": sample.response, "response_length": sample.response_length,
        "loss_mask": sample.loss_mask, "rollout_log_probs": sample.rollout_log_probs, "status": sample.status,
        "weight_versions": [v.to_dict() for v in sample.weight_versions],
    }


def _dump(name: str, document: dict) -> None:
    out = os.environ.get("MILES_TEST_OUT")
    if out:
        Path(out, f"{name}.json").write_text(json.dumps(document))


def test_the_adapters_flags_reach_the_generate_function(miles_env):
    path = miles_env.args.custom_generate_function_path
    assert getattr(path, "path", path) == environment.ADAPTER
    assert miles_env.args.trajectory_store_address == os.environ["TRAJECTORY_STORE_TARGET"]
    assert miles_env.args.trajectory_store_session_workers == 1
    assert miles_env.args.custom_agent_function_mode == "inline"


def test_an_episode_is_saved_and_its_sample_is_the_one_miles_builds(run, store):
    start = len(run.engine.request_log)
    own = run.generate(environment.MILES_OWN, run.sample())
    requests_per_episode = len(run.engine.request_log) - start
    assert requests_per_episode == 3 and own.status.value == "completed"

    sample = run.generate(environment.ADAPTER, run.sample())

    # The sample comes from Miles' own code, so it is the sample that Miles' own path gives.
    assert _training_fields(sample) == _training_fields(own)
    assert sample.metadata["reward"] == 1.0 and sample.metadata["session_id"]
    assert len(run.engine.request_log) == start + 2 * requests_per_episode

    (summary,) = store.all()
    d = summary.description
    assert summary.status == ts.COMPLETED and summary.total_reward == 1.0 and summary.outcome == "Submitted"
    assert (d.sample_key, d.task_id, d.group_id, d.attempt) == ("g0_s0", "task-1", "g0", 1)
    assert d.session_id == sample.metadata["session_id"]
    assert (summary.num_turns, summary.first_policy_version, summary.mixed_policy_versions) == (3, "7", False)

    # Every model call is in the store with its exact tokens and log-probs, as a valid ATIF document.
    full, turns = store.get_for_atif(store.run, summary.trajectory_id)
    document = atif.to_atif(full, turns)
    _dump("episode", document)
    agents = [s for s in document["steps"] if s["source"] == "agent"]
    assert [s["source"] for s in document["steps"]] == ["user", "agent", "agent", "agent"]
    assert [s["step_id"] for s in document["steps"]] == [1, 2, 3, 4]
    assert document["agent"]["name"] == "miles_test_agent.run" and document["agent"]["version"].startswith("miles-")
    assert document["agent"]["model_name"] == run.checkpoint and document["session_id"] == d.session_id
    last = agents[-1]["metrics"]
    assert last["prompt_token_ids"] + last["completion_token_ids"] == sample.metadata["accumulated_token_ids"]
    for step, request in zip(agents, run.engine.request_log[start + requests_per_episode:]):
        assert step["metrics"]["prompt_token_ids"] == request["input_ids"]
        assert len(step["metrics"]["logprobs"]) == len(step["metrics"]["completion_token_ids"]) > 0
        assert step["llm_call_count"] == 1 and step["extra"]["rl_blocks"]["policy_version"] == "7"
    # The result of each tool call is on the step that made the call.
    for step in agents[:2]:
        (call,) = step["tool_calls"]
        assert step["observation"]["results"] == [{"source_call_id": call["tool_call_id"], "content": environment.TOOL_RESULT}]
    assert "observation" not in agents[2]


def test_a_killed_session_process_is_rebuilt_from_the_store_and_the_agent_continues(run, store):
    reference = run.generate(environment.MILES_OWN, run.sample())
    killed = []

    def kill_during_the_second_model_call(answered: int) -> None:
        if answered == 1 and not killed:
            process = adapter._runtime.pool.processes[0]
            killed.append((process.proc.pid, process.port, time.time()))
            environment.kill(process.proc.pid)

    run.before_reply = kill_during_the_second_model_call
    sample = run.generate(environment.ADAPTER, run.sample())

    ((pid, port, _),) = killed
    process = adapter._runtime.pool.processes[0]
    assert process.launches == 2 and process.port == port and process.proc.pid != pid
    # The episode was not lost and not dispatched again: one trajectory, finished, with the same sample.
    assert sample.status.value == "completed"
    assert _training_fields(sample) == _training_fields(reference)
    (summary,) = store.all()
    assert (summary.status, summary.num_turns, summary.takeovers) == (ts.COMPLETED, 3, 1)

    (rebuilt,) = [e for e in _events(run, "rebuilt") if e["trajectory"] == summary.trajectory_id]
    assert rebuilt["turns"] == 1 and rebuilt["session"] == sample.metadata["session_id"]
    assert rebuilt["miles_session"] != rebuilt["session"]
    (read,) = [e for e in _events(run, "rehydrate") if e["trajectory"] == summary.trajectory_id]
    assert read["outcome"] == "read" and read["turns"] == 1
    assert [e["pid"] for e in _events(run, "session_process_exit")][-1] == pid
    _dump("episode-after-kill", atif.to_atif(*store.get_for_atif(store.run, summary.trajectory_id)))
    # Every turn was stored against the prompt and reply of the call before, and Miles' own token checkpoint
    # of that call was the same sequence. This is the contract check of session-state on this Miles.
    assert len(_events(run, "turn_write")) >= 3 and _events(run, "sequence_mismatch") == []


def test_a_resubmitted_job_reuses_the_finished_episode(run, store):
    log = run.engine.request_log
    start = len(log)
    first = run.generate(environment.ADAPTER, run.sample(index=0))
    assert len(log) == start + 3

    adapter.shutdown()  # the job died. The same command line is submitted again, with the same run id.
    again = run.generate(environment.ADAPTER, run.sample(index=0))
    assert again.to_dict() == first.to_dict()
    assert len(log) == start + 3  # nothing was generated
    assert len(store.all()) == 1 and len(_events(run, "reuse")) >= 1

    # A sample that the dead attempt did not finish is generated.
    other = run.generate(environment.ADAPTER, run.sample(index=1))
    assert other.status.value == "completed" and len(log) == start + 6
    assert sorted(s.description.sample_key for s in store.all()) == ["g0_s0", "g0_s1"]

    # Under other weights nothing is reused.
    adapter.shutdown()
    run.version = "8"
    fresh = run.generate(environment.ADAPTER, run.sample(index=0))
    assert fresh.status.value == "completed" and len(log) == start + 9
    assert len(store.all()) == 3


def test_a_new_attempt_cancels_the_episodes_a_dead_attempt_left_running(run, store):
    store.register(store.run, "left-by-a-dead-attempt", sample_key="g0_s7", labels={"miles.job_attempt": "dead"})
    store.open(store.run, "left-by-a-dead-attempt")
    run.generate(environment.ADAPTER, run.sample(index=0))
    assert adapter._runtime.episodes.orphans_done.wait(60)  # cancelled in the background
    assert store.summary("left-by-a-dead-attempt").status == ts.CANCELLED


def test_the_run_goes_on_when_the_store_is_unreachable(run, store, monkeypatch):
    load = config.Settings.load
    # This job's store address answers nothing, in this process and in the session processes it starts.
    monkeypatch.setattr(
        config.Settings, "load", staticmethod(lambda args=None: replace(load(args), store="127.0.0.1:1", rpc_timeout=2.0))
    )
    before = len(run.engine.request_log)
    sample = run.generate(environment.ADAPTER, run.sample(index=0))
    assert sample.status.value == "completed" and len(run.engine.request_log) == before + 3
    assert store.all() == []


def test_evaluation_runs_on_miles_own_session_server(run, store):
    from miles.rollout.base_types import GenerateFnInput
    from miles.rollout.inference_rollout.compatibility import load_generate_function
    from miles.utils.async_utils import run as run_async

    fn = load_generate_function(environment.ADAPTER)
    input = GenerateFnInput(state=run.state, sample=run.sample(), sampling_params=dict(environment.SAMPLING), evaluation=True)
    sample = run_async(fn(input)).samples
    assert sample.status.value == "completed"
    assert store.all() == [] and adapter._runtime is None
