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

"""Settings read from the environment, the store client, and a small JSONL metrics writer."""

from __future__ import annotations

import json
import os
import socket
import threading
import time
import uuid
from typing import Any

ENV_STORE = "RL_BLOCKS_TRAJECTORY_STORE"
ENV_RUN_ID = "RL_BLOCKS_RUN_ID"
ENV_SESSION = "RL_BLOCKS_MILES_SESSION"
ENV_SESSION_RESTART = "RL_BLOCKS_MILES_SESSION_RESTART"
ENV_WRITE_MODE = "RL_BLOCKS_MILES_WRITE_MODE"
ENV_METRICS_DIR = "RL_BLOCKS_MILES_METRICS_DIR"
ENV_JOB_ATTEMPT = "RL_BLOCKS_MILES_JOB_ATTEMPT"
ENV_AGENT_FUNCTION = "RL_BLOCKS_MILES_AGENT_FUNCTION"
ENV_BASE_ROLLOUT_FN = "RL_BLOCKS_MILES_BASE_ROLLOUT_FN"
ENV_CANCEL_ORPHANS = "RL_BLOCKS_MILES_CANCEL_ORPHANS"
ENV_RPC_TIMEOUT = "RL_BLOCKS_MILES_RPC_TIMEOUT_S"
ENV_READ_TIMEOUT = "RL_BLOCKS_MILES_READ_TIMEOUT_S"
ENV_DIGEST = "RL_BLOCKS_MILES_DIGEST"

DEFAULT_STORE = "trajectory-store.rl-blocks.svc:9090"

#: Key under which a sample's identity travels to the agent function in ``sample.metadata``.
METADATA_KEY = "rl_blocks_trajectory"
AGENT_FUNCTION_PATH = "rl_blocks_miles.agent.run"


def run_id() -> str:
    return os.environ[ENV_RUN_ID]


def write_mode() -> str:
    mode = os.environ.get(ENV_WRITE_MODE, "sync")
    if mode not in ("sync", "async"):
        raise ValueError(f"{ENV_WRITE_MODE} must be sync or async, got {mode!r}")
    return mode


def make_client():
    """A client for the store named by RL_BLOCKS_TRAJECTORY_STORE."""
    from rl_blocks.trajectory_store import TrajectoryStoreClient

    return TrajectoryStoreClient(
        os.environ.get(ENV_STORE, DEFAULT_STORE),
        timeout=float(os.environ.get(ENV_RPC_TIMEOUT, "10")),
        read_timeout=float(os.environ.get(ENV_READ_TIMEOUT, "60")),
    )


def job_attempt() -> str:
    """Identity of this job attempt. A resubmitted job is a new attempt of the same run.

    The default is unique per process: the Ray job id alone repeats when a run is resubmitted on a new Ray
    cluster.
    """
    explicit = os.environ.get(ENV_JOB_ATTEMPT)
    if explicit:
        return explicit
    suffix = uuid.uuid4().hex[:8]
    try:
        import ray

        return f"ray-{ray.get_runtime_context().get_job_id()}-{suffix}"
    except Exception:
        return f"pid-{socket.gethostname()}-{os.getpid()}-{suffix}"


class Metrics:
    """Appends one JSON line per event to a per-process file under RL_BLOCKS_MILES_METRICS_DIR."""

    def __init__(self, directory: str | None = None, *, keep_events: bool = False):
        directory = directory if directory is not None else os.environ.get(ENV_METRICS_DIR)
        self._file = None
        self._lock = threading.Lock()
        self.events: list[dict] | None = [] if keep_events else None
        if directory:
            os.makedirs(directory, exist_ok=True)
            name = f"rl-blocks-miles-{socket.gethostname()}-{os.getpid()}-{int(time.time())}.jsonl"
            self._file = open(os.path.join(directory, name), "a", buffering=1)

    def emit(self, event: str, **fields: Any) -> None:
        if self.events is not None:
            self.events.append({"event": event, **fields})
        if self._file is None:
            return
        line = json.dumps({"t": time.time(), "event": event, **fields}, default=str)
        with self._lock:
            self._file.write(line + "\n")
