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

"""Stand-ins for Miles, for the tests that run where Miles is not installed.

``FakeSession`` and ``FakeRegistry`` keep the state that the adapter reads from Miles' v1 session classes,
and commit a turn the way those classes do. ``FakeSessionApp`` is an ASGI app with Miles' session routes on
top of them. The tests in ``test_miles_*.py`` run the same flows on Miles itself.
"""

from __future__ import annotations

import enum
import json
import uuid
from dataclasses import asdict, dataclass, field


@dataclass
class Record:
    timestamp: float
    method: str
    path: str
    request: dict
    response: dict
    status_code: int
    request_timestamp: float | None = None


class FakeSession:
    def __init__(self, evaluation=False, sampling_defaults=None, sampling_support_replay=False, priority=None):
        self.evaluation = evaluation
        self.sampling_defaults = dict(sampling_defaults or {})
        self.sampling_support_replay = sampling_support_replay
        self.priority = priority
        self.messages: list[dict] = []
        self.records: list[Record] = []
        self.trajectory_token_ids: list[list[int]] = []
        self.generated_checkpoint_message_ends: list[int] = []
        self.finish_reasons: list[str] = []

    @property
    def token_ids(self) -> list[int]:
        return self.trajectory_token_ids[-1] if self.trajectory_token_ids else []

    def update_pretokenized_state(self, request_messages, assistant_message, prompt_token_ids,
                                  completion_token_ids, max_trim_tokens, turn_args=None, finish_reason="stop"):
        self.messages = self.messages + request_messages[len(self.messages):] + [assistant_message]
        self.trajectory_token_ids.append(prompt_token_ids + completion_token_ids)
        self.generated_checkpoint_message_ends.append(len(request_messages) + 1)
        self.finish_reasons.append(finish_reason)

    def append_record(self, record) -> None:
        self.records.append(record)

    def rollback(self) -> None:
        """Drops the last checkpoint, as Miles does when the agent retries its last step."""
        self.records.pop()
        self.trajectory_token_ids.pop()
        self.finish_reasons.pop()
        self.generated_checkpoint_message_ends.pop()
        end = self.generated_checkpoint_message_ends[-1] if self.generated_checkpoint_message_ends else 0
        self.messages = self.messages[:end]

    def state(self) -> dict:
        """Everything a rebuilt session must have in common with the original."""
        return {
            "evaluation": self.evaluation,
            "sampling_defaults": self.sampling_defaults,
            "sampling_support_replay": self.sampling_support_replay,
            "priority": self.priority,
            "messages": self.messages,
            "records": [asdict(r) for r in self.records],
            "trajectory_token_ids": self.trajectory_token_ids,
            "generated_checkpoint_message_ends": self.generated_checkpoint_message_ends,
            "finish_reasons": self.finish_reasons,
        }


class FakeRegistry:
    def __init__(self):
        self.sessions: dict[str, FakeSession] = {}

    def create_session(self, *, evaluation=False, sampling_defaults=None, sampling_support_replay=False,
                       extra_key=None, priority=None) -> str:
        session_id = uuid.uuid4().hex
        self.sessions[session_id] = FakeSession(evaluation, sampling_defaults, sampling_support_replay, priority)
        return session_id

    def get_session(self, session_id: str) -> FakeSession:
        if session_id not in self.sessions:
            raise LookupError(f"session not found: session_id={session_id}")
        return self.sessions[session_id]


