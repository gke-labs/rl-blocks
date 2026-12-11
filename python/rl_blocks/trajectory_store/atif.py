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

"""Maps a trajectory of the Trajectory Store to an ATIF document.

ATIF is the Agent Trajectory Interchange Format of the Harbor project. The mapping is
the one that "ATIF mapping" in the Trajectory Store specification defines. It is a pure
function of what ``TrajectoryStoreClient.get`` returns with ``include_details=True``:
the summary and every turn. The store has no call for it.
"""

from __future__ import annotations

from typing import Any, Sequence

from google.protobuf import json_format

from rl_blocks.trajectory_store.v1alpha1 import trajectory_store_pb2 as pb

#: The ATIF version of the documents that ``to_atif`` builds.
SCHEMA_VERSION = "ATIF-v1.8"

#: The key of the object, in the ``extra`` object of the root and of every step, that
#: holds the fields ATIF does not have.
EXTENSION_KEY = "rl_blocks"

_SOURCES = {
    pb.STEP_SOURCE_SYSTEM: "system",
    pb.STEP_SOURCE_USER: "user",
    pb.STEP_SOURCE_AGENT: "agent",
}

_STATUS_PREFIX = "TRAJECTORY_STATUS_"


class NoStepsError(ValueError):
    """The trajectory has no steps. ATIF requires one, so it has no document."""


def _set_string(o: dict, key: str, value: str) -> None:
    if value:
        o[key] = value


def _set_struct(o: dict, key: str, value) -> None:
    if len(value.fields) > 0:
        o[key] = json_format.MessageToDict(value)


def _time(ts) -> str:
    # RFC 3339 in UTC, with 0, 3, 6 or 9 digits after the second.
    return ts.ToJsonString()


def _content(c) -> tuple[Any, bool]:
    """A string, or a list of parts when the content has parts. False when it holds nothing."""
    if len(c.parts) == 0:
        return c.text, c.text != ""
    parts = []
    for part in c.parts:
        kind = part.WhichOneof("part")
        if kind == "text":
            parts.append({"type": "text", "text": part.text})
        elif kind == "image":
            parts.append({"type": "image", "source": {"media_type": part.image.media_type, "path": part.image.path}})
        elif kind == "audio":
            source = {"media_type": part.audio.media_type, "path": part.audio.path}
            if part.audio.HasField("duration_sec"):
                source["duration_sec"] = part.audio.duration_sec
            parts.append({"type": "audio", "source": source})
    return parts, True


def _result(r) -> dict:
    o: dict = {}
    _set_string(o, "source_call_id", r.source_call_id)
    value, ok = _content(r.content)
    if ok:
        o["content"] = value
    if len(r.subagent_trajectory_ref) > 0:
        refs = []
        for ref in r.subagent_trajectory_ref:
            item: dict = {}
            _set_string(item, "trajectory_id", ref.trajectory_id)
            _set_string(item, "trajectory_path", ref.trajectory_path)
            _set_string(item, "session_id", ref.session_id)
            _set_struct(item, "extra", ref.extra)
            refs.append(item)
        o["subagent_trajectory_ref"] = refs
    _set_struct(o, "extra", r.extra)
    return o


def _with_extension(extra, extension: dict) -> dict:
    o = json_format.MessageToDict(extra)
    o[EXTENSION_KEY] = extension
    return o


