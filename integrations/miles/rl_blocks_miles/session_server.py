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

"""The adapter's session process: Miles' own session server app inside a wrapper that saves each turn.

Started by ``supervisor.SessionPool`` as ``python -m rl_blocks_miles.session_server <Miles session server
arguments>``. The process builds the app that Miles' own session server runs and serves it through
``DurableApp``, an ASGI app that:

* takes ``/ep/<trajectory id>`` off the front of each request path, so that Miles sees its usual paths,
* after Miles handled a request, and before the reply leaves, saves the turns the request committed,
* for a session id it does not know, rebuilds the session from the store before Miles handles the request,
* before a session's samples are collected, sends what is still queued,
* answers "session not found" itself for a session that was created under another trajectory id.

Miles' handlers are not changed and not replaced. A rebuilt session gets a new id inside Miles, and the
wrapper maps the id that the agent uses to it in the request path.

An error in the wrapper's own work is logged and counted, and the request goes on to Miles as if the wrapper
were not there.
"""

from __future__ import annotations

import asyncio
import json
import logging
import os
import sys
import time

from rl_blocks_miles import config, miles_seam
from rl_blocks_miles.config import Metrics, Settings
from rl_blocks_miles.supervisor import die_with_parent
from rl_blocks_miles.persistence import FINAL_OUTCOMES, Remembered, SessionPersistence, SessionSync

logger = logging.getLogger(__name__)


class _Episode:
    """One session that this process serves."""

    def __init__(self, sync: SessionSync, miles_session_id: str):
        self.sync = sync  # the store's record of the session, under the id in the agent's URLs
        self.miles_session_id = miles_session_id  # the id of the session inside Miles
        self.lock = asyncio.Lock()  # one store operation at a time for this session


