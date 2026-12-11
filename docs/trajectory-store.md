# Trajectory Store

The Trajectory Store is a durable record of agent episodes, saved one model call at a time. An RL framework writes each model call of an episode to it as the call completes. When a component fails, the episode's history is still there: a restarted process reads it back and continues, and a restarted training job finds the episodes that already finished.

The record follows the Agent Trajectory Interchange Format (ATIF) of the Harbor project. The Go and Python clients map any stored trajectory to an ATIF document, so tools that read ATIF read what the store holds.

This page is the user guide for the implementation in this repository. The rules of the interface are in other documents:

| Document | What it holds |
|---|---|
| [Specification](../blocks/trajectory-store/SPEC.md) | The terms, every call, every rule, the error codes, the limits and what a retry does |
| [`trajectory_store.proto`](../proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto) | The calls and messages, field by field |
| [Implementing guide](../blocks/trajectory-store/IMPLEMENTING.md) | How to build your own implementation, and the conformance suite |
| [What a block is](blocks.md) | How the interface, the spec, the suite and the implementations relate |

## What this repository ships

One server, `trajectory-store`, built from two parts: a server core that applies the rules of the specification, and a backend that stores the data.

| Backend | Keeps data in | Conformance profile | Use it for |
|---|---|---|---|
| `postgres` | PostgreSQL | durable | Training runs |
| `memory` | The server process | core | Tests and trying things out. A restart loses everything |

The server holds no state of its own with the `postgres` backend, so it can be restarted or replaced at any time.

## How one GRPO step uses it

Training step 7 samples 8 episodes for each of 4 prompts: 32 episodes in 4 groups. A rollout manager starts the episodes, and a session server sees every model call.

1. **Check.** The rollout manager computes its 32 sample keys, `r7_g12_s0` through `r7_g15_s7`, and calls `GetSummaries` for finished trajectories. On a first attempt all 32 come back missing.
2. **Register.** As it starts each episode, the rollout manager calls `RegisterTrajectory` with the trajectory id, sample key, task and group.
3. **Open.** The session server calls `OpenTrajectory` for the episode and receives a write token.
4. **Turns.** After each model call the session server calls `AppendTurn` with one turn. The next section shows what a turn holds.
5. **Finish.** When the episode is scored, the rollout manager calls `FinishTrajectory` with the status, the total reward and, if it wants, extra data.
6. **Metrics.** After the trainer has used the episode, it calls `UpdateMetrics` with values it computed, such as the advantage. This also works on a finished trajectory.

When something fails:

| Failure | Calls |
|---|---|
| The session server restarts | The new process calls `OpenTrajectory`, sees how many turns are stored, and calls `GetTrajectory` to rebuild the session. If the old process is still alive, its writes are rejected |
| An agent restored from a sandbox snapshot repeats or changes its recent turns | The session server answers repeated turns from `GetTrajectory`, and calls `TruncateTrajectory` at the first turn that differs |
| The training job restarts | The rollout manager computes the same sample keys and calls `GetSummaries` with a status filter. It reuses the episodes that finished entirely under the current policy version, which the policy version fields of each summary show |
| An episode cannot be recovered | The rollout manager calls `FinishTrajectory` with `INFRA_FAILED`, and keeps it out of training |

## What a turn holds

A turn is what one `AppendTurn` call stores. Its content is ATIF steps. The session server sees model calls, not the agent's own steps, so it builds each turn from what one model call added to the conversation.

Take an agent that is asked to fix a test, calls a tool, and then answers:

| Model call | Input the call added | Reply | The turn |
|---|---|---|---|
| 1 | The system prompt and the task | A tool call `run_tests`, id `c1` | A `SYSTEM` step, a `USER` step, and an `AGENT` step with the tool call |
| 2 | The output of `c1` | The final answer | One result for `c1`, and an `AGENT` step with the answer |

