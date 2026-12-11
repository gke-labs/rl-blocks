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

"""The contract between the adapter and Miles: every dependency on Miles internals, checked on Miles itself.

``miles_seam`` holds the dependencies and names them. A failure here prints the name of the dependency that
changed and what the adapter needs from it.
"""

from __future__ import annotations

import ast
import asyncio
from pathlib import Path

import pytest

import rl_blocks_miles
from conftest import require_miles
from fakes import call
from rl_blocks_miles import miles_seam

PACKAGE = Path(rl_blocks_miles.__file__).parent


def test_only_the_seam_module_imports_miles():
    offenders = []
    for path in sorted(PACKAGE.glob("*.py")):
        if path.name == "miles_seam.py":
            continue
        for node in ast.walk(ast.parse(path.read_text())):
            names = [a.name for a in node.names] if isinstance(node, ast.Import) else []
            if isinstance(node, ast.ImportFrom) and node.module:
                names.append(node.module)
            offenders += [f"{path.name}: {name}" for name in names if name == "miles" or name.startswith("miles.")]
    assert offenders == []


def test_only_the_seam_module_names_what_miles_and_the_engines_do_not_promise():
    """The fields of an engine reply, the router's routes and Miles' wrapper attributes are in the seam only."""
    names = ("meta_info", "input_ids", "output_token_logprobs", "weight_versions", "/workers", "/model_info",
             "/get_weight_version", "reads_sample_agent_fields", "session_server_instances", "_core")
    offenders = [
        f"{path.name}: {name}"
        for path in sorted(PACKAGE.glob("*.py")) if path.name != "miles_seam.py"
        for name in names if name in path.read_text()
    ]
    assert offenders == []


def test_only_the_seam_module_reads_attributes_of_miles_objects():
    """No other module reads or calls an attribute that belongs to a Miles sample, session, args or input.

    The check goes by attribute name, so it cannot see an attribute reached through ``getattr`` with a name
    that is built at run time, nor the names that Miles shares with the store's own messages and with plain
    Python (``index``, ``status``, ``metadata``, ``prompt``, ``reward``, ``state``, ``args``, ``sample``, ``samples``).
    For those the rule is that a Miles object is handed to ``miles_seam`` and never read elsewhere.
    """
    miles_only = {
        # a sample
        "to_dict", "from_dict", "non_generation_time", "agent_function_path", "rollout_store_plan", "group_index",
        # a session, its registry and its records
        "sampling_defaults", "sampling_support_replay", "trajectory_token_ids", "generated_checkpoint_message_ends",
        "update_pretokenized_state", "append_record", "create_session", "get_session", "records", "messages",
        "request_timestamp", "status_code",
        # args, a generate input and a rollout input
        "session_server_instances", "use_session_server", "custom_agent_function_path", "hf_checkpoint",
        "sglang_router_ip", "sglang_router_port", "session_server_ip", "session_server_external_host",
        "evaluation", "weight_version", "sampling_params",
    }
    offenders = []
    for path in sorted(PACKAGE.glob("*.py")):
        if path.name == "miles_seam.py":
            continue
        for node in ast.walk(ast.parse(path.read_text())):
            if isinstance(node, ast.Attribute) and node.attr in miles_only:
                offenders.append(f"{path.name}:{node.lineno}: .{node.attr}")
    assert offenders == []


def test_nothing_assigns_to_miles():
    """The seam reads Miles and calls it. It never assigns to an attribute or an item of a Miles object."""
    seam = ast.parse((PACKAGE / "miles_seam.py").read_text())
    ours = {"self", "problems", "values", "create", "commit", "record", "function", "sample"}
    written = []
    for node in ast.walk(seam):
        targets = node.targets if isinstance(node, ast.Assign) else [node.target] if isinstance(node, ast.AugAssign) else []
        for target in targets:
            if isinstance(target, (ast.Attribute, ast.Subscript)):
                root = target.value
                while isinstance(root, (ast.Attribute, ast.Subscript)):
                    root = root.value
                if not (isinstance(root, ast.Name) and root.id in ours):
                    written.append(ast.unparse(target))
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id in ("setattr", "delattr"):
            written.append(ast.unparse(node))
    assert written == []


def test_the_installed_miles_is_what_the_seam_expects():
    require_miles()
    problems = miles_seam.contract_problems()
    assert problems == [], "Miles changed under the adapter:\n" + "\n".join(problems)


