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

"""The one module of the adapter that touches Miles.

Every import of Miles is here, and every use of something that Miles does not promise to keep. The rest of
the adapter works on plain values that this module returns. When Miles changes, this file is where the
adapter breaks. ``contract_problems`` names what broke, and the contract test fails with that text.

Nothing here assigns to a Miles module, class or object. Miles code is called, and Miles objects are read.

The dependencies on Miles internals, by the key that the contract test reports:
"""

from __future__ import annotations

import dataclasses
import importlib.util
import inspect
import json
import os
import re
import socket
import threading
import time
import urllib.request
from typing import Any, Callable, NamedTuple

DEPENDENCIES = {
    "generate-input": (
        "Miles' agentic generate function and its tracer read the session server instances from "
        "input.args.session_server_instances, and input.args is input.state.args. The adapter passes a copy "
        "of the input whose args is a read-only view that returns one instance of its own."
    ),
    "instance-url": (
        "SessionServerInstance.addr and external_addr are plain strings, and the tracer builds every URL as "
        "'http://' + addr + '/sessions...'. The adapter puts '/ep/<trajectory id>' after host:port, so each "
        "request names the trajectory of its episode."
    ),
    "session-config": (
        "compute_session_server_config accepts the args that a generate function receives, and "
        "config_to_argv and parse_config_argv carry the result to another process."
    ),
    "session-app": (
        "SessionServer(config) builds the FastAPI app in .app and keeps the session core in the protected "
        "attribute ._core, whose .registry holds the sessions."
    ),
    "session-routes": (
        "The session routes are POST /sessions, DELETE /sessions/{id}, POST /sessions/{id}/v1/chat/completions, "
        "POST /sessions/{id}/v1/messages and POST /sessions/{id}/samples, and the create reply is JSON with "
        "'session_id'."
    ),
    "session-state": (
        "A v1 session has the fields records, messages, trajectory_token_ids, generated_checkpoint_message_ends, "
        "evaluation, sampling_defaults and sampling_support_replay. A record has timestamp, request_timestamp, "
        "method, path, status_code, request and response. registry.get_session(id) returns a session or raises. "
        "trajectory_token_ids[i] is the prompt token ids of call i followed by the token ids it generated."
    ),
    "session-replay": (
        "registry.create_session(...) returns the id of a new empty session, and a turn is committed to a "
        "session by update_pretokenized_state(...) followed by append_record(SessionRecord(...)), as "
        "SessionCore.chat_completions does. A max_trim_tokens above the length of a session switches the "
        "prefix check of update_pretokenized_state off."
    ),
    "engine-reply": (
        "A session record keeps the prompt token ids in request['input_ids'], and the engine's reply in "
        "response['choices'][0] with 'finish_reason' and 'meta_info'. meta_info holds 'output_token_logprobs', "
        "one [log-prob, token id, ...] entry per generated token, and the weight version in 'weight_version' "
        "or in the last entry of 'weight_versions'."
    ),
    "router-endpoints": (
        "The router answers GET /workers with {'workers': [{'url': ...}]}, where a url may end in '@<rank>'. "
        "An engine answers GET /model_info with {'weight_version': ...}. An older engine answers "
        "GET /get_weight_version the same way, which is tried second."
    ),
    "wrapper-mark": (
        "Miles reads the attributes add_arguments and reads_sample_agent_fields of a generate function: the "
        "first registers its flags, the second lets datasets name an agent function and a length limit of "
        "their own."
    ),
    "sample-fields": (
        "A Miles Sample has the fields group_index, index, prompt, metadata, reward, status (an enum with "
        ".value), agent_function_path, rollout_store_plan and non_generation_time, and the methods to_dict() "
        "and from_dict(data). A generate input has sample, evaluation and args, and a generate output has "
        "samples."
    ),
    "session-constructor": (
        "Hook mode only. LinearTrajectory(evaluation=..., sampling_defaults=..., sampling_support_replay=..., "
        "priority=...) builds an empty v1 session, which the hook's restore call returns to Miles."
    ),
    "persistence-hook": (
        "Hook mode only. A Miles with miles/rollout/session/persistence.py calls a backend with on_create, "
        "on_commit, before_collect, on_delete and restore in a session server, and with on_rollout_start, "
        "find_result, on_episode_start and on_episode_end in the rollout process."
    ),
}
__doc__ += "".join(f"\n* ``{key}``: {text}" for key, text in DEPENDENCIES.items())

