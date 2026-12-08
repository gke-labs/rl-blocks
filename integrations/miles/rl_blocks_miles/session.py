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

"""Turn writer for Miles' session server: saves each committed turn and rebuilds sessions after a restart.

The session server keeps every session in memory. This class is the store side of the hooks that
``session_shim`` attaches to it:

* ``on_create``: ``OpenTrajectory``. The trajectory id is the Miles session id.
* ``on_commit``: ``AppendTurn`` for the turn just committed. Turns the store did not accept yet (store
  unreachable) stay queued on the session and go out with the next commit.
* ``flush``: before the session's samples are collected, sends what is still queued and drops a stored turn
  that Miles rolled back and never committed again.
* ``rehydrate``: on the first request for a session id this process does not know, ``OpenTrajectory`` then
  ``GetTrajectory``, and the session is rebuilt from the stored turns.
* ``on_delete``: marks the trajectory so that it is not rebuilt again.

A write that fails with ``ABORTED`` means another writer opened the trajectory. ``FAILED_PRECONDITION`` means
its owner finished it. In both cases the session stops writing and the server stops serving it.

The store accepts only the next turn, or the last turn again. A one-step rollback in Miles commits the last
index again, which replaces the stored turn. If the store ever answers ``OUT_OF_RANGE``, the stored record is
not where the session is, and the adapter rewrites it from the session in memory.

Two write modes, chosen by ``RL_BLOCKS_MILES_WRITE_MODE``:

* ``sync`` (default): ``AppendTurn`` returns before the model reply goes back to the agent. While the store
  accepts writes, a turn the agent has seen is in the store. A turn whose write failed stays queued, and a
  crash before it is written loses it.
* ``async``: the turn is queued to one background thread that writes in order. The reply does not wait. A
  crash can lose the turns still queued.

The store never fails a model call. Errors are counted in the metrics file and the session goes on.
"""

from __future__ import annotations

import hashlib
import logging
import os
import queue
import threading
import time
from array import array
from collections import deque

from rl_blocks_miles import config, turns

logger = logging.getLogger(__name__)

# Store answers that will not change when the same turn is sent again.
_PERMANENT = ("INVALID_ARGUMENT", "RESOURCE_EXHAUSTED", "NOT_FOUND", "DATA_LOSS")
# Turns of one session kept in memory while the store cannot be written. Past this the session is not saved.
_MAX_QUEUED_TURNS = 256


def token_digest(token_ids: list[int]) -> str:
    """Digest of a session's full token sequence, to compare a session before a restart with its rebuilt copy."""
    return hashlib.sha256(array("q", token_ids).tobytes()).hexdigest()[:24]


def _code_name(error: Exception) -> str:
    code = getattr(error, "code", None)
    try:
        return code().name if callable(code) else ""
    except Exception:
        return ""


class _State:
    """Store-side state of one live session."""

    __slots__ = ("writer", "pending", "fenced", "broken", "rebuilt", "lock", "idle", "backfill", "resync", "stored")

    def __init__(self, writer, *, rebuilt: bool = False):
        self.writer = writer
        self.pending: deque = deque()  # turns not yet accepted by the store, in index order
        self.fenced = False  # another writer or a finished trajectory: stop writing and stop serving
        self.broken = False  # the store rejected a turn for good: stop writing, keep serving
        self.backfill = False  # the session was opened late: its earlier turns still have to be written
        self.resync = False  # the stored record diverged: truncate it and write every turn again
        self.rebuilt = rebuilt
        self.stored = writer.summary.num_turns  # turns in the store, as far as this process knows
        self.lock = threading.Lock()  # guards pending and idle
        self.idle = threading.Event()  # async mode: nothing queued
        self.idle.set()


