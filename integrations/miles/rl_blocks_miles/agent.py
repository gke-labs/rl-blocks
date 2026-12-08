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

"""Agent function wrapper that registers the episode with the Trajectory Store, then runs the real agent.

Use ``--custom-agent-function-path rl_blocks_miles.agent.run`` and name the recipe's own agent function in
``RL_BLOCKS_MILES_AGENT_FUNCTION`` (for the SWE recipe: ``swe_agent_function.run``).

Miles creates the episode's session just before it calls the agent function, and passes the session URL. This
is the first place where both the session id and the sample's identity are known. The wrapper calls
``RegisterTrajectory`` with the session id as the trajectory id and the sample key, task and group that
``rl_blocks_miles.rollout`` put in the sample metadata. It then calls the real agent function with the
metadata as Miles built it. The agent's behaviour is unchanged.
"""

from __future__ import annotations

import asyncio
import importlib
import logging
import os
import re
from typing import Any

from rl_blocks_miles import config
from rl_blocks_miles.config import METADATA_KEY

logger = logging.getLogger(__name__)

_SESSION_ID = re.compile(r"/sessions/([^/?#]+)")


def session_id_from_url(url: str) -> str | None:
    m = _SESSION_ID.search(url or "")
    return m.group(1) if m else None


def _inner_module_and_name() -> tuple[Any, str]:
    module, _, name = os.environ[config.ENV_AGENT_FUNCTION].rpartition(".")
    return importlib.import_module(module), name


def register(base_url: str, identity: dict, client=None) -> str | None:
    """Tells the store which sample the session behind ``base_url`` belongs to. Returns the trajectory id."""
    session_id = session_id_from_url(base_url)
    if session_id is None:
        return None
    own = client is None
    client = client if client is not None else config.make_client()
    try:
        client.register(
            identity["run_id"], session_id, sample_key=identity["sample_key"], task_id=identity["task_id"],
            group_id=identity["group_id"], labels=identity["labels"],
        )
    finally:
        if own:
            client.close()
    return session_id


async def run(
    base_url: str, prompt: Any, request_kwargs: dict | None = None, metadata: dict | None = None, **kwargs
) -> dict[str, Any] | None:
    metadata = dict(metadata or {})
    identity = metadata.pop(METADATA_KEY, None)
    if identity:
        try:
            await asyncio.to_thread(register, base_url, identity)
        except Exception as e:  # the store never fails an episode
            logger.warning("trajectory store register failed for %s: %r", identity.get("sample_key"), e)
    module, name = _inner_module_and_name()
    return await getattr(module, name)(base_url, prompt, request_kwargs=request_kwargs, metadata=metadata, **kwargs)


async def abort(args) -> None:
    """Miles calls the ``abort`` next to the agent function when it stops a rollout early."""
    module, _ = _inner_module_and_name()
    inner = getattr(module, "abort", None)
    if inner is not None:
        await inner(args)