def commit_turn(session: FakeSession, *, version: str = "7", tool_call_id: str | None = "call-{i}",
                arguments: str = '{"path": "a.py", "line": 3}', timestamp: float = 100.0) -> None:
    """Commits one model call to a session the way Miles' ``SessionCore.chat_completions`` does.

    The first call sends a system and a user message. Every later call answers the tool call of the reply
    before it. The log-probs include a missing one and entries of two shapes, as engines return them.
    """
    i = len(session.records)
    if i == 0:
        request_messages = [{"role": "system", "content": "be brief"}, {"role": "user", "content": "fix it"}]
        prompt = [1, 2, 3]
    else:
        answered = (session.messages[-1].get("tool_calls") or [{}])[0].get("id")
        request_messages = session.messages + [{"role": "tool", "content": f"out {i}", "tool_call_id": answered}]
        prompt = session.token_ids + [100 + i]
    completion = [50 + i, 60 + i, 70 + i]
    reply = {"role": "assistant", "content": f"step {i}", "reasoning_content": "hm"}
    if tool_call_id is not None:
        reply["tool_calls"] = [{
            "id": tool_call_id.format(i=i), "index": 0, "type": "function",
            "function": {"name": "read", "arguments": arguments},
        }]
    body = {"messages": request_messages, "temperature": 0.8, "top_k": 40, "max_tokens": 64, "input_ids": prompt}
    out = [[-0.1234567890123 - i, completion[0], None], [None, completion[1], None], [-1.5, completion[2]]]
    meta = {"output_token_logprobs": out, "weight_version": version, "completion_tokens": len(completion)}
    response = {
        "id": f"chatcmpl-{i}", "created": 1765400000 + i, "model": "m",
        "choices": [{"index": 0, "message": reply, "meta_info": meta, "finish_reason": "tool_calls"}],
    }
    session.update_pretokenized_state(
        request_messages, reply, prompt_token_ids=prompt, completion_token_ids=completion, max_trim_tokens=0,
        turn_args=body, finish_reason="tool_calls",
    )
    session.append_record(Record(
        timestamp=timestamp + i, request_timestamp=timestamp + i - 0.5, method="POST",
        path="/v1/chat/completions", status_code=200, request=body, response=response,
    ))


class FakeSessionApp:
    """Miles' session routes as an ASGI app, on a ``FakeRegistry``. A chat request commits one turn."""

    def __init__(self, registry: FakeRegistry | None = None):
        self.registry = registry or FakeRegistry()
        self.paths: list[str] = []

    async def __call__(self, scope, receive, send) -> None:
        assert scope["type"] == "http"
        method, path = scope["method"], scope["path"]
        self.paths.append(f"{method} {path}")
        parts = path.strip("/").split("/")
        status, body = 404, {"error": "not found"}
        if method == "POST" and path == "/sessions":
            status, body = 200, {"session_id": self.registry.create_session()}
        elif method == "GET" and path == "/health":
            status, body = 200, {"status": "ok"}
        elif parts[0] == "sessions" and len(parts) >= 2:
            session = self.registry.sessions.get(parts[1])
            rest = "/".join(parts[2:])
            if session is None:
                status, body = 404, {"error": f"session not found: session_id={parts[1]}"}
            elif method == "POST" and rest in ("v1/chat/completions", "v1/messages"):
                commit_turn(session)
                status, body = 200, {"choices": [{"message": session.messages[-1]}]}
            elif method == "POST" and rest == "samples":
                status, body = 200, {"turns": len(session.records)}
            elif method == "DELETE" and rest == "":
                del self.registry.sessions[parts[1]]
                status, body = 204, None
        payload = b"" if body is None else json.dumps(body).encode()
        await send({"type": "http.response.start", "status": status,
                    "headers": [(b"content-type", b"application/json")]})
        await send({"type": "http.response.body", "body": payload})


async def call(app, method: str, path: str) -> tuple[int, dict | None]:
    """One request to an ASGI app. Returns the status and the JSON body."""
    sent: list[dict] = []

    async def receive():
        return {"type": "http.request", "body": b"", "more_body": False}

    async def send(message):
        sent.append(message)

    scope = {"type": "http", "method": method, "path": path, "raw_path": path.encode(), "query_string": b"",
             "headers": []}
    await app(scope, receive, send)
    status = next(m["status"] for m in sent if m["type"] == "http.response.start")
    body = b"".join(m.get("body", b"") for m in sent if m["type"] == "http.response.body")
    return status, (json.loads(body) if body else None)


class Status(enum.Enum):
    COMPLETED = "completed"
    ABORTED = "aborted"
    FAILED = "failed"


@dataclass
class FakeSample:
    """The fields of a Miles sample that the adapter reads."""

    group_index: int = 0
    index: int = 0
    prompt: list = field(default_factory=lambda: [{"role": "user", "content": "fix it"}])
    tokens: list = field(default_factory=list)
    response: str = ""
    reward: float | None = None
    status: Status = Status.COMPLETED
    metadata: dict = field(default_factory=dict)
    non_generation_time: float = 0.0
    rollout_store_plan: object = None
    agent_function_path: str | None = None

    def to_dict(self) -> dict:
        value = dict(self.__dict__)
        value["status"] = self.status.value
        return value

    @staticmethod
    def from_dict(data: dict) -> "FakeSample":
        data = dict(data)
        data["status"] = Status(data["status"])
        return FakeSample(**data)
