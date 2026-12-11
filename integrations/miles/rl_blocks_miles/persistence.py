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

"""Turn writer of a session process: the store calls for the sessions it serves.

* ``open``: ``OpenTrajectory`` when a session is created. The trajectory id comes from the request URL.
* ``write``: ``AppendTurn`` for the turns just committed. Turns the store did not accept yet (store
  unreachable) stay queued on the session and go out with the next commit.
* ``flush``: before the session's samples are collected, sends what is still queued and drops a stored turn
  that Miles rolled back and never committed again.
* ``load``: for a session id this process does not know, reads the trajectory and takes over as its writer.

``SessionSync`` keeps the stored record of one live session in step with the session, on top of these calls.

A write that fails with ``ABORTED`` means another writer opened the trajectory. ``FAILED_PRECONDITION`` means
its owner finished it. In both cases the session stops writing and is marked fenced, and the caller stops
serving it.

The store accepts only the next turn, or the last turn again. A one-step rollback in Miles commits the last
index again, which replaces the stored turn. If the store answers ``OUT_OF_RANGE``, the stored record is not
where the session is, and ``write`` asks the caller once for every turn to rewrite the record.

Two write modes:

* ``sync``: ``write`` returns after ``AppendTurn`` did. While the store accepts writes, a turn the agent has
  seen is in the store. A turn whose write failed stays queued, and a crash before it is written loses it.
* ``async``: the turn is queued to one background thread that writes in order. A crash can lose the turns
  still queued.

No method raises for a store failure. Errors are counted in the metrics and the session goes on.
"""

from __future__ import annotations

import hashlib
import logging
import threading
import time
from array import array
from collections import OrderedDict, deque

from rl_blocks_miles import miles_seam, turns
from rl_blocks_miles.config import Metrics, code_name

logger = logging.getLogger(__name__)

# Store answers that will not change when the same turn is sent again.
_PERMANENT = ("INVALID_ARGUMENT", "RESOURCE_EXHAUSTED", "NOT_FOUND", "DATA_LOSS")
# Turns of one session kept in memory while the store cannot be written. Past this the session is not saved.
_MAX_QUEUED_TURNS = 256
LABEL_JOB_ATTEMPT = "miles.job_attempt"


def token_digest(token_ids: list[int]) -> str:
    """Digest of a session's full token sequence, to compare a session before a restart with its rebuilt copy."""
    return hashlib.sha256(array("q", token_ids).tobytes()).hexdigest()[:24]


class Remembered:
    """The newest keys of a set, up to a limit. For what a long-lived process must not keep forever."""

    def __init__(self, limit: int = 100_000):
        self._limit = limit
        self._keys: OrderedDict = OrderedDict()

    def add(self, key) -> None:
        self._keys[key] = None
        self._keys.move_to_end(key)
        while len(self._keys) > self._limit:
            self._keys.popitem(last=False)

    def __contains__(self, key) -> bool:
        return key in self._keys

    def __len__(self) -> int:
        return len(self._keys)


#: Why ``load`` gave no session, when the answer will not change: the caller need not ask the store again.
FINAL_OUTCOMES = ("not_found", "other_session", "finished", "other_attempt")


class WriterState:
    """Store-side state of one live session."""

    def __init__(self, writer, *, rebuilt: bool = False):
        self.writer = writer
        self.pending: deque = deque()  # turns not yet accepted by the store, in index order
        self.fenced = False  # another writer or a finished trajectory: stop writing and stop serving
        self.broken = False  # the store rejected a turn for good: stop writing, keep serving
        self.backfill = False  # the session was opened late: its earlier turns still have to be written
        self.resync = False  # the stored record diverged: truncate it and write every turn again
        self.resyncs = 0
        self.rebuilt = rebuilt
        self.stored = writer.summary.num_turns  # turns in the store, as far as this process knows
        self.lock = threading.Lock()  # guards pending and idle
        self.idle = threading.Event()  # async mode: nothing queued
        self.idle.set()

    @property
    def usable(self) -> bool:
        return not (self.fenced or self.broken)