class SessionPersistence:
    def __init__(
        self, client=None, *, run_id: str | None = None, mode: str | None = None, metrics=None, record_factory=None
    ):
        from rl_blocks.trajectory_store import PENDING, RUNNING, FinishedError, StaleWriterError

        self._open_statuses = (PENDING, RUNNING)
        # Another writer took the trajectory over, or its owner finished it: stop writing.
        self._stop_errors = (StaleWriterError, FinishedError)
        self._record_factory = record_factory  # None: Miles' SessionRecord
        self._client = client if client is not None else config.make_client()
        self._run_id = run_id or config.run_id()
        self._mode = mode or config.write_mode()
        self.metrics = metrics or config.Metrics()
        # After a failed call the store is left alone for a moment, so an outage does not stall every turn.
        self._cooldown_s = 2.0
        self._down_until = 0.0
        # Sessions this process lost to another writer. They are not rebuilt here again.
        self._lost: set[str] = set()
        # Optional proof for tests: log a digest of the session's tokens with every turn.
        self._digest = os.environ.get(config.ENV_DIGEST) == "1"
        self._queue: queue.Queue | None = None
        if self._mode == "async":
            self._queue = queue.Queue()
            threading.Thread(target=self._drain_forever, name="rl-blocks-turn-writer", daemon=True).start()
        self.metrics.emit("store_open", run_id=self._run_id, mode=self._mode)

    # ------------------------------------------------------------------ writes

    def on_create(self, session_id: str, session) -> None:
        if not session.evaluation:
            self._open(session_id, session)

    def _open(self, session_id: str, session) -> "_State | None":
        if time.monotonic() < self._down_until or getattr(session, "_rlb_refused", False):
            return None
        t0 = time.perf_counter()
        try:
            writer = self._client.open(self._run_id, session_id, labels=turns.session_labels(session))
        except Exception as e:
            if _code_name(e) in _PERMANENT or isinstance(e, ValueError):
                session._rlb_refused = True  # this session cannot be saved: do not ask again
            else:
                self._pause(e)
            self.metrics.emit("create", session=session_id, ok=False, error=repr(e))
            logger.warning("trajectory store open failed for session %s: %r", session_id, e)
            return None
        session._rlb = _State(writer)
        self.metrics.emit("create", session=session_id, ok=True, open_s=time.perf_counter() - t0)
        return session._rlb

    def on_commit(self, session_id: str, session) -> None:
        """Called on the serving path after a turn was committed to the session, under the session lock."""
        if session.evaluation:
            return
        t0 = time.perf_counter()
        state: _State | None = getattr(session, "_rlb", None)
        i = len(session.trajectory_token_ids) - 1
        if state is None:  # the store was unreachable when the session was created
            state = self._open(session_id, session)
            if state is not None:
                state.backfill = i > 0
        if state is None or state.fenced or state.broken:
            return
        try:
            built = self._build(session, state, i)
            turn = built[-1]
        except Exception as e:
            self.metrics.emit("turn_build_error", session=session_id, turn=i, error=repr(e))
            logger.exception("could not build turn %d of session %s", i, session_id)
            return
        build_s = time.perf_counter() - t0
        self._queue_turns(state, built)
        if len(state.pending) > _MAX_QUEUED_TURNS:
            # The store has been failing for this long: stop keeping turns in memory for this session.
            state.broken = True
            self._clear(state)
            self.metrics.emit("turn_rejected", session=session_id, turn=i, error="too many turns queued")
            return
        fields = dict(
            session=session_id, turn=i, mode=self._mode, build_s=build_s, bytes=turn.ByteSize(),
            prompt_tokens=turn.usage.prompt_tokens, completion_tokens=turn.usage.completion_tokens,
            version=turn.policy_version, call_s=turn.usage.latency_ms / 1000.0,
        )
        if self._digest:
            fields["digest"] = token_digest(session.trajectory_token_ids[-1])
        if self._queue is not None:
            self._queue.put((session_id, state, fields))
            self.metrics.emit("turn_enqueue", **fields, on_path_s=time.perf_counter() - t0)
            return
        ok, rpc_s, sent = self._send_pending(session_id, state)
        if state.resync and not state.fenced:
            # The store refused the index. Rewrite the whole record from the session, once.
            try:
                self._queue_turns(state, self._build(session, state, i))
                ok, rpc_s, sent = self._send_pending(session_id, state)
            except Exception as e:
                self.metrics.emit("turn_build_error", session=session_id, turn=i, error=repr(e))
        self.metrics.emit("turn_write", **fields, ok=ok, rpc_s=rpc_s, sent=sent, on_path_s=time.perf_counter() - t0)

    @staticmethod
    def _build(session, state: _State, i: int) -> list:
        """The turns to send for commit ``i``: that turn, or every turn when earlier ones are missing in the store."""
        first = 0 if (state.backfill or state.resync) else i
        state.backfill = False
        return [turns.turn_from_session(session, k) for k in range(first, i + 1)]

    @staticmethod
    def _queue_turns(state: _State, built: list) -> None:
        with state.lock:
            # A rollback commits an index again: drop queued turns that the new ones replace.
            while state.pending and state.pending[-1].index >= built[0].index:
                state.pending.pop()
            state.pending.extend(built)
            state.idle.clear()

    def _send_pending(self, session_id: str, state: _State, *, force: bool = False) -> tuple[bool, float, int]:
        """Appends the queued turns of one session in order. Leaves them queued on a transient error.

        The lock is not held during a store call, so the serving path never waits on one in async mode.
        """
        t0 = time.perf_counter()
        sent = 0
        if not force and time.monotonic() < self._down_until:
            return False, 0.0, 0
        while not state.fenced and not state.broken:
            with state.lock:
                turn = state.pending[0] if state.pending else None
            if turn is None:
                break
            try:
                if state.resync and turn.index == 0:
                    state.writer.truncate(0)
                    state.resync = False
                state.stored = state.writer.append(turn)
            except self._stop_errors as e:
                state.fenced = True
                self._lost.add(session_id)
                self._clear(state)
                self.metrics.emit("fenced", session=session_id, turn=turn.index, detail=repr(e))
                logger.warning("session %s has another writer or is finished, no longer saving: %r", session_id, e)
                break
            except Exception as e:
                code = _code_name(e)
                if code == "OUT_OF_RANGE":
                    # The stored record is not where this session is. Every turn is sent again after a truncate.
                    state.resync = True
                    self._clear(state)
                    self.metrics.emit("out_of_range", session=session_id, turn=turn.index, detail=repr(e))
                elif code in _PERMANENT:
                    state.broken = True
                    self._clear(state)
                    self.metrics.emit("turn_rejected", session=session_id, turn=turn.index, error=repr(e))
                    logger.warning("the trajectory store rejected turn %d of session %s for good, no longer saving: %r",
                                   turn.index, session_id, e)
                else:
                    self._pause(e)
                    self.metrics.emit("write_error", session=session_id, turn=turn.index, error=repr(e))
                    logger.warning("trajectory store write failed for session %s: %r", session_id, e)
                return False, time.perf_counter() - t0, sent
            with state.lock:
                if state.pending and state.pending[0] is turn:  # unless a rollback replaced it meanwhile
                    state.pending.popleft()
            sent += 1
        return True, time.perf_counter() - t0, sent

    def _pause(self, error: Exception) -> None:
        """Leaves the store alone for a moment after a failed call. A call that timed out held the serving
        path for the whole timeout, so the pause after one is longer."""
        slow = _code_name(error) == "DEADLINE_EXCEEDED"
        self._down_until = time.monotonic() + (self._cooldown_s * 15 if slow else self._cooldown_s)

    @staticmethod
    def _clear(state: _State) -> None:
        with state.lock:
            state.pending.clear()
            state.idle.set()

    def _drain_forever(self) -> None:
        while True:
            session_id, state, fields = self._queue.get()
            try:
                ok, rpc_s, sent = self._send_pending(session_id, state)
                self.metrics.emit("turn_write", **fields, ok=ok, rpc_s=rpc_s, sent=sent)
            except Exception:  # keep the writer thread alive
                logger.exception("turn writer failed for session %s", session_id)
                ok = False
            with state.lock:
                left = bool(state.pending)
                if not left:
                    state.idle.set()
            if not ok and left:
                time.sleep(0.5)
                self._queue.put((session_id, state, fields))

    def flush(self, session_id: str, session, committed_turns: int, timeout: float = 10.0) -> None:
        """Called before a session's samples are collected. The episode owner finishes the trajectory next.

        Sends the turns still queued. Then drops a stored turn that Miles rolled back without committing a
        replacement, so that the record ends where the session does. ``committed_turns`` is the session's turn
        count.
        """
        state: _State | None = getattr(session, "_rlb", None)
        if state is None or state.fenced or state.broken:
            return
        if self._queue is not None:
            if not state.idle.wait(timeout):
                self.metrics.emit("flush_timeout", session=session_id, queued=len(state.pending))
        elif state.pending:
            self._send_pending(session_id, state, force=True)
        if state.resync and committed_turns and not (state.fenced or state.broken):
            # The store refused an index and no later commit will rewrite the record: do it here.
            try:
                self._queue_turns(state, self._build(session, state, committed_turns - 1))
                if self._queue is not None:  # only the writer thread sends in async mode
                    self._queue.put((session_id, state, {"session": session_id, "turn": committed_turns - 1}))
                    state.idle.wait(timeout)
                else:
                    self._send_pending(session_id, state, force=True)
            except Exception as e:
                self.metrics.emit("turn_build_error", session=session_id, turn=committed_turns - 1, error=repr(e))
        if state.pending or state.stored <= committed_turns:
            return
        try:
            state.stored = state.writer.truncate(committed_turns)
            self.metrics.emit("truncate_rolled_back", session=session_id, turns=committed_turns)
        except self._stop_errors as e:
            state.fenced = True
            self.metrics.emit("fenced", session=session_id, turn=committed_turns, detail=repr(e))
        except Exception as e:
            self.metrics.emit("write_error", session=session_id, turn=committed_turns, error=repr(e))

    def on_delete(self, session_id: str, session) -> None:
        state: _State | None = getattr(session, "_rlb", None)
        if state is None:
            return
        try:
            self._client.register(self._run_id, session_id, labels={turns.LABEL_CLOSED: "1"})
            self.metrics.emit("delete", session=session_id, ok=True)
        except Exception as e:
            self.metrics.emit("delete", session=session_id, ok=False, error=repr(e))

    def drop_reason(self, session_id: str, session) -> str | None:
        """Why the samples of a session must not be trained: it was rebuilt and its turns span policy versions."""
        state: _State | None = getattr(session, "_rlb", None)
        if state is None or not state.rebuilt:
            return None
        versions = {turns.version_of(r.response) for r in session.records} - {""}
        if len(versions) > 1:
            self.metrics.emit("drop_mixed_policy", session=session_id, versions=sorted(versions))
            return "mixed_policy"
        return None

    # ------------------------------------------------------------------ rebuild

    def rehydrate(self, session_id: str, factory):
        """Rebuilds a session this process does not know from the store, or returns None.

        ``factory(**fields)`` builds a ``LinearTrajectory``. Opening the trajectory makes this process its
        writer, so the process that held the session before can no longer add turns.
        """
        if session_id in self._lost:
            return None
        t0 = time.perf_counter()
        try:
            found = self._client.get_summaries(self._run_id, trajectory_ids=[session_id])
            if not found.summaries:
                self.metrics.emit("rehydrate", session=session_id, outcome="not_found")
                return None
            summary = found.summaries[0]
            labels = dict(summary.labels)
            if turns.LABEL_SESSION not in labels or labels.get(turns.LABEL_CLOSED) == "1":
                self.metrics.emit("rehydrate", session=session_id, outcome="closed")
                return None
            if summary.status not in self._open_statuses:
                self.metrics.emit("rehydrate", session=session_id, outcome="finished")
                return None
            # Read and rebuild first. Only a session that can be rebuilt is taken over.
            stored = self._read_turns(session_id)
            fields, info = turns.rebuild_fields(labels, stored, self._record_factory)
            writer = self._client.open(self._run_id, session_id)
            if writer.finished:
                self.metrics.emit("rehydrate", session=session_id, outcome="finished")
                return None
            if writer.summary.num_turns != len(stored):
                # The earlier writer added or dropped turns before it lost the token. It cannot any more.
                stored = self._read_turns(session_id)
                fields, info = turns.rebuild_fields(labels, stored, self._record_factory)
        except Exception as e:
            self.metrics.emit("rehydrate", session=session_id, outcome="error", error=repr(e))
            logger.exception("could not rebuild session %s from the trajectory store", session_id)
            return None
        session = factory(**fields)
        state = session._rlb = _State(writer, rebuilt=True)
        token_ids = fields["trajectory_token_ids"]
        state.stored = len(stored)
        self.metrics.emit(
            "rehydrate", session=session_id, outcome="rebuilt", read_s=time.perf_counter() - t0,
            turns=len(token_ids), stored_turns=len(stored), tokens=len(token_ids[-1]) if token_ids else 0,
            takeovers=writer.summary.takeovers, versions=sorted(info["versions"]),
            digest=token_digest(token_ids[-1]) if token_ids else None,
        )
        return session

    def _read_turns(self, session_id: str) -> list:
        """The stored turns. The store ends a read with ABORTED when turns changed under it: read again."""
        for attempt in range(3):
            try:
                return self._client.get(self._run_id, session_id)[1]
            except Exception as e:
                if attempt == 2 or _code_name(e) != "ABORTED":
                    raise
        return []