class SessionHooks:
    """What the wrapper does around Miles' session routes. Every method may raise: the caller guards it."""

    def __init__(self, registry, persistence: SessionPersistence, *, output_store: bool = False,
                 digest: bool = False, record_factory=None):
        self._registry = registry
        self._persistence = persistence
        self._output_store = output_store
        self._digest = digest
        self._record_factory = record_factory  # None: Miles' session record class
        # All of these are dropped when a session is deleted, so they hold the live sessions only.
        self._episodes: dict[tuple[str, str], _Episode] = {}
        self._rebuilding: dict[tuple[str, str], list] = {}
        self._owners: dict[str, str] = {}  # session id, as the agent and as Miles know it, to its trajectory id
        # Sessions that are gone for good: deleted here, or with nothing in the store to rebuild. The newest
        # ones only: the store is asked again about an older one, and answers the same.
        self._gone = Remembered()
        self.metrics = persistence.metrics

    def _episode(self, trajectory_id: str, session_id: str, miles_session_id: str, **kwargs) -> _Episode:
        sync = SessionSync(self._persistence, trajectory_id, session_id, digest=self._digest, **kwargs)
        episode = self._episodes[(trajectory_id, session_id)] = _Episode(sync, miles_session_id)
        self._owners[session_id] = self._owners[miles_session_id] = trajectory_id
        return episode

    def foreign(self, trajectory_id: str, session_id: str) -> bool:
        """True when a request names a live session under a trajectory it was not created under."""
        return self._owners.get(session_id, trajectory_id) != trajectory_id

    def sizes(self) -> dict[str, int]:
        """How much the process keeps, for tests and for the metrics."""
        return {"episodes": len(self._episodes), "rebuilding": len(self._rebuilding), "owners": len(self._owners),
                "gone": len(self._gone)}

    async def created(self, trajectory_id: str, session_id: str) -> None:
        """A session was created through the wrapper."""
        session = miles_seam.find_session(self._registry, session_id)
        if session is None:
            return
        episode = self._episode(trajectory_id, session_id, session_id)
        await asyncio.to_thread(episode.sync.open, miles_seam.session_settings(session))

    async def resolve(self, trajectory_id: str, session_id: str) -> _Episode | None:
        """The episode behind a session id in a request, rebuilt from the store when this process lacks it."""
        key = (trajectory_id, session_id)
        episode = self._episodes.get(key)
        if episode is not None or key in self._gone or session_id in self._owners:
            return episode
        if miles_seam.find_session(self._registry, session_id) is not None:
            return None  # a live session that the wrapper does not save: Miles serves it as it is
        waiting = self._rebuilding.setdefault(key, [asyncio.Lock(), 0])  # the lock, and how many requests use it
        waiting[1] += 1
        try:
            async with waiting[0]:
                episode = self._episodes.get(key)
                if episode is not None or key in self._gone:
                    return episode
                if self._output_store:
                    self.metrics.emit("rehydrate", trajectory=trajectory_id, outcome="output_store")
                    self._gone.add(key)
                    return None
                loaded = await asyncio.to_thread(self._persistence.load, trajectory_id, session_id)
                if isinstance(loaded, str):
                    if loaded in FINAL_OUTCOMES:
                        self._gone.add(key)  # an agent that keeps asking does not make the store answer again
                    return None
                settings, plan, state = loaded
                t0 = time.perf_counter()
                try:
                    miles_session_id = miles_seam.rebuild_session(self._registry, settings, plan, self._record_factory)
                except Exception as e:
                    # The trajectory is taken over and its turns do not replay. Another try would read it all
                    # again and fail the same way, so the session is given up.
                    self._gone.add(key)
                    self.metrics.emit("rebuild_failed", trajectory=trajectory_id, session=session_id, error=repr(e))
                    logger.exception("could not replay the stored turns of trajectory %s", trajectory_id)
                    return None
                session = miles_seam.find_session(self._registry, miles_session_id)
                episode = self._episode(
                    trajectory_id, session_id, miles_session_id, state=state, saved=miles_seam.session_records(session)
                )
                self.metrics.emit(
                    "rebuilt", trajectory=trajectory_id, session=session_id, miles_session=miles_session_id,
                    turns=len(plan), replay_s=time.perf_counter() - t0,
                )
                return episode
        finally:
            waiting[1] -= 1
            if waiting[1] == 0:
                self._rebuilding.pop(key, None)

    async def _save(self, episode: _Episode) -> None:
        session = miles_seam.find_session(self._registry, episode.miles_session_id)
        if session is None:
            return
        for _ in range(3):
            # Built here, on the event loop, where no other request can change the session meanwhile.
            built = episode.sync.build(session)
            if built is None or not await asyncio.to_thread(episode.sync.write, built):
                return

    async def committed(self, episode: _Episode) -> None:
        """Saves the turns of a session that the store does not hold yet."""
        async with episode.lock:
            await self._save(episode)

    async def before_collect(self, episode: _Episode) -> None:
        """The episode owner finishes the trajectory after the collect: the last turns go to the store first."""
        async with episode.lock:
            await self._save(episode)
            await asyncio.to_thread(episode.sync.flush)

    def deleted(self, episode: _Episode) -> None:
        key = (episode.sync.trajectory_id, episode.sync.session_id)
        self._episodes.pop(key, None)
        self._rebuilding.pop(key, None)
        self._owners.pop(episode.sync.session_id, None)
        self._owners.pop(episode.miles_session_id, None)
        self._gone.add(key)

    def fenced(self, episode: _Episode) -> bool:
        return episode.sync.fenced