class SessionPersistence:
    def __init__(self, client, *, run_id: str, mode: str = "sync", metrics: Metrics | None = None,
                 job_attempt: str = ""):
        from rl_blocks.trajectory_store import PENDING, RUNNING, FinishedError, StaleWriterError

        self._open_statuses = (PENDING, RUNNING)
        # Another writer took the trajectory over, or its owner finished it: stop writing.
        self._stop_errors = (StaleWriterError, FinishedError)
        self._client = client
        self._run_id = run_id
        self._mode = mode
        self._job_attempt = job_attempt
        self.metrics = metrics or Metrics()
        # After a failed call the store is left alone for a moment, so an outage does not stall every turn.
        self._cooldown_s = 2.0
        self._down_until = 0.0
        self._refused: set[str] = set()  # trajectories the store will never open
        # async mode: the sessions that have turns to write, one entry per session however many turns wait.
        self._waiting: dict[int, tuple[str, WriterState]] | None = None
        self._wake = threading.Condition()
        if self._mode == "async":
            self._waiting = {}
            threading.Thread(target=self._drain_forever, name="rl-blocks-turn-writer", daemon=True).start()
        self.metrics.emit("store_open", run_id=run_id, mode=mode)

    # ------------------------------------------------------------------ writes

    def open(self, trajectory_id: str, session_id: str, settings: dict) -> WriterState | None:
        """Becomes the writer of the trajectory of a new session. None when the store cannot be reached."""
        if time.monotonic() < self._down_until or trajectory_id in self._refused:
            return None
        t0 = time.perf_counter()
        try:
            labels = {LABEL_JOB_ATTEMPT: self._job_attempt} if self._job_attempt else None
            writer = self._client.open(
                self._run_id, trajectory_id, session_id=session_id, extra=turns.session_extra(settings), labels=labels
            )
            if writer.finished:
                raise ValueError("the trajectory is finished")
        except Exception as e:
            if code_name(e) in _PERMANENT or isinstance(e, ValueError):
                self._refused.add(trajectory_id)  # this session cannot be saved: do not ask again
            else:
                self._pause(e)
            self.metrics.emit("create", trajectory=trajectory_id, session=session_id, ok=False, error=repr(e))
            logger.warning("trajectory store open failed for %s: %r", trajectory_id, e)
            return None
        self.metrics.emit("create", trajectory=trajectory_id, session=session_id, ok=True,
                          open_s=time.perf_counter() - t0)
        return WriterState(writer)

    @staticmethod
    def first_needed(state: WriterState, first_changed: int) -> int:
        """The first turn the caller must build: every turn when earlier ones are missing in the store."""
        return 0 if (state.backfill or state.resync) else first_changed

    def write(self, trajectory_id: str, state: WriterState, built: list, **fields) -> str:
        """Stores the turns ``built``, in index order. Returns "resync" when the caller must pass every turn."""
        if not state.usable or not built:
            return "skipped"
        t0 = time.perf_counter()
        state.backfill = False
        self._queue_turns(state, built)
        last = built[-1]
        if len(state.pending) > _MAX_QUEUED_TURNS:
            # The store has been failing for this long: stop keeping turns in memory for this session.
            state.broken = True
            self._clear(state)
            self.metrics.emit("turn_rejected", trajectory=trajectory_id, turn=last.index, error="too many turns queued")
            return "skipped"
        step = last.steps[-1]
        fields = dict(
            trajectory=trajectory_id, turn=last.index, mode=self._mode, bytes=last.ByteSize(),
            prompt_tokens=step.metrics.prompt_tokens, completion_tokens=step.metrics.completion_tokens,
            version=step.policy_version, **fields,
        )
        if self._waiting is not None:
            with self._wake:
                self._waiting[id(state)] = (trajectory_id, state)
                self._wake.notify()
            self.metrics.emit("turn_enqueue", **fields)
            return "queued"
        ok, rpc_s, sent = self._send_pending(trajectory_id, state)
        self.metrics.emit("turn_write", **fields, ok=ok, rpc_s=rpc_s, sent=sent, write_s=time.perf_counter() - t0)
        return "resync" if self._wants_resync(trajectory_id, state) else "ok"

    def _wants_resync(self, trajectory_id: str, state: WriterState) -> bool:
        if not state.resync or not state.usable:
            return False
        if state.resyncs > 1:
            # The record was rewritten once and the store still refuses it: stop saving this session.
            state.broken = True
            self._clear(state)
            self.metrics.emit("turn_rejected", trajectory=trajectory_id, error="the store refuses the rewritten record")
            return False
        return True

    @staticmethod
    def _queue_turns(state: WriterState, built: list) -> None:
        with state.lock:
            # A rollback commits an index again: drop queued turns that the new ones replace.
            while state.pending and state.pending[-1].index >= built[0].index:
                state.pending.pop()
            state.pending.extend(built)
            state.idle.clear()

    def _send_pending(self, trajectory_id: str, state: WriterState, *, force: bool = False) -> tuple[bool, float, int]:
        """Appends the queued turns of one session in order. Leaves them queued on a transient error.

        The lock is not held during a store call.
        """
        t0 = time.perf_counter()
        sent = 0
        if not force and time.monotonic() < self._down_until:
            return False, 0.0, 0
        while state.usable:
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
                self._clear(state)
                self.metrics.emit("fenced", trajectory=trajectory_id, turn=turn.index, detail=repr(e))
                logger.warning("trajectory %s has another writer or is finished, no longer saving: %r", trajectory_id, e)
                break
            except Exception as e:
                code = code_name(e)
                if code == "OUT_OF_RANGE":
                    # The stored record is not where this session is. Every turn is sent again after a truncate.
                    state.resync = True
                    state.resyncs += 1
                    self._clear(state)
                    self.metrics.emit("out_of_range", trajectory=trajectory_id, turn=turn.index, detail=repr(e))
                elif code in _PERMANENT:
                    state.broken = True
                    self._clear(state)
                    self.metrics.emit("turn_rejected", trajectory=trajectory_id, turn=turn.index, error=repr(e))
                    logger.warning("the trajectory store rejected turn %d of %s for good, no longer saving: %r",
                                   turn.index, trajectory_id, e)
                else:
                    self._pause(e)
                    self.metrics.emit("write_error", trajectory=trajectory_id, turn=turn.index, error=repr(e))
                    logger.warning("trajectory store write failed for %s: %r", trajectory_id, e)
                return False, time.perf_counter() - t0, sent
            with state.lock:
                if state.pending and state.pending[0] is turn:  # unless a rollback replaced it meanwhile
                    state.pending.popleft()
                if not state.pending:
                    state.idle.set()
            sent += 1
        return True, time.perf_counter() - t0, sent

    def _pause(self, error: Exception) -> None:
        """Leaves the store alone for a moment after a failed call. A call that timed out held its caller for
        the whole timeout, so the pause after one is longer."""
        slow = code_name(error) == "DEADLINE_EXCEEDED"
        self._down_until = time.monotonic() + (self._cooldown_s * 15 if slow else self._cooldown_s)

    @staticmethod
    def _clear(state: WriterState) -> None:
        with state.lock:
            state.pending.clear()
            state.idle.set()

    def _drain_forever(self) -> None:
        """The background writer of async mode. One pass sends what every waiting session has queued. A
        session with turns left over waits for the next pass, and a pass with a failure is followed by one
        short sleep, however many sessions wait."""
        while True:
            with self._wake:
                while not self._waiting:
                    self._wake.wait()
                batch = list(self._waiting.values())
                self._waiting.clear()
            failed = False
            for trajectory_id, state in batch:
                try:
                    ok, rpc_s, sent = self._send_pending(trajectory_id, state)
                    if sent:
                        self.metrics.emit("turn_write", trajectory=trajectory_id, mode=self._mode, ok=ok,
                                          rpc_s=rpc_s, sent=sent)
                except Exception:  # keep the writer thread alive
                    logger.exception("turn writer failed for %s", trajectory_id)
                with state.lock:
                    left = bool(state.pending)
                if left and state.usable:
                    failed = True
                    with self._wake:
                        self._waiting.setdefault(id(state), (trajectory_id, state))
            if failed:
                time.sleep(0.5)

    def flush(self, trajectory_id: str, state: WriterState, committed_turns: int, timeout: float = 10.0) -> None:
        """Called before a session's samples are collected. The episode owner finishes the trajectory next.

        Sends the turns still queued. Then drops a stored turn that Miles rolled back without committing a
        replacement, so that the record ends where the session does. ``committed_turns`` is the session's turn
        count.
        """
        if not state.usable:
            return
        if self._waiting is not None:
            if not state.idle.wait(timeout):
                self.metrics.emit("flush_timeout", trajectory=trajectory_id, queued=len(state.pending))
        elif state.pending:
            self._send_pending(trajectory_id, state, force=True)
        if state.pending or state.resync or not state.usable or state.stored <= committed_turns:
            return
        try:
            state.stored = state.writer.truncate(committed_turns)
            self.metrics.emit("truncate_rolled_back", trajectory=trajectory_id, turns=committed_turns)
        except self._stop_errors as e:
            state.fenced = True
            self.metrics.emit("fenced", trajectory=trajectory_id, turn=committed_turns, detail=repr(e))
        except Exception as e:
            self.metrics.emit("write_error", trajectory=trajectory_id, turn=committed_turns, error=repr(e))

    # ------------------------------------------------------------------ rebuild

    def load(self, trajectory_id: str, session_id: str) -> tuple[dict, list[dict], WriterState] | str:
        """Reads a session this process does not know from the store.

        Returns the session's creation settings, the replay plan of its turns and the writer state. Or the
        reason why there is no such session to serve: one of ``FINAL_OUTCOMES``, or "error". Opening
        the trajectory makes this process its writer, so the process that held the session before can no
        longer add turns.
        """
        t0 = time.perf_counter()
        try:
            found = self._client.get_summaries(self._run_id, trajectory_ids=[trajectory_id], include_details=True)
            if not found.summaries:
                self.metrics.emit("rehydrate", trajectory=trajectory_id, outcome="not_found")
                return "not_found"
            summary = found.summaries[0]
            settings = turns.session_settings(summary.description.extra)
            if settings is None or summary.description.session_id != session_id:
                self.metrics.emit("rehydrate", trajectory=trajectory_id, outcome="other_session")
                return "other_session"
            if summary.status not in self._open_statuses:
                self.metrics.emit("rehydrate", trajectory=trajectory_id, outcome="finished")
                return "finished"
            owner = summary.description.labels.get(LABEL_JOB_ATTEMPT)
            if self._job_attempt and owner and owner != self._job_attempt:
                # An episode of another attempt of the job, whose agent is still calling. It is not taken
                # over: this attempt runs its own episode of the sample.
                self.metrics.emit("rehydrate", trajectory=trajectory_id, outcome="other_attempt")
                return "other_attempt"
            # Read and plan first. Only a session that can be rebuilt is taken over.
            stored = self._read_turns(trajectory_id)
            plan, versions = turns.replay_plan(stored)
            writer = self._client.open(self._run_id, trajectory_id)
            if writer.finished:
                self.metrics.emit("rehydrate", trajectory=trajectory_id, outcome="finished")
                return "finished"
            if writer.summary.num_turns != len(stored):
                # The earlier writer added or dropped turns before it lost the token. It cannot any more.
                stored = self._read_turns(trajectory_id)
                plan, versions = turns.replay_plan(stored)
        except Exception as e:
            self.metrics.emit("rehydrate", trajectory=trajectory_id, outcome="error", error=repr(e))
            logger.exception("could not read session %s of trajectory %s from the store", session_id, trajectory_id)
            return "error"
        state = WriterState(writer, rebuilt=True)
        state.stored = len(stored)
        # Stored turns that the plan does not cover cannot be kept: the next commit rewrites them.
        state.resync = len(plan) < len(stored)
        tokens = plan[-1]["prompt_token_ids"] + plan[-1]["completion_token_ids"] if plan else []
        self.metrics.emit(
            "rehydrate", trajectory=trajectory_id, session=session_id, outcome="read",
            read_s=time.perf_counter() - t0, turns=len(plan), stored_turns=len(stored), tokens=len(tokens),
            takeovers=writer.summary.takeovers, versions=sorted(versions),
            digest=token_digest(tokens) if tokens else None,
        )
        return settings, plan, state

    def _read_turns(self, trajectory_id: str) -> list:
        """The stored turns. The store ends a read with ABORTED when turns changed under it: read again."""
        for attempt in range(3):
            try:
                return self._client.get(self._run_id, trajectory_id)[1]
            except Exception as e:
                if attempt == 2 or code_name(e) != "ABORTED":
                    raise
        return []