EPISODE_PREFIX = "/ep/"
_TRAJECTORY_ID = re.compile(r"^[A-Za-z0-9._-]{1,200}$")
_RECORD_FIELDS = ("timestamp", "request_timestamp", "method", "path", "status_code", "request", "response")
_SESSION_FIELDS = (
    "records", "messages", "trajectory_token_ids", "generated_checkpoint_message_ends", "evaluation",
    "sampling_defaults", "sampling_support_replay",
)


# ---------------------------------------------------------------- the plug-in contract that Miles documents


def miles_generate() -> Callable:
    """Miles' own agentic generate function."""
    from miles.rollout.generate_hub.agentic_tool_call import generate

    return generate


def declare_generate_wrapper(function: Callable, add_arguments: Callable) -> None:
    """Marks the adapter's own generate function as a wrapper of Miles' agentic one (wrapper-mark).

    ``add_arguments`` registers the wrapper's flags. Miles' agentic flags are registered with them.
    """

    def both(parser) -> None:
        miles_generate().add_arguments(parser)
        add_arguments(parser)

    function.add_arguments = both
    function.reads_sample_agent_fields = True


def generate_output(samples):
    from miles.rollout.base_types import GenerateFnOutput

    return GenerateFnOutput(samples=samples)


class SampleInfo(NamedTuple):
    """What the adapter reads of a Miles sample (sample-fields)."""

    group: Any  # the sample's group index
    number: Any  # the sample's index
    prompt: Any
    metadata: dict
    agent_function: Any  # the sample's own agent function path, if it names one
    reward: Any
    status: str  # the value of Miles' status enum: completed, truncated, aborted, failed, pending
    in_output_store: bool  # its replay arrays live in the output store, in objects that are deleted after training


def sample_info(sample) -> SampleInfo:
    # Plain attribute access, with no default: a field that Miles renames must fail here and in the contract
    # check, not pass as "not set".
    return SampleInfo(
        group=sample.group_index,
        number=sample.index,
        prompt=sample.prompt,
        metadata=sample.metadata or {},
        agent_function=sample.agent_function_path,
        reward=sample.reward,
        status=sample.status.value,
        in_output_store=sample.rollout_store_plan is not None,
    )


def sample_to_dict(sample) -> dict:
    return sample.to_dict()


def sample_from_dict(like, data: dict):
    """A stored sample as an object of the class of ``like``, ready to be returned in place of a new episode."""
    sample = type(like).from_dict(data)
    # The time the agent spent outside generation was spent in the episode that produced the sample, not in
    # the step that reuses it.
    sample.non_generation_time = 0.0
    return sample


def generate_input(input) -> tuple[Any, bool, Any]:
    """The sample, whether this is evaluation, and Miles' args, of the input of a generate function."""
    return input.sample, bool(input.evaluation), input.args


def output_samples(output) -> list:
    """The samples of the output of a generate function, as a list."""
    samples = output.samples
    return samples if isinstance(samples, list) else [samples]


def session_server_version(args) -> str | None:
    """"v1", "v2" or None, from --use-session-server."""
    value = getattr(args, "use_session_server", False)
    if value is True or value == "v1":
        return "v1"
    return value if value == "v2" else None


def miles_instance_ids(args) -> list[str | None]:
    """The instance ids of Miles' own session servers. Agent integrations use them, for example to flush."""
    return [instance.instance_id for instance in (getattr(args, "session_server_instances", None) or [])]


def agent_description(args) -> dict:
    """The run's agent function, the Miles version and the model, as the store records the agent system."""
    from importlib import metadata

    path = getattr(args, "custom_agent_function_path", None)
    try:
        version = metadata.version("miles")
    except Exception:
        version = "unknown"
    return {
        "name": str(getattr(path, "path", path) or "miles"),
        "version": f"miles-{version}",
        "model_name": str(getattr(args, "hf_checkpoint", "") or ""),
    }


def router_url(args) -> str:
    return f"http://{args.sglang_router_ip}:{args.sglang_router_port}"


def bind_and_advertise_hosts(args) -> tuple[str, str, str]:
    """Where a session process binds, and the hosts that peers inside and outside the cluster dial."""
    bind = getattr(args, "session_server_ip", None) or _node_ip()
    inside = _node_ip() if bind in ("0.0.0.0", "::") else bind
    outside = getattr(args, "session_server_external_host", None) or os.environ.get("MILES_NODE_EXTERNAL_IP") or inside
    return bind, inside, outside