def test_a_session_app_built_from_the_generate_args_has_the_expected_routes(miles_env):
    """session-config, session-app, session-routes and session-state, on a running app."""
    argv = miles_seam.session_server_argv(miles_env.args, host="127.0.0.1", port=1, instance_id="contract-0")
    built = miles_seam.build_session_app(argv)
    paths = {(method, route.path) for route in built.app.routes for method in getattr(route, "methods", None) or ()}
    expected = {
        ("POST", "/sessions"), ("DELETE", "/sessions/{session_id}"),
        ("POST", "/sessions/{session_id}/v1/chat/completions"), ("POST", "/sessions/{session_id}/v1/messages"),
        ("POST", "/sessions/{session_id}/samples"), ("GET", "/health"),
    }
    assert expected <= paths, f"session-routes: missing {sorted(expected - paths)}. {miles_seam.DEPENDENCIES['session-routes']}"
    assert (built.host, built.port, built.output_store) == ("127.0.0.1", 1, False)

    status, body = asyncio.run(call(built.app, "POST", "/sessions"))
    assert status == 200 and set(body) == {"session_id"}, miles_seam.DEPENDENCIES["session-routes"]
    session = miles_seam.find_session(built.registry, body["session_id"])
    assert session is not None and miles_seam.find_session(built.registry, "unknown") is None
    assert miles_seam.session_settings(session)["evaluation"] is False
    assert miles_seam.session_records(session) == [] and miles_seam.session_tokens(session) == []
    # An empty replay gives a session under an id that Miles picks.
    rebuilt = miles_seam.rebuild_session(built.registry, {"sampling_defaults": {"temperature": 0.7}}, [])
    assert rebuilt != body["session_id"] and miles_seam.find_session(built.registry, rebuilt) is not None


def test_the_args_view_changes_one_value_and_nothing_in_miles(miles_env):
    """generate-input and instance-url, on Miles' own input and instance classes."""
    from miles.rollout.base_types import GenerateFnInput

    original = GenerateFnInput(state=miles_env.state, sample=miles_env.sample(), sampling_params={}, evaluation=False)
    before = list(original.args.session_server_instances)
    instance = miles_seam.make_instance("127.0.0.1:9", "outside.test:9", "g0_s0-a1-abc", before[0].instance_id)
    redirected = miles_seam.input_for_instance(original, instance)

    assert redirected.args.session_server_instances == [instance]
    assert redirected.args.custom_agent_function_mode == original.args.custom_agent_function_mode
    assert redirected.args.use_session_server == original.args.use_session_server
    assert redirected.sample is original.sample and redirected.state.tokenizer is original.state.tokenizer
    assert original.args.session_server_instances == before and miles_env.state.args is original.args
    with pytest.raises(AttributeError):
        redirected.args.session_server_instances = []
    with pytest.raises(ValueError):
        miles_seam.make_instance("127.0.0.1:9", "127.0.0.1:9", "bad/id", None)


def test_paths_are_split_and_classified():
    assert miles_seam.split_episode_path("/ep/g0_s0-a1-abc/sessions/s1/samples") == ("g0_s0-a1-abc", "/sessions/s1/samples")
    assert miles_seam.split_episode_path("/ep/t") == ("t", "")
    assert miles_seam.split_episode_path("/health") == (None, "/health")
    assert miles_seam.split_episode_path("/ep/bad id/sessions") == (None, "/ep/bad id/sessions")
    kinds = {
        ("POST", "/sessions"): "create",
        ("POST", "/sessions/s1/v1/chat/completions"): "turn",
        ("POST", "/sessions/s1/v1/messages"): "turn",
        ("POST", "/sessions/s1/samples"): "samples",
        ("DELETE", "/sessions/s1"): "delete",
        ("GET", "/sessions/s1"): "other",
        ("POST", "/sessions/s1/v1/embeddings"): "other",
    }
    for (method, path), kind in kinds.items():
        assert miles_seam.classify_route(method, path).kind == kind
    assert miles_seam.classify_route("GET", "/sessions") is None and miles_seam.classify_route("GET", "/health") is None
    route = miles_seam.classify_route("POST", "/sessions/s1/samples")
    assert route.before + "other" + route.after == "/sessions/other/samples"
