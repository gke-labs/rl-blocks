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

"""Generate function for Miles that records every agentic episode in the Trajectory Store.

Use ``--custom-generate-function-path rl_blocks_miles.generate.generate`` in place of Miles'
``miles.rollout.generate_hub.agentic_tool_call.generate``. Every other flag stays as it is.

For each training sample the function:

* returns the stored sample of an episode that an earlier attempt of the job finished, when
  ``EpisodeStore.reusable`` allows it,
* else registers a new trajectory, and calls Miles' own agentic generate function with an input whose session
  server instance is one of the adapter's session processes, which save every model call of the episode,
* then finishes the trajectory with the status, the reward and the sample.

The episode itself runs in Miles' code: the session, the agent function call and the sample are Miles' own.

Evaluation samples, and every sample when the adapter cannot run (no run id, a session server version it
does not support, session processes that do not start), go to Miles' generate function unchanged. An error
in a store call never fails an episode.
"""

from __future__ import annotations

import asyncio
import concurrent.futures
import logging
import os
import sys
import threading
import uuid

from rl_blocks_miles import config, miles_seam
from rl_blocks_miles.episodes import EpisodeStore
from rl_blocks_miles.supervisor import SessionPool, SessionProcess, free_port

logger = logging.getLogger(__name__)


class _Runtime:
    """What one rollout process keeps for the adapter: the session processes and the episode store."""

    def __init__(self, args):
        settings = config.Settings.load(args)
        if not settings.run_id:
            raise ValueError(f"no run id: pass --trajectory-store-run-id or set {config.ENV_RUN_ID}")
        version = miles_seam.session_server_version(args)
        if version != "v1":
            raise ValueError(f"the adapter supports the v1 session server only, and this run uses {version!r}")
        instance_ids = miles_seam.miles_instance_ids(args)
        if not instance_ids:
            raise ValueError("Miles started no session server: pass --use-session-server")
        for problem in miles_seam.contract_problems():
            logger.error("this Miles version is not the one the adapter was written for: %s", problem)

        self.settings = settings
        self.metrics = config.Metrics(settings.metrics_dir)
        bind, inside, outside = miles_seam.bind_and_advertise_hosts(args)
        self._inside, self._outside = inside, outside
        # The adapter's processes report the instance ids of Miles' own session servers, so that agent
        # integrations which act on those ids, for example to stop their sandboxes, still match.
        self._instance_ids: dict[str, str | None] = {}
        processes = []
        workers = len(instance_ids) if settings.session_workers is None else settings.session_workers
        if workers < 1:
            raise ValueError(f"the number of session processes must be at least 1, got {workers}")
        if settings.session_port and not (0 < settings.session_port and settings.session_port + workers - 1 <= 65535):
            raise ValueError(f"the session ports {settings.session_port} to {settings.session_port + workers - 1} are not ports")
        for i in range(workers):
            port = settings.session_port + i if settings.session_port else free_port(bind)
            instance_id = instance_ids[i % len(instance_ids)]
            argv = miles_seam.session_server_argv(args, host=bind, port=port, instance_id=instance_id)
            process = SessionProcess(
                f"session-{i}", bind, port, [sys.executable, "-m", "rl_blocks_miles.session_server", *argv]
            )
            self._instance_ids[process.name] = instance_id
            processes.append(process)
        env = {**os.environ, **settings.to_env(), "PYTHONPATH": os.pathsep.join(p for p in sys.path if p)}
        self.pool = SessionPool(processes, env=env, metrics=self.metrics)
        try:
            if not self.pool.start():
                raise RuntimeError("the adapter's session processes did not start")
            self.episodes = EpisodeStore(
                settings.client(), run_id=settings.run_id, job_attempt=settings.job_attempt, metrics=self.metrics,
                engine_version=miles_seam.EngineVersion(miles_seam.router_url(args)).read,
                agent=miles_seam.agent_description(args),
            )
            self.episodes.start()
        except BaseException:
            self.pool.stop()  # the run goes on without the adapter: its processes must not stay behind
            raise

    def instance_for(self, trajectory_id: str):
        process = self.pool.pick()
        if process is None:
            return None
        return miles_seam.make_instance(
            miles_seam.host_port(self._inside, process.port), miles_seam.host_port(self._outside, process.port),
            trajectory_id, self._instance_ids[process.name],
        )


