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

"""Mapping between one model call of a Miles session and one turn of the Trajectory Store.

``to_turn`` takes a view of a session checkpoint, as ``miles_seam.turn_view`` returns it:

* ``index``: the position of the model call in the session.
* ``record``: the session record as a dict: ``timestamp``, ``request_timestamp``, ``method``, ``path``,
  ``status_code``, ``request`` (with ``input_ids``) and ``response``.
* ``messages``: the messages this call added to the session, the model's reply last.
* ``message_end``: how many messages the session holds after this call.
* ``previous_tokens``: prompt plus completion token ids of the call before, empty for the first call.
* ``previous_request_messages``: the ``messages`` of the request before, or None.
* ``previous_reply``: the reply of the call before, or None.

The turn it builds:

* ``results``: the tool messages the call added. A result names the tool call it answers when the reply
  before made that call and no other result of the turn names it. Tool messages before any reply are kept
  only in ``miles.turn``, because the store takes results only after an agent step.
* ``steps``: the system and user messages the call added, then the reply as one agent step with the token
  ids, the log-probs, the policy version and the model name.
* ``extra["miles.turn"]`` of the agent step: a JSON text with what else a session needs to be rebuilt
  exactly: the added messages as Miles stored them, the request and the response record without the fields
  that the step already holds, and the log-probs that are not finite numbers. It is a text, not a JSON
  object, so that integers come back as integers.

``replay_plan`` is the inverse: it turns stored turns into the calls that commit them to a new session.
"""

from __future__ import annotations

import json
import math
from typing import Any, Iterable

import orjson
from google.protobuf import struct_pb2

from rl_blocks.trajectory_store.v1alpha1 import trajectory_store_pb2 as pb
from rl_blocks_miles.config import clip_name

EXTRA_TURN = "miles.turn"
EXTRA_SESSION = "miles.session"
_MAX_TIMESTAMP = 253402300799  # the last second of the year 9999


def lcp(a: list[int], b: list[int]) -> int:
    """Length of the longest common prefix. Compares slices, which is much faster than a Python loop."""
    n = min(len(a), len(b))
    if a[:n] == b[:n]:
        return n
    lo, hi = 0, n  # a[:lo] == b[:lo] holds, a[:hi] == b[:hi] does not
    while hi - lo > 1:
        mid = (lo + hi) // 2
        if a[lo:mid] == b[lo:mid]:
            lo = mid
        else:
            hi = mid
    return lo


def version_of(response: dict) -> str:
    """The weight version the engine put in its reply, or ""."""
    try:
        meta = response["choices"][0]["meta_info"]
        version = meta.get("weight_version")
        if version is None and meta.get("weight_versions"):
            version = meta["weight_versions"][-1].get("version")
    except (KeyError, IndexError, TypeError, AttributeError):
        return ""
    return "" if version is None else str(version)


def session_extra(settings: dict) -> dict:
    """The ``extra`` of a trajectory description that keeps what a session was created with."""
    return {EXTRA_SESSION: json.dumps(settings, separators=(",", ":"))}


def session_settings(extra: struct_pb2.Struct) -> dict | None:
    """The inverse of ``session_extra``. None when the trajectory holds no session settings."""
    if EXTRA_SESSION not in extra.fields:
        return None
    return json.loads(extra.fields[EXTRA_SESSION].string_value)


def _text(value: Any) -> str:
    if value is None:
        return ""
    return value if isinstance(value, str) else json.dumps(value, ensure_ascii=False)


def _content(value: Any) -> pb.Content:
    if value is None:
        return pb.Content()
    if isinstance(value, str):
        return pb.Content(text=value)
    if isinstance(value, list):
        parts = []
        for part in value:
            if isinstance(part, dict) and part.get("type") == "text" and isinstance(part.get("text"), str):
                parts.append(pb.ContentPart(text=part["text"]))
            else:
                parts.append(pb.ContentPart(text=_text(part)))
        return pb.Content(parts=parts) if parts else pb.Content()
    return pb.Content(text=_text(value))


def _refuse_constant(name: str):
    raise ValueError(f"{name} is not a JSON number")


def _struct(value: dict) -> struct_pb2.Struct:
    out = struct_pb2.Struct()
    out.update(value)
    return out


