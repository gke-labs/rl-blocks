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

"""Mapping between a Miles session and Trajectory Store turns.

A Miles v1 session (``miles.rollout.session.linear_trajectory.LinearTrajectory``) keeps, per model call
("checkpoint"), the full message history, the request and response (``SessionRecord``), the token ids of
prompt plus completion, and the message index the checkpoint ends at. One checkpoint becomes one ``Turn``:

* ``input_messages`` and ``output``: the messages this call added, for readers of the store.
* ``tokens``: the prompt tokens after the prefix shared with the previous checkpoint, the generated tokens
  and their log-probs.
* ``policy_version``: the weight version the engine reported.
* ``extra["miles.turn"]``: JSON with what else the session needs to be rebuilt exactly: the committed
  messages as Miles stored them, the message index the checkpoint ends at, and the ``SessionRecord`` without
  the fields that the token record already holds.
* ``extra["miles.logprobs"]``: the log-probs as float64, because the ``tokens`` field holds float32. A token
  the engine gave no log-prob for is NaN here and 0.0 in ``tokens``.

``rebuild_fields`` is the inverse: it turns the stored turns back into the constructor fields of a session.
"""

from __future__ import annotations

import json
import math
from array import array
from typing import Any, Callable, Iterable

from rl_blocks.trajectory_store.v1alpha1 import trajectory_store_pb2 as pb

import orjson

_dumps = orjson.dumps
_loads = orjson.loads

EXTRA_TURN = "miles.turn"
EXTRA_LOGPROBS = "miles.logprobs"
LABEL_SESSION = "miles.session"
LABEL_CLOSED = "miles.session_closed"
#: A label value holds at most this many bytes of the session's settings. Longer settings use more labels.
_LABEL_CHUNK = 240
_MAX_LABEL_CHUNKS = 8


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
        v = response["choices"][0]["meta_info"].get("weight_version")
    except (KeyError, IndexError, TypeError, AttributeError):
        return ""
    return "" if v is None else str(v)


def session_labels(session) -> dict[str, str]:
    """Creation parameters of a session, kept in labels on its trajectory.

    A store must accept label values of 256 bytes. The settings are ASCII JSON, cut into pieces of 240 bytes:
    ``miles.session``, then ``miles.session.1`` and so on. Settings that need more than 8 pieces raise
    ValueError, and the session is not saved.
    """
    text = json.dumps(
        {
            "evaluation": bool(session.evaluation),
            "sampling_defaults": session.sampling_defaults,
            "sampling_support_replay": bool(session.sampling_support_replay),
        },
        separators=(",", ":"),
    )
    chunks = [text[i : i + _LABEL_CHUNK] for i in range(0, len(text), _LABEL_CHUNK)]
    if len(chunks) > _MAX_LABEL_CHUNKS:
        raise ValueError(f"session settings of {len(text)} bytes do not fit in {_MAX_LABEL_CHUNKS} labels")
    return {LABEL_SESSION if i == 0 else f"{LABEL_SESSION}.{i}": chunk for i, chunk in enumerate(chunks)}


def session_settings(labels: dict[str, str]) -> dict:
    """The inverse of ``session_labels``."""
    text = labels.get(LABEL_SESSION) or "{}"
    i = 1
    while f"{LABEL_SESSION}.{i}" in labels:
        text += labels[f"{LABEL_SESSION}.{i}"]
        i += 1
    return json.loads(text)


def _name(value: Any, max_bytes: int = 256) -> str:
    """A string the store accepts as a name: no NUL character, at most ``max_bytes`` bytes of UTF-8."""
    return _text(value).replace("\x00", "").encode()[:max_bytes].decode(errors="ignore")


def _text(value: Any) -> str:
    if value is None:
        return ""
    return value if isinstance(value, str) else json.dumps(value, ensure_ascii=False)


def to_message(m: dict) -> pb.Message:
    calls = []
    for c in m.get("tool_calls") or []:
        fn = c.get("function") or {}
        calls.append(pb.ToolCall(id=_text(c.get("id")), name=_text(fn.get("name")), arguments=_text(fn.get("arguments"))))
    return pb.Message(
        role=_text(m.get("role")),
        content=_text(m.get("content")),
        tool_calls=calls,
        tool_call_id=_text(m.get("tool_call_id")),
        name=_text(m.get("name")),
    )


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


