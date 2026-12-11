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

"""What the tests on Miles share: a fake engine behind a fake router, Miles' parsed args, and a generate state.

Nothing here needs a GPU or an inference engine. The fake engine is Miles' own mock server, which answers chat
completions with real token ids for the tokenizer of a small public model. The fake router adds the two
routes that the adapter reads the engines' weight version from.
"""

# No "from __future__ import annotations" here: the web framework reads the route signatures below.
import os
import signal
from dataclasses import dataclass, field
from typing import Any, Callable
from unittest.mock import patch

# The tokenizer of a small public model, at a pinned revision. hack/versions.env names both.
MODEL = os.environ.get("MILES_TEST_TOKENIZER", "Qwen/Qwen3-0.6B")
REVISION = os.environ.get("MILES_TEST_TOKENIZER_REVISION")
_TOKENIZER_FILES = ["config.json", "generation_config.json", "tokenizer*", "vocab.json", "merges.txt",
                    "special_tokens_map.json", "added_tokens.json", "*.jinja"]
TOOL_RESULT = '{"year": 2026}'  # what Miles' mock tool get_year returns
TOOL_CALL = '<tool_call>\n{"name": "get_year", "arguments": {}}\n</tool_call>'
SAMPLING = {"max_new_tokens": 64, "temperature": 0.7}
ADAPTER = "rl_blocks_miles.generate.generate"
MILES_OWN = "miles.rollout.generate_hub.agentic_tool_call.generate"


@dataclass
class MilesEnv:
    args: Any  # the args a generate function receives
    state: Any  # Miles' GenerateState
    engine: Any  # Miles' mock engine
    router_url: str
    metrics_dir: str
    checkpoint: str = ""  # the local directory with the tokenizer files
    version: str = "7"  # the weight version the fake engine reports
    tool_turns: int = 2  # model calls that end in a tool call, before the final answer
    before_reply: Callable[[int], None] | None = None  # called with the number of tool results in the prompt
    stops: list = field(default_factory=list)
    # Hook mode: Miles' session server runs as a process of its own.
    session_command: list = field(default_factory=list)
    session_port: int = 0
    pool: Any = None

    def generate(self, path: str, sample):
        """Runs one sample through a generate function, the way Miles' rollout does."""
        from miles.rollout.base_types import GenerateFnInput
        from miles.rollout.inference_rollout.compatibility import load_generate_function
        from miles.utils.async_utils import run

        fn = load_generate_function(path)
        return run(fn(GenerateFnInput(state=self.state, sample=sample, sampling_params=dict(SAMPLING), evaluation=False))).samples

    def sample(self, index: int = 0):
        from miles.utils.types import Sample

        return Sample(
            prompt=[{"role": "user", "content": "What year is it? Use the tool."}], index=index, group_index=0,
            metadata={"instance_id": "task-1"},
        )

    def close(self) -> None:
        for stop in reversed(self.stops):
            stop()


def kill(pid: int) -> None:
    os.kill(pid, signal.SIGKILL)


