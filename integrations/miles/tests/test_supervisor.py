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

"""The pool of session processes: start, restart on the same port, stop."""

from __future__ import annotations

import os
import signal
import sys
import time
from pathlib import Path

from rl_blocks_miles.config import Metrics
from rl_blocks_miles.supervisor import SessionPool, SessionProcess, free_port

DUMMY = str(Path(__file__).with_name("dummy_session_process.py"))


def _pool(n: int) -> SessionPool:
    processes = []
    for i in range(n):
        port = free_port("127.0.0.1")
        processes.append(SessionProcess(f"session-{i}", "127.0.0.1", port, [sys.executable, DUMMY, str(port)]))
    return SessionPool(processes, metrics=Metrics(keep_events=True))


def _alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
        return True
    except ProcessLookupError:
        return False


def test_a_killed_process_comes_back_on_the_same_port():
    pool = _pool(2)
    try:
        assert pool.start(timeout=60)
        first, second = pool.processes
        assert {pool.pick().name for _ in range(4)} == {"session-0", "session-1"}
        pid, port, other = first.proc.pid, first.port, second.proc.pid

        os.kill(pid, signal.SIGKILL)
        deadline = time.monotonic() + 60
        while not (first.launches == 2 and first.ready.is_set()) and time.monotonic() < deadline:
            time.sleep(0.05)
        assert first.launches == 2 and first.ready.is_set()
        assert first.port == port and first.proc.pid != pid
        assert second.proc.pid == other and second.launches == 1
        assert pool.pick() is not None
        assert [e["code"] for e in pool.metrics.named("session_process_exit")] == [-signal.SIGKILL]
    finally:
        pids = [p.proc.pid for p in pool.processes if p.proc is not None]
        pool.stop()
    assert not any(_alive(pid) for pid in pids)


def test_a_process_that_never_answers_fails_the_start():
    process = SessionProcess("session-0", "127.0.0.1", free_port("127.0.0.1"), [sys.executable, "-c", "raise SystemExit(3)"])
    pool = SessionPool([process], metrics=Metrics(keep_events=True))
    try:
        assert pool.start(timeout=3) is False
        assert pool.pick() is None
        assert process.launches >= 2  # it was started again, more slowly each time
    finally:
        pool.stop()