def turn_from_session(session, i: int) -> pb.Turn:
    """Checkpoint ``i`` of a session as a Turn."""
    record = session.records[i]
    request, response = record.request, record.response
    prompt_ids = request["input_ids"]
    choice = response["choices"][0]
    out = choice["meta_info"]["output_token_logprobs"]
    completion_ids = [t[1] for t in out]
    logprobs = [float(t[0]) if t[0] is not None else math.nan for t in out]

    end = session.generated_checkpoint_message_ends[i]
    start = session.generated_checkpoint_message_ends[i - 1] if i > 0 else 0
    committed = session.messages[start:end]
    prefix_len = lcp(prompt_ids, session.trajectory_token_ids[i - 1]) if i > 0 else 0

    previous_request = session.records[i - 1].request.get("messages") if i > 0 else None
    compact_request = {k: v for k, v in request.items() if k != "input_ids"}
    if "messages" in compact_request:
        compact_request["messages"] = _compact_messages(compact_request["messages"], previous_request)
    third = [t[2] if len(t) > 2 else None for t in out]
    placeholder = {
        "$from_tokens": len(out),
        "third": third if any(x is not None for x in third) else None,
        "len": [len(t) for t in out] if any(len(t) != 3 for t in out) else None,
    }
    compact_choice = {**choice, "meta_info": {**choice["meta_info"], "output_token_logprobs": placeholder}}
    compact_response = {**response, "choices": [compact_choice, *response["choices"][1:]]}
    extra = {
        "record": {
            "timestamp": record.timestamp,
            "request_timestamp": record.request_timestamp,
            "method": record.method,
            "path": record.path,
            "status_code": record.status_code,
            "request": compact_request,
            "response": compact_response,
        },
        "messages": committed,
        "message_end": end,
    }
    latency_ms = 0
    if record.request_timestamp is not None:
        latency_ms = int((record.timestamp - record.request_timestamp) * 1000)
    return pb.Turn(
        index=i,
        input_messages=[to_message(m) for m in committed[:-1]],
        output=to_message(committed[-1]) if committed else None,
        model=_name(response.get("model")),
        usage=pb.Usage(prompt_tokens=len(prompt_ids), completion_tokens=len(completion_ids), latency_ms=latency_ms),
        tokens=pb.TokenRecord(
            input_prefix_len=prefix_len,
            input_token_ids=prompt_ids[prefix_len:],
            output_token_ids=completion_ids,
            output_logprobs=[0.0 if math.isnan(x) else x for x in logprobs],
        ),
        policy_version=_name(version_of(response)),
        extra={EXTRA_TURN: _dumps(extra), EXTRA_LOGPROBS: array("d", logprobs).tobytes()},
    )


def rebuild_fields(
    labels: dict[str, str], turns: Iterable[pb.Turn], record_factory: Callable[..., Any] | None = None
) -> tuple[dict, dict]:
    """Constructor fields of a ``LinearTrajectory`` from stored turns, plus the policy versions seen.

    Turns are used in order up to the first gap. ``record_factory`` builds a ``SessionRecord`` and defaults to
    Miles' class.
    """
    if record_factory is None:
        from miles.rollout.session.types import SessionRecord as record_factory

    base = session_settings(labels)
    messages: list[dict] = []
    records, checkpoints, ends, turn_args = [], [], [], []
    versions: set[str] = set()
    previous_request: list | None = None
    for expected, turn in enumerate(turns):
        if turn.index != expected:
            break
        x = _loads(turn.extra[EXTRA_TURN])
        tokens = turn.tokens
        if expected == 0:
            prompt_ids = list(tokens.input_token_ids)
        else:
            prompt_ids = checkpoints[-1][: tokens.input_prefix_len] + list(tokens.input_token_ids)
        completion = list(tokens.output_token_ids)
        logprobs = array("d")
        logprobs.frombytes(turn.extra[EXTRA_LOGPROBS])
        messages = messages + list(x["messages"])
        rec = x["record"]
        request = rec["request"]
        if "messages" in request:
            request["messages"] = _expand_messages(request["messages"], previous_request)
            previous_request = request["messages"]
        request["input_ids"] = prompt_ids
        meta = rec["response"]["choices"][0]["meta_info"]
        placeholder = meta["output_token_logprobs"]
        third = placeholder.get("third") or [None] * len(completion)
        lens = placeholder.get("len")
        rebuilt = []
        for k, (lp, tok) in enumerate(zip(logprobs, completion, strict=True)):
            item = [None if math.isnan(lp) else lp, tok, third[k]]
            rebuilt.append(item[: lens[k]] if lens is not None else item)
        meta["output_token_logprobs"] = rebuilt
        records.append(record_factory(**rec))
        checkpoints.append(prompt_ids + completion)
        ends.append(int(x["message_end"]))
        turn_args.append(request)
        if turn.policy_version:
            versions.add(turn.policy_version)
    fields = {
        "evaluation": bool(base.get("evaluation", False)),
        "sampling_defaults": dict(base.get("sampling_defaults") or {}),
        "sampling_support_replay": bool(base.get("sampling_support_replay", False)),
        "messages": messages,
        "records": records,
        "trajectory_token_ids": checkpoints,
        "generated_checkpoint_message_ends": ends,
        "num_assistant": len(ends),
        "turn_args_history": turn_args,
    }
    return fields, {"versions": versions}