Each `AGENT` step carries the reply, its `metrics` (token counts, generated token ids, log-probabilities) and its `policy_version`. `prompt_prefix_len` and `prompt_suffix_token_ids` hold the input of the call without repeating the history: how many tokens it shares with the call before, and the tokens after them.

The output of a tool arrives one model call after the reply that asked for it. ATIF keeps it with that reply, in the step's `observation`. The turn of call 2 therefore carries it as a result, and the ATIF mapping writes it into the step of call 1:

| Step of the ATIF document | Source | Holds |
|---|---|---|
| 1 | `system` | The system prompt |
| 2 | `user` | The task |
| 3 | `agent` | The tool call `c1`, and the observation with the output of `c1` |
| 4 | `agent` | The final answer |

Fields that ATIF does not have, such as `policy_version`, the reward of a step and the trajectory's status, are in the `rl_blocks` object of the `extra` object beside them. The mapping also rebuilds the full `prompt_token_ids` of every agent step, so a tool that trains from ATIF token ids needs nothing else. The [specification](../blocks/trajectory-store/SPEC.md#atif-mapping) lists every field.

The mapping runs in the client, on what `GetTrajectory` returns:

| Client | Call |
|---|---|
| Go | `atif.Marshal(summary, turns)` in `github.com/gke-labs/rl-blocks/api/trajectorystore/atif`. `atif.Validate` checks that a document is valid ATIF v1.8 |
| Python | `atif.to_atif(summary, turns)` in `rl_blocks.trajectory_store` |

## Install on Kubernetes

Build the image from the repository root and push it to a registry your cluster can pull from:

```bash
make image IMAGE=REGISTRY/trajectory-store:TAG
docker push REGISTRY/trajectory-store:TAG
```

Create the namespace and the Secret that holds the database password and URL:

```bash
kubectl apply -f deploy/trajectory-store/namespace.yaml
PASSWORD=$(openssl rand -hex 16)
kubectl -n rl-blocks create secret generic trajectory-store-postgres \
  --from-literal=password="$PASSWORD" \
  --from-literal=url="postgres://trajectory_store:$PASSWORD@trajectory-store-postgres:5432/trajectory_store"
```

Install PostgreSQL and the store. Set the image in `trajectory-store.yaml` first.

```bash
kubectl apply -f deploy/trajectory-store/postgres.yaml
kubectl apply -f deploy/trajectory-store/trajectory-store.yaml
kubectl -n rl-blocks rollout status deployment/trajectory-store
```

Callers connect to `trajectory-store.rl-blocks.svc:9090`.

To use a PostgreSQL you already run, skip `postgres.yaml` and put its connection URL in the `url` key of the Secret. The store creates its tables when it starts, in a schema of its own, so it can share a database with other software.

There are no migrations yet. The store records the version of its tables in the schema. A store that finds tables of another version, tables without a version, or a version without all of its tables does not start: it exits with an error that says the tables are from another version of the store.

**Upgrading to a build with another interface or other tables.** The interface is an alpha version and changes in place, and a build does not read data that a build with other tables stored. It refuses to start with that error, and nothing is migrated. An upgrade takes these steps, in this order:

1. Stop every replica of the old build. The table version is checked only when a store starts, so an old replica that is still running would write old data into new tables.
2. Reset the data, in one of two ways:
   - Drop the schema, which deletes its trajectories: `DROP SCHEMA rl_blocks CASCADE`, with the name that `--postgres-schema` gives. The store creates the tables again when it starts.
   - Set `--postgres-schema` to a new name, which leaves the old data where it is.
3. Start the new build.
4. Deploy callers that are built against the new interface, together with the store. A caller built against another version of an alpha interface is not refused: its messages are read as the wrong fields. Regenerate clients from the proto file of the build you run.

The table version is 2. Tables of any other version, and tables without a version, need the reset.

## Check an install

The image carries the conformance suite as `/trajectory-store-conformance`. It checks, against the running store, every requirement that the specification marks as checked, and prints the result for each. Its last line names the requirements it did not check. It leaves its test data in the store, under run ids that start with the `--run-id` you give.

