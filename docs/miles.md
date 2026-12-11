# Miles adapter

The Miles adapter connects [Miles](https://github.com/radixark/miles) to the [Trajectory Store](trajectory-store.md). Every model call of every agentic episode is saved as it completes. When a part of the rollout path fails, the saved turns let the run continue or restart without repeating finished work.

The adapter is a Python package, `rl_blocks_miles`, in [`integrations/miles`](../integrations/miles). It changes no Miles source and patches nothing in Miles at run time. It plugs in through one flag that Miles supports: `--custom-generate-function-path`. For a Miles that carries the session persistence hook there is a second way, [hook mode](#hook-mode).

## What it does

Miles runs an agentic episode through a generate function. The stock one, `miles.rollout.generate_hub.agentic_tool_call.generate`, creates a session on a Miles session server, calls your agent function, and collects the training sample. The session server keeps the tokens and log-probs of the episode in memory until the episode ends.

The adapter's generate function, `rl_blocks_miles.generate.generate`, takes the place of the stock one. For each training sample it does this:

| Step | What happens |
|---|---|
| Look up | A sample that an earlier attempt of the job already finished comes back from the store. Nothing is generated for it |
| Register | A new trajectory is registered with the sample's key, task, group and attempt, before the first model call |
| Run | Miles' own agentic generate function runs the episode. The only difference: the session lives in one of the adapter's session processes |
| Finish | The trajectory is finished with the status, the reward and the training sample |

A session process of the adapter runs the app of Miles' own session server, unchanged, inside a wrapper. The wrapper saves each model call to the store before the reply returns to the agent. When a session process dies, the adapter starts it again on the same port, and the first request for each of its sessions rebuilds the session from the store.

Your agent function (`--custom-agent-function-path`), your rollout function and every other part of Miles are untouched: the router, the engines, weight updates, filters, rewards and training.

### What one stored turn holds

One model call is one turn. The trajectory maps to an [ATIF](trajectory-store.md) document with `rl_blocks.trajectory_store.atif.to_atif`.

| Part of the turn | Content |
|---|---|
| `results` | The tool messages the call added, each linked to the tool call it answers |
| System and user steps | The system and user messages the call added. A message of another role that the agent added, such as an assistant message the model did not generate, is kept only in `extra["miles.turn"]` |
| The agent step | The model's reply, its reasoning and tool calls, the model name |
| `metrics` of the agent step | Token counts, the generated token ids and their log-probs |
| `prompt_prefix_len`, `prompt_suffix_token_ids` | The exact prompt token ids, without repeating the tokens of the turn before |
| `policy_version` | The weight version the engine reported in its reply |
| `extra["miles.turn"]` | What else Miles needs to rebuild the session: its stored messages and the request and response record |

The sample key is `g<group index>_s<sample index>`. Miles' data source counts both over the whole run and saves them with its checkpoints, so a restarted job draws the same samples under the same key. This holds with over-sampling and dynamic filtering, which only change how many samples a step draws. Where a resumed job resets its data source, the same key can name another row: the task id and a digest of the prompt are compared before an episode is reused, so such a sample is generated. Partial rollout cannot be combined with the session server in Miles.

## Which failures it recovers

| Failure | Stock Miles | With the adapter |
|---|---|---|
| A session process dies | The sessions it held are gone. Their episodes fail | The process is started again on the same port. The first request for each of its sessions rebuilds the session from the store. The agent's retry reaches it and the episode continues from its last saved turn |
| The training job or the rollout process dies | The job fails. A restart repeats every step since the last checkpoint | Submit the same command again with the same run id. Episodes that finished under the weights the engines serve come back from the store. The others are generated |

### When a finished episode is reused

All of these must hold.

- The episode finished as `COMPLETED` or `TRUNCATED` in an earlier attempt of the job, and its training sample was stored with it. Within one attempt nothing is reused: Miles asks again for a sample only because it rejected the first result.
- The store holds the episode's turns, and every one was generated under the weight version that the engines serve now.
- The engines still serve the weight version that this attempt started with. After the first weight update of an attempt nothing more is reused: weights trained again after a restart carry the same version number, but they are not guaranteed to be identical.
- The task id and the prompt of the sample are the ones the episode was recorded for.

The adapter reads the engines' weight version through the router: the worker list from `/workers`, then `/model_info` of each worker, or `/get_weight_version` on an engine that has no `/model_info`. When it cannot read it, or the engines do not agree, nothing is reused. When it cannot read it at the start of an attempt, nothing is reused in that attempt.

Each sample is looked up in the store when it is drawn, by its key. A stored episode is returned at most once per attempt.

### How an episode ends in the store

The store has no status for an agent failure. The outcome tells an agent failure from a lost episode. Miles itself trains a failed episode like any other, with the reward its reward step gives it.

| What happened | Status | Outcome |
|---|---|---|
| Miles returned a completed sample | `COMPLETED` | The agent's `exit_status` from its metadata, or `completed` |
| Miles returned a truncated sample | `TRUNCATED` | The agent's `exit_status`, or `truncated` |
| Miles returned a failed sample, its status for an agent or tool failure | `INFRA_FAILED` | `agent_failed` |
| Miles aborted the sample and the store holds no turn: the agent made no model call | `INFRA_FAILED` | `agent_made_no_model_call` |
| Miles aborted the sample after model calls: its samples could not be collected | `INFRA_FAILED` | `samples_not_collected` |
| The generate function raised | `INFRA_FAILED` | `generate_raised: <error type>` |
| The episode was cancelled | `CANCELLED` | `cancelled` |
| An earlier job attempt left it unfinished | `CANCELLED` | `left unfinished by an earlier job attempt` |

Miles' agentic generate function catches an exception of the agent function and still returns the collected sample, so such an episode ends as `COMPLETED` or `TRUNCATED`, without an `exit_status` from the agent.

### What a restarted job does with unfinished episodes

On its first episode, a job attempt starts to finish every trajectory of the run that another attempt left unfinished as `CANCELLED`. This runs in the background, and is tried again for an hour while the store cannot be reached. The first finish of a trajectory wins, so a late result from the dead attempt does not replace it. A session process does not rebuild a session whose trajectory names another job attempt, and stops serving one whose trajectory is finished. An agent left over from the dead attempt therefore gets "session not found" at its next model call, also before its trajectory is cancelled.

## Turning it on and off

A vanilla agentic run:

```bash
python3 train.py ... \
  --custom-generate-function-path miles.rollout.generate_hub.agentic_tool_call.generate \
  --custom-agent-function-path    my_agent.run \
  --use-session-server
```

The same run with the adapter:

```bash
python3 train.py ... \
  --custom-generate-function-path rl_blocks_miles.generate.generate \
  --custom-agent-function-path    my_agent.run \
  --use-session-server \
  --trajectory-store-run-id       my-run \
  --trajectory-store-address      trajectory-store.rl-blocks.svc:9090
```

- **On:** change the value of `--custom-generate-function-path` and add the run id and the store address. Keep `--use-session-server` and every other flag as they are.
- **Off:** set `--custom-generate-function-path` back to Miles' function and drop the `--trajectory-store-*` flags.
- **Per dataset:** Miles accepts `custom_generate_function_path` per dataset in `--rollout-data-yaml-config`. Name the adapter's function there to save only that dataset's episodes.
- **Recover from a job failure:** submit the same command again with the same run id.

### Flags

Each flag has an environment variable that is used when the flag is not given.

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `--trajectory-store-run-id` | `RL_BLOCKS_RUN_ID` | Required | The store run id. Keep it the same when you resubmit a job |
| `--trajectory-store-address` | `RL_BLOCKS_TRAJECTORY_STORE` | `trajectory-store.rl-blocks.svc:9090` | Address of the store |
| `--trajectory-store-write-mode` | `RL_BLOCKS_MILES_WRITE_MODE` | `sync` | `sync` saves a turn before its reply returns to the agent. `async` queues it to a background writer |
| `--trajectory-store-session-workers` | `RL_BLOCKS_MILES_SESSION_WORKERS` | The number of Miles session servers | Number of session processes the adapter starts |
| `--trajectory-store-session-port` | `RL_BLOCKS_MILES_SESSION_PORT` | Free ports | Base port of the adapter's session processes. Process `i` listens on this port plus `i` |
| `--trajectory-store-metrics-dir` | `RL_BLOCKS_MILES_METRICS_DIR` | Off | Directory for one JSON-lines file per process with the timing of every store call |

Environment only:

| Variable | Default | Meaning |
|---|---|---|
| `RL_BLOCKS_MILES_JOB_ATTEMPT` | A new name per rollout process | Name of this job attempt. It must differ between a job and its resubmission |
| `RL_BLOCKS_MILES_RPC_TIMEOUT_S` | `10` | Time limit of one store call |
| `RL_BLOCKS_MILES_READ_TIMEOUT_S` | `60` | Time limit for reading a whole trajectory back when a session is rebuilt |
| `RL_BLOCKS_MILES_DIGEST` | Off | Set to `1` to log a digest of each session's tokens with every turn. Used to check rebuilt sessions |

A run that names both Miles' agentic generate function and the adapter's in one `--rollout-data-yaml-config` cannot use the `--trajectory-store-*` flags, because Miles lets two functions share all of their flags or none. Use the environment variables there.

### Install

The adapter and the store client are plain Python. They need `grpcio>=1.74`, `protobuf>=6.31.1` and `orjson`, which a current Miles image already has.

1. Install the Trajectory Store. See [trajectory-store.md](trajectory-store.md).
2. Make both packages importable in the process that runs Miles' rollout. Either install them into the image:

   ```bash
   pip install ./python ./integrations/miles
   ```

   or put `python/` and `integrations/miles/` of a checkout on `PYTHONPATH`.

The session processes are children of the rollout process and import what it imports.

## Processes

| Process | Started by | When it dies |
|---|---|---|
| Rollout process, which runs the generate function | Miles | The job fails, as in stock Miles. Resubmit it |
| The adapter's session processes | The generate function, on the first training episode. They are children of the rollout process | The adapter starts the process again on the same port, more slowly when it dies at once. A process that is alive but answers no health check for 60 seconds is killed and started again |
| Miles' own session servers | Miles, because `--use-session-server` is set | As in stock Miles. They serve evaluation episodes only |

This is the same on Miles' Ray backend and on its Kubernetes backend: the session processes live wherever the rollout process lives.

- **Addresses:** a session process binds `--session-server-ip`, or the node's address. Agents outside the cluster reach it on `--session-server-external-host` or the node's `MILES_NODE_EXTERNAL_IP`, as for Miles' own session servers. The ports are the adapter's own.
- **One rollout process per job:** each rollout process is a job attempt of its own. A job that ran the generate function in several processes at once would have each cancel the others' episodes.
- **Agent URLs:** the base URL an agent function receives is `http://<host>:<port>/ep/<trajectory id>/sessions/<session id>`. Treat it as opaque, as Miles asks.
- **Instance ids:** the adapter's processes report the instance ids of Miles' own session servers, so an agent integration that acts on those ids still matches.

## What works, and what is lost against Miles' own agentic path

The episode runs in Miles' code. These work as in a vanilla run: the chat completions endpoint and its fake streaming, the Anthropic Messages endpoint, the TITO families and templates (`--tito-model`), message matchers, one-step rollback, truncated continuation, stop token replacement, routing keys to the router, retries of a lost model call, sample assembly and `--max-seq-len` truncation, weight version spans, the TITO mismatch metric, `--custom-agent-function-mode`, the agent's `preflight` and `abort` hooks, per-dataset agent functions, and evaluation.

What is lost or different:

| Area | With the adapter |
|---|---|
| Session server v2 (`--use-session-server v2`) | Not supported. The adapter turns itself off for the run and logs an error. Episodes run on Miles' own path and are not saved |
| `--use-output-store` | Turns are saved. A session is not rebuilt after its process dies, and no episode is reused after a restart |
| Routing replay (R3), top-k log-probs, sampling masks | Turns are saved and sessions are rebuilt. The training sample holds arrays that JSON cannot carry, so no episode is reused after a restart |
| Routing replay forcing | The count of refused turns is not saved. A rebuilt session starts with none |
| Engine affinity after a rebuild | A rebuilt session has a new id inside Miles, which is its routing key. Its later model calls may reach another engine and miss the prefix cache once |
| Where sessions run | All of the adapter's session processes run on the node of the rollout process. Miles can spread its own session servers over nodes |
| Miles' own session servers | They still start and stay idle, each with a tokenizer in memory |
| Sample collection during an outage | An episode whose samples are collected in the seconds while its session process is down is aborted by Miles. Its turns are stored |
| Fully async rollout | Supported with the v1 session server. Episodes that span a weight update are saved and rebuilt but are not reused after a restart |
| Reward | A reward that Miles computes after generation is not known when the trajectory is finished. The store then holds the reward the agent returned in its metadata, if any. A reused sample goes through Miles' reward step again |
| A turn that Miles' checkpoint and the call before disagree on | Each turn stores its prompt against the prompt and reply of the call before. If Miles' own token checkpoint ever differs from that, the session process logs it and counts `sequence_mismatch` |
| Agents with a short retry budget | A session process is back after it has loaded Miles and the tokenizer, which takes seconds to tens of seconds. An agent harness that does not retry a failed model call for that long fails its episode |
| Sandboxes | Not snapshotted or restored. An episode whose sandbox or agent process is lost is not recovered |

Do not run two jobs with the same run id at the same time.

## Hook mode

Hook mode is a second way to attach the same store logic. It needs a Miles that carries the session persistence hook: the setting `--session-persistence-path` and the module `miles/rollout/session/persistence.py`. **The hook is not in upstream Miles.** On a Miles without it the flag does not exist, and the mode above is the one to use.

With the hook, Miles' own session servers and Miles' own agentic generate function call a backend that the flag names. The adapter's generate function and its session processes are not used.

```bash
export RL_BLOCKS_RUN_ID=my-run
export RL_BLOCKS_TRAJECTORY_STORE=trajectory-store.rl-blocks.svc:9090

python3 train.py ... \
  --custom-generate-function-path miles.rollout.generate_hub.agentic_tool_call.generate \
  --custom-agent-function-path    my_agent.run \
  --use-session-server \
  --session-persistence-path      rl_blocks_miles.hook.make_persistence
```

- **On:** add `--session-persistence-path` and set the run id and the store address in the environment of every Miles process. Every other flag stays as in a vanilla run.
- **Off:** drop the flag.
- **Settings:** the environment variables of the tables above. The `--trajectory-store-*` flags belong to the adapter's generate function and do not exist in this mode.

| Hook call | Process | What the backend does |
|---|---|---|
| `on_create` | Session server | Opens the trajectory. The trajectory id is the Miles session id |
| `on_commit` | Session server | Saves the turn. Tells Miles to stop serving the session when the trajectory has another writer or is finished |
| `before_collect` | Session server | Sends what is queued and drops a turn that was rolled back |
| `on_delete` | Session server | Forgets the session. It is not restored again |
| `restore` | Session server | Rebuilds a session that the process does not hold from its stored turns |
| `on_rollout_start` | Rollout process | Takes the weight version the engines serve |
| `find_result` | Rollout process | Returns the stored sample of an episode that an earlier attempt finished, by the reuse rule above. Never for evaluation |
| `on_episode_start` | Rollout process | Registers the trajectory with the sample's key, task, group and attempt |
| `on_episode_end` | Rollout process | Finishes the trajectory with the status, the reward and the sample |

What differs from the mode above:

| Area | Hook mode |
|---|---|
| Miles | Needs the hook. Tested on Miles `c6facb7` with the hook's source files laid over it |
| Dependencies on Miles internals | `generate-input`, `instance-url`, `session-config`, `session-app` and `session-routes` are not used. `session-state` and `session-replay` are, plus `session-constructor` and `persistence-hook`, which `miles_seam.py` lists |
| A session server that dies | **Nothing starts it again on Miles' Ray backend.** Miles starts its session servers itself and does not relaunch one, and the adapter cannot do it without wrapping Miles' launch, which this mode does not do. The sessions of a dead server are restored only if something brings a session server back on the same address: on Miles' Kubernetes backend the cluster restarts the pod. Without that, the episodes of a dead server fail as in stock Miles, and the restart reuse below still works |
| Restart reuse | As above. The weight version comes from Miles through `on_rollout_start`, not from the router, so `router-endpoints` is not used either. Under Miles' legacy rollout interface that call is not made, and nothing is reused |
| Where a turn is written | On the session server's event loop, as the hook calls the backend there. In `sync` mode one store call per model call runs on that loop. `async` mode moves it to a background thread |
| Session id after a restore | Unchanged, so the routing key and the engine affinity are kept |
| An episode that is cancelled | Miles reports no end for it. Its trajectory stays unfinished until the next job attempt cancels it. A trajectory of a session whose episode never got registered carries no job attempt and is never cancelled |
| An agent left over from a dead attempt | A session server does not know the job attempt. It restores such a session until the new attempt has cancelled its trajectory |
| Evaluation | Not saved and never reused |
| Session processes, idle Miles session servers, the `/ep/` URL prefix | None of these exist in this mode |

## Supported Miles versions

| Miles commit | Image | How it is tested |
|---|---|---|
| `c6facb7` (2026-12-07) | `radixark/miles@sha256:0a4f213404d40b0e1e3a4ab9622df644db252ae40eae0da8ac0bfc5b18939613` | `make miles-test` runs on this image by default. It is pinned in `hack/versions.env` |
| `28dac25` (2026-11-17) | `radixark/miles@sha256:0490e03a28ccd6855992bf17e0a9ccf006d05f282cb74d8729e4de22d285cfbe` | Run by hand on 2026-12-11, with `MILES_IMAGE_OVERRIDE` |
| `3809ad6` (2026-12-10) | `radixark/miles@sha256:9d5988d969884aa02fe5ccf772e2a8c5e6779e6312a90ee1ae37fe92cf7a64e1` | Run by hand on 2026-12-11, with `MILES_IMAGE_OVERRIDE` |

To test another Miles image:

```bash
MILES_IMAGE_OVERRIDE=radixark/miles:dev make miles-test
```

Miles does not promise the parts of its code that the adapter uses, nor do the engines promise the fields of their replies. Every such use is in one module, [`miles_seam.py`](../integrations/miles/rl_blocks_miles/miles_seam.py), which lists them:

| Dependency | What the adapter relies on |
|---|---|
| `generate-input` | Miles' agentic generate function reads the session server instances from `input.args`. The adapter passes a copy of the input with a read-only view of the args that names one instance of its own |
| `instance-url` | A session server instance address is a plain string, and Miles builds session URLs by appending to it. The adapter appends `/ep/<trajectory id>` |
| `session-config` | `compute_session_server_config` accepts the args that a generate function receives |
| `session-app` | `SessionServer(config)` keeps its app in `.app` and its core in the protected attribute `._core` |
| `session-routes` | The paths of the session routes and the shape of the create reply |
| `session-state` | The fields of a v1 session and of a session record that the adapter reads |
| `engine-reply` | Where a session record keeps the prompt token ids, the generated tokens with their log-probs, and the weight version |
| `router-endpoints` | The router's `/workers` and an engine's `/model_info` or `/get_weight_version` |
| `wrapper-mark` | The attributes Miles reads on a generate function that wraps its agentic one |
| `sample-fields` | The fields and methods of a Miles sample that are read, and the fields of a generate input and output |
| `session-replay` | A turn is committed to a session with `update_pretokenized_state` and `append_record`, and a large `max_trim_tokens` switches the prefix check of the first off |

With another Miles version, run `make miles-test` on it first, as above. The contract test names the dependency that changed. Tests also check that no other module of the adapter imports Miles, names these fields and routes, or reads an attribute that only a Miles object has. They cannot see a name that Miles shares with plain Python or with the store's messages, such as `index` or `status`.

A session process also logs every dependency it finds broken when it starts.

## When the store fails

The adapter never fails a model call, an episode or the run because of the store, or because of an error in its own code. Errors are logged and counted in the metrics file.

| Situation | What happens |
|---|---|
| The adapter cannot start: no run id, session processes that do not come up, an unsupported session server version | It logs an error once and turns itself off for the run. Episodes run on Miles' own path and are not saved |
| A turn write fails | The turn stays queued on its session. It goes out with the next turn, or when the session's samples are collected. Store calls pause for 2 seconds after a failure, and for 30 seconds after a call that timed out. A session with more than 256 turns queued is no longer saved |
| The store rejects a turn for good, for example because it is larger than the store's limit for one turn | The session stops writing and keeps serving. Its episode is trained as usual. After a session process restart it cannot be rebuilt past that turn |
| A write is rejected with `ABORTED` or `FAILED_PRECONDITION` | Another writer opened the trajectory, or its owner finished it. The session stops writing and the process stops serving it |
| A write is rejected with `OUT_OF_RANGE` | The stored record is not where the session is. The adapter truncates it and writes every turn again from the session in memory, once |
| A sample's lookup in the store fails | That sample is generated. After a failed call the store is left alone for 2 seconds, and for 30 seconds after a call that timed out, so an outage costs an episode one wait and not one per call |
| Register or finish fails | The episode is trained as usual. It cannot be reused after a restart |
| A session must be rebuilt while the store is down | It is not rebuilt. The agent gets "session not found" and the episode fails as in stock Miles |
| A sample holds a value that JSON cannot carry back unchanged, or is larger than the store's limit for extra data | The trajectory is finished without the sample. The episode is trained as usual and is generated again after a restart |

### Write mode

| Mode | What a session process crash can lose |
|---|---|
| `sync` | Nothing the agent has seen, as long as the store accepted the writes. A turn whose write failed is queued, and is lost if the process crashes before it is written |
| `async` | The turns still queued. While the store is unreachable the queue grows, and turns still queued 10 seconds after the episode ends are not stored |

A rebuilt session that is behind its agent sees the agent's later messages as new history, and Miles decides whether it accepts them. Use `async` only if the time of one store call per model call matters more than that guarantee.

## Store limits

The store's specification sets limits, and a request beyond one fails with `RESOURCE_EXHAUSTED`.

| Limit | What the adapter does |
|---|---|
| Names of at most 256 bytes without NUL characters | The model name, the policy version and the task id are cut to 256 bytes and NUL characters are removed. The exact model name and policy version stay in `extra["miles.turn"]`. The exact task id stays in the metadata of the stored sample, when the episode has one |
| Outcome of at most 4096 bytes | The agent's exit status is cut to 4096 bytes |
| Size of one turn | A larger turn is rejected. The session stops writing, see above. A stored turn holds its new messages about three times: as steps, and inside the request and response record that Miles needs back |
| Size of a trajectory's details | A larger sample is not stored. The trajectory is finished without it |
| No number that JSON cannot hold | A missing or infinite log-prob is stored as 0.0 in the step and exactly in `extra["miles.turn"]`. Tool call arguments that are not a JSON object of finite numbers are stored as text |

## Tests

```bash
make image
make miles-unit
make miles-test
```

Both need only `make` and Docker. They start the store image and run the tests in `integrations/miles/tests`.

| Target | Where | What runs |
|---|---|---|
| `make miles-unit` | A plain Python image, the in-memory backend. Part of `make ci` | The turn mapping, the turn writer, the episode owner, the wrapper and the supervisor, on stand-ins for Miles' classes. The tests that need Miles are skipped |
| `make miles-test` | The Miles image pinned by digest in `hack/versions.env`, PostgreSQL. Not part of `make ci`: the image is tens of gigabytes | Every test. With a fake engine, no GPU and no inference engine, the tests run whole episodes through Miles' real argument parser, generate state, agentic generate function and session server code, kill a session process in the middle of an episode, resubmit a job, and check the contract with Miles' internals |

The tests of hook mode run in `make miles-test` too. They are skipped on a Miles without the hook. `MILES_OVERLAY=<directory> make miles-test` copies the source files of a Miles with the hook over the Miles of the test container and runs them.

`make miles-test` downloads the tokenizer files of a small public model, at the revision pinned in `hack/versions.env`. Run it for every change under `integrations/miles`.