def _finite(value: Any) -> bool:
    """True when a JSON value holds no number that the store refuses."""
    if isinstance(value, float):
        return math.isfinite(value)
    if isinstance(value, dict):
        return all(_finite(v) for v in value.values())
    if isinstance(value, list):
        return all(_finite(v) for v in value)
    return True


def _tool_call(call: dict) -> pb.ToolCall:
    """ATIF wants the arguments as a JSON object. Arguments that are not one are kept as text in ``extra``."""
    function = call.get("function") or {}
    raw = function.get("arguments")
    arguments = None
    try:
        parsed = json.loads(raw, parse_constant=_refuse_constant) if isinstance(raw, str) else raw
        if isinstance(parsed, dict) and _finite(parsed):
            arguments = _struct(parsed)
    except Exception:
        arguments = None
    out = pb.ToolCall(tool_call_id=_text(call.get("id")), function_name=_text(function.get("name")))
    if arguments is not None:
        out.arguments.CopyFrom(arguments)
    elif raw not in (None, ""):
        out.extra.CopyFrom(_struct({"arguments_text": _text(raw)}))
    return out


def _compact_messages(messages: list, previous: list | None) -> Any:
    """Request messages as the count shared with the previous request plus the new tail."""
    if previous is None:
        return messages
    n = 0
    for a, b in zip(previous, messages):
        if a != b:
            break
        n += 1
    return {"$prev": n, "tail": messages[n:]}


def _expand_messages(value: Any, previous: list | None) -> list:
    if isinstance(value, dict) and "$prev" in value:
        return list((previous or [])[: value["$prev"]]) + list(value["tail"])
    return value


def to_turn(view: dict) -> pb.Turn:
    """One session checkpoint as a turn. Raises when the checkpoint cannot be stored exactly."""
    i = view["index"]
    record = view["record"]
    request, response = record["request"], record["response"]
    prompt_ids = request["input_ids"]
    choice = response["choices"][0]
    out = choice["meta_info"]["output_token_logprobs"]
    completion_ids = [int(t[1]) for t in out]
    logprobs, odd = [], []
    for k, t in enumerate(out):
        value = t[0]
        if isinstance(value, (int, float)) and not isinstance(value, bool) and math.isfinite(value):
            logprobs.append(float(value))
        else:
            # The store refuses a number that JSON cannot hold. The exact value stays in miles.turn.
            logprobs.append(0.0)
            odd.append([k, None if value is None else repr(float(value))])

    messages = view["messages"]
    added, reply = messages[:-1], messages[-1]
    open_calls = {_text(c.get("id")) for c in (view["previous_reply"] or {}).get("tool_calls") or []} - {""}
    results, steps = [], []
    for message in added:
        role = message.get("role")
        if role == "tool":
            if i == 0:
                continue
            call_id = _text(message.get("tool_call_id"))
            if call_id in open_calls:
                open_calls.discard(call_id)
            else:
                call_id = ""
            results.append(pb.ObservationResult(source_call_id=call_id, content=_content(message.get("content"))))
        elif role in ("system", "developer"):
            steps.append(pb.Step(source=pb.STEP_SOURCE_SYSTEM, message=_content(message.get("content"))))
        elif role == "user":
            steps.append(pb.Step(source=pb.STEP_SOURCE_USER, message=_content(message.get("content"))))

    prefix_len = lcp(prompt_ids, view["previous_tokens"]) if i > 0 else 0
    third = [t[2] if len(t) > 2 else None for t in out]
    placeholder = {
        "$from_step": len(out),
        "third": third if any(x is not None for x in third) else None,
        "len": [len(t) for t in out] if any(len(t) != 3 for t in out) else None,
    }
    compact_request = {k: v for k, v in request.items() if k != "input_ids"}
    if "messages" in compact_request:
        compact_request["messages"] = _compact_messages(
            compact_request["messages"], view["previous_request_messages"]
        )
    compact_choice = {**choice, "meta_info": {**choice["meta_info"], "output_token_logprobs": placeholder}}
    kept = {
        "record": {
            **{k: v for k, v in record.items() if k not in ("request", "response")},
            "request": compact_request,
            "response": {**response, "choices": [compact_choice, *response["choices"][1:]]},
        },
        "messages": messages,
        "message_end": view["message_end"],
        "odd_logprobs": odd,
    }

    latency_ms = 0.0
    if record.get("request_timestamp") is not None:
        latency_ms = round((record["timestamp"] - record["request_timestamp"]) * 1000.0, 3)
    agent = pb.Step(
        source=pb.STEP_SOURCE_AGENT,
        message=_content(reply.get("content")),
        reasoning_content=_text(reply.get("reasoning_content")),
        tool_calls=[_tool_call(c) for c in reply.get("tool_calls") or []],
        model_name=clip_name(response.get("model")),
        policy_version=clip_name(version_of(response)),
        llm_call_count=1,
        prompt_prefix_len=prefix_len,
        prompt_suffix_token_ids=prompt_ids[prefix_len:],
        metrics=pb.Metrics(
            prompt_tokens=len(prompt_ids),
            completion_tokens=len(completion_ids),
            completion_token_ids=completion_ids,
            logprobs=logprobs,
            extra=_struct({"latency_ms": latency_ms if math.isfinite(latency_ms) else 0.0}),
        ),
        extra=_struct({EXTRA_TURN: orjson.dumps(kept).decode()}),
    )
    timestamp = record.get("timestamp")
    if isinstance(timestamp, (int, float)) and 0 < timestamp < _MAX_TIMESTAMP:
        agent.timestamp.FromNanoseconds(int(timestamp * 1e9))
    steps.append(agent)
    return pb.Turn(index=i, results=results, steps=steps)


