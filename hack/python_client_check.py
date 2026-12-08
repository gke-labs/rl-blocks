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

import sys
import time

import grpc

from rl_blocks import trajectory_store as ts


def turn(i: int) -> ts.Turn:
    return ts.Turn(
        index=i,
        input_messages=[ts.Message(role="user" if i == 0 else "tool", content=f"input {i}")],
        output=ts.Message(
            role="assistant",
            content=f"reply {i}",
            tool_calls=[ts.ToolCall(id=f"call-{i}", name="bash", arguments='{"command": "ls"}')],
        ),
        model="check-model",
        usage=ts.Usage(prompt_tokens=10, completion_tokens=3, latency_ms=5),
        tokens=ts.TokenRecord(output_token_ids=[i, 2, 3], output_logprobs=[-0.1, -0.2, -0.3]),
        policy_version="v1",
    )


def main() -> None:
    target = sys.argv[1]
    run_id = f"python-check-{time.time_ns()}"
    # A store that was just started may not be listening yet.
    channel = grpc.insecure_channel(target)
    grpc.channel_ready_future(channel).result(timeout=120)
    with ts.TrajectoryStoreClient(target, channel=channel) as store:
        store.register(run_id, "a", sample_key="r0_g0_s0", task_id="task", group_id="g0", labels={"training_step": "0"})

        first = store.open(run_id, "a")
        assert not first.finished and first.summary.num_turns == 0
        assert isinstance(first.write_token, str) and first.write_token
        assert first.append(turn(0)) == 1

        # A second writer takes over. The first can no longer write.
        second = store.open(run_id, "a")
        assert second.summary.num_turns == 1 and second.write_token != first.write_token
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
        assert turns[2].output.tool_calls[0].name == "bash"
        assert list(turns[3].tokens.output_token_ids) == [3, 2, 3]
        assert abs(turns[3].tokens.output_logprobs[1] + 0.2) < 1e-6
        assert summary.takeovers == 1 and [c.reference for c in summary.checkpoints] == ["snapshot://a/2", "snapshot://a/3"]

        done = second.finish(ts.COMPLETED, score=1.0, outcome="tests passed", extra={"sample": b"opaque"})
        assert not done.already_finished and done.summary.status == ts.COMPLETED and done.summary.score == 1.0
        # The first finish wins: the same status again changes nothing, another status is refused.
        again = store.finish(run_id, "a", ts.COMPLETED, score=0.0)
        assert again.already_finished and again.summary.score == 1.0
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
        summary, _ = store.get(run_id, "a", summary_only=True, include_extra=True)
        assert summary.status == ts.COMPLETED and summary.score == 1.0 and summary.extra["sample"] == b"opaque"
        assert not store.get(run_id, "a", summary_only=True)[0].extra

        found = store.get_summaries(run_id, sample_keys=["r0_g0_s0", "missing"], statuses=[ts.COMPLETED])
        assert len(found.summaries) == 1 and list(found.missing_sample_keys) == ["missing"]
        listed = list(store.list(run_id, statuses=[ts.COMPLETED], labels={"training_step": "0"}))
        assert [s.trajectory_id for s in listed] == ["a"]
    print("PASS python client")


if __name__ == "__main__":
    main()
