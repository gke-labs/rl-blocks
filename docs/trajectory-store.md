# Trajectory Store

The Trajectory Store is a durable record of agent episodes, saved one model call at a time. An RL framework writes each model call of an episode to it as the call completes. When a component fails, the episode's history is still there: a restarted process reads it back and continues, and a restarted training job finds the episodes that already finished.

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
4. **Turns.** After each model call the session server calls `AppendTurn`.
5. **Finish.** When the episode is scored, the rollout manager calls `FinishTrajectory` with the status, the score and, if it wants, the finished training sample as extra data.

When something fails:

| Failure | Calls |
|---|---|
| The session server restarts | The new process calls `OpenTrajectory`, sees how many turns are stored, and calls `GetTrajectory` to rebuild the session. If the old process is still alive, its writes are rejected |
| An agent restored from a sandbox snapshot repeats or changes its recent turns | The session server answers repeated turns from `GetTrajectory`, and calls `TruncateTrajectory` at the first turn that differs |
| The training job restarts | The rollout manager computes the same sample keys and calls `GetSummaries` with a status filter. It reuses the episodes that finished entirely under the current policy version, which the policy version fields of each summary show |
| An episode cannot be recovered | The rollout manager calls `FinishTrajectory` with `INFRA_FAILED`, and keeps it out of training |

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

**Upgrading from an earlier build.** A build whose tables differ does not read the old ones. It refuses to start with that error, and the tables must be reset: drop the schema, which deletes its trajectories, or set `--postgres-schema` to a new one. Builds from before the store recorded a version left tables without one, so the first upgrade from such a build always needs the reset.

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

Turns and extra data can be large, and gRPC clients receive at most 4 MiB by default. The Python client raises that limit. A Go caller sets `grpc.MaxCallRecvMsgSize` and `grpc.MaxCallSendMsgSize`.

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