def host_port(host: str, port: int) -> str:
    """``host:port`` as it goes into a URL: an IPv6 address in brackets."""
    return f"[{host}]:{port}" if ":" in host and not host.startswith("[") else f"{host}:{port}"


def _node_ip() -> str:
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
            s.connect(("10.255.255.255", 1))  # no packet is sent: this only picks the outgoing interface
            return s.getsockname()[0]
    except OSError:
        return "127.0.0.1"


# ---------------------------------------------------------------- generate-input


class _ArgsView:
    """Miles' args, read-only, with the session server instances replaced."""

    __slots__ = ("_base", "_instances")

    def __init__(self, base, instances):
        object.__setattr__(self, "_base", base)
        object.__setattr__(self, "_instances", list(instances))

    @property
    def session_server_instances(self):
        return self._instances

    def __getattr__(self, name):
        return getattr(self._base, name)

    def __setattr__(self, name, value):
        raise AttributeError("the args view is read-only")


class _StateView:
    """Miles' generate state, read-only, with the args replaced."""

    __slots__ = ("_base", "_args")

    def __init__(self, base, args):
        object.__setattr__(self, "_base", base)
        object.__setattr__(self, "_args", args)

    @property
    def args(self):
        return self._args

    def __getattr__(self, name):
        return getattr(self._base, name)

    def __setattr__(self, name, value):
        raise AttributeError("the state view is read-only")


def input_for_instance(input, instance):
    """A copy of a generate input that sends the episode to ``instance``. The original input is not changed."""
    return dataclasses.replace(input, state=_StateView(input.state, _ArgsView(input.args, [instance])))


# ---------------------------------------------------------------- instance-url


def make_instance(addr: str, external_addr: str, trajectory_id: str, instance_id: str | None):
    """A session server instance whose URLs carry the trajectory id of one episode."""
    from miles.rollout.session.types import SessionServerInstance

    if not _TRAJECTORY_ID.match(trajectory_id):
        raise ValueError(f"trajectory id {trajectory_id!r} cannot be part of a URL path")
    suffix = f"{EPISODE_PREFIX}{trajectory_id}"
    return SessionServerInstance(addr=addr + suffix, external_addr=external_addr + suffix, instance_id=instance_id)


def split_episode_path(path: str) -> tuple[str | None, str]:
    """``/ep/<trajectory id>/rest`` as (trajectory id, ``/rest``). Any other path as (None, path)."""
    if not path.startswith(EPISODE_PREFIX):
        return None, path
    trajectory_id, sep, rest = path[len(EPISODE_PREFIX):].partition("/")
    if not _TRAJECTORY_ID.match(trajectory_id):
        return None, path
    return trajectory_id, sep + rest


class Route(NamedTuple):
    kind: str  # create, turn, samples, delete, other
    session_id: str | None
    before: str  # the path up to the session id
    after: str  # the path after the session id


def classify_route(method: str, path: str) -> Route | None:
    """Which session route a request is, from the path without the episode prefix."""
    if path == "/sessions":
        return Route("create", None, path, "") if method == "POST" else None
    if not path.startswith("/sessions/"):
        return None
    session_id, sep, rest = path[len("/sessions/"):].partition("/")
    if not session_id:
        return None
    after = sep + rest
    if after == "":
        kind = "delete" if method == "DELETE" else "other"
    elif method == "POST" and after in ("/v1/chat/completions", "/v1/messages"):
        kind = "turn"
    elif method == "POST" and after == "/samples":
        kind = "samples"
    else:
        kind = "other"
    return Route(kind, session_id, "/sessions/", after)


# ---------------------------------------------------------------- session-config, session-app


def session_server_argv(args, *, host: str, port: int, instance_id: str | None) -> list[str]:
    """The command line arguments of a session server for this run, as Miles builds them for its own."""
    from miles.rollout.session.config import compute_session_server_config
    from miles.utils.workers.argv_utils import config_to_argv

    config = compute_session_server_config(
        args, host=host, port=port, instance_id=instance_id, backend_url=router_url(args)
    )
    return config_to_argv(config)


class SessionApp(NamedTuple):
    app: Any  # Miles' ASGI app, unchanged
    registry: Any  # Miles' session registry
    host: str
    port: int
    output_store: bool  # the run keeps replay arrays in the output store