Run its two phases with a restart of the store in between. This also confirms that nothing is lost across the restart. For a stricter check, delete the store's pod without a grace period and restart PostgreSQL as well:

```bash
kubectl -n rl-blocks run conformance-write --rm -i --restart=Never --image=REGISTRY/trajectory-store:TAG \
  --command -- /trajectory-store-conformance --target trajectory-store:9090 --restart-phase write --run-id check-1
kubectl -n rl-blocks rollout restart deployment/trajectory-store
kubectl -n rl-blocks rollout status deployment/trajectory-store
kubectl -n rl-blocks run conformance-verify --rm -i --restart=Never --image=REGISTRY/trajectory-store:TAG \
  --command -- /trajectory-store-conformance --target trajectory-store:9090 --restart-phase verify --run-id check-1
```

The [implementing guide](../blocks/trajectory-store/IMPLEMENTING.md#prove-that-it-conforms) lists the flags of the command.

## Configuration

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `--backend` | `TRAJECTORY_STORE_BACKEND` | `postgres` | `postgres` or `memory` |
| `--postgres-url` | `TRAJECTORY_STORE_POSTGRES_URL` | none, required by the `postgres` backend | PostgreSQL connection URL |
| `--postgres-schema` | `TRAJECTORY_STORE_POSTGRES_SCHEMA` | `rl_blocks` | Schema that holds the store's tables |
| `--listen` | `TRAJECTORY_STORE_LISTEN` | `:9090` | Address to serve gRPC on |
| `--max-message-mb` | | `32` | Largest gRPC message accepted or sent, in MiB. At least 32, which the specification requires |
| `--max-concurrent-reads` | | `8` | How many `GetSummaries` and `ListTrajectories` calls build a response at one time. Further calls wait |
| `--startup-timeout` | | `2m` | How long to keep retrying the database at startup |

The limits of this implementation are the minimums of the specification, with two exceptions: the message size, which `--max-message-mb` sets, and the number of turns in one trajectory, which is 100,000.

Memory: a read that returns a full response holds it about three times over while it is built and sent, so reads can take up to 3 x `--max-message-mb` x `--max-concurrent-reads`. That is 768 MiB with the defaults. Writes add the turns in flight, at most 16 MiB each. The memory limit in `deploy/trajectory-store/trajectory-store.yaml` is 2 GiB, which fits the defaults. Raise it when you raise either flag.

The store serves the standard gRPC health service. The default service reports whether the backend is reachable. The service named `liveness` reports that the process is running.

## Clients

- **Go:** import `github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1`.
- **Python:** install the package in [`python/`](../python) and import `rl_blocks.trajectory_store`. Its README has an example.

Turns and details can be large, and gRPC clients receive at most 4 MiB by default. The Python client raises that limit. A Go caller sets `grpc.MaxCallRecvMsgSize` and `grpc.MaxCallSendMsgSize`.

## Development

Code generation, build and tests run in containers and need only `make`, `bash` and Docker. `make ci` runs everything. [AGENTS.md](../AGENTS.md) lists the single targets.

| Path | Contents |
|---|---|
| `blocks/trajectory-store/server/` | The server core: every rule of the specification, on top of the `Backend` interface |
| `blocks/trajectory-store/backends/postgres/` | The PostgreSQL backend |
| `blocks/trajectory-store/backends/memory/` | The in-memory backend |
| `blocks/trajectory-store/conformance/` | The conformance suite |
| `cmd/trajectory-store/` | The server command |
| `cmd/trajectory-store-conformance/` | The conformance command |
| `api/trajectorystore/atif/` | The ATIF mapping and validator for Go |
| `python/rl_blocks/trajectory_store/atif.py` | The ATIF mapping for Python |
| `blocks/trajectory-store/testdata/atif/` | One trajectory and its ATIF document, which both mappings are tested against |
