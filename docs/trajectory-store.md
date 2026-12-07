# Trajectory Store

The Trajectory Store is a durable record of agent episodes, saved turn by turn. An RL framework writes each model call of an episode to it as the call completes. When a component fails, the episode's history is still there: a restarted process reads it back and continues, and a restarted training job finds the episodes that already finished.

It is one gRPC service in front of PostgreSQL. It holds no state of its own.

## Vocabulary

| Term | Meaning |
|---|---|
| run | One training or evaluation run. Its id stays the same when the run restarts |
| trajectory | One episode of one agent. Unique within a run |
| turn | One model call inside a trajectory: the messages the agent added since the previous call, the model's reply, and optionally the reply's tokens. It is not a training step |
| group | The sibling trajectories sampled from one task, which group-relative algorithms such as GRPO compare |
| sample key | A stable name for one sample that the caller can compute again after a restart, for example `r7_g12_s3` for training step 7, prompt 12, sample 3 |
| write token | A number the store hands to a trajectory's writer when it opens the trajectory. Turn writes must present it. Opening the trajectory again issues a new one and cancels the old one |

## Who calls it

Two roles write to the store. One component may play both.

| Role | Knows | Calls |
|---|---|---|
| Turn writer. The component every model call passes through, such as a session server or gateway | The messages, tokens and log-probs of each turn | `OpenTrajectory`, `AppendTurn`, `TruncateTrajectory`, `RecordCheckpoint`, `GetTrajectory` |
| Episode owner. The component that dispatches episodes, such as a rollout manager | Which task, group and sample an episode belongs to, and its score | `RegisterTrajectory`, `FinishTrajectory`, `GetSummaries` |

## API

The full definition with field comments is [`trajectory_store.proto`](../proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto).

| Call | What it does |
|---|---|
| `RegisterTrajectory` | Sets a trajectory's descriptive fields: sample key, task, group and labels. Creates the record when missing. Needs no write token |
| `OpenTrajectory` | Makes the caller the writer and returns a write token. Creates the record when missing. Returns how many turns are already stored |
| `AppendTurn` | Saves one turn. The turn is durable when the call returns |
| `TruncateTrajectory` | Drops the turns after a given point |
| `RecordCheckpoint` | Notes that a sandbox snapshot matches the state after a given number of turns. The store keeps the reference only |
| `FinishTrajectory` | Closes the trajectory with a final status, a score and optional opaque data |
| `GetTrajectory` | Streams one trajectory: its summary, then its turns in order |
| `GetSummaries` | Returns the summaries of specific trajectories, looked up by id or by sample key, oldest first, optionally filtered by status |
| `ListTrajectories` | Returns summaries of a run's trajectories, filtered by task, group, status or labels, in pages |

### Rules

- **A replaced writer cannot write.** Each `OpenTrajectory` issues a new write token and cancels the one before it. `AppendTurn` and `TruncateTrajectory` with an older token fail with `ABORTED`. The token is kept in the database, so the rule holds across a store restart.
- **Turns are appended in order.** A turn's index must be the number of turns stored. The one exception is the last turn, which may be sent again and is then replaced, so a retry after a timeout is safe. Any other index fails with `OUT_OF_RANGE`. To change earlier turns, truncate first.
- **The first finish wins.** `FinishTrajectory` with the same status again changes nothing and reports `already_finished`. A different status fails with `FAILED_PRECONDITION`.
- **A finished trajectory does not change.** `AppendTurn`, `TruncateTrajectory` and `RecordCheckpoint` fail with `FAILED_PRECONDITION`. `OpenTrajectory` returns no write token, and neither it nor `RegisterTrajectory` changes the record.
- **Finish after the last turn.** The episode owner finishes a trajectory only after its writer has stored the last turn. A turn that arrives later is rejected.
- **Truncating also drops checkpoints** taken after more turns than are kept, since they no longer match the record.
- **A read that overlaps a change is refused.** If turns are replaced or dropped while `GetTrajectory` streams, it ends with `ABORTED` and the caller reads again.
- **The store does not interpret content.** Messages, tokens and the `extra` fields are saved and returned unchanged.

### Error codes

| Code | Meaning | What the caller does |
|---|---|---|
| `INVALID_ARGUMENT` | The request can never succeed: a required field is missing, or the data cannot be stored, such as a NUL character in a string | Fix the request |
| `NOT_FOUND` | The trajectory does not exist | |
| `ABORTED` | The write token is stale, or a read overlapped a change | A replaced writer stops writing. A reader reads again |
| `FAILED_PRECONDITION` | The trajectory is finished | Stop writing |
| `OUT_OF_RANGE` | A turn index or checkpoint is not where the record is | Read the summary and continue from its turn count |
| `UNAVAILABLE` | The database could not be reached | Retry |
| `RESOURCE_EXHAUSTED` | A message is larger than the size limit, for example many summaries with `extra` included | Ask for less per call, or raise the limits |
| `INTERNAL`, `DATA_LOSS` | A database error, or stored data that cannot be decoded | Report it |

### What a turn holds

| Field | Required | For |
|---|---|---|
| `index` | yes | everyone |
| `input_messages`, `output` | expected, not checked | everyone |
| `model`, `usage`, `error` | no | everyone |
| `tokens`: input token ids after the shared prefix, output token ids and their log-probs | no | RL training |
| `policy_version` | no | RL training |
| `extra` | no | data owned by the writer |

