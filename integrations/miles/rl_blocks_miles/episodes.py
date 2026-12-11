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

"""The store calls of the episode owner, the generate function, and the rule for reusing a stored episode.

A sample has a key that is the same when a restarted job draws it again: ``g<group index>_s<sample index>``.
Miles' data source counts both indexes over the whole run and saves them with its checkpoints.

* At the start of a job attempt: the weight version the engines serve is noted, and a background thread
  finishes as CANCELLED the trajectories that earlier attempts left unfinished.
* When a sample is drawn: one ``GetSummaries`` by its key. A finished episode of an earlier attempt that
  ``reusable`` allows is returned from the store, with the sample that was stored at its finish. Each stored
  episode is returned at most once per attempt.
* When an episode is dispatched: ``RegisterTrajectory`` with its key, task, group and attempt. The attempt is
  one more than the number of trajectories the store holds for the key, in any status.
* At the end: ``FinishTrajectory`` with the status, the reward and the Miles sample.

No method raises for a store failure. Errors are counted in the metrics and the episode goes on. The methods
are called from several threads at once.
"""

from __future__ import annotations

import base64
import enum
import gzip
import hashlib
import json
import logging
import math
import threading
import time
from collections import Counter
from typing import Any, Callable

from rl_blocks_miles.config import Metrics, clip_name, code_name
from rl_blocks_miles.persistence import LABEL_JOB_ATTEMPT

logger = logging.getLogger(__name__)

EXTRA_SAMPLE = "miles.sample"
LABEL_PROMPT = "miles.prompt_sha"
DONE = ("completed", "truncated")

def _jsonable(o):
    if isinstance(o, enum.Enum):
        return o.value
    # Anything else would not come back as the same object. Such a sample is not stored and so never reused.
    raise TypeError(f"cannot store a sample field of type {type(o).__name__}")


def _same(a, b) -> bool:
    """True when ``b``, read back from JSON, equals ``a`` in value and in type, enums aside."""
    if isinstance(a, enum.Enum):
        return a.value == b
    if isinstance(a, dict):
        return isinstance(b, dict) and a.keys() == b.keys() and all(_same(v, b[k]) for k, v in a.items())
    if isinstance(a, list):
        return isinstance(b, list) and len(a) == len(b) and all(_same(x, y) for x, y in zip(a, b))
    return type(a) is type(b) and a == b


def encode_sample(sample) -> str:
    """A Miles sample as base64 of gzip-compressed JSON. Raises TypeError when it would not come back the same."""
    original = sample.to_dict()
    text = json.dumps(original, default=_jsonable)
    if not _same(original, json.loads(text)):
        raise TypeError("the sample does not survive the JSON round trip")
    return base64.b64encode(gzip.compress(text.encode(), compresslevel=1)).decode()


def decode_sample(data: str) -> dict:
    return json.loads(gzip.decompress(base64.b64decode(data)))


def restore_sample(sample_type, data: dict):
    """A stored sample as an object of ``sample_type``, ready to be returned in place of a new episode."""
    sample = sample_type.from_dict(data)
    if getattr(sample, "non_generation_time", 0):
        # The time the agent spent outside generation was spent in the episode that produced the sample, not
        # in the step that reuses it.
        sample.non_generation_time = 0.0
    return sample


def prompt_digest(prompt: Any) -> str:
    return hashlib.sha256(json.dumps(prompt, sort_keys=True, default=str).encode()).hexdigest()[:24]


