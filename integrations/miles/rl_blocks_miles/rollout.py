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

"""Episode owner for Miles: a rollout function that records every episode in the Trajectory Store.

Use ``--rollout-function-path rl_blocks_miles.rollout.RolloutFn``. It subclasses the rollout function the
recipe would use (``RL_BLOCKS_MILES_BASE_ROLLOUT_FN``, default the recipe's ``generate.RolloutFn`` when it can
be imported, else Miles' ``InferenceRolloutFn``) and wraps its generate function. Generation and training
logic are unchanged.

For each sample of a training step it computes a sample key, ``ep_r<rollout>_g<group>_s<index>``. Miles draws
the same samples under the same indices when a restarted job repeats a step, so the key is stable across
restarts of a run.

* Before dispatch: ``GetSummaries`` by sample key. An episode that is COMPLETED or TRUNCATED and allowed by
  ``EpisodeStore.reusable`` is returned from the store: its sample is read with ``GetTrajectory``. Nothing is
  generated for it.
* At dispatch: the sample key travels to the agent function (``rl_blocks_miles.agent.run``), which calls
  ``RegisterTrajectory`` as soon as the session exists.
* At the end: ``RegisterTrajectory`` again (same values) and ``FinishTrajectory`` with the status, the reward
  and the finished Miles sample in ``extra``. The session server has stored the last turn by then. The first
  finish of a trajectory wins.
* First step of a job attempt: trajectories that an earlier attempt of the run left unfinished are finished as
  CANCELLED, so their sessions are not rebuilt for agents nobody waits for.
"""

from __future__ import annotations

import asyncio
import enum
import gzip
import importlib
import json
import logging
import os
import threading
import time

from rl_blocks_miles import config

logger = logging.getLogger(__name__)

EXTRA_SAMPLE = "miles.sample.json.gz"
LABEL_POLICY_VERSION = "miles.policy_version"
LABEL_JOB_ATTEMPT = "miles.job_attempt"
LABEL_ATTEMPT = "miles.attempt"
LABEL_ROLLOUT = "miles.rollout_id"
METADATA_KEY = config.METADATA_KEY
AGENT_FUNCTION_PATH = config.AGENT_FUNCTION_PATH

DONE = ("completed", "truncated")


def _jsonable(o):
    if isinstance(o, enum.Enum):
        return o.value
    # Anything else would not come back as the same object. Such a sample is not stored and so never reused.
    raise TypeError(f"cannot store a sample field of type {type(o).__name__}")


def clip_name(value: str, max_bytes: int = 256) -> str:
    """A string the store accepts as a name: no NUL character, at most ``max_bytes`` bytes of UTF-8."""
    value = value.replace("\x00", "")
    return value.encode()[:max_bytes].decode(errors="ignore")


def _code_name(error: Exception) -> str:
    code = getattr(error, "code", None)
    try:
        return code().name if callable(code) else ""
    except Exception:
        return ""


def encode_sample(sample) -> bytes:
    """A Miles sample as gzip-compressed JSON. Raises TypeError when it would not come back the same."""
    original = sample.to_dict()
    text = json.dumps(original, default=_jsonable)
    if not _same(original, json.loads(text)):
        raise TypeError("the sample does not survive the JSON round trip")
    return gzip.compress(text.encode(), compresslevel=1)


def _same(a, b) -> bool:
    """True when ``b``, read back from JSON, equals ``a`` in value and in type, enums aside."""
    if isinstance(a, enum.Enum):
        return a.value == b
    if isinstance(a, dict):
        return isinstance(b, dict) and a.keys() == b.keys() and all(_same(v, b[k]) for k, v in a.items())
    if isinstance(a, list):
        return isinstance(b, list) and len(a) == len(b) and all(_same(x, y) for x, y in zip(a, b))
    return type(a) is type(b) and a == b


def decode_sample(data: bytes) -> dict:
    return json.loads(gzip.decompress(data))