def _step(turn, s, prompt: list[int]) -> dict:
    """Maps one step. ``prompt`` is the model input of an agent step, rebuilt."""
    if s.source not in _SOURCES:
        raise ValueError(f"step {s.step_id} has the source {s.source}, which ATIF does not have")
    o: dict = {"step_id": s.step_id, "source": _SOURCES[s.source]}
    if s.HasField("timestamp"):
        o["timestamp"] = _time(s.timestamp)
    elif turn.HasField("create_time"):
        o["timestamp"] = _time(turn.create_time)
    message, ok = _content(s.message)
    o["message"] = message if ok else ""
    _set_string(o, "model_name", s.model_name)
    effort = s.WhichOneof("reasoning_effort")
    if effort == "reasoning_effort_label":
        _set_string(o, "reasoning_effort", s.reasoning_effort_label)
    elif effort == "reasoning_effort_score":
        o["reasoning_effort"] = s.reasoning_effort_score
    _set_string(o, "reasoning_content", s.reasoning_content)
    if len(s.tool_calls) > 0:
        calls = []
        for call in s.tool_calls:
            item = {"tool_call_id": call.tool_call_id, "function_name": call.function_name, "arguments": {}}
            _set_struct(item, "arguments", call.arguments)
            _set_struct(item, "extra", call.extra)
            calls.append(item)
        o["tool_calls"] = calls
    metrics: dict = {}
    if s.HasField("metrics"):
        m = s.metrics
        for field in ("prompt_tokens", "completion_tokens", "cached_tokens", "cost_usd"):
            if m.HasField(field):
                metrics[field] = getattr(m, field)
        if len(m.completion_token_ids) > 0:
            metrics["completion_token_ids"] = list(m.completion_token_ids)
        if len(m.logprobs) > 0:
            metrics["logprobs"] = list(m.logprobs)
        _set_struct(metrics, "extra", m.extra)
    if len(prompt) > 0:
        metrics["prompt_token_ids"] = prompt
    if metrics:
        o["metrics"] = metrics
    if s.HasField("llm_call_count"):
        o["llm_call_count"] = s.llm_call_count
    if s.HasField("is_copied_context"):
        o["is_copied_context"] = s.is_copied_context
    extension: dict = {"turn_index": turn.index}
    if s.source == pb.STEP_SOURCE_AGENT:
        # Always written on an agent step: an empty policy version counts as a value.
        extension["policy_version"] = s.policy_version
    if s.HasField("reward"):
        extension["reward"] = s.reward
    if s.HasField("done"):
        extension["done"] = s.done
    if s.prompt_prefix_len != 0:
        extension["prompt_prefix_len"] = s.prompt_prefix_len
    o["extra"] = _with_extension(s.extra, extension)
    return o


