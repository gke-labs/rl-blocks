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

"""Attaches the turn writer to stock Miles' session server at interpreter start.

Miles has no extension point inside the session server process. ``sitecustomize/sitecustomize.py`` (put its
directory on ``PYTHONPATH``) calls ``maybe_install`` in every Python process. It acts only in a process
started as ``python -m miles.rollout.session.server`` and only when ``RL_BLOCKS_MILES_SESSION=1``:

* It wraps five methods of Miles' v1 session classes: session create, lookup of an unknown session id,
  turn commit, session delete, and sample collection. Miles source files are not edited. An error in a
  wrapper's store call is logged and never reaches the caller.
* With ``RL_BLOCKS_MILES_SESSION_RESTART=1`` the process becomes a supervisor that runs the real server as a
  child and starts it again on the same port whenever it exits. Stock Miles does not relaunch a dead
  session server.
"""

from __future__ import annotations

import asyncio
import logging
import os
import signal
import subprocess
import sys
import time

from rl_blocks_miles import config

logger = logging.getLogger(__name__)

_CHILD_ENV = "_RL_BLOCKS_MILES_SESSION_CHILD"
_installed = False


def _cmdline() -> list[str]:
    try:
        with open("/proc/self/cmdline", "rb") as f:
            return [a.decode(errors="replace") for a in f.read().split(b"\0") if a]
    except OSError:
        return list(sys.argv)


def is_session_server_process(argv: list[str] | None = None) -> bool:
    argv = _cmdline() if argv is None else argv
    return "-m" in argv and any(a == "miles.rollout.session.server" for a in argv)


def maybe_install() -> None:
    if os.environ.get(config.ENV_SESSION) != "1":
        return
    argv = _cmdline()
    if not is_session_server_process(argv):
        return
    if os.environ.get(config.ENV_SESSION_RESTART) == "1" and not os.environ.get(_CHILD_ENV):
        _supervise(argv)  # never returns
    install()


def _supervise(argv: list[str]) -> None:
    """Runs the session server as a child and starts it again, with the same arguments, whenever it exits."""
    try:
        import setproctitle

        setproctitle.setproctitle("miles-session-supervisor")
    except Exception:
        pass
    env = {**os.environ, _CHILD_ENV: "1"}
    child: subprocess.Popen | None = None
    stopping = False

    def _forward(signum, _frame):
        nonlocal stopping
        stopping = True
        if child is not None and child.poll() is None:
            child.send_signal(signum)

    signal.signal(signal.SIGTERM, _forward)
    signal.signal(signal.SIGINT, _forward)
    launches = 0
    delay = 1.0
    while True:
        launches += 1
        started = time.monotonic()
        child = subprocess.Popen([sys.executable, *argv[1:]], env=env, preexec_fn=_die_with_parent)
        code = child.wait()
        if stopping:
            os._exit(0)
        # A server that dies at once, for example because its port is taken, is retried more slowly.
        delay = 1.0 if time.monotonic() - started > 30 else min(delay * 2, 30.0)
        print(
            f"[rl_blocks_miles] session server pid={child.pid} exited code={code}, relaunch #{launches} at "
            f"{time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())}",
            file=sys.stderr,
            flush=True,
        )
        time.sleep(delay)
        if stopping:  # told to stop while no child was running
            os._exit(0)


def _die_with_parent() -> None:
    """The child dies with its supervisor (PR_SET_PDEATHSIG), as Miles arranges for the server it starts.
    A server that outlived its job would hold the port against the next job."""
    try:
        import ctypes

        ctypes.CDLL(None, use_errno=True).prctl(1, signal.SIGKILL)
    except Exception:
        pass


def install(make=None) -> None:
    """Wraps Miles' v1 session classes in this process. ``make()`` builds the turn writer."""
    global _installed
    if _installed:
        return
    _installed = True
    from miles.rollout.session import core as core_mod
    from miles.rollout.session import linear_trajectory as lt

    if make is None:
        from rl_blocks_miles.session import SessionPersistence as make

    Registry, Session, Core = lt.SessionRegistry, lt.LinearTrajectory, core_mod.SessionCore
    orig_init, orig_create, orig_get = Registry.__init__, Registry.create_session, Registry.get_session
    orig_append = Session.append_record
    orig_delete, orig_collect = Core.delete_session, Core.collect_samples

    def guarded(what, fn, *a):
        """Runs a store hook. An error in it never reaches Miles' serving path."""
        try:
            return fn(*a)
        except Exception:
            logger.exception("trajectory store hook %s failed", what)
            return None

    def __init__(self, *a, **k):
        orig_init(self, *a, **k)
        # With a wrong setting the turn writer cannot be built. The server then runs as stock Miles.
        self.persistence = guarded("make", make)

    def create_session(self, *a, **k):
        sid = orig_create(self, *a, **k)
        if self.persistence is None:
            return sid
        sess = self.sessions[sid]
        sess._rlb_bind = (self.persistence, sid)
        guarded("on_create", self.persistence.on_create, sid, sess)
        return sid

    def get_session(self, session_id):
        sess = self.sessions.get(session_id)
        state = getattr(sess, "_rlb", None)
        if state is not None and state.fenced:
            # Another writer took the session over, or its owner finished it: stop serving it here.
            self.sessions.pop(session_id, None)
            return orig_get(self, session_id)  # raises SessionNotFoundError
        if sess is None and self.persistence is not None:
            sess = guarded("rehydrate", self.persistence.rehydrate, session_id, Session)
            if sess is not None:
                sess._rlb_bind = (self.persistence, session_id)
                self.sessions[session_id] = sess
        if sess is None:
            sess = orig_get(self, session_id)  # raises SessionNotFoundError
        return sess

    def append_record(self, record):
        orig_append(self, record)
        bind = getattr(self, "_rlb_bind", None)
        if bind is not None:
            persistence, sid = bind
            guarded("on_commit", persistence.on_commit, sid, self)

    async def delete_session(self, session_id, *, samples_received=True):
        sess = self.registry.sessions.get(session_id)
        resp = await orig_delete(self, session_id, samples_received=samples_received)
        if sess is not None and self.registry.persistence is not None:
            guarded("on_delete", self.registry.persistence.on_delete, session_id, sess)
        return resp

    async def collect_samples(self, session_id, *, max_seq_len):
        persistence = self.registry.persistence
        if persistence is None:
            return await orig_collect(self, session_id, max_seq_len=max_seq_len)
        sess = self.registry.get_session(session_id)
        reason = guarded("drop_reason", persistence.drop_reason, session_id, sess)
        if reason:
            from miles.rollout.session.samples.codec import encode_samples

            return core_mod._samples_response(
                encode_samples([], self._session_metadata(session_id, sess), empty_reason=reason)
            )
        # The episode owner finishes the trajectory after this call: the last turns go to the store first.
        committed = len(sess.trajectory_token_ids)
        try:
            await asyncio.to_thread(persistence.flush, session_id, sess, committed)
        except Exception:
            logger.exception("trajectory store flush failed for session %s", session_id)
        return await orig_collect(self, session_id, max_seq_len=max_seq_len)

    Registry.__init__, Registry.create_session, Registry.get_session = __init__, create_session, get_session
    Session.append_record = append_record
    Core.delete_session, Core.collect_samples = delete_session, collect_samples