class EpisodeStore:
    """The store calls of the episode owner, and the rule for reusing a stored episode."""

    def __init__(self, client=None, *, run_id: str | None = None, metrics=None, job_attempt: str | None = None):
        from rl_blocks import trajectory_store as ts

        self._ts = ts
        self._client = client if client is not None else config.make_client()
        self.run_id = run_id or config.run_id()
        self.metrics = metrics or config.Metrics()
        self.job_attempt = job_attempt or config.job_attempt()
        #: The policy version this job attempt started with.
        self.base_version: str | None = None

    @staticmethod
    def key(rollout_id, sample) -> str:
        return f"ep_r{rollout_id}_g{sample.group_index}_s{sample.index}"

    def lookup(self, key: str) -> list:
        """Every trajectory recorded for a sample key, oldest first. Empty when the store cannot be read.

        The summaries come without their extra data, so the response stays small however many trajectories
        share the key. ``load_sample`` reads the stored sample of the one that is reused.
        """
        t0 = time.perf_counter()
        try:
            found = list(self._client.get_summaries(self.run_id, sample_keys=[key]).summaries)
        except Exception as e:
            self.metrics.emit("lookup_error", key=key, error=repr(e))
            return []
        self.metrics.emit("lookup", key=key, found=len(found), read_s=time.perf_counter() - t0)
        return found

    def reusable(self, summary, version: str | None, task_id: str = "") -> str | None:
        """None when a stored episode may be reused under the current policy version, else the reason.

        Reuse needs all of the following, and a stored sample (``pick`` checks that):
        * the episode finished as COMPLETED or TRUNCATED,
        * it has stored turns, and every one was generated under the policy version the engines serve now,
        * it comes from this job attempt, or the engines still serve the version this attempt started with.
          Weights retrained after a restart carry the same version number but are not guaranteed identical,
        * it was recorded for the same task, when both sides name one.
        """
        ts = self._ts
        if summary.status not in (ts.COMPLETED, ts.TRUNCATED):
            return "not_done"
        if summary.num_turns == 0:
            return "no_turns"  # the store never got the turns, so their policy versions are not known
        version = None if version is None else clip_name(str(version))
        if version is None or summary.labels.get(LABEL_POLICY_VERSION) != version:
            return "stale_version"
        if (
            summary.mixed_policy_versions
            or summary.first_policy_version != str(version)
            or summary.last_policy_version != str(version)
        ):
            return "stale_version"
        base = None if self.base_version is None else clip_name(str(self.base_version))
        if summary.labels.get(LABEL_JOB_ATTEMPT) != self.job_attempt and version != base:
            return "stale_attempt"
        if task_id and summary.task_id and summary.task_id != task_id:
            return "different_task"  # the key no longer names the same sample
        return None

    def load_sample(self, summary) -> bytes | None:
        """The sample stored with a finished trajectory, or None."""
        try:
            full, _ = self._client.get(self.run_id, summary.trajectory_id, summary_only=True, include_extra=True)
            return full.extra.get(EXTRA_SAMPLE)
        except Exception as e:
            self.metrics.emit("lookup_error", key=summary.sample_key, trajectory=summary.trajectory_id, error=repr(e))
            return None

    def pick(self, found: list, version: str | None, task_id: str = "") -> tuple[object | None, bytes | None, list[str]]:
        """The newest reusable trajectory among ``found`` with its stored sample, and why the others were refused."""
        reasons = []
        for summary in reversed(found):
            reason = self.reusable(summary, version, task_id)
            if reason is None:
                payload = self.load_sample(summary)
                if payload is not None:
                    return summary, payload, reasons
                reason = "no_sample"
            reasons.append(reason)
        return None, None, reasons

    def labels(self, *, rollout_id, version: str | None, attempt: int) -> dict[str, str]:
        return {
            LABEL_POLICY_VERSION: "" if version is None else clip_name(str(version)),
            LABEL_JOB_ATTEMPT: self.job_attempt,
            LABEL_ATTEMPT: str(attempt),
            LABEL_ROLLOUT: str(rollout_id),
        }

    def finish(self, trajectory_id: str, identity: dict, sample, status_name: str, store_sample: bool = True) -> None:
        """Registers the descriptive fields and closes the trajectory. ``sample`` is the Miles sample."""
        ts = self._ts
        status = {"completed": ts.COMPLETED, "truncated": ts.TRUNCATED, "cancelled": ts.CANCELLED}.get(
            status_name, ts.INFRA_FAILED
        )
        metadata = (sample.metadata or {}) if sample is not None else {}
        extra = None
        if status_name in DONE and store_sample:
            try:
                extra = {EXTRA_SAMPLE: encode_sample(sample)}
            except Exception as e:
                self.metrics.emit("sample_not_stored", key=identity["sample_key"], error=repr(e))
        reward = metadata.get("reward")
        score = float(reward) if isinstance(reward, (int, float)) else None
        outcome = clip_name(str(metadata.get("exit_status") or status_name), 4096)
        t0 = time.perf_counter()
        try:
            self._client.register(
                self.run_id, trajectory_id, sample_key=identity["sample_key"], task_id=identity["task_id"],
                group_id=identity["group_id"], labels=identity["labels"],
            )
            try:
                self._client.finish(self.run_id, trajectory_id, status, score=score, outcome=outcome, extra=extra)
            except Exception as e:
                if extra is None or _code_name(e) != "RESOURCE_EXHAUSTED":
                    raise
                # The sample is larger than the store takes. Record the result without it.
                self.metrics.emit("sample_not_stored", key=identity["sample_key"], error=repr(e))
                extra = None
                self._client.finish(self.run_id, trajectory_id, status, score=score, outcome=outcome)
        except Exception as e:
            self.metrics.emit("finish_error", key=identity["sample_key"], trajectory=trajectory_id, error=repr(e))
            logger.warning("trajectory store finish failed for %s: %r", trajectory_id, e)
            return
        self.metrics.emit(
            "finish", key=identity["sample_key"], trajectory=trajectory_id, status=status_name,
            write_s=time.perf_counter() - t0, payload_bytes=len(extra[EXTRA_SAMPLE]) if extra else 0,
        )

    def close_unfinished(self, key: str, status_name: str) -> int:
        """Finishes this job attempt's unfinished trajectories of a sample key as CANCELLED or INFRA_FAILED.
        Returns the count.

        Used when Miles gives up on an episode without a session id on the sample it returns: the session's own
        trajectory, registered under the key by the agent wrapper, would otherwise stay RUNNING.
        """
        ts = self._ts
        status = ts.CANCELLED if status_name == "cancelled" else ts.INFRA_FAILED
        n = 0
        for summary in self.lookup(key):
            mine = summary.labels.get(LABEL_JOB_ATTEMPT) == self.job_attempt
            if mine and summary.status in (ts.PENDING, ts.RUNNING):
                try:
                    self._client.finish(self.run_id, summary.trajectory_id, status, outcome=status_name)
                    n += 1
                except Exception as e:
                    self.metrics.emit("finish_error", key=key, trajectory=summary.trajectory_id, error=repr(e))
        if n:
            self.metrics.emit("close_unfinished", key=key, status=status_name, closed=n)
        return n

    def cancel_orphans(self) -> int:
        """Finishes as CANCELLED what earlier attempts of this run left unfinished. Returns the count."""
        ts = self._ts
        n = 0
        try:
            unfinished = list(self._client.list(self.run_id, statuses=[ts.PENDING, ts.RUNNING], page_size=1000))
        except Exception as e:
            self.metrics.emit("cancel_orphans_error", error=repr(e), cancelled=n)
            return n
        for summary in unfinished:
            if summary.labels.get(LABEL_JOB_ATTEMPT) == self.job_attempt:
                continue
            try:
                self._client.finish(
                    self.run_id, summary.trajectory_id, ts.CANCELLED, outcome="left unfinished by an earlier job attempt"
                )
                n += 1
            except Exception as e:  # for example finished meanwhile with another status
                self.metrics.emit("cancel_orphans_error", trajectory=summary.trajectory_id, error=repr(e))
        self.metrics.emit("cancel_orphans", cancelled=n)
        return n


