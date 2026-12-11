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

"""Exercises a running trajectory store through the Python client.

Usage: python hack/python_client_check.py <host:port>
"""

import json
import pathlib
import sys
import time

import grpc
from google.protobuf import json_format

from rl_blocks import trajectory_store as ts
from rl_blocks.trajectory_store import atif

FIXTURES = pathlib.Path(__file__).resolve().parent.parent / "blocks" / "trajectory-store" / "testdata" / "atif"


def turn(i: int) -> ts.Turn:
    """Turn i as a turn writer stores it: the result of the call before, a user message on the first, the reply."""
    steps = []
    if i == 0:
        steps.append(ts.Step(source=ts.USER, message=ts.Content(text="Fix the failing test.")))
    steps.append(
        ts.Step(
            source=ts.AGENT,
            message=ts.Content(text=f"reply {i}"),
            model_name="check-model",
            tool_calls=[ts.ToolCall(tool_call_id=f"call-{i}", function_name="bash", arguments=ts.to_struct({"command": "ls"}))],
            metrics=ts.Metrics(
                prompt_tokens=10,
                completion_tokens=3,
                completion_token_ids=[i, 2, 3],
                logprobs=[-0.1, -0.2, -0.3],
                extra=ts.to_struct({"latency_ms": 5}),
            ),
            llm_call_count=1,
            policy_version="v1",
            prompt_prefix_len=0 if i == 0 else 4,
            prompt_suffix_token_ids=[7, i],
        )
    )
    results = [] if i == 0 else [ts.ObservationResult(source_call_id=f"call-{i - 1}", content=ts.Content(text=f"output {i - 1}"))]
    return ts.Turn(index=i, results=results, steps=steps)


def check_mapping_fixture() -> None:
    """The mapping of the shared fixture is the document that the Go client builds from it."""
    data = json.loads((FIXTURES / "trajectory.json").read_text())
    summary = json_format.ParseDict(data["summary"], ts.TrajectorySummary())
    turns = [json_format.ParseDict(t, ts.Turn()) for t in data["turns"]]
    got = json.loads(json.dumps(atif.to_atif(summary, turns)))
    want = json.loads((FIXTURES / "document.json").read_text())
    assert got == want, f"the mapping built\n{json.dumps(got, indent=1, sort_keys=True)}\nwant\n{json.dumps(want, indent=1, sort_keys=True)}"
    try:
        atif.to_atif(summary, [])
    except atif.NoStepsError:
        pass
    else:
        raise AssertionError("a trajectory without steps was mapped to a document")