def agent_step(turn: pb.Turn) -> pb.Step | None:
    """The agent step of a turn that this adapter wrote, or None for any other turn."""
    if not turn.steps:
        return None
    step = turn.steps[-1]
    if step.source != pb.STEP_SOURCE_AGENT or EXTRA_TURN not in step.extra.fields:
        return None
    return step


def replay_plan(stored: Iterable[pb.Turn]) -> tuple[list[dict], set[str]]:
    """The calls that commit stored turns to a new session, in order, and the policy versions seen.

    Each entry holds ``request_messages``, ``reply``, ``prompt_token_ids``, ``completion_token_ids``,
    ``finish_reason`` and ``record``, the fields of a session record. Turns are used in order up to the
    first gap or the first turn that this adapter did not write.
    """
    plan: list[dict] = []
    versions: set[str] = set()
    messages: list[dict] = []
    previous_tokens: list[int] = []
    previous_request: list | None = None
    for expected, turn in enumerate(stored):
        step = agent_step(turn)
        if turn.index != expected or step is None:
            break
        kept = orjson.loads(step.extra.fields[EXTRA_TURN].string_value)
        prompt_ids = previous_tokens[: step.prompt_prefix_len] + list(step.prompt_suffix_token_ids)
        completion = list(step.metrics.completion_token_ids)
        logprobs: list[Any] = list(step.metrics.logprobs)
        for k, text in kept["odd_logprobs"]:
            logprobs[k] = None if text is None else float(text)

        record = kept["record"]
        request = record["request"]
        if "messages" in request:
            request["messages"] = _expand_messages(request["messages"], previous_request)
            previous_request = request["messages"]
        request["input_ids"] = prompt_ids
        choice = record["response"]["choices"][0]
        placeholder = choice["meta_info"]["output_token_logprobs"]
        third = placeholder.get("third") or [None] * len(completion)
        lens = placeholder.get("len")
        rebuilt = []
        for k, (logprob, token) in enumerate(zip(logprobs, completion, strict=True)):
            item = [logprob, token, third[k]]
            rebuilt.append(item[: lens[k]] if lens is not None else item)
        choice["meta_info"]["output_token_logprobs"] = rebuilt

        added = list(kept["messages"])
        plan.append(
            {
                "request_messages": messages + added[:-1],
                "reply": added[-1],
                "prompt_token_ids": prompt_ids,
                "completion_token_ids": completion,
                "finish_reason": choice.get("finish_reason") or "",
                "record": record,
            }
        )
        messages = messages + added
        previous_tokens = prompt_ids + completion
        if step.policy_version:
            versions.add(step.policy_version)
    return plan, versions