_runtime: _Runtime | None = None
_runtime_failed = False
_runtime_lock = threading.Lock()


def _get_runtime(args) -> _Runtime | None:
    """The runtime of this process, built on first use. None when the adapter cannot run here."""
    global _runtime, _runtime_failed
    with _runtime_lock:
        if _runtime is None and not _runtime_failed:
            try:
                _runtime = _Runtime(args)
            except Exception as e:
                _runtime_failed = True
                logger.error(
                    "the trajectory store adapter is off for this run, episodes go to Miles' own generate "
                    "function and are not saved: %s", e, exc_info=True,
                )
        return _runtime


def shutdown() -> None:
    """Stops the adapter's session processes and forgets the runtime. The next call builds a new one."""
    global _runtime, _runtime_failed
    with _runtime_lock:
        if _runtime is not None:
            _runtime.pool.stop()
        _runtime, _runtime_failed = None, False


# The adapter's blocking work, the store calls and the start of the runtime, runs on threads of its own, so
# that a slow store cannot use up the default executor that Miles and the agents share.
_executor = concurrent.futures.ThreadPoolExecutor(max_workers=16, thread_name_prefix="rl-blocks-store")


def _in_thread(function, *args):
    return asyncio.get_running_loop().run_in_executor(_executor, function, *args)


async def generate(input):
    miles = miles_seam.miles_generate()
    sample, evaluation, args = miles_seam.generate_input(input)
    try:
        info = miles_seam.sample_info(sample)
        usable = not evaluation and info.number is not None and info.group is not None
    except Exception:
        logger.exception("the sample is not what the adapter expects, running the episode unsaved")
        usable = False
    if not usable:
        return await miles(input)
    runtime = _runtime if _runtime is not None or _runtime_failed else await _in_thread(_get_runtime, args)
    if runtime is None:
        return await miles(input)
    episodes = runtime.episodes

    try:
        stored = await _in_thread(episodes.reuse, sample)
        if stored is not None:
            # The sample as it left generation. Miles' reward step then treats it like a fresh one.
            return miles_seam.generate_output(miles_seam.sample_from_dict(sample, stored))
    except Exception as e:
        episodes.metrics.emit("reuse_error", error=repr(e))
        logger.exception("could not reuse a stored episode, generating it")

    try:
        identity = await _in_thread(episodes.identity, sample)
        trajectory_id = f"{identity['sample_key']}-a{identity['attempt']}-{uuid.uuid4().hex[:12]}"
        instance = runtime.instance_for(trajectory_id)
        redirected = miles_seam.input_for_instance(input, instance) if instance is not None else None
    except Exception as e:
        episodes.metrics.emit("dispatch_error", error=repr(e))
        logger.exception("could not prepare an episode for the trajectory store, running it unsaved")
        redirected = None
    if redirected is None:
        return await miles(input)
    await _in_thread(episodes.register, trajectory_id, identity)

    try:
        output = await miles(redirected)
    except asyncio.CancelledError:
        # Without waiting: the rollout is being torn down.
        _executor.submit(episodes.finish, trajectory_id, None, "cancelled")
        raise
    except BaseException as e:
        _executor.submit(episodes.finish, trajectory_id, None, f"raised: {type(e).__name__}")
        raise

    try:
        samples = miles_seam.output_samples(output)
        # Only an episode that is one sample is stored for reuse.
        await _in_thread(episodes.finish, trajectory_id, samples[0] if samples else None, None, len(samples) == 1)
    except Exception as e:
        episodes.metrics.emit("finish_error", trajectory=trajectory_id, error=repr(e))
        logger.exception("could not finish trajectory %s", trajectory_id)
    return output


# The function delegates to Miles' agentic generate function, which reads a sample's own agent function and
# length limit. Miles asks a wrapper to say so, and to register that function's flags with its own.
miles_seam.declare_generate_wrapper(generate, config.add_arguments)