def build_session_app(argv: list[str]) -> SessionApp:
    """Builds Miles' own session server app from its command line arguments."""
    from miles.rollout.session.config import SessionServerConfig
    from miles.rollout.session.server import SessionServer
    from miles.utils.workers.argv_utils import parse_config_argv

    config = parse_config_argv(SessionServerConfig, argv)
    server = SessionServer(config)
    core = server._core
    if core is None:
        raise RuntimeError("Miles built no session routes: --hf-checkpoint is not set")
    return SessionApp(
        app=server.app,
        registry=core.registry,
        host=config.host,
        port=config.port,
        output_store=config.output_store_backend_config is not None,
    )


# ---------------------------------------------------------------- session-state


def find_session(registry, session_id: str):
    """The live session with this id, or None."""
    try:
        return registry.get_session(session_id)
    except Exception:
        return None


def session_settings(session) -> dict:
    """What a session was created with, as JSON values."""
    return {
        "evaluation": bool(session.evaluation),
        "sampling_defaults": dict(session.sampling_defaults or {}),
        "sampling_support_replay": bool(session.sampling_support_replay),
        "priority": getattr(session, "priority", None),
    }


def session_records(session) -> list:
    """The committed records of a session, one per model call. A new list of the same objects."""
    return list(session.records)


def session_tokens(session) -> list[int]:
    """Every token id of a session so far: the prompt and the completion of its last model call."""
    return session.trajectory_token_ids[-1] if session.trajectory_token_ids else []


def turn_view(session, i: int) -> dict:
    """Checkpoint ``i`` of a session as plain values. ``turns.to_turn`` documents the keys."""
    record = session.records[i]
    ends = session.generated_checkpoint_message_ends
    end = ends[i]
    start = ends[i - 1] if i > 0 else 0
    previous = record_sequence({name: getattr(session.records[i - 1], name) for name in _RECORD_FIELDS}) if i > 0 else []
    return {
        "index": i,
        "record": {name: getattr(record, name) for name in _RECORD_FIELDS},
        "messages": session.messages[start:end],
        "message_end": end,
        "previous_tokens": previous,
        # Miles keeps the same sequence itself. The caller reports a difference: it would mean that Miles
        # changed what a checkpoint holds.
        "previous_tokens_match": i == 0 or session.trajectory_token_ids[i - 1] == previous,
        "previous_request_messages": session.records[i - 1].request.get("messages") if i > 0 else None,
        "previous_reply": session.messages[start - 1] if i > 0 else None,
    }


# ---------------------------------------------------------------- engine-reply


def record_tokens(record: dict) -> tuple[list[int], list]:
    """The prompt token ids of a session record, and one [log-prob, token id, ...] entry per generated token."""
    return record["request"]["input_ids"], record["response"]["choices"][0]["meta_info"]["output_token_logprobs"]


def record_sequence(record: dict) -> list[int]:
    """Every token id of a model call: its prompt followed by what the model generated.

    The store, the turn writer and the rebuild all count a prompt prefix against this sequence of the call
    before.
    """
    prompt_ids, generated = record_tokens(record)
    return list(prompt_ids) + [int(t[1]) for t in generated]


def record_reply(record: dict) -> tuple[str, str]:
    """The weight version the engine put in its reply, or "", and why the engine stopped, or ""."""
    try:
        choice = record["response"]["choices"][0]
        meta = choice["meta_info"]
        version = meta.get("weight_version")
        if version is None and meta.get("weight_versions"):
            version = meta["weight_versions"][-1].get("version")
    except (KeyError, IndexError, TypeError, AttributeError):
        return "", ""
    return ("" if version is None else str(version)), (choice.get("finish_reason") or "")


def record_without_tokens(record: dict, placeholder: Any) -> dict:
    """A copy of a session record without the token arrays: ``placeholder`` stands where the log-probs were."""
    request, response = record["request"], record["response"]
    choice = response["choices"][0]
    return {
        **{k: v for k, v in record.items() if k not in ("request", "response")},
        "request": {k: v for k, v in request.items() if k != "input_ids"},
        "response": {
            **response,
            "choices": [
                {**choice, "meta_info": {**choice["meta_info"], "output_token_logprobs": placeholder}},
                *response["choices"][1:],
            ],
        },
    }


def record_placeholder(record: dict) -> Any:
    """What ``record_without_tokens`` left in place of the log-probs."""
    return record["response"]["choices"][0]["meta_info"]["output_token_logprobs"]