def main() -> None:
    target = sys.argv[1]
    check_mapping_fixture()
    run_id = f"python-check-{time.time_ns()}"
    # A store that was just started may not be listening yet.
    channel = grpc.insecure_channel(target)
    grpc.channel_ready_future(channel).result(timeout=120)
    with ts.TrajectoryStoreClient(target, channel=channel) as store:
        registered = store.register(
            run_id, "a", sample_key="r0_g0_s0", task_id="task", group_id="g0", group_index=0, labels={"training_step": "0"},
            agent=ts.Agent(name="check-agent", version="1"), extra={"seed": 7},
        )
        assert registered.description.task_id == "task" and registered.description.group_index == 0
        assert not registered.description.HasField("agent"), "a write returned the details"
        try:
            store.register(run_id, "a", ts.describe(task_id="task"), group_id="g1")
        except TypeError:
            pass
        else:
            raise AssertionError("a description and keyword fields together were accepted")

        first = store.open(run_id, "a")
        assert not first.finished and first.summary.num_turns == 0
        assert isinstance(first.write_token, str) and first.write_token
        assert first.append(turn(0)) == 1

        # A second writer takes over. The first can no longer write.
        second = store.open(run_id, "a")
        assert second.summary.num_turns == 1 and second.summary.num_steps == 2 and second.write_token != first.write_token
        try:
            first.append(turn(1))
        except ts.StaleWriterError:
            pass
        else:
            raise AssertionError("the replaced writer was not rejected")
        for i in range(1, 5):
            second.append(turn(i))
        second.record_checkpoint(3, "snapshot://a/3")
        # A checkpoint needs no token, and a token that is not current is refused.
        store.record_checkpoint(run_id, "a", 2, "snapshot://a/2")
        try:
            store.record_checkpoint(run_id, "a", 2, "snapshot://a/other", write_token=first.write_token)
        except ts.StaleWriterError:
            pass
        else:
            raise AssertionError("a checkpoint with a stale token was not rejected")
        assert second.truncate(4) == 4

        summary, turns = store.get(run_id, "a")
        assert [t.index for t in turns] == [0, 1, 2, 3], [t.index for t in turns]
        assert [s.step_id for t in turns for s in t.steps] == [1, 2, 3, 4, 5]
        assert turns[2].steps[0].tool_calls[0].function_name == "bash"
        assert turns[2].results[0].source_call_id == "call-1"
        assert list(turns[3].steps[0].metrics.completion_token_ids) == [3, 2, 3]
        assert turns[3].steps[0].metrics.logprobs[1] == -0.2
        assert summary.takeovers == 1 and [c.reference for c in summary.checkpoints] == ["snapshot://a/2", "snapshot://a/3"]

        done = second.finish(ts.COMPLETED, total_reward=1.0, outcome="tests passed", extra={"sample": "opaque"})
        assert not done.already_finished and done.summary.status == ts.COMPLETED and done.summary.total_reward == 1.0
        # The first finish wins: the same status again changes nothing, another status is refused.
        again = store.finish(run_id, "a", ts.COMPLETED, total_reward=0.0)
        assert again.already_finished and again.summary.total_reward == 1.0
        try:
            store.finish(run_id, "a", ts.INFRA_FAILED)
        except ts.FinishedError:
            pass
        else:
            raise AssertionError("a finished trajectory was finished with another status")
        reopened = store.open(run_id, "a")
        assert reopened.finished and reopened.write_token is None
        # A handle on a finished trajectory cannot change the result. Repeating the
        # same finish, as a restarted writer would, is answered as already done.
        assert reopened.finish(ts.COMPLETED).already_finished
        try:
            reopened.finish(ts.INFRA_FAILED)
        except ts.FinishedError:
            pass
        else:
            raise AssertionError("a finished trajectory was finished again through a writer")
        # Metrics can still be set, and nothing else changes.
        measured = store.update_metrics(run_id, "a", {"advantage": 0.5})
        assert measured.metrics["advantage"] == 0.5 and measured.status == ts.COMPLETED

        summary, turns = store.get(run_id, "a", include_details=True)
        assert summary.status == ts.COMPLETED and summary.total_reward == 1.0
        assert summary.description.extra["sample"] == "opaque" and summary.description.extra["seed"] == 7
        assert summary.description.agent.name == "check-agent"
        assert not store.get(run_id, "a", summary_only=True)[0].description.HasField("extra")

        # The trajectory as an ATIF document.
        doc = atif.to_atif(summary, turns)
        json.dumps(doc)
        assert doc["schema_version"] == "ATIF-v1.8" and doc["agent"]["name"] == "check-agent"
        assert [s["step_id"] for s in doc["steps"]] == [1, 2, 3, 4, 5]
        assert [s["source"] for s in doc["steps"]] == ["user", "agent", "agent", "agent", "agent"]
        # The results of each turn are in the observation of the agent step before it.
        assert doc["steps"][2]["observation"]["results"][0]["source_call_id"] == "call-1"
        assert "observation" not in doc["steps"][4]
        # The model input is rebuilt from the prefix shared with the call before.
        assert doc["steps"][1]["metrics"]["prompt_token_ids"] == [7, 0]
        assert doc["steps"][2]["metrics"]["prompt_token_ids"] == [7, 0, 0, 2, 7, 1]
        assert doc["final_metrics"] == {"total_steps": 5, "total_prompt_tokens": 40, "total_completion_tokens": 12, "extra": {"advantage": 0.5}}
        assert doc["extra"]["rl_blocks"]["status"] == "COMPLETED" and doc["extra"]["seed"] == 7

        found = store.get_summaries(run_id, sample_keys=["r0_g0_s0", "missing"], statuses=[ts.COMPLETED])
        assert len(found.summaries) == 1 and list(found.missing_sample_keys) == ["missing"]
        listed = list(store.list(run_id, statuses=[ts.COMPLETED], labels={"training_step": "0"}))
        assert [s.trajectory_id for s in listed] == ["a"]
    print("PASS python client")


if __name__ == "__main__":
    main()
