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

"""Backend for Miles' session persistence hook: ``--session-persistence-path rl_blocks_miles.hook.make_persistence``.

This mode needs a Miles that carries the hook, ``miles/rollout/session/persistence.py``. With it, Miles' own
session servers and Miles' own agentic generate function call this backend, and the adapter's generate function
and session processes are not used.

Miles builds one backend per process. A session server passes its config and calls ``on_create``,
``on_commit``, ``before_collect``, ``on_delete`` and ``restore``. The rollout process passes ``None`` and calls
``on_rollout_start``, ``find_result``, ``on_episode_start`` and ``on_episode_end``. Both sides reach the same
store. The trajectory id of an episode is its Miles session id.

The settings come from the environment: ``RL_BLOCKS_RUN_ID``, ``RL_BLOCKS_TRAJECTORY_STORE`` and the others
that ``config`` lists. Miles does not catch what a backend raises, so every call here catches its own errors,
counts them and goes on. The rollout side is called from several threads at once.
"""

from __future__ import annotations

import logging
import os
import threading

from rl_blocks_miles import config, miles_seam
from rl_blocks_miles.episodes import EpisodeStore
from rl_blocks_miles.persistence import FINAL_OUTCOMES, Remembered, SessionPersistence, SessionSync

logger = logging.getLogger(__name__)


def make_persistence(session_server_config=None):
    """The factory that ``--session-persistence-path`` names."""
    return HookBackend(session_server_config)


def _guarded(method):
    """A call of the backend never raises into Miles. An error is logged and counted, and the call returns None."""

    def call(self, *args, **kwargs):
        try:
            return method(self, *args, **kwargs)
        except Exception as e:
            self.metrics.emit("hook_error", call=method.__name__, error=repr(e))
            logger.exception("trajectory store hook %s failed", method.__name__)
            return None

    call.__name__ = method.__name__
    call.__doc__ = method.__doc__
    return call