def record_with_tokens(record: dict, prompt_ids: list[int], generated: list) -> None:
    """The inverse of ``record_without_tokens``, in place."""
    record["request"]["input_ids"] = prompt_ids
    record["response"]["choices"][0]["meta_info"]["output_token_logprobs"] = generated


# ---------------------------------------------------------------- router-endpoints

# The calls go straight to the router and the engines, whatever proxy the environment names.
_direct = urllib.request.build_opener(urllib.request.ProxyHandler({}))


class EngineVersion:
    """Reads the weight version that the inference engines serve, through the router.

    ``read`` returns it as a string, or None when it cannot be read or the engines do not agree.
    """

    def __init__(self, router: str, *, timeout: float = 3.0, ttl: float = 1.0):
        self._router = router.rstrip("/")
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
        for worker in self._get(f"{self._router}/workers")["workers"]:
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


# ---------------------------------------------------------------- session-replay


def _accepted(function: Callable, values: dict) -> dict:
    """The entries of ``values`` that ``function`` takes. A Miles version without a newer argument still works."""
    parameters = inspect.signature(function).parameters
    return {k: v for k, v in values.items() if k in parameters}


# Miles checks that the tokens of a turn start with the tokens of the turn before, up to a few trailing
# tokens that a model family may replace. The stored turns passed that check when they were committed. The
# replay does not know the family's allowance, so it allows any.
_ANY_TRIM = 1 << 60


def replay_turns(session, plan: list[dict], record_factory: Callable | None = None) -> None:
    """Commits stored turns to an empty session, as ``SessionCore.chat_completions`` commits a turn.

    ``plan`` comes from ``turns.replay_plan``. ``record_factory`` builds a session record and defaults to
    Miles' class.
    """
    if record_factory is None:
        from miles.rollout.session.types import SessionRecord as record_factory
    for turn in plan:
        commit = {
            "prompt_token_ids": turn["prompt_token_ids"],
            "completion_token_ids": turn["completion_token_ids"],
            "max_trim_tokens": _ANY_TRIM,
            "turn_args": turn["record"]["request"],
            "finish_reason": turn["finish_reason"],
        }
        session.update_pretokenized_state(
            turn["request_messages"], turn["reply"], **_accepted(session.update_pretokenized_state, commit)
        )
        session.append_record(record_factory(**turn["record"]))


def _creation_arguments(settings: dict) -> dict:
    return {
        "evaluation": bool(settings.get("evaluation", False)),
        "sampling_defaults": dict(settings.get("sampling_defaults") or {}),
        "sampling_support_replay": bool(settings.get("sampling_support_replay", False)),
        "priority": settings.get("priority"),
    }


def new_session(settings: dict):
    """An empty v1 session with the settings a stored session was created with. For the hook's restore call."""
    from miles.rollout.session.linear_trajectory import LinearTrajectory

    return LinearTrajectory(**_accepted(LinearTrajectory, _creation_arguments(settings)))


def rollout_weight_version(input) -> str | None:
    """The weight version the engines serve, from the rollout input that the hook's on_rollout_start gets."""
    version = input.weight_version
    return None if version is None else str(version)


def config_uses_output_store(config) -> bool:
    """Whether a session server config, or None in the rollout process, keeps replay arrays in the output store."""
    return config is not None and config.output_store_backend_config is not None


def has_persistence_hook() -> bool:
    """Whether the installed Miles carries the session persistence hook. Upstream Miles does not."""
    try:
        import miles.rollout.session.persistence  # noqa: F401
    except ImportError:
        return False
    return True


def rebuild_session(registry, settings: dict, plan: list[dict], record_factory: Callable | None = None) -> str:
    """Creates a session in ``registry`` and commits the stored turns to it. Returns its session id.

    The id is a new one that Miles picks. The caller maps the id that the agent uses to it.
    """
    session_id = registry.create_session(**_accepted(registry.create_session, _creation_arguments(settings)))
    replay_turns(registry.get_session(session_id), plan, record_factory)
    return session_id


# ---------------------------------------------------------------- the contract