def _uses_agent_wrapper(args) -> bool:
    path = getattr(args, "custom_agent_function_path", None)
    return str(getattr(path, "path", path)) == AGENT_FUNCTION_PATH


def make_generate(orig, episodes: EpisodeStore, current):
    """Wraps a Miles generate function. ``current()`` returns (rollout id, policy version)."""

    async def generate(gin):
        from miles.rollout.base_types import GenerateFnOutput
        from miles.utils.types import Sample

        sample = gin.sample
        rollout_id, version = current()
        if gin.evaluation or rollout_id is None or sample.index is None:
            return await orig(gin)
        key = episodes.key(rollout_id, sample)
        found = await asyncio.to_thread(episodes.lookup, key)
        metadata = sample.metadata or {}
        task_id = clip_name(str(metadata.get("instance_id") or metadata.get("task_id") or ""))
        stored, payload, reasons = await asyncio.to_thread(episodes.pick, found, version, task_id)
        if stored is not None:
            try:
                # The sample as it left generation. Miles' reward step then treats it like a fresh one.
                restored = Sample.from_dict(decode_sample(payload))
            except Exception as e:
                reasons, restored = ["unreadable_sample"], None
                episodes.metrics.emit("reuse_error", key=key, trajectory=stored.trajectory_id, error=repr(e))
            if restored is not None:
                episodes.metrics.emit(
                    "reuse", key=key, trajectory=stored.trajectory_id, version=version, turns=stored.num_turns,
                    tokens=len(restored.tokens),
                )
                return GenerateFnOutput(samples=restored)
        if found:
            episodes.metrics.emit("redispatch", key=key, reasons=reasons, version=version)
        attempt = len(found) + 1
        identity = {
            "run_id": episodes.run_id,
            "sample_key": key,
            "task_id": task_id,
            "group_id": f"r{rollout_id}_g{sample.group_index}",
            "labels": episodes.labels(rollout_id=rollout_id, version=version, attempt=attempt),
        }
        episodes.metrics.emit("dispatch", key=key, attempt=attempt, version=version)
        via_agent = _uses_agent_wrapper(gin.args)
        if via_agent:
            sample.metadata = {**metadata, METADATA_KEY: identity}
        try:
            out = await orig(gin)
        except asyncio.CancelledError:
            # Off the event loop, and without waiting: the rollout is being torn down.
            threading.Thread(target=episodes.close_unfinished, args=(key, "cancelled"), daemon=True).start()
            raise
        except Exception:
            threading.Thread(target=episodes.close_unfinished, args=(key, "failed"), daemon=True).start()
            raise
        finally:
            if via_agent and sample.metadata:
                sample.metadata.pop(METADATA_KEY, None)
        samples = out.samples if isinstance(out.samples, list) else [out.samples]
        for s in samples:
            if s.metadata:
                s.metadata.pop(METADATA_KEY, None)
        if not samples:
            await asyncio.to_thread(episodes.close_unfinished, key, "aborted")
            return out
        result = samples[0]
        status = result.status.value if hasattr(result.status, "value") else str(result.status)
        session_id = (result.metadata or {}).get("session_id")
        # Only an episode that is one sample is stored for reuse.
        one = len(samples) == 1
        if session_id:
            await asyncio.to_thread(episodes.finish, session_id, identity, result, status, one)
        elif not await asyncio.to_thread(episodes.close_unfinished, key, status):
            # Miles gave the episode up before it had a session: record that under a name of its own.
            await asyncio.to_thread(episodes.finish, f"{key}_a{attempt}", identity, result, status, one)
        return out

    for attr in ("reads_sample_agent_fields", "add_arguments", "config_class"):
        if hasattr(orig, attr):
            setattr(generate, attr, getattr(orig, attr))
    return generate