class SessionSync:
    """Keeps the store's record of one live session in step with the session.

    ``build`` looks at the session and returns the turns to write. It makes no store call and must run where
    nothing changes the session meanwhile: on the event loop that serves it. ``write`` makes the store calls
    and may block. It returns True when ``build`` must run again, which happens when the trajectory was just
    opened or the stored record must be rewritten. ``run`` does both for a caller that may block.
    """

    def __init__(self, persistence: SessionPersistence, trajectory_id: str, session_id: str,
                 state: WriterState | None = None, saved: list | None = None, digest: bool = False):
        self._persistence = persistence
        self.trajectory_id = trajectory_id
        self.session_id = session_id  # the id in the agent's URLs, which the store keeps
        self.state = state
        self.saved: list = list(saved or [])  # the session records handed to the turn writer, by index
        self._digest = digest
        self._released: int | None = None  # how many records the session had when they were let go
        self._mismatch_reported = False
        self._records: list = []
        self._first = 0
        self._settings: dict = {}
        self._fields: dict = {}

    @property
    def fenced(self) -> bool:
        return self.state is not None and self.state.fenced

    def open(self, settings: dict) -> None:
        """For a new session: becomes the writer of its trajectory. Evaluation sessions are not saved."""
        if not settings.get("evaluation"):
            self.state = self._persistence.open(self.trajectory_id, self.session_id, settings)

    def build(self, session) -> list | None:
        """The turns that ``write`` must send, or None when the store has everything."""
        records = miles_seam.session_records(session)
        n = len(records)
        if self._released is not None:
            if n == self._released:
                return None  # collected before, and nothing happened since
            # A turn after the collect: the records were let go, so the stored record is rewritten whole.
            self._released = None
            if self.state is not None and self.state.usable:
                self.state.resync = True
        first = 0
        while first < n and first < len(self.saved) and records[first] is self.saved[first]:
            first += 1
        state = self.state
        resync = state is not None and state.resync and state.usable and n > 0
        if first >= n and not resync:
            self.saved = records  # nothing new, or a rollback that committed nothing yet
            return None
        self._settings = miles_seam.session_settings(session)
        if self._settings["evaluation"]:
            return None
        self._records, self._first = records, first
        if state is None:
            return []  # the store was unreachable when the session was created: write opens the trajectory
        if not state.usable:
            self.saved = records
            return None
        t0 = time.perf_counter()
        try:
            start = self._persistence.first_needed(state, first)
            views = [miles_seam.turn_view(session, k) for k in range(start, n)]
            if not self._mismatch_reported and not all(v["previous_tokens_match"] for v in views):
                # Miles' own checkpoint differs from the prompt and reply of the call before. The turn is
                # stored against the call before, as the store defines it. The contract with Miles changed.
                self._mismatch_reported = True
                self._persistence.metrics.emit("sequence_mismatch", trajectory=self.trajectory_id, turn=n - 1)
                logger.error("%s: Miles' token checkpoint is not the prompt and reply of the call before. %s",
                             self.trajectory_id, miles_seam.DEPENDENCIES["session-state"])
            built = [turns.to_turn(view) for view in views]
        except Exception as e:
            self._persistence.metrics.emit("turn_build_error", trajectory=self.trajectory_id, turn=n - 1, error=repr(e))
            logger.exception("could not build turn %d of trajectory %s", n - 1, self.trajectory_id)
            self.saved = records
            return None
        self._fields = {"build_s": time.perf_counter() - t0}
        if self._digest:
            self._fields["digest"] = token_digest(miles_seam.session_tokens(session))
        return built

    def write(self, built: list) -> bool:
        """Sends what ``build`` returned. True when ``build`` must run again."""
        if self.state is None:
            self.state = self._persistence.open(self.trajectory_id, self.session_id, self._settings)
            if self.state is None:
                self.saved = self._records
                return False
            self.state.backfill = self._first > 0
            return True
        if self._persistence.write(self.trajectory_id, self.state, built, **self._fields) == "resync":
            return True
        self.saved = self._records
        return False

    def run(self, session) -> None:
        for _ in range(3):
            built = self.build(session)
            if built is None or not self.write(built):
                return
        self.saved = self._records

    def flush(self) -> None:
        """Before the session's samples are collected: sends what is queued and drops a rolled back turn.

        The records of the session are let go after it: the session's work is done, and they hold every
        token of the episode. A second collect with nothing new writes nothing. A turn that still comes
        later rewrites the stored record from the session.
        """
        if self.state is not None and self._released is None:
            self._persistence.flush(self.trajectory_id, self.state, len(self.saved))
            if not self.state.pending and not self.state.resync:
                self._released = len(self.saved)
                self.saved = []