def contract_problems() -> list[str]:
    """What this module needs from the installed Miles and does not find. Empty when all is as expected.

    Each entry starts with the key of the dependency in ``DEPENDENCIES``. The checks need no engine and no
    tokenizer. The contract test adds the checks that need a running session app.
    """
    problems: list[str] = []

    def check(key: str, what: str, test: Callable[[], bool]) -> None:
        try:
            ok = test()
        except Exception as e:
            ok, what = False, f"{what} ({e!r})"
        if not ok:
            problems.append(f"{key}: {what}. {DEPENDENCIES[key]}")

    def has_parameters(function, *names) -> bool:
        return set(names) <= set(inspect.signature(function).parameters)

    def source_of(function) -> str:
        return inspect.getsource(function)

    def generate_reads_args() -> bool:
        from miles.rollout.base_types import GenerateFnInput
        from miles.rollout.generate_utils.openai_endpoint_utils import OpenAIEndpointTracer

        fields = {f.name for f in dataclasses.fields(GenerateFnInput)}
        return (
            {"state", "sample", "sampling_params", "evaluation"} <= fields
            and "self.state.args" in source_of(GenerateFnInput.args.fget)
            and "args.session_server_instances" in source_of(OpenAIEndpointTracer.create)
            and "OpenAIEndpointTracer.create" in source_of(miles_generate())
            and callable(getattr(miles_generate(), "add_arguments", None))
        )

    def instance_urls() -> bool:
        from miles.rollout.generate_utils.openai_endpoint_utils import OpenAIEndpointTracer

        instance = make_instance("10.0.0.1:1234", "example.test:99", "g0_s0-abc", "id-0")
        tracer = OpenAIEndpointTracer(
            router_url=instance.url, session_id="sid", session_server_instance_id=instance.instance_id,
            agent_router_url=instance.external_url,
        )
        return (
            instance.url == "http://10.0.0.1:1234/ep/g0_s0-abc"
            and tracer.base_url == "http://10.0.0.1:1234/ep/g0_s0-abc/sessions/sid"
            and tracer.agent_base_url == "http://example.test:99/ep/g0_s0-abc/sessions/sid"
            and '{session_url}/sessions"' in source_of(OpenAIEndpointTracer.create)
        )

    def config_functions() -> bool:
        from miles.rollout.session.config import SessionServerConfig, compute_session_server_config
        from miles.utils.workers.argv_utils import config_to_argv, parse_config_argv

        fields = SessionServerConfig.model_fields
        return (
            has_parameters(compute_session_server_config, "args", "host", "port", "instance_id", "backend_url")
            and {"host", "port", "backend_url", "hf_checkpoint", "output_store_backend_config"} <= set(fields)
            and callable(config_to_argv)
            and len(inspect.signature(parse_config_argv).parameters) == 2
        )

    def server_core() -> bool:
        from miles.rollout.session.server import SessionServer

        source = source_of(SessionServer.__init__)
        return "self.app" in source and "self._core = setup_session_routes(" in source

    def core_registry() -> bool:
        from miles.rollout.session.core import SessionCore

        return "self.registry = registry" in source_of(SessionCore.__init__)

    def session_fields() -> bool:
        from miles.rollout.session.linear_trajectory import LinearTrajectory, SessionRegistry
        from miles.rollout.session.types import SessionRecord

        return (
            set(_SESSION_FIELDS) <= {f.name for f in dataclasses.fields(LinearTrajectory)}
            and set(_RECORD_FIELDS) <= set(SessionRecord.model_fields)
            and has_parameters(SessionRegistry.get_session, "session_id")
        )

    def replay_methods() -> bool:
        from miles.rollout.session.linear_trajectory import LinearTrajectory, SessionRegistry

        update = inspect.signature(LinearTrajectory.update_pretokenized_state).parameters
        known = {
            "self", "request_messages", "assistant_message", "prompt_token_ids", "completion_token_ids",
            "max_trim_tokens", "turn_args", "finish_reason",
        }
        create = inspect.signature(SessionRegistry.create_session).parameters
        return (
            list(update)[:3] == ["self", "request_messages", "assistant_message"]
            and {"prompt_token_ids", "completion_token_ids", "max_trim_tokens", "turn_args"} <= set(update)
            # an argument the adapter does not pass must have a default
            and all(p.default is not inspect.Parameter.empty for name, p in update.items() if name not in known)
            and {"evaluation", "sampling_defaults", "sampling_support_replay"} <= set(create)
            and all(p.default is not inspect.Parameter.empty for name, p in create.items() if name != "self")
            and has_parameters(LinearTrajectory.append_record, "record")
        )

    def source_text(module: str) -> str:
        """The source of a Miles module, read from its file: importing it may pull in an engine."""
        with open(importlib.util.find_spec(module).origin) as f:
            return f.read()

    def engine_reply() -> bool:
        from miles.utils.types import WeightVersionsPerCall

        core = source_text("miles.rollout.session.core")
        versions = source_of(WeightVersionsPerCall.from_meta_info)
        return (
            'meta_info["output_token_logprobs"]' in core
            and 'request_body["input_ids"]' in core
            and "t[1] for t in output_token_logprobs" in core
            and '"weight_version"' in versions
            and '"weight_versions"' in versions
        )

    def router_endpoints() -> bool:
        engine = source_text("miles.backends.sglang_utils.sglang_api_client")
        rollout = source_text("miles.rollout.inference_rollout.inference_rollout_train")
        return (
            '("/model_info", "/get_weight_version")' in engine
            and '["weight_version"]' in engine
            and '/workers")' in rollout
            and 'response["workers"]' in rollout
        )

    def wrapper_mark() -> bool:
        return (
            'getattr(generate, "reads_sample_agent_fields", False)' in source_text("miles.utils.arguments")
            and 'getattr(fn, "add_arguments", None)' in source_text("miles.utils.args.custom_function")
        )

    def sample_fields() -> bool:
        from miles.rollout.base_types import GenerateFnInput, GenerateFnOutput
        from miles.utils.types import Sample

        fields = {f.name for f in dataclasses.fields(Sample)}
        needed = {"group_index", "index", "prompt", "metadata", "reward", "status", "agent_function_path",
                  "rollout_store_plan", "non_generation_time"}
        sample = Sample()
        return (
            needed <= fields
            and callable(Sample.to_dict) and callable(Sample.from_dict)
            and {"completed", "truncated", "aborted", "failed"} <= {s.value for s in Sample.Status}
            and sample_info(sample).status == sample.status.value
            and sample_info(sample_from_dict(sample, sample_to_dict(sample))).number == sample.index
            and {"sample", "evaluation", "state"} <= {f.name for f in dataclasses.fields(GenerateFnInput)}
            and {"samples"} <= {f.name for f in dataclasses.fields(GenerateFnOutput)}
        )

    check("sample-fields", "the fields of a Miles sample or of a generate input changed", sample_fields)
    check("engine-reply", "the fields of an engine reply in a session record changed", engine_reply)
    check("router-endpoints", "the router or engine routes that give the weight version changed", router_endpoints)
    check("wrapper-mark", "Miles no longer reads the attributes of a wrapping generate function", wrapper_mark)
    def session_constructor() -> bool:
        from miles.rollout.session.linear_trajectory import LinearTrajectory

        fields = {f.name: f for f in dataclasses.fields(LinearTrajectory)}
        ours = {"evaluation", "sampling_defaults", "sampling_support_replay"}
        return ours <= set(fields) and all(
            f.default is not dataclasses.MISSING or f.default_factory is not dataclasses.MISSING
            for f in fields.values()
        )

    def hook_protocol() -> bool:
        from miles.rollout.session.persistence import SessionPersistence

        expected = {
            "on_create": ["session_id", "session"], "on_commit": ["session_id", "session"],
            "before_collect": ["session_id", "session"], "on_delete": ["session_id", "session"],
            "restore": ["session_id"], "on_rollout_start": ["input"], "find_result": ["input"],
            "on_episode_start": ["session_id", "input"], "on_episode_end": ["session_id", "input", "output"],
        }
        return all(
            list(inspect.signature(getattr(SessionPersistence, name)).parameters)[1:] == parameters
            for name, parameters in expected.items()
        )

    if has_persistence_hook():
        check("session-constructor", "an empty session can no longer be built from its settings", session_constructor)
        check("persistence-hook", "the calls of the session persistence hook changed", hook_protocol)
    check("generate-input", "the agentic generate function no longer reads the instances through input.args",
          generate_reads_args)
    check("instance-url", "an instance address with a path no longer gives the expected session URLs", instance_urls)
    check("session-config", "the session server config functions changed", config_functions)
    check("session-app", "SessionServer no longer keeps .app and ._core", server_core)
    check("session-app", "SessionCore no longer keeps .registry", core_registry)
    check("session-state", "the fields of a session or of a session record changed", session_fields)
    check("session-replay", "the calls that commit a turn to a session changed", replay_methods)
    return problems