def _base_rollout_fn():
    path = os.environ.get(config.ENV_BASE_ROLLOUT_FN)
    if path:
        module, _, name = path.rpartition(".")
        return getattr(importlib.import_module(module), name)
    try:  # the SWE recipe's rollout function, when examples/swe-agent-harbor-docker is on PYTHONPATH
        from generate import RolloutFn
    except ModuleNotFoundError as e:
        if e.name != "generate":
            raise
        from miles.rollout.inference_rollout.inference_rollout_common import InferenceRolloutFn as RolloutFn
    logger.info("rl_blocks_miles wraps the rollout function %s.%s", RolloutFn.__module__, RolloutFn.__name__)
    return RolloutFn


def _make_rollout_fn():
    base = _base_rollout_fn()

    class RolloutFn(base):
        def __init__(self, input):
            super().__init__(input)
            self._episodes = EpisodeStore()
            self._rollout_id = None
            self._version: str | None = None
            self._first = True
            self.state.generate_function = make_generate(
                self.state.generate_function, self._episodes, lambda: (self._rollout_id, self._version)
            )

        async def _call_train(self, input):
            episodes = self._episodes
            if self._first:
                self._first = False
                if os.environ.get(config.ENV_CANCEL_ORPHANS, "1") == "1":
                    await asyncio.to_thread(episodes.cancel_orphans)
            self._rollout_id = input.rollout_id
            self._version = None if input.weight_version is None else str(input.weight_version)
            if episodes.base_version is None and self._version is not None:
                episodes.base_version = self._version
            episodes.metrics.emit(
                "rollout_start", rollout_id=input.rollout_id, version=self._version, base=episodes.base_version,
                job_attempt=episodes.job_attempt,
            )
            t0 = time.perf_counter()
            output = await super()._call_train(input)
            episodes.metrics.emit("rollout_end", rollout_id=input.rollout_id, seconds=time.perf_counter() - t0)
            return output

    return RolloutFn


_rollout_fn = None


def __getattr__(name: str):
    # The class is built on first use, because its base class is only importable inside Miles.
    global _rollout_fn
    if name == "RolloutFn":
        if _rollout_fn is None:
            _rollout_fn = _make_rollout_fn()
        return _rollout_fn
    raise AttributeError(name)
