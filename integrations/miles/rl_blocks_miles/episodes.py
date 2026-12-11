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

* At the start of a job attempt: the finished episodes of earlier attempts are listed once, and the
  trajectories that earlier attempts left unfinished are finished as CANCELLED.
* Before an episode is generated: a finished episode of an earlier attempt that ``reusable`` allows is
  returned from the store, with the sample that was stored at its finish.
* When an episode is dispatched: ``RegisterTrajectory`` with its key, task, group and attempt.
* At the end: ``FinishTrajectory`` with the status, the reward and the Miles sample.

No method raises for a store failure. Errors are counted in the metrics and the episode goes on.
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
import urllib.request
from collections import Counter
from typing import Any, Callable

from rl_blocks_miles.config import Metrics, clip_name, code_name
from rl_blocks_miles.persistence import LABEL_JOB_ATTEMPT

logger = logging.getLogger(__name__)

EXTRA_SAMPLE = "miles.sample"
LABEL_PROMPT = "miles.prompt_sha"
DONE = ("completed", "truncated")

_direct = urllib.request.build_opener(urllib.request.ProxyHandler({}))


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


class EngineVersion:
    """Reads the weight version that the inference engines serve, through the router.

    ``read`` returns it as a string, or None when it cannot be read or the engines do not agree.
    """

    def __init__(self, router_url: str, *, timeout: float = 3.0, ttl: float = 1.0):
        self._router_url = router_url.rstrip("/")
        self._timeout = timeout
        self._ttl = ttl
        self._lock = threading.Lock()
        self._at = 0.0
        self._value: str | None = None

    def _get(self, url: str) -> Any:
        with _direct.open(url, timeout=self._timeout) as response:
            return json.loads(response.read())

    def _worker_urls(self) -> list[str]:
        urls = []
        for worker in self._get(f"{self._router_url}/workers")["workers"]:
            base, sep, rank = worker["url"].rpartition("@")
            url = base if sep and rank.isdigit() else worker["url"]  # one engine may be listed once per rank
            if url not in urls:
                urls.append(url)
        return urls

    def _one(self, url: str) -> Any:
        for endpoint in ("/model_info", "/get_weight_version"):
            try:
                return self._get(url.rstrip("/") + endpoint)["weight_version"]
            except Exception:
                continue
        return None

    def read(self) -> str | None:
        with self._lock:
            if time.monotonic() - self._at < self._ttl:
                return self._value
            try:
                versions = {self._one(url) for url in self._worker_urls()}
            except Exception:
                versions = set()
            value = versions.pop() if len(versions) == 1 else None
            self._value = None if value is None else str(value)
            self._at = time.monotonic()
            return self._value


class EpisodeStore:
    def __init__(self, client, *, run_id: str, job_attempt: str, metrics: Metrics | None = None,
                 engine_version: Callable[[], str | None] = lambda: None, agent: dict | None = None):
        from rl_blocks import trajectory_store as ts

        self._ts = ts
        #: What the store records as the agent system: ``name``, ``version`` and ``model_name``.
        self._agent = dict(agent or {})
        self._client = client
        self.run_id = run_id
        self.job_attempt = job_attempt
        self.metrics = metrics or Metrics()
        self._engine_version = engine_version
        #: The policy version the engines served when this job attempt started.
        self.base_version: str | None = None
        self._candidates: dict[str, list] = {}
        self._reuse_open = False
        self._dispatched: Counter = Counter()
        self._lock = threading.Lock()  # the methods are called from several threads at once

    # ------------------------------------------------------------------ identity

    @staticmethod
    def key(sample) -> str:
        return f"g{sample.group_index}_s{sample.index}"

    def identity(self, sample) -> dict:
        """What the store keeps to tell which sample an episode belongs to."""
        metadata = sample.metadata or {}
        key = self.key(sample)
        with self._lock:
            self._dispatched[key] += 1
            dispatched = self._dispatched[key]
        return {
            "sample_key": key,
            "task_id": clip_name(metadata.get("instance_id") or metadata.get("task_id") or ""),
            "group_id": f"g{sample.group_index}",
            "attempt": len(self._candidates.get(key, ())) + dispatched,
            "labels": {LABEL_JOB_ATTEMPT: self.job_attempt, LABEL_PROMPT: prompt_digest(sample.prompt)},
            # A sample of a mixed dataset may name an agent function of its own.
            "agent": {**self._agent, **({"name": str(own)} if (own := getattr(sample, "agent_function_path", None)) else {})},
        }

    # ------------------------------------------------------------------ start of a job attempt

    def start(self) -> None:
        """Lists what earlier attempts of the run finished, and cancels what they left unfinished."""
        ts = self._ts
        self.base_version = self._engine_version()
        try:
            for summary in self._client.list(self.run_id, statuses=[ts.COMPLETED, ts.TRUNCATED], page_size=1000):
                if summary.description.labels.get(LABEL_JOB_ATTEMPT) != self.job_attempt:
                    self._candidates.setdefault(summary.description.sample_key, []).append(summary)
            self._reuse_open = bool(self._candidates)
        except Exception as e:
            self._candidates = {}
            self.metrics.emit("lookup_error", error=repr(e))
            logger.warning("could not list finished episodes, none is reused: %r", e)
        self.metrics.emit("attempt_start", job_attempt=self.job_attempt, base_version=self.base_version,
                          finished_before=sum(len(v) for v in self._candidates.values()))
        self.cancel_orphans()

    def cancel_orphans(self) -> int:
        """Finishes as CANCELLED what other attempts of this run left unfinished. Returns the count."""
        ts = self._ts
        n = 0
        try:
            unfinished = list(self._client.list(self.run_id, statuses=[ts.PENDING, ts.RUNNING], page_size=1000))
        except Exception as e:
            self.metrics.emit("cancel_orphans_error", error=repr(e))
            return n
        for summary in unfinished:
            if summary.description.labels.get(LABEL_JOB_ATTEMPT) == self.job_attempt:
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
        found = self._candidates.get(key)
        if not found:
            return None
        version = self._engine_version()
        with self._lock:
            if self.base_version is None:
                self.base_version = version
            if version is not None and version != self.base_version:
                # Weights trained again after a restart carry the same version number but are not guaranteed
                # to be identical. Once the engines left the version this attempt started with, nothing is
                # reused.
                self._reuse_open = False
        if version is None:
            self.metrics.emit("redispatch", key=key, reasons=["unknown_version"])
            return None
        if not self._reuse_open:
            self.metrics.emit("reuse_closed", version=version, base_version=self.base_version)
            return None
        metadata = sample.metadata or {}
        task_id = clip_name(metadata.get("instance_id") or metadata.get("task_id") or "")
        prompt = prompt_digest(sample.prompt)
        reasons = []
        for summary in reversed(found):
            reason = self.reusable(summary, version, task_id, prompt)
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
                    return data
            reasons.append(reason)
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