def build(store_target: str, metrics_dir: str, hook: bool = False) -> MilesEnv:
    """The environment of a run with the adapter's generate function, or with ``hook`` of a run with the hook."""
    import sys

    import httpx
    from fastapi import FastAPI, Request
    from fastapi.responses import JSONResponse

    from miles.ray.rollout.rollout_executor import _compute_rollout_function_config
    from miles.rollout.inference_rollout.inference_rollout_common import GenerateState
    from miles.rollout.session.config import compute_session_server_config
    from miles.rollout.session.server import SessionServer
    from miles.rollout.session.types import SessionServerInstance
    from miles.utils.args.component_rollout import InferenceRuntimeMutState
    from miles.utils.arguments import parse_args
    from miles.utils.http_utils import find_available_port, init_http_client
    from miles.utils.test_utils.mock_sglang_server import MockSGLangServer, ProcessResult, ProcessResultMetaInfo
    from miles.utils.test_utils.uvicorn_thread_server import UvicornThreadServer

    from huggingface_hub import snapshot_download

    env = MilesEnv(args=None, state=None, engine=None, router_url="", metrics_dir=metrics_dir)
    # No weights: the files of the tokenizer and the model config only, at the pinned revision.
    env.checkpoint = snapshot_download(MODEL, revision=REVISION, allow_patterns=_TOKENIZER_FILES)

    def process(prompt: str) -> ProcessResult:
        answered = prompt.count(TOOL_RESULT)
        if env.before_reply is not None:
            env.before_reply(answered)
        text = TOOL_CALL if answered < env.tool_turns else "It is 2026."
        return ProcessResult(text=text, finish_reason="stop", meta_info=ProcessResultMetaInfo(weight_version=env.version))

    engine = MockSGLangServer(model_name=env.checkpoint, process_fn=process, host="127.0.0.1", port=find_available_port(30000))
    engine.start()
    env.engine = engine
    env.stops.append(engine.stop)

    # The router: lists itself as the one engine, reports the weight version, and forwards model calls.
    router_port = find_available_port(31000)
    env.router_url = f"http://127.0.0.1:{router_port}"
    router = FastAPI()

    @router.get("/workers")
    async def workers():
        return {"workers": [{"url": env.router_url}]}

    @router.get("/model_info")
    async def model_info():
        return {"weight_version": env.version}

    @router.post("/v1/chat/completions")
    async def chat(request: Request):
        async with httpx.AsyncClient(timeout=60, trust_env=False) as client:
            response = await client.post(f"{engine.url}/v1/chat/completions", content=await request.body(),
                                         headers={"content-type": "application/json"})
        return JSONResponse(response.json(), status_code=response.status_code)

    router_server = UvicornThreadServer(router, host="127.0.0.1", port=router_port)
    router_server.start()
    env.stops.append(router_server.stop)

    argv = [
        "pytest", "--train-backend", "fsdp", "--ci-test", "--no-enable-sample-ownership-checker",
        "--rollout-batch-size", "1", "--num-rollout", "1", "--rollout-num-gpus", "1",
        "--rollout-num-gpus-per-engine", "1", "--hf-checkpoint", env.checkpoint, "--prompt-data", "/dev/null",
        "--rm-type", "math", "--sglang-router-ip", "127.0.0.1", "--sglang-router-port", str(router_port),
        "--rollout-max-response-len", "16",
        # A vanilla agentic run, with the user's own agent function.
        "--custom-agent-function-path", "miles_test_agent.run", "--custom-agent-function-mode", "inline",
        "--use-session-server", "--tito-model", "qwen3", "--session-server-ip", "127.0.0.1",
    ]
    if hook:
        # Hook mode: Miles' own generate function, and the backend. Its settings come from the environment.
        argv += ["--custom-generate-function-path", MILES_OWN,
                 "--session-persistence-path", "rl_blocks_miles.hook.make_persistence"]
    else:
        # The adapter: the switch, and where the store is. The run id comes from the environment in these tests.
        argv += ["--custom-generate-function-path", ADAPTER,
                 "--trajectory-store-address", store_target, "--trajectory-store-metrics-dir", metrics_dir,
                 "--trajectory-store-session-workers", "1"]
    with patch("sys.argv", argv):
        args = parse_args()
    args.inference_runtime_mut_state.set_(InferenceRuntimeMutState(engine_count=1, gpu_count=1))
    init_http_client(args)

    # Miles' own session server, which a real run starts for --use-session-server.
    miles_port = find_available_port(32000)
    instance_id = f"{args.run_uuid}-0"
    args.session_server_instances = [SessionServerInstance(addr=f"127.0.0.1:{miles_port}", instance_id=instance_id)]
    config = compute_session_server_config(
        args, host="127.0.0.1", port=miles_port, instance_id=instance_id, backend_url=env.router_url
    )
    if hook:
        from miles.utils.workers.argv_utils import config_to_argv

        env.session_port = miles_port
        env.session_command = [sys.executable, "-m", "miles.rollout.session.server", *config_to_argv(config)]
    else:
        miles_server = UvicornThreadServer(SessionServer(config).app, host="127.0.0.1", port=miles_port)
        miles_server.start()
        env.stops.append(miles_server.stop)

    env.args = _compute_rollout_function_config(args, args.rollout_function_path)
    env.state = GenerateState(env.args)
    return env
