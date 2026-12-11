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


def _pool(n: int, **kwargs) -> SessionPool:
    processes = []
    for i in range(n):
        port = free_port("127.0.0.1")
        processes.append(SessionProcess(f"session-{i}", "127.0.0.1", port, [sys.executable, DUMMY, str(port)]))
    return SessionPool(processes, metrics=Metrics(keep_events=True), **kwargs)


def _wait_for(condition, seconds: float = 60) -> bool:
    deadline = time.monotonic() + seconds
    while not condition() and time.monotonic() < deadline:
        time.sleep(0.05)
    return condition()


def _alive(pid: int) -> bool:
    """False for a process that is gone, or that was killed and waits for its parent to collect it."""
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    try:
        with open(f"/proc/{pid}/stat") as f:
            return f.read().rpartition(")")[2].split()[0] != "Z"
    except OSError:
        return True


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


def test_a_process_that_hangs_is_replaced():
    pool = _pool(1, unhealthy_timeout=2.0, check_interval=0.2)
    try:
        assert pool.start(timeout=60)
        (process,) = pool.processes
        pid, port = process.proc.pid, process.port
        os.kill(pid, signal.SIGSTOP)  # alive, holding its port, answering nothing
        assert _wait_for(lambda: process.launches == 2 and process.ready.is_set())
        assert process.port == port and process.proc.pid != pid and not _alive(pid)
        assert [e["pid"] for e in pool.metrics.named("session_process_hung")] == [pid]
    finally:
        pool.stop()


def test_a_process_that_never_comes_up_is_replaced_too():
    port = free_port("127.0.0.1")
    silent = [sys.executable, "-c", "import time; time.sleep(600)"]
    pool = SessionPool([SessionProcess("session-0", "127.0.0.1", port, silent)], metrics=Metrics(keep_events=True),
                       start_timeout=1.0)
    try:
        assert pool.start(timeout=4) is False
        assert pool.processes[0].launches >= 2 and pool.metrics.named("session_process_hung")
    finally:
        pool.stop()


def test_a_session_process_dies_with_the_process_that_started_it(tmp_path):
    if not sys.platform.startswith("linux"):
        return
    port = free_port("127.0.0.1")
    child = (
        "import sys, time; from rl_blocks_miles.supervisor import die_with_parent; die_with_parent(); "
        "print(__import__('os').getpid(), flush=True); time.sleep(600)"
    )
    parent = (
        "import sys, time\n"
        "from rl_blocks_miles.supervisor import SessionPool, SessionProcess\n"
        f"pool = SessionPool([SessionProcess('s', '127.0.0.1', {port}, [sys.executable, '-c', {child!r}])])\n"
        "pool.start(timeout=3)\n"
        "time.sleep(600)\n"
    )
    import subprocess

    proc = subprocess.Popen([sys.executable, "-c", parent], stdout=subprocess.PIPE, text=True)
    try:
        child_pid = int(proc.stdout.readline())
        assert _alive(child_pid)
        proc.kill()  # no chance to clean up
        proc.wait()
        assert _wait_for(lambda: not _alive(child_pid), 10)
    finally:
        proc.kill()


def test_a_process_that_never_answers_fails_the_start():
    process = SessionProcess("session-0", "127.0.0.1", free_port("127.0.0.1"), [sys.executable, "-c", "raise SystemExit(3)"])
    pool = SessionPool([process], metrics=Metrics(keep_events=True))
    try:
        assert pool.start(timeout=3) is False
        assert pool.pick() is None
        assert process.launches >= 2  # it was started again, more slowly each time
    finally:
        pool.stop()