def to_atif(summary: pb.TrajectorySummary, turns: Sequence[pb.Turn]) -> dict:
    """Maps a stored trajectory to an ATIF document, as a dict that ``json.dumps`` takes.

    ``summary`` and ``turns`` are what ``TrajectoryStoreClient.get`` returns for the whole
    trajectory with ``include_details=True``. Without the details the document lacks the
    agent, the notes and the extra data of the trajectory.

    ``TrajectoryStoreClient.get_for_atif`` reads exactly that input.

    Raises ``NoStepsError`` for a trajectory without a step, and ``ValueError`` for input
    that is not one state of a trajectory: a number of turns that is not the summary's
    ``num_turns``, turns that do not start at index 0 or leave one out, results with no
    agent step before them, or a ``prompt_prefix_len`` above the length of the sequence
    it refers to.
    """
    if len(turns) != summary.num_turns:
        raise ValueError(
            f"the summary counts {summary.num_turns} turns and {len(turns)} were given: the mapping needs the summary "
            "and exactly its turns"
        )
    steps: list[dict] = []
    # agent is the mapped step of the last agent step so far, which the results of later
    # turns belong to. sequence is its full sequence: the token ids of its input and of
    # its reply.
    agent: dict | None = None
    sequence: list[int] = []
    totals: dict = {}
    for i, turn in enumerate(turns):
        if turn.index != i:
            raise ValueError(f"position {i} holds the turn with index {turn.index}: the mapping needs every turn, from the first")
        if len(turn.results) > 0:
            if agent is None:
                raise ValueError(f"turn {i} carries results and no agent step comes before it")
            observation = agent.setdefault("observation", {"results": []})
            observation["results"].extend(_result(r) for r in turn.results)
        for s in turn.steps:
            prompt: list[int] = []
            is_agent = s.source == pb.STEP_SOURCE_AGENT
            if is_agent:
                prefix = s.prompt_prefix_len
                if prefix < 0 or prefix > len(sequence):
                    raise ValueError(
                        f"step {s.step_id} has prompt_prefix_len {prefix}, and the full sequence of the agent step "
                        f"before it has {len(sequence)} tokens"
                    )
                prompt = sequence[:prefix] + list(s.prompt_suffix_token_ids)
                sequence = prompt + list(s.metrics.completion_token_ids)
            mapped = _step(turn, s, prompt)
            if s.HasField("metrics"):
                for field in ("prompt_tokens", "completion_tokens", "cached_tokens", "cost_usd"):
                    if s.metrics.HasField(field):
                        totals[field] = totals.get(field, 0) + getattr(s.metrics, field)
            steps.append(mapped)
            if is_agent:
                agent = mapped
    if not steps:
        raise NoStepsError("the trajectory has no steps, and ATIF requires one")

    d = summary.description
    agent_info: dict = {"name": d.agent.name, "version": d.agent.version}
    _set_string(agent_info, "model_name", d.agent.model_name)
    if len(d.agent.tool_definitions) > 0:
        agent_info["tool_definitions"] = [json_format.MessageToDict(tool) for tool in d.agent.tool_definitions]
    _set_struct(agent_info, "extra", d.agent.extra)

    final: dict = {"total_steps": len(steps)}
    for field, name in (
        ("prompt_tokens", "total_prompt_tokens"),
        ("completion_tokens", "total_completion_tokens"),
        ("cached_tokens", "total_cached_tokens"),
        ("cost_usd", "total_cost_usd"),
    ):
        if field in totals:
            final[name] = totals[field]
    _set_struct(final, "extra", summary.metrics)

    try:
        status = pb.TrajectoryStatus.Name(summary.status)
    except ValueError:
        status = str(summary.status)
    if status.startswith(_STATUS_PREFIX):
        status = status[len(_STATUS_PREFIX):]
    extension: dict = {
        "run_id": summary.run_id,
        "status": status,
        "num_turns": summary.num_turns,
        "first_policy_version": summary.first_policy_version,
        "last_policy_version": summary.last_policy_version,
        "mixed_policy_versions": summary.mixed_policy_versions,
        "takeovers": summary.takeovers,
        "create_time": _time(summary.create_time),
        "update_time": _time(summary.update_time),
    }
    _set_string(extension, "sample_key", d.sample_key)
    _set_string(extension, "task_id", d.task_id)
    _set_string(extension, "group_id", d.group_id)
    if d.HasField("group_index"):
        extension["group_index"] = d.group_index
    if d.attempt != 0:
        extension["attempt"] = d.attempt
    if len(d.labels) > 0:
        extension["labels"] = dict(d.labels)
    if summary.HasField("total_reward"):
        extension["total_reward"] = summary.total_reward
    _set_string(extension, "outcome", summary.outcome)
    if len(summary.checkpoints) > 0:
        extension["checkpoints"] = [
            {"num_turns": cp.num_turns, "reference": cp.reference, "create_time": _time(cp.create_time)}
            for cp in summary.checkpoints
        ]
    if summary.HasField("finish_time"):
        extension["finish_time"] = _time(summary.finish_time)

    doc: dict = {
        "schema_version": SCHEMA_VERSION,
        "trajectory_id": summary.trajectory_id,
        "agent": agent_info,
        "steps": steps,
        "final_metrics": final,
        "extra": _with_extension(d.extra, extension),
    }
    _set_string(doc, "session_id", d.session_id)
    _set_string(doc, "notes", d.notes)
    _set_string(doc, "continued_trajectory_ref", d.continued_trajectory_ref)
    return doc
