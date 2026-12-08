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

"""The shim on Miles' real session classes. Skipped where Miles is not installed."""

from __future__ import annotations

from types import SimpleNamespace

import pytest

lt = pytest.importorskip("miles.rollout.session.linear_trajectory")

from rl_blocks_miles import config, session_shim  # noqa: E402
from rl_blocks_miles.session import SessionPersistence  # noqa: E402


def test_restarted_registry_rebuilds_the_same_session(store):
    from miles.rollout.session.errors import SessionNotFoundError
    from miles.rollout.session.types import SessionRecord

    session_shim._installed = False
    session_shim.install(
        make=lambda: SessionPersistence(store, run_id=store.run, mode="sync", metrics=config.Metrics("", keep_events=True))
    )
    tito = SimpleNamespace(create_comparator=lambda: None)
    registry = lt.SessionRegistry(None, tito_tokenizer=tito)
    sid = registry.create_session(sampling_defaults={"temperature": 0.8})
    session = registry.get_session(sid)

    # Commit three turns the way SessionCore.chat_completions does.
    for i in range(3):
        if i == 0:
            request_messages, prompt = [{"role": "user", "content": "fix it"}], [1, 2, 3]
        else:
            request_messages = session.messages + [{"role": "tool", "content": f"out {i}", "tool_call_id": "c"}]
            prompt = session.token_ids + [100 + i]
        completion = [50 + i, 60 + i]
        assistant = {"role": "assistant", "content": f"step {i}", "reasoning_content": "hm"}
        body = {"messages": request_messages, "temperature": 0.8, "input_ids": prompt}
        out = [[-0.1234567890123 - i, tok, None] for tok in completion]
        meta = {"output_token_logprobs": out, "weight_version": "7", "completion_tokens": 2}
        response = {"model": "m", "choices": [{"message": assistant, "meta_info": meta, "finish_reason": "stop"}]}
        session.update_pretokenized_state(
            request_messages, assistant, prompt_token_ids=prompt, completion_token_ids=completion,
            max_trim_tokens=0, turn_args=body,
        )
        session.append_record(SessionRecord(
            timestamp=2.0 + i, request_timestamp=1.0 + i, method="POST", path="/v1/chat/completions",
            status_code=200, request=body, response=response,
        ))
    assert store.summary(sid).num_turns == 3 and store.summary(sid).last_policy_version == "7"

    restarted = lt.SessionRegistry(None, tito_tokenizer=tito)
    rebuilt = restarted.get_session(sid)
    assert rebuilt is not session
    assert rebuilt.messages == session.messages
    assert rebuilt.trajectory_token_ids == session.trajectory_token_ids
    assert rebuilt.generated_checkpoint_message_ends == session.generated_checkpoint_message_ends
    assert rebuilt.num_assistant == 3 and rebuilt.sampling_defaults == {"temperature": 0.8}
    assert rebuilt.turn_args_history == session.turn_args_history
    assert [r.model_dump() for r in rebuilt.records] == [r.model_dump() for r in session.records]
    assert store.summary(sid).takeovers == 1

    with pytest.raises(SessionNotFoundError):
        restarted.get_session("0" * 32)


def test_generate_wrapper_finishes_then_reuses_an_episode(store):
    import asyncio
    from copy import deepcopy

    from miles.rollout.base_types import GenerateFnInput, GenerateFnOutput
    from miles.utils.types import Sample

    from rl_blocks import trajectory_store as ts
    from rl_blocks_miles import rollout

    generated = []

    async def orig(gin):
        # What Miles' agentic generate hands back: a finished sample that carries its session id.
        assert rollout.METADATA_KEY in gin.sample.metadata
        generated.append(gin.sample.index)
        s = deepcopy(gin.sample)
        s.tokens, s.response, s.response_length = [1, 2, 3, 4], "ok", 2
        s.loss_mask, s.rollout_log_probs = [1, 1], [-0.25, -0.5]
        s.status = Sample.Status.COMPLETED
        s.metadata = {**s.metadata, "session_id": f"sess-{len(generated)}", "reward": 1.0, "exit_status": "Submitted"}
        store.open(store.run, s.metadata["session_id"]).append(ts.Turn(index=0, policy_version="0"))
        return GenerateFnOutput(samples=s)

    args = SimpleNamespace(custom_agent_function_path=SimpleNamespace(path=rollout.AGENT_FUNCTION_PATH))

    def gin():
        sample = Sample(index=3, group_index=1, prompt="p", metadata={"instance_id": "task-1"})
        return GenerateFnInput(state=SimpleNamespace(args=args), sample=sample, sampling_params={}, evaluation=False)

    def episodes(attempt):
        e = rollout.EpisodeStore(store, run_id=store.run, metrics=config.Metrics("", keep_events=True), job_attempt=attempt)
        e.base_version = "0"
        return e

    first = rollout.make_generate(orig, episodes("attempt-1"), lambda: (0, "0"))
    out = asyncio.run(first(gin()))
    assert generated == [3] and rollout.METADATA_KEY not in out.samples.metadata
    summary = store.summary("sess-1")
    assert (summary.sample_key, summary.task_id, summary.group_id) == ("ep_r0_g1_s3", "task-1", "r0_g1")
    assert summary.status == ts.COMPLETED and summary.score == 1.0

    # A resubmitted job repeats the step under the same policy version: the episode comes from the store.
    second = rollout.make_generate(orig, episodes("attempt-2"), lambda: (0, "0"))
    reused = asyncio.run(second(gin())).samples
    assert generated == [3]
    assert reused.tokens == [1, 2, 3, 4] and reused.rollout_log_probs == [-0.25, -0.5] and reused.loss_mask == [1, 1]
    assert reused.status == Sample.Status.COMPLETED and reused.reward is None
    assert reused.metadata["reward"] == 1.0 and reused.metadata["session_id"] == "sess-1"

    # After a weight update in the new attempt, the stored episode of the same step is not reused.
    third = rollout.make_generate(orig, episodes("attempt-2"), lambda: (0, "1"))
    asyncio.run(third(gin()))
    assert generated == [3, 3] and len(store.get_summaries(store.run, sample_keys=["ep_r0_g1_s3"]).summaries) == 2