class HookBackend:
    def __init__(self, session_server_config=None, *, settings: config.Settings | None = None, client=None,
                 metrics: config.Metrics | None = None, record_factory=None, session_factory=None):
        try:
            self._settings = settings or config.Settings.load()
            problem = None if self._settings.run_id else f"{config.ENV_RUN_ID} is not set"
        except Exception as e:  # a setting that the store would refuse
            self._settings, problem = None, str(e)
        self._off = problem is not None
        if self._off:
            logger.error("the trajectory store hook is off, nothing is saved: %s", problem)
        self.metrics = metrics or config.Metrics(self._settings.metrics_dir if self._settings else None)
        self._client = client
        self._lock = threading.Lock()
        # Session server side.
        self._output_store = miles_seam.config_uses_output_store(session_server_config)
        self._record_factory = record_factory  # None: Miles' session record class
        self._session_factory = session_factory or miles_seam.new_session
        self._digest = os.environ.get(config.ENV_DIGEST) == "1"
        self._persistence: SessionPersistence | None = None
        self._sessions: dict[str, SessionSync] = {}
        self._gone = Remembered()  # sessions that are deleted, or that the store has nothing to restore of
        # Rollout side.
        self._episodes: EpisodeStore | None = None
        self._version: str | None = None

    def _store(self):
        if self._client is None:
            self._client = self._settings.client()
        return self._client

    # ------------------------------------------------------------------ session server process

    def _writer(self) -> SessionPersistence:
        with self._lock:
            if self._persistence is None:
                # No job attempt label from here: a session server does not know the attempt of the job. The
                # rollout process sets it when it registers the episode.
                self._persistence = SessionPersistence(
                    self._store(), run_id=self._settings.run_id, mode=self._settings.write_mode, metrics=self.metrics
                )
            return self._persistence

    def _sync(self, session_id: str) -> SessionSync:
        with self._lock:
            sync = self._sessions.get(session_id)
        if sync is None:
            sync = SessionSync(self._writer(), session_id, session_id, digest=self._digest)
            with self._lock:
                sync = self._sessions.setdefault(session_id, sync)
        return sync

    @_guarded
    def on_create(self, session_id, session) -> None:
        if not self._off:
            self._sync(session_id).open(miles_seam.session_settings(session))

    @_guarded
    def _commit(self, session_id, session) -> bool:
        sync = self._sync(session_id)
        sync.run(session)
        return sync.fenced

    def on_commit(self, session_id, session) -> bool | None:
        """False when the trajectory has another writer or is finished: Miles then stops serving the session."""
        if self._off:
            return None
        return False if self._commit(session_id, session) else None

    @_guarded
    def before_collect(self, session_id, session) -> None:
        if not self._off:
            sync = self._sync(session_id)
            sync.run(session)
            sync.flush()
        return None

    @_guarded
    def on_delete(self, session_id, session) -> None:
        with self._lock:
            self._sessions.pop(session_id, None)
            self._gone.add(session_id)

    @_guarded
    def restore(self, session_id):
        """The session rebuilt from the store, or None for Miles' usual "session not found"."""
        if self._off or session_id in self._gone:
            return None
        if self._output_store:
            self.metrics.emit("rehydrate", trajectory=session_id, outcome="output_store")
            return None
        loaded = self._writer().load(session_id, session_id)
        if isinstance(loaded, str):
            if loaded in FINAL_OUTCOMES:
                self._gone.add(session_id)  # an agent that keeps asking does not make the store answer again
            return None
        settings, plan, state = loaded
        try:
            session = self._session_factory(settings)
            miles_seam.replay_turns(session, plan, self._record_factory)
        except Exception:
            self._gone.add(session_id)  # taken over, and its turns do not replay: another try fails the same way
            raise
        sync = SessionSync(
            self._writer(), session_id, session_id, state=state, saved=miles_seam.session_records(session),
            digest=self._digest,
        )
        with self._lock:
            self._sessions[session_id] = sync
        self.metrics.emit("rebuilt", trajectory=session_id, session=session_id, turns=len(plan))
        return session

    # ------------------------------------------------------------------ rollout process

    def _owner(self) -> EpisodeStore:
        with self._lock:
            if self._episodes is None:
                episodes = EpisodeStore(
                    self._store(), run_id=self._settings.run_id, job_attempt=self._settings.job_attempt,
                    metrics=self.metrics, engine_version=lambda: self._version,
                )
                # Notes the weight version, and cancels in the background what earlier attempts left unfinished:
                # an episode whose end was never reported counts as unfinished.
                episodes.start()
                self._episodes = episodes
            return self._episodes

    @staticmethod
    def _sample(input):
        """The training sample of an episode call, or None for a call the backend does not act on."""
        sample, evaluation, _ = miles_seam.generate_input(input)
        info = miles_seam.sample_info(sample)
        return None if evaluation or info.number is None or info.group is None else sample

    @_guarded
    def on_rollout_start(self, input) -> None:
        """Miles tells the weight version the engines serve. The samples do not carry it."""
        if self._off:
            return
        self._version = miles_seam.rollout_weight_version(input)
        self._owner()

    @_guarded
    def find_result(self, input):
        if self._off or (sample := self._sample(input)) is None:
            return None
        stored = self._owner().reuse(sample)
        if stored is None:
            return None
        restored = miles_seam.sample_from_dict(sample, stored)
        if miles_seam.sample_info(restored).in_output_store:
            return None  # it names output store objects that were deleted after training
        return restored

    @_guarded
    def on_episode_start(self, session_id, input) -> None:
        if self._off or (sample := self._sample(input)) is None:
            return
        episodes = self._owner()
        _, _, args = miles_seam.generate_input(input)
        episodes.register(session_id, episodes.identity(sample, miles_seam.agent_description(args)))

    @_guarded
    def on_episode_end(self, session_id, input, output) -> None:
        if self._off or (sample := self._sample(input)) is None:
            return
        samples = miles_seam.output_samples(output)
        # Only an episode that is one sample is stored for reuse.
        self._owner().finish(session_id, samples[0] if samples else None, None, len(samples) == 1)
