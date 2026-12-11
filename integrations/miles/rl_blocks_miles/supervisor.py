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

"""Starts the adapter's session processes and starts each one again, on the same port, when it exits.

The processes are children of the process that runs the generate function. One thread starts them and
watches them: a process that exits, or that stops answering its health check, is replaced. A session process
arranges at its own start to die with its parent (``die_with_parent``), so a dead job attempt holds no ports.
Nothing runs between fork and exec in the parent.
"""

from __future__ import annotations

import atexit
import logging
import os
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.request

from rl_blocks_miles.config import Metrics

logger = logging.getLogger(__name__)

# Health checks go straight to the process, whatever proxy the environment names.
_direct = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def free_port(host: str) -> int:
    with socket.socket(socket.AF_INET6 if ":" in host else socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind((host, 0))
        return s.getsockname()[1]


ENV_PARENT = "RL_BLOCKS_MILES_SUPERVISOR_PID"


def die_with_parent() -> None:
    """Called by a session process at its start: the kernel kills it when the thread that started it ends.

    That thread is the pool's own, which lives as long as the parent process. Where the kernel has no such
    call, or the process was started by hand, nothing happens, and ``SessionPool.stop`` ends the process.
    """
    parent = os.environ.get(ENV_PARENT)
    if not parent or not sys.platform.startswith("linux"):
        return
    import ctypes

    prctl = ctypes.CDLL(None, use_errno=True).prctl
    prctl.argtypes = [ctypes.c_int] + [ctypes.c_ulong] * 4
    if prctl(1, int(signal.SIGKILL), 0, 0, 0) != 0:  # PR_SET_PDEATHSIG
        logger.warning("could not arrange to die with the parent process: errno %d", ctypes.get_errno())
        return
    if os.getppid() != int(parent):
        os._exit(0)  # the parent died before the call above


class SessionProcess:
    def __init__(self, name: str, host: str, port: int, command: list[str]):
        self.name = name
        self.host = host
        self.port = port
        self.command = command
        self.proc: subprocess.Popen | None = None
        self.launches = 0
        self.ready = threading.Event()  # answered a health check since its last launch
        self.was_ready = False  # answered a health check at least once
        self._started = 0.0
        self._delay = 0.5
        self._next_launch = 0.0
        self._last_answer = 0.0  # when it last answered a health check
        self._next_check = 0.0

    @property
    def health_url(self) -> str:
        host = "127.0.0.1" if self.host in ("0.0.0.0", "") else "[::1]" if self.host == "::" else self.host
        return f"http://{host}:{self.port}/health"


class SessionPool:
    def __init__(self, processes: list[SessionProcess], *, env: dict[str, str] | None = None,
                 metrics: Metrics | None = None, start_timeout: float = 900.0, unhealthy_timeout: float = 60.0,
                 check_interval: float = 5.0):
        """A process that does not answer within ``start_timeout`` of its launch, or that stops answering for
        ``unhealthy_timeout``, is killed and started again."""
        self.processes = processes
        self._env = {**(os.environ if env is None else env), ENV_PARENT: str(os.getpid())}
        self._start_timeout = start_timeout
        self._unhealthy_timeout = unhealthy_timeout
        self._check_interval = check_interval
        self.metrics = metrics or Metrics()
        self._stopping = threading.Event()
        self._thread: threading.Thread | None = None
        self._next = 0
        self._lock = threading.Lock()

    def start(self, timeout: float | None = None) -> bool:
        """Starts every process and waits until each answers. False when one did not within ``timeout``,
        which is by default the time a process has to come up before it is replaced."""
        timeout = self._start_timeout if timeout is None else timeout
        self._thread = threading.Thread(target=self._run, name="rl-blocks-session-pool", daemon=True)
        self._thread.start()
        atexit.register(self.stop)
        deadline = time.monotonic() + timeout
        for process in self.processes:
            if not process.ready.wait(max(0.0, deadline - time.monotonic())):
                logger.error("session process %s did not answer on port %d in time", process.name, process.port)
                return False
        return True

    def pick(self) -> SessionProcess | None:
        """The process for the next episode, in turn. One that is restarting is still picked: it comes back
        on the same port, and Miles retries the session create until then."""
        with self._lock:
            usable = [p for p in self.processes if p.was_ready]
            if not usable:
                return None
            self._next += 1
            return usable[self._next % len(usable)]

    def stop(self) -> None:
        self._stopping.set()
        if self._thread is not None and self._thread is not threading.current_thread():
            self._thread.join(timeout=10)

    def _run(self) -> None:
        try:
            while not self._stopping.is_set():
                now = time.monotonic()
                for process in self.processes:
                    self._watch(process, now)
                self._stopping.wait(0.2)
        finally:
            for process in self.processes:
                if process.proc is not None and process.proc.poll() is None:
                    process.proc.terminate()
            for process in self.processes:
                if process.proc is not None:
                    try:
                        process.proc.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.proc.kill()

    def _watch(self, process: SessionProcess, now: float) -> None:
        proc = process.proc
        if proc is not None and proc.poll() is None:
            if now < process._next_check:
                return
            answered = self._healthy(process)
            process._next_check = now + (self._check_interval if process.ready.is_set() else 0.2)
            if answered:
                process._last_answer = now
                if not process.ready.is_set():
                    process.ready.set()
                    process.was_ready = True
                    self.metrics.emit("session_process_ready", name=process.name, port=process.port, pid=proc.pid,
                                      launch=process.launches, start_s=now - process._started)
                return
            limit = self._unhealthy_timeout if process.ready.is_set() else self._start_timeout
            if now - max(process._last_answer, process._started) < limit:
                return
            # Alive but silent for too long: a hung process holds its port and its sessions. Replace it.
            self.metrics.emit("session_process_hung", name=process.name, port=process.port, pid=proc.pid,
                              silent_s=now - max(process._last_answer, process._started))
            logger.warning("session process %s (pid %d, port %d) does not answer, killing it", process.name,
                           proc.pid, process.port)
            proc.kill()
            proc.wait()
        if proc is not None:
            # A process that dies at once, for example because its port is taken, is retried more slowly.
            process._delay = 0.5 if now - process._started > 30 else min(process._delay * 2, 30.0)
            process._next_launch = now + process._delay
            process.ready.clear()
            process.proc = None
            self.metrics.emit("session_process_exit", name=process.name, port=process.port, pid=proc.pid,
                              code=proc.returncode, launch=process.launches)
            logger.warning("session process %s (pid %d, port %d) exited with code %s, starting it again",
                           process.name, proc.pid, process.port, proc.returncode)
        if now < process._next_launch:
            return
        process.launches += 1
        process._started = now
        process._next_check = 0.0
        try:
            process.proc = subprocess.Popen(process.command, env=self._env)
        except Exception as e:
            process._next_launch = now + 5.0
            self.metrics.emit("session_process_error", name=process.name, error=repr(e))
            logger.exception("could not start session process %s", process.name)

    @staticmethod
    def _healthy(process: SessionProcess) -> bool:
        try:
            with _direct.open(process.health_url, timeout=2) as response:
                return response.status == 200
        except Exception:
            return False
