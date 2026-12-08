# Miles adapter

The Miles adapter connects [Miles](https://github.com/radixark/miles) to the [Trajectory Store](trajectory-store.md). Every model call of every episode is saved as it completes. When a part of the rollout path fails, the saved turns let the run continue or restart without repeating finished work.

The adapter is a Python package, `rl_blocks_miles`, in [`integrations/miles`](../integrations/miles). It needs no change to Miles source. It attaches through three Miles flags and a small shim that loads when Python starts.

## What it does

Miles runs agent episodes through a session server. The agent sends each model call to its session. The session server keeps the tokens and log-probs of the episode in memory until the episode ends. The rollout manager dispatches episodes and collects the finished samples.

The adapter gives each of these two components its role in the store.

| Miles component | Store role | What the adapter does |
|---|---|---|
| Session server | Turn writer | Opens a trajectory when a session is created. Appends one turn after each model call. Sends anything still queued before the session's samples are collected. Rebuilds a session from the store when a restarted server is asked for a session it does not know |
| Rollout manager | Episode owner | Looks up each sample by a stable key before it dispatches it. Reuses finished episodes, reading the stored sample of each one it reuses. Registers each episode with its task and group. Finishes each episode with its status, reward and training sample |

The trajectory id is the Miles session id. An episode that Miles gives up before it has a session is recorded as `<sample key>_a<attempt>`. The sample key is `ep_r<rollout step>_g<group index>_s<sample index>`. Miles draws the same samples under the same indexes when a restarted job repeats a step, so the key names the same sample after a restart.

### What one turn holds

| Turn field | Content |
|---|---|
| `input_messages`, `output` | The messages the agent added since the previous call, and the model's reply |
| `tokens` | The prompt tokens after the prefix shared with the previous turn, the generated tokens and their log-probs |
| `policy_version` | The weight version the engine reported in its reply |
| `usage`, `model` | Token counts, latency and model name |
| `extra["miles.turn"]` | What else Miles needs to rebuild the session: its stored messages and the request and response record |
| `extra["miles.logprobs"]` | The log-probs as 64-bit floats, so that a rebuilt session is exact |

## Which failures it recovers

| Failure | Stock Miles | With the adapter |
|---|---|---|
| A session server process dies | The server is not relaunched. Its episodes fail and their groups are dropped and sampled again | A supervisor relaunches the server on the same port. The first call for each of its sessions rebuilds the session from the store. The episodes continue from their last saved turn |
| The training job or its driver crashes | The job fails. A restart repeats every step since the last checkpoint | Resubmit the job with the same run id. Episodes that finished under the current weights come back from the store. Nothing is generated for them |
| The rollout manager dies | The job fails. Same as above | Same as above. Finished episodes of the interrupted step are reused one by one. Only the unfinished ones are generated again |

Measured results are in the section [Measured results](#measured-results).

### When a finished episode is reused

All of these must hold.

- The stored status is `COMPLETED` or `TRUNCATED` and the training sample was stored with it.
- The store holds the episode's turns, and every stored turn was generated under the policy version that the engines serve now.
- The episode comes from the current job attempt, or the engines still serve the version this job attempt started with. Weights that were trained again after a restart carry the same version number, but they are not guaranteed to be identical.
- The stored task id equals the task id of the sample, when both are set.

The store's summary carries the first and the last policy version of an episode and a flag for mixed versions. The adapter reads those. A sample is stored only if it reads back from JSON with the same values and types. An episode that fails one of the conditions is dispatched again. The store then holds more than one trajectory for its sample key.

### One case where a rebuilt session is not trained

If a session was rebuilt after a restart and its turns were generated under more than one policy version, the session server returns no samples for it. Miles treats the episode as aborted. A session that was never rebuilt is not affected.

If the generate function raises or is cancelled, the adapter finishes the episode's trajectory as `INFRA_FAILED` or `CANCELLED`.

### What a restarted job does with unfinished episodes

On its first rollout step, a job finishes every trajectory that an earlier attempt of the same run left unfinished as `CANCELLED`. The first finish of a trajectory wins, so a late result from the dead attempt does not replace it. A session server refuses a cancelled session, so an agent left over from the dead attempt stops at its next model call.

## What it does not do

- It does not snapshot or restore sandboxes. An episode whose sandbox or agent process is lost is not recovered.
- It does not reattach to agents that outlive a dead job. Their episodes are generated again from the task prompt.
- It does not hand complete groups to the trainer.
- It supports Miles' v1 session server (`--use-session-server`). The v2 session server is not supported. It wraps internal classes of Miles and is tested with Miles commit 28dac25.
- Do not run two jobs with the same run id at the same time.
- An episode is stored for reuse only if its generate function returns exactly one sample, which is what Miles' v1 session server does.

## Install

The adapter and the store client are plain Python. They need `grpcio>=1.74` and `protobuf>=6.31.1`, which a current Miles image already has.

1. Install the Trajectory Store. See [trajectory-store.md](trajectory-store.md).
2. Make both packages importable on every node that runs Miles. Either install them into the image:

   ```bash
   pip install ./python ./integrations/miles
   ```

   or copy `python/` and `integrations/miles/` to a volume that every node mounts.
3. Put the shim directory first on `PYTHONPATH` for the Miles job. With pip, it is `integrations/miles/sitecustomize` from a checkout. With a copy on a volume:

   ```bash
   export PYTHONPATH=$D/integrations/miles/sitecustomize:$D/integrations/miles:$D/python:$PYTHONPATH
   ```

4. Set the environment variables and add the flags below.

With Ray, set `PYTHONPATH` and the variables in the job's runtime environment, so that every Miles process gets them.

## Flags

| Miles flag | Value | Why |
|---|---|---|
| `--use-session-server` | (as the recipe sets it) | Turns are written by the session server |
| `--rollout-function-path` | `rl_blocks_miles.rollout.RolloutFn` | The episode owner. It wraps the rollout function the recipe would use |
| `--custom-agent-function-path` | `rl_blocks_miles.agent.run` | Registers each episode with the store when its session exists, then calls the recipe's agent function |

All other flags stay as the recipe has them.

## Environment variables

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `RL_BLOCKS_RUN_ID` | yes | | The store run id. Keep it the same when you resubmit a job |
| `RL_BLOCKS_TRAJECTORY_STORE` | no | `trajectory-store.rl-blocks.svc:9090` | Address of the store |
| `RL_BLOCKS_MILES_SESSION` | yes | | Set to `1` to attach the turn writer to session server processes |
| `RL_BLOCKS_MILES_SESSION_RESTART` | no | off | Set to `1` to relaunch a session server that exits |
| `RL_BLOCKS_MILES_AGENT_FUNCTION` | yes | | The recipe's own agent function, for example `swe_agent_function.run` |
| `RL_BLOCKS_MILES_BASE_ROLLOUT_FN` | no | the recipe's `generate.RolloutFn` when importable, else Miles' default | The rollout function class to wrap |
| `RL_BLOCKS_MILES_WRITE_MODE` | no | `sync` | `sync` saves the turn before the reply returns to the agent. `async` queues it to a background writer |
| `RL_BLOCKS_MILES_JOB_ATTEMPT` | no | the Ray job id plus a random suffix | Name of this job attempt. It must differ between a job and its resubmission |
| `RL_BLOCKS_MILES_CANCEL_ORPHANS` | no | `1` | Set to `0` to leave the unfinished trajectories of earlier attempts alone |
| `RL_BLOCKS_MILES_METRICS_DIR` | no | off | Directory for one JSON-lines file per process with the timing of every store call |
| `RL_BLOCKS_MILES_RPC_TIMEOUT_S` | no | `10` | Time limit of one store call |
| `RL_BLOCKS_MILES_READ_TIMEOUT_S` | no | `60` | Time limit for reading a whole trajectory back when a session is rebuilt |
| `RL_BLOCKS_MILES_DIGEST` | no | off | Set to `1` to log a digest of each session's tokens with every turn. Used to check rebuilt sessions |

## Example: the SWE recipe

`examples/swe-agent-harbor-docker` with the adapter. `$D` holds a copy of this repository.

```bash
export PYTHONPATH=$D/integrations/miles/sitecustomize:$D/integrations/miles:$D/python:$PYTHONPATH
export RL_BLOCKS_RUN_ID=my-run
export RL_BLOCKS_MILES_SESSION=1
export RL_BLOCKS_MILES_SESSION_RESTART=1
export RL_BLOCKS_MILES_AGENT_FUNCTION=swe_agent_function.run

python3 train.py ... \
  --custom-generate-function-path miles.rollout.generate_hub.agentic_tool_call.generate \
  --use-session-server \
  --rollout-function-path rl_blocks_miles.rollout.RolloutFn \
  --custom-agent-function-path rl_blocks_miles.agent.run
```

To recover from a job failure, submit the same command again with the same `RL_BLOCKS_RUN_ID`.

## How it attaches

Miles has plug-in flags for the rollout function and the agent function. The adapter uses them as they are.

Miles has no plug-in point inside the session server. The session server is a separate process, started as `python -m miles.rollout.session.server`. The shim is a `sitecustomize` module, which Python imports at start. In any other process it does nothing. In a session server process it wraps five methods of Miles' session classes: create a session, look up a session, commit a turn, delete a session and collect samples. With `RL_BLOCKS_MILES_SESSION_RESTART=1` the process first becomes a supervisor that runs the real server as a child and starts it again when it exits.

## When the store fails

In sync mode the store calls run on the session server's event loop. A call that fails fast costs under 2 ms. A store that does not answer holds the server for the call's time limit (`RL_BLOCKS_MILES_RPC_TIMEOUT_S`), after which the adapter leaves the store alone for 30 seconds. Rebuilding a session after a restart reads its whole trajectory on that loop too.

The adapter never fails a model call or an episode because of the store.

| Situation | What happens |
|---|---|
| A turn write fails | The turn stays queued on its session. It goes out with the next turn, or when the session's samples are collected. Store calls pause for 2 seconds after a failure so that an outage does not slow every turn. A session with more than 256 turns queued is no longer saved |
| The store rejects a turn for good, for example with `RESOURCE_EXHAUSTED` because it is larger than the store's limit for one turn | The session stops writing and keeps serving. Its episode is trained as usual. After a session server restart it cannot be rebuilt past that turn |
| A write is rejected with `ABORTED` or `FAILED_PRECONDITION` | Another writer opened the trajectory (`ABORTED`), or its owner finished it (`FAILED_PRECONDITION`). The session stops writing and the server stops serving it |
| A write is rejected with `OUT_OF_RANGE` | The stored record is not where the session is. The adapter truncates it and writes every turn again from the session in memory, with the session's next turn or when its samples are collected |
| A lookup before dispatch fails | The episode is generated as if the store were empty |
| Register or finish fails | The episode is trained as usual. It cannot be reused after a restart |
| A sample holds a value that JSON cannot carry back unchanged, or is larger than the store's limit for extra data | The trajectory is finished without the sample. The episode is trained as usual and is generated again after a restart |

## Write mode: why sync is the default

The cost that the adapter adds to each model call was measured on the session server, on real runs of the SWE recipe.

| Mode | Added to each model call | What a session server crash can lose |
|---|---|---|
| `sync` | p50 3.6 ms, p90 4.7 ms, p99 9.7 ms (6,185 turns). Of that, building the turn takes p50 0.5 ms and the store call p50 3.1 ms | Nothing the agent has seen, as long as the store accepted the writes. A turn whose write failed is queued, and is lost if the server crashes before it is written |
| `async` | p50 1.1 ms, p99 1.9 ms in the one async run (3,106 turns). The store call, p50 3.1 ms, runs on the background thread | The turns still queued. While the store is unreachable the queue grows, and turns still queued 10 seconds after the episode ends are not stored |

A model call in these runs takes p50 840 ms. In sync mode the store added 25 seconds in total to 9,140 seconds of model calls, which is 0.3 percent. That cost means a rebuilt session does not miss a turn the agent already acted on, unless the store was failing at that moment, so sync is the default. A rebuilt session that is behind its agent sees the agent's later messages as new history, and Miles decides whether it accepts them. Use async only if a few milliseconds per call matter more than that guarantee.

## Measured results

Miles' SWE recipe on Kubernetes: Qwen3-4B, 32 episodes per step, 2 steps, agents in gVisor sandboxes. Each case ran once with stock Miles and once with the adapter, on the same nodes with the same settings and the same injected failure.

| Case | Stock Miles | With the adapter |
|---|---|---|
| No failure | Job succeeded. 32 of 32 episodes trained in both steps | Job succeeded. 32 of 32 trained in both steps. All 64 episodes and their 6,010 turns were read back from the store |
| Session server killed in step 2 | The server never came back. Its 4 episodes failed after about 280 seconds. Miles dropped 3 of the 4 groups and dispatched 32 new episodes | The server was back after 11 seconds. Its 4 sessions were rebuilt with the same tokens and went on. No episode was dispatched again |
| Driver killed in step 2, job resubmitted | The new job generated both steps again. Step 1 took 2,405 seconds | Step 1 came back from the store in 2.4 seconds, with the same 32 samples. Only step 2 was generated again |
| Rollout manager killed in step 1, job resubmitted | The new job generated all 32 episodes of the step again | The 8 episodes that had finished were reused. The other 24 were generated again |

Two things to know when reading step times. A step waits for its slowest episode, and in these runs steps without any failure took between 577 and 2,405 seconds. A single pair of runs therefore cannot show a time difference smaller than that spread. The counts in the table do not depend on it.

During one adapter run the node that hosted the store was replaced, and store calls failed for about 97 seconds. No model call failed. The 12 turns committed in that time stayed queued and were written with the next turn when the store came back.

## Store limits

The store's specification sets limits, and a request beyond one fails with `RESOURCE_EXHAUSTED`. This is how the adapter stays inside them.

| Limit | What the adapter does |
|---|---|
| Label values of at most 256 bytes | A session's creation settings are spread over up to 8 labels. A session whose settings need more is not saved |
| Names of at most 256 bytes without NUL characters | The model name, the policy version and the task id are cut to 256 bytes and NUL characters are removed. The exact model name and policy version stay in the turn's `extra` |
| Outcome of at most 4096 bytes | The agent's exit status is cut to 4096 bytes |
| Size of one turn | A larger turn is rejected. The session stops writing, see above. A stored turn holds its new messages about three times (as messages, and inside the request and response record that Miles needs back), so a turn with about 5 MiB of new content reaches a 16 MiB limit |
| Size of a trajectory's `extra` | A larger sample is not stored. The trajectory is finished without it |
| Size of one response | Lookups by sample key ask for summaries without `extra`. The sample of an episode is read alone, when the episode is reused |

## Tests

```bash
make image
make miles-test
```

`make miles-test` needs only `make` and Docker. It starts the store image on its in-memory backend and runs the tests in `integrations/miles/tests` against it. `make ci` runs it too.

Two tests run the adapter on Miles' real classes. They are skipped where Miles is not installed, which includes `make miles-test`. To include them, run the same tests inside a Miles install, with `TRAJECTORY_STORE_TARGET` set to the address of a store:

```bash
cd integrations/miles
TRAJECTORY_STORE_TARGET=trajectory-store.rl-blocks.svc:9090 python -m pytest tests
```
