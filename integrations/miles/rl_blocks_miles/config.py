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

"""Settings, the store client, and a small JSONL metrics writer.

The rollout process reads the settings from Miles' args, where the flags that ``add_arguments`` registers
land, and falls back to the environment. It hands them to the session processes it starts through the
environment.
"""

from __future__ import annotations

import argparse
import json
import os
import socket
import threading
import time
import uuid
from collections import Counter
from dataclasses import dataclass
from typing import Any

ENV_STORE = "RL_BLOCKS_TRAJECTORY_STORE"
ENV_RUN_ID = "RL_BLOCKS_RUN_ID"
ENV_WRITE_MODE = "RL_BLOCKS_MILES_WRITE_MODE"
ENV_METRICS_DIR = "RL_BLOCKS_MILES_METRICS_DIR"
ENV_JOB_ATTEMPT = "RL_BLOCKS_MILES_JOB_ATTEMPT"
ENV_SESSION_WORKERS = "RL_BLOCKS_MILES_SESSION_WORKERS"
ENV_SESSION_PORT = "RL_BLOCKS_MILES_SESSION_PORT"
ENV_RPC_TIMEOUT = "RL_BLOCKS_MILES_RPC_TIMEOUT_S"
ENV_READ_TIMEOUT = "RL_BLOCKS_MILES_READ_TIMEOUT_S"
ENV_DIGEST = "RL_BLOCKS_MILES_DIGEST"

DEFAULT_STORE = "trajectory-store.rl-blocks.svc:9090"
WRITE_MODES = ("sync", "async")

# (flag, attribute on Miles' args, environment variable, type, help)
_FLAGS = (
    ("--trajectory-store-run-id", "trajectory_store_run_id", ENV_RUN_ID, str,
     "The run id in the Trajectory Store. Keep it the same when a job is resubmitted."),
    ("--trajectory-store-address", "trajectory_store_address", ENV_STORE, str,
     f"Address of the Trajectory Store. Default {DEFAULT_STORE}."),
    ("--trajectory-store-write-mode", "trajectory_store_write_mode", ENV_WRITE_MODE, str,
     "sync (default) saves a turn before its reply returns to the agent. async queues it to a background writer."),
    ("--trajectory-store-session-workers", "trajectory_store_session_workers", ENV_SESSION_WORKERS, int,
     "Number of session processes the adapter starts. Default: the number of Miles session servers."),
    ("--trajectory-store-session-port", "trajectory_store_session_port", ENV_SESSION_PORT, int,
     "Base port of the adapter's session processes. Process i listens on this port plus i. Default: free ports."),
    ("--trajectory-store-metrics-dir", "trajectory_store_metrics_dir", ENV_METRICS_DIR, str,
     "Directory for one JSON-lines file per process with the timing of every store call."),
)


def add_arguments(parser: argparse.ArgumentParser) -> None:
    """Registers the adapter's flags. Every one defaults to its environment variable."""
    for flag, _, _, kind, text in _FLAGS:
        parser.add_argument(flag, type=kind, default=None, help=text)


@dataclass(frozen=True)
class Settings:
    run_id: str | None
    store: str
    write_mode: str
    metrics_dir: str | None
    job_attempt: str
    session_workers: int | None
    session_port: int | None
    rpc_timeout: float
    read_timeout: float

    @staticmethod
    def load(args: Any = None) -> "Settings":
        """From Miles' args when given, with the environment as the fallback for each value."""
        values = {}
        for _, name, env, kind, _ in _FLAGS:
            value = getattr(args, name, None) if args is not None else None
            if value is None and os.environ.get(env):
                value = kind(os.environ[env])
            values[name] = value
        mode = values["trajectory_store_write_mode"] or "sync"
        if mode not in WRITE_MODES:
            raise ValueError(f"the write mode must be sync or async, got {mode!r}")
        job_attempt = os.environ.get(ENV_JOB_ATTEMPT) or new_job_attempt()
        # The store refuses a longer name or label value, and would refuse it on every call.
        for what, value in (("run id", values["trajectory_store_run_id"]), (ENV_JOB_ATTEMPT, job_attempt)):
            if value and (len(value.encode()) > 256 or "\x00" in value):
                raise ValueError(f"the {what} must be at most 256 bytes without a NUL character")
        return Settings(
            run_id=values["trajectory_store_run_id"],
            store=values["trajectory_store_address"] or DEFAULT_STORE,
            write_mode=mode,
            metrics_dir=values["trajectory_store_metrics_dir"],
            job_attempt=job_attempt,
            session_workers=values["trajectory_store_session_workers"],
            session_port=values["trajectory_store_session_port"],
            rpc_timeout=float(os.environ.get(ENV_RPC_TIMEOUT, "10")),
            read_timeout=float(os.environ.get(ENV_READ_TIMEOUT, "60")),
        )

    def to_env(self) -> dict[str, str]:
        """The environment of a session process, so that ``load()`` there returns the same settings."""
        env = {
            ENV_RUN_ID: self.run_id or "",
            ENV_STORE: self.store,
            ENV_WRITE_MODE: self.write_mode,
            ENV_JOB_ATTEMPT: self.job_attempt,
            ENV_RPC_TIMEOUT: str(self.rpc_timeout),
            ENV_READ_TIMEOUT: str(self.read_timeout),
        }
        if self.metrics_dir:
            env[ENV_METRICS_DIR] = self.metrics_dir
        return env

    def client(self):
        from rl_blocks.trajectory_store import TrajectoryStoreClient

        return TrajectoryStoreClient(self.store, timeout=self.rpc_timeout, read_timeout=self.read_timeout)


def new_job_attempt() -> str:
    """A name for this job attempt. A resubmitted job is a new attempt of the same run."""
    return f"{socket.gethostname()}-{os.getpid()}-{uuid.uuid4().hex[:8]}"


def code_name(error: Exception) -> str:
    """The gRPC status code name of a store error, or ""."""
    code = getattr(error, "code", None)
    try:
        return code().name if callable(code) else ""
    except Exception:
        return ""


def clip_name(value: Any, max_bytes: int = 256) -> str:
    """A string the store accepts as a name: no NUL character, at most ``max_bytes`` bytes of UTF-8."""
    text = "" if value is None else str(value)
    return text.replace("\x00", "").encode()[:max_bytes].decode(errors="ignore")


class Metrics:
    """Counts every event, and appends one JSON line per event to a per-process file when a directory is set."""

    def __init__(self, directory: str | None = None, *, keep_events: bool = False):
        self._file = None
        self._lock = threading.Lock()
        self.counts: Counter = Counter()
        self.events: list[dict] | None = [] if keep_events else None
        if directory:
            os.makedirs(directory, exist_ok=True)
            name = f"rl-blocks-miles-{socket.gethostname()}-{os.getpid()}-{int(time.time())}.jsonl"
            self._file = open(os.path.join(directory, name), "a", buffering=1)

    def emit(self, event: str, **fields: Any) -> None:
        with self._lock:
            self.counts[event] += 1
            if self.events is not None:
                self.events.append({"event": event, **fields})
            if self._file is not None:
                self._file.write(json.dumps({"t": time.time(), "event": event, **fields}, default=str) + "\n")

    def named(self, event: str) -> list[dict]:
        return [e for e in (self.events or []) if e["event"] == event]