class EpisodeStore:
    def __init__(self, client, *, run_id: str, job_attempt: str, metrics: Metrics | None = None,
                 engine_version: Callable[[], str | None] = lambda: None, agent: dict | None = None,
                 orphan_retry_s: float = 30.0):
        from rl_blocks import trajectory_store as ts

        self._ts = ts
        #: What the store records as the agent system: ``name``, ``version`` and ``model_name``.
        self._agent = dict(agent or {})
        self._client = client
        self.run_id = run_id
        self.job_attempt = job_attempt
        self.metrics = metrics or Metrics()
        self._engine_version = engine_version
        self._orphan_retry_s = orphan_retry_s
        #: The policy version the engines served when this job attempt started.
        self.base_version: str | None = None
        self._reuse_open = False
        self._lock = threading.Lock()
        self._found: dict[str, list] = {}  # what reuse read for a key, for the identity of the same sample
        self._returned: set[str] = set()  # stored episodes this attempt already returned
        self._dispatched: Counter = Counter()
        self.orphans_done = threading.Event()

    # ------------------------------------------------------------------ identity

    @staticmethod
    def key(sample) -> str:
        return f"g{sample.group_index}_s{sample.index}"

    def _lookup(self, key: str) -> list | None:
        """Every trajectory the store holds for a sample key, oldest first. None when it cannot be read."""
        try:
            found = list(self._client.get_summaries(self.run_id, sample_keys=[key]).summaries)
        except Exception as e:
            self.metrics.emit("lookup_error", key=key, error=repr(e))
            return None
        return sorted(found, key=lambda s: (s.create_time.seconds, s.create_time.nanos, s.trajectory_id))

    def identity(self, sample) -> dict:
        """What the store keeps to tell which sample an episode belongs to."""
        metadata = sample.metadata or {}
        key = self.key(sample)
        with self._lock:
            found = self._found.pop(key, None)
            self._dispatched[key] += 1
            dispatched = self._dispatched[key]
        if found is None:
            found = self._lookup(key)
        return {
            "sample_key": key,
            "task_id": clip_name(metadata.get("instance_id") or metadata.get("task_id") or ""),
            "group_id": f"g{sample.group_index}",
            # One more than the trajectories of the key, in any status. Without the store, this attempt's count.
            "attempt": len(found) + 1 if found is not None else dispatched,
            "labels": {LABEL_JOB_ATTEMPT: self.job_attempt, LABEL_PROMPT: prompt_digest(sample.prompt)},
            # A sample of a mixed dataset may name an agent function of its own.
            "agent": {**self._agent, **({"name": str(own)} if (own := getattr(sample, "agent_function_path", None)) else {})},
        }

    # ------------------------------------------------------------------ start of a job attempt

    def start(self) -> None:
        """Notes the weight version the engines serve, and cancels in the background what earlier attempts
        of the run left unfinished. Makes no store call itself."""
        self.base_version = self._engine_version()
        self._reuse_open = self.base_version is not None
        if not self._reuse_open:
            # A version read later may come after this attempt's first weight update.
            logger.warning("the weight version of the engines is not known at the start: no stored episode is reused")
        self.metrics.emit("attempt_start", job_attempt=self.job_attempt, base_version=self.base_version)
        threading.Thread(target=self._cancel_orphans_until_done, name="rl-blocks-orphans", daemon=True).start()

    def _cancel_orphans_until_done(self) -> None:
        for _ in range(120):  # the store may be down at the start: try again for an hour
            if self.cancel_orphans() is not None:
                break
            time.sleep(self._orphan_retry_s)
        self.orphans_done.set()

    def cancel_orphans(self) -> int | None:
        """Finishes as CANCELLED what other attempts of this run left unfinished. Returns the count, or None
        when the store could not be read.

        Only a trajectory that names another job attempt is cancelled. One without the label is left alone:
        it may be an episode of this attempt that is not registered yet.
        """
        ts = self._ts
        n = 0
        try:
            unfinished = list(self._client.list(self.run_id, statuses=[ts.PENDING, ts.RUNNING], page_size=1000))
        except Exception as e:
            self.metrics.emit("cancel_orphans_error", error=repr(e))
            return None
        for summary in unfinished:
            if summary.description.labels.get(LABEL_JOB_ATTEMPT, self.job_attempt) == self.job_attempt:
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

    # ------------------------------------------------------------------ reuse

    def reusable(self, summary, version: str, task_id: str, prompt: str) -> str | None:
        """None when a stored episode may be returned in place of a new one, else the reason.

        Reuse needs all of the following, and a stored sample (``reuse`` checks that):
        * the episode finished as COMPLETED or TRUNCATED, in an earlier job attempt. Within one attempt Miles
          asks again for a sample only because it rejected the first result,
        * it has stored turns, and every one was generated under ``version``, the policy version the engines
          serve now,
        * it was recorded for the same task, when both sides name one, and for the same prompt.
        """
        ts = self._ts
        labels = summary.description.labels
        if summary.status not in (ts.COMPLETED, ts.TRUNCATED):
            return "not_done"
        if labels.get(LABEL_JOB_ATTEMPT) == self.job_attempt:
            return "same_attempt"
        if summary.num_turns == 0:
            return "no_turns"  # the store never got the turns, so their policy versions are not known
        if summary.mixed_policy_versions or summary.first_policy_version != version or summary.last_policy_version != version:
            return "stale_version"
        if task_id and summary.description.task_id and summary.description.task_id != task_id:
            return "different_task"  # the key no longer names the same sample
        if labels.get(LABEL_PROMPT) != prompt:
            return "different_prompt"
        return None

    def reuse(self, sample) -> dict | None:
        """The stored Miles sample, as a dict, of a finished episode of this sample. None to generate it."""
        if not self._reuse_open:
            return None
        key = self.key(sample)
        version = self._engine_version()
        if version != self.base_version:
            if version is None:
                self.metrics.emit("redispatch", key=key, reasons=["unknown_version"])
                return None
            # Weights trained again after a restart carry the same version number but are not guaranteed to
            # be identical. Once the engines left the version this attempt started with, nothing is reused.
            self._reuse_open = False
            self.metrics.emit("reuse_closed", version=version, base_version=self.base_version)
            return None
        found = self._lookup(key)
        if found is None:
            return None
        with self._lock:
            self._found[key] = found
        metadata = sample.metadata or {}
        task_id = clip_name(metadata.get("instance_id") or metadata.get("task_id") or "")
        prompt = prompt_digest(sample.prompt)
        reasons = []
        for summary in reversed(found):  # the newest first
            reason = self.reusable(summary, version, task_id, prompt)
            if reason is None:
                with self._lock:
                    # Miles asks again for a sample when it rejected the result: the same one is not offered twice.
                    if summary.trajectory_id in self._returned:
                        reason = "returned_before"
                    else:
                        self._returned.add(summary.trajectory_id)
            if reason is None:
                t0 = time.perf_counter()
                try:
                    full, _ = self._client.get(self.run_id, summary.trajectory_id, summary_only=True, include_details=True)
                    data = decode_sample(full.description.extra.fields[EXTRA_SAMPLE].string_value)
                except Exception as e:
                    reason = "no_sample"
                    self.metrics.emit("reuse_error", key=key, trajectory=summary.trajectory_id, error=repr(e))
                else:
                    self.metrics.emit("reuse", key=key, trajectory=summary.trajectory_id, version=version,
                                      turns=summary.num_turns, read_s=time.perf_counter() - t0)
                    with self._lock:
                        self._found.pop(key, None)  # no episode follows, so no identity is asked for
                    return data
            reasons.append(reason)
        if reasons:
            self.metrics.emit("redispatch", key=key, reasons=reasons, version=version)
        return None

    # ------------------------------------------------------------------ one episode

    def register(self, trajectory_id: str, identity: dict) -> bool:
        t0 = time.perf_counter()
        try:
            agent = identity.get("agent") or {}
            self._client.register(
                self.run_id, trajectory_id, sample_key=identity["sample_key"], task_id=identity["task_id"],
                group_id=identity["group_id"], attempt=identity["attempt"], labels=identity["labels"],
                agent=self._ts.Agent(**agent) if agent.get("name") else None,
            )
        except Exception as e:
            self.metrics.emit("register_error", key=identity["sample_key"], trajectory=trajectory_id, error=repr(e))
            logger.warning("trajectory store register failed for %s: %r", trajectory_id, e)
            return False
        self.metrics.emit("dispatch", key=identity["sample_key"], trajectory=trajectory_id,
                          attempt=identity["attempt"], write_s=time.perf_counter() - t0)
        return True

    def finish(self, trajectory_id: str, sample, status_name: str, store_sample: bool = True) -> None:
        """Closes the trajectory. ``sample`` is the Miles sample, or None when there is none."""
        ts = self._ts
        status = {"completed": ts.COMPLETED, "truncated": ts.TRUNCATED, "cancelled": ts.CANCELLED}.get(
            status_name, ts.INFRA_FAILED
        )
        metadata = (sample.metadata or {}) if sample is not None else {}
        extra = None
        # A sample whose replay arrays live in the output store names objects that are deleted after training.
        if (status_name in DONE and store_sample and sample is not None
                and getattr(sample, "rollout_store_plan", None) is None):
            try:
                extra = {EXTRA_SAMPLE: encode_sample(sample)}
            except Exception as e:
                self.metrics.emit("sample_not_stored", trajectory=trajectory_id, error=repr(e))
        reward = None
        for value in (getattr(sample, "reward", None), metadata.get("reward")):
            if isinstance(value, (int, float)) and not isinstance(value, bool) and math.isfinite(value):
                reward = float(value)
                break
        outcome = clip_name(metadata.get("exit_status") or status_name, 4096)
        t0 = time.perf_counter()
        try:
            try:
                self._client.finish(self.run_id, trajectory_id, status, total_reward=reward, outcome=outcome, extra=extra)
            except Exception as e:
                if extra is None or code_name(e) != "RESOURCE_EXHAUSTED":
                    raise
                # The sample is larger than the store takes. Record the result without it.
                self.metrics.emit("sample_not_stored", trajectory=trajectory_id, error=repr(e))
                extra = None
                self._client.finish(self.run_id, trajectory_id, status, total_reward=reward, outcome=outcome)
        except Exception as e:
            self.metrics.emit("finish_error", trajectory=trajectory_id, error=repr(e))
            logger.warning("trajectory store finish failed for %s: %r", trajectory_id, e)
            return
        self.metrics.emit("finish", trajectory=trajectory_id, status=status_name, write_s=time.perf_counter() - t0,
                          payload_bytes=len(extra[EXTRA_SAMPLE]) if extra else 0)