class DurableApp:
    """ASGI app around Miles' session server app."""

    def __init__(self, inner, hooks: SessionHooks):
        self._inner = inner
        self._hooks = hooks
        self.metrics = hooks.metrics

    async def __call__(self, scope, receive, send) -> None:
        if scope["type"] != "http":
            return await self._inner(scope, receive, send)
        trajectory_id, path = miles_seam.split_episode_path(scope["path"])
        if trajectory_id is None:
            return await self._inner(scope, receive, send)
        route = miles_seam.classify_route(scope["method"], path)
        episode = None
        if route is not None and route.session_id is not None:
            if self._hooks.foreign(trajectory_id, route.session_id):
                # The session belongs to another trajectory: its turns must not be written under this one.
                self.metrics.emit("foreign_session", trajectory=trajectory_id, session=route.session_id)
                return await _reply_not_found(send, route.session_id)
            episode = await self._guard("resolve", self._hooks.resolve(trajectory_id, route.session_id))
            if episode is not None and self._hooks.fenced(episode):
                # Another writer took the trajectory over, or its owner finished it: stop serving it here.
                await self._drop(scope, episode)
                return await _reply_not_found(send, route.session_id)
            if episode is not None:
                path = route.before + episode.miles_session_id + route.after
            if episode is not None and route.kind == "samples":
                await self._guard("before_collect", self._hooks.before_collect(episode))

        inner_scope = dict(scope, path=path, raw_path=path.encode())
        if route is None or route.kind == "other":
            return await self._inner(inner_scope, receive, send)

        # The reply is held back until the store has what the request committed.
        held: list[dict] = []

        async def hold(message) -> None:
            held.append(message)

        await self._inner(inner_scope, receive, hold)
        status = next((m["status"] for m in held if m["type"] == "http.response.start"), 0)
        if route.kind == "create" and status == 200:
            session_id = _session_id_of(held)
            if session_id:
                await self._guard("created", self._hooks.created(trajectory_id, session_id))
        elif route.kind == "turn" and episode is not None:
            await self._guard("committed", self._hooks.committed(episode))
        elif route.kind == "delete" and episode is not None and status < 300:
            await self._guard("deleted", _call(self._hooks.deleted, episode))
        for message in held:
            await send(message)

    async def _guard(self, what: str, awaitable):
        """Runs a step of the wrapper. An error in it never reaches the request."""
        try:
            return await awaitable
        except Exception as e:
            self.metrics.emit("wrapper_error", step=what, error=repr(e))
            logger.exception("trajectory store wrapper step %s failed", what)
            return None

    async def _drop(self, scope, episode: _Episode) -> None:
        """Deletes a session that is no longer served, through Miles' own delete route."""
        path = f"/sessions/{episode.miles_session_id}"
        delete_scope = dict(scope, method="DELETE", path=path, raw_path=path.encode(), query_string=b"")

        async def no_body():
            return {"type": "http.request", "body": b"", "more_body": False}

        async def discard(message) -> None:
            return None

        await self._guard("drop", self._inner(delete_scope, no_body, discard))
        await self._guard("deleted", _call(self._hooks.deleted, episode))


async def _call(function, *args):
    return function(*args)


def _session_id_of(messages: list[dict]) -> str | None:
    body = b"".join(m.get("body", b"") for m in messages if m["type"] == "http.response.body")
    try:
        return json.loads(body).get("session_id")
    except (ValueError, AttributeError):
        return None


async def _reply_not_found(send, session_id: str) -> None:
    body = json.dumps({"error": f"session not found: session_id={session_id}"}).encode()
    await send({
        "type": "http.response.start", "status": 404,
        "headers": [(b"content-type", b"application/json"), (b"content-length", str(len(body)).encode())],
    })
    await send({"type": "http.response.body", "body": body})


def build_app(session_app: miles_seam.SessionApp, settings: Settings):
    """Miles' app inside the wrapper. Miles' app alone when the store side cannot be set up."""
    try:
        if not settings.run_id:
            raise ValueError("no run id is set")
        metrics = Metrics(settings.metrics_dir)
        persistence = SessionPersistence(
            settings.client(), run_id=settings.run_id, mode=settings.write_mode, metrics=metrics,
            job_attempt=settings.job_attempt,
        )
        hooks = SessionHooks(
            session_app.registry, persistence, output_store=session_app.output_store,
            digest=os.environ.get(config.ENV_DIGEST) == "1",
        )
    except Exception:
        logger.exception("the trajectory store wrapper is off: this session process saves nothing")
        return _PrefixOnly(session_app.app)
    return DurableApp(session_app.app, hooks)


class _PrefixOnly:
    """Serves Miles' app under the episode paths and does nothing else."""

    def __init__(self, inner):
        self._inner = inner

    async def __call__(self, scope, receive, send) -> None:
        if scope["type"] == "http":
            trajectory_id, path = miles_seam.split_episode_path(scope["path"])
            if trajectory_id is not None:
                scope = dict(scope, path=path, raw_path=path.encode())
        return await self._inner(scope, receive, send)


def main(argv: list[str] | None = None) -> None:
    import uvicorn

    die_with_parent()
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
    session_app = miles_seam.build_session_app(sys.argv[1:] if argv is None else argv)
    for problem in miles_seam.contract_problems():
        logger.error("this Miles version is not the one the adapter was written for: %s", problem)
    app = build_app(session_app, Settings.load())
    logger.info("trajectory store session process on %s:%s", session_app.host, session_app.port)
    # The settings of Miles' own session server.
    uvicorn.run(app, host=session_app.host, port=session_app.port, log_level="info", access_log=False,
                timeout_keep_alive=60)


if __name__ == "__main__":
    main()