### Status values

| Status | Meaning |
|---|---|
| `PENDING` | Registered. No writer has opened it |
| `RUNNING` | A writer has opened it |
| `COMPLETED` | The episode ended normally |
| `TRUNCATED` | The episode was cut short by a budget. Still usable |
| `INFRA_FAILED` | The episode was lost to an infrastructure failure. Not for training |
| `CANCELLED` | The owner cancelled it |

## How it is used in one GRPO step

Training step 7 with 4 prompts and 8 samples each, so 32 episodes in 4 groups.

1. **Check.** The rollout manager computes its 32 sample keys, `r7_g12_s0` through `r7_g15_s7`, and calls `GetSummaries` for finished trajectories. On a first attempt all 32 come back missing.
2. **Register.** As each episode is dispatched, the rollout manager calls `RegisterTrajectory` with the trajectory id, sample key, task and group.
3. **Open.** The session server calls `OpenTrajectory` for the episode and receives a write token.
4. **Turns.** After each model call the session server calls `AppendTurn`.
5. **Finish.** When the episode is scored, the rollout manager calls `FinishTrajectory` with the status, the score and, if it wants, the finished training sample in `extra`.

When something fails:

| Failure | Calls |
|---|---|
| The session server restarts | The new process calls `OpenTrajectory`, sees the turns stored, and calls `GetTrajectory` to rebuild the session. If the old process is still alive, its writes are rejected |
| An agent restored from a sandbox snapshot repeats or changes its recent turns | The session server answers repeated turns from `GetTrajectory`, and calls `TruncateTrajectory` at the first turn that differs |
| The training job restarts | The rollout manager computes the same sample keys and calls `GetSummaries` with a status filter. Episodes that finished entirely under the current policy version are reused and not generated again. The summary's first and last policy version and its mixed-versions flag tell which those are |
| An episode cannot be recovered | The rollout manager calls `FinishTrajectory` with `INFRA_FAILED`, and keeps it out of training |

## Install on Kubernetes

Build the image from the repository root and push it to a registry your cluster can pull from:

```bash
docker build -f images/trajectory-store/Dockerfile -t REGISTRY/trajectory-store:TAG .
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

Clients connect to `trajectory-store.rl-blocks.svc:9090`.

To use a PostgreSQL you already run, skip `postgres.yaml` and put its connection URL in the `url` key of the Secret. The store keeps its tables in a schema of its own, `rl_blocks` by default, so it can share a database with other software.

### Check an install

The image carries a check tool that writes trajectories, confirms a replaced writer is rejected, and reports `AppendTurn` latency. Run its two phases with a store restart in between to confirm nothing is lost:

```bash
kubectl -n rl-blocks run check-write --rm -i --restart=Never --image=REGISTRY/trajectory-store:TAG \
  --command -- /trajectory-store-check --target trajectory-store:9090 --phase write --run-id check-1
kubectl -n rl-blocks rollout restart deployment/trajectory-store
kubectl -n rl-blocks rollout status deployment/trajectory-store
kubectl -n rl-blocks run check-verify --rm -i --restart=Never --image=REGISTRY/trajectory-store:TAG \
  --command -- /trajectory-store-check --target trajectory-store:9090 --phase verify --run-id check-1
```

## Configuration

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `--postgres-url` | `TRAJECTORY_STORE_POSTGRES_URL` | none, required | PostgreSQL connection URL |
| `--postgres-schema` | `TRAJECTORY_STORE_POSTGRES_SCHEMA` | `rl_blocks` | Schema that holds the store's tables |
| `--listen` | `TRAJECTORY_STORE_LISTEN` | `:9090` | Address to serve gRPC on |
| `--max-message-mb` | | `64` | Largest gRPC message, in MiB |
| `--startup-timeout` | | `2m` | How long to keep retrying the database at startup |

Message size: turns and `extra` payloads can be large. The server accepts messages up to `--max-message-mb`. gRPC clients default to 4 MiB on receive, so raise the client limit to read large turns. The Python client in this repository does this. Reads return `extra` only when asked with `include_extra`, and `GetSummaries` takes at most 1000 ids and keys per call.

The store serves the standard gRPC health service. The default service reports whether the database is reachable. The service named `liveness` reports that the process is running.

## Clients

- **Go:** import `github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1`.
- **Python:** install the package in [`python/`](../python) and import `rl_blocks.trajectory_store`. See its README for an example.

## Storage

Three PostgreSQL tables, created when the store starts.

| Table | One row per | Holds |
|---|---|---|
| `trajectories` | trajectory | Descriptive fields, status, score, turn count, policy versions, the current write token |
| `turns` | turn | The serialized turn |
| `checkpoints` | snapshot reference | The reference and the turn count it matches |

## Development

Code generation, build and tests run in containers through [`hack/cloudbuild.yaml`](../hack/cloudbuild.yaml), which needs no local toolchain. It generates the Go and Python code from the proto file, runs the Go tests against a real PostgreSQL, builds the image, and checks a running store with both clients across a restart. The tests read the database address from `TEST_POSTGRES_URL`.

Files ending in `.pb.go` and `_pb2*.py` are generated. Change the proto file and regenerate.

## Not included yet

- Buffering in the client while the store is unreachable.
- Metrics and cleanup of old runs.
- Access control between callers.
- Handing complete groups to a trainer under a lease.
