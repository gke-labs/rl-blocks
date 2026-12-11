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

"""An agent function for the tests on Miles: a tool loop over the session's chat completions endpoint.

It stands for a user's own ``--custom-agent-function-path``. It retries a call that fails in transport, as
agent harnesses do, so that an episode survives a session process that is started again.
"""

from __future__ import annotations

import asyncio
import json
import time
from copy import deepcopy

import httpx

RETRY_SECONDS = 300


async def _chat(client: httpx.AsyncClient, url: str, payload: dict) -> dict:
    deadline = time.monotonic() + RETRY_SECONDS
    while True:
        try:
            response = await client.post(url, json=payload)
        except httpx.TransportError:
            if time.monotonic() > deadline:
                raise
            await asyncio.sleep(0.5)
            continue
        response.raise_for_status()
        return response.json()


async def run(base_url, prompt, request_kwargs=None, metadata=None, **kwargs):
    from miles.utils.test_utils.mock_tools import SAMPLE_TOOLS, execute_tool_call

    messages = deepcopy(prompt)
    async with httpx.AsyncClient(timeout=60, trust_env=False) as client:
        for _ in range(8):
            payload = {"model": "default", "messages": messages, "tools": SAMPLE_TOOLS}
            reply = (await _chat(client, base_url + "/v1/chat/completions", payload))["choices"][0]["message"]
            calls = reply.get("tool_calls") or []
            if not calls:
                break
            messages.append({"role": "assistant", "content": reply.get("content"), "tool_calls": calls})
            for call in calls:
                name = call["function"]["name"]
                result = await execute_tool_call(name, json.loads(call["function"].get("arguments") or "{}"))
                messages.append({"role": "tool", "tool_call_id": call.get("id"), "content": result, "name": name})
    return {"reward": 1.0, "exit_status": "Submitted"}
