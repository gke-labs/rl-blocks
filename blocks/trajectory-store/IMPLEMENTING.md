# Implementing the Trajectory Store

This guide is for building your own implementation of the Trajectory Store and proving that it conforms. Read [the specification](SPEC.md) first. It is the definition of correct. The code in this repository is one example.

## Choose a level

[What a block is](../../docs/blocks.md#two-ways-to-bring-your-own-implementation) describes the two levels: the whole block in any language, or only a backend in Go for the server core of this repository.

Choose the backend level when you only want different storage underneath and your storage can change several items of one trajectory atomically. It is far less work, because the write token, turn order, step, finish and policy version rules are already written and tested in the server core.

Choose the whole block when you need another language, or when your storage cannot give that atomicity, as with an object store or a key-value store limited to single-item writes. The spec can still be met on such stores, but the design is yours.

## Level 1: the whole block

1. Generate server code for your language from [`trajectory_store.proto`](../../proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto). Do not edit the proto file.
2. Implement the ten calls so that every requirement in the spec holds.
3. Run the conformance suite against your server until it passes. See below.

The record follows ATIF, the trajectory format of the Harbor project. The messages of the proto file are the objects of ATIF v1.8, and the spec's section "ATIF mapping" says how a stored trajectory becomes an ATIF document. You do not implement the mapping: it runs in the reader, and the clients of this repository carry it. Your part is TS-120 to TS-128, the rules a turn must meet so that the mapping always has a valid document to build. The suite maps what your server returns and checks the document (TS-130).

The code here is a worked example: [`server/`](server) holds the rules, and [`backends/memory/`](backends/memory) is the shortest complete backend to read.

## Level 2: a backend for the server core

The server core in [`server/`](server) turns each call into a few operations on a `Backend`. A backend stores and returns data. It never interprets it and never applies a rule of the spec.

The backend interface is a convenience of this repository, not part of the standard. It has no version of its own and may change. The proof that your implementation conforms is the conformance suite.

### What a backend stores

| Data | Key | Notes |
|---|---|---|
| Record | run id, trajectory id | A few indexed fields the backend filters on, plus one opaque blob that the core owns |
| Details | run id, trajectory id | One opaque blob that the core owns, possibly large. Returned only when asked for |
| Turns | run id, trajectory id, turn index | One opaque blob per turn |
| Checkpoints | run id, trajectory id, number of turns | A reference string and a time |

The indexed fields are: sample key, task id, group id, labels, status and creation time. Everything else about a trajectory that is small is inside the blob, including what the core needs to apply the rules: the current write token, the takeover count, the number of steps, where the last agent step is and how long its token sequence is, the policy versions of the first and the last agent step, the metrics, and a revision number that the core raises whenever turns are replaced or dropped. The agent, the notes and the extra data of a trajectory are the details.

### The interface

The interface is `Backend` and `Tx` in [`server/backend.go`](server/backend.go). Its doc comments are the definition of each operation, including the edge cases. This table is a summary.

| Operation | What it does |
|---|---|
| `Update(key, fn)` | Runs `fn` on one trajectory and applies what it changed, all together. May run `fn` more than once |
| `Tx.Record` | The stored record with its checkpoints, as it was before the update, or nil |
| `Tx.Details` | The stored details, as they were before the update. The core reads them only in a call that changes them |
| `Tx.Turns` | The stored payloads of a range of turns, as they were before the update. The core reads turns this way when a turn carries results, and when turns are replaced or dropped |
| `Tx.Put` | Creates the record or replaces its indexed fields and blob |
| `Tx.SetDetails` | Replaces the details, or clears them |
| `Tx.PutTurn`, `Tx.DeleteTurnsFrom` | Stores one turn. Drops the turns from an index on |
| `Tx.PutCheckpoint`, `Tx.DeleteCheckpointsFrom` | Stores one checkpoint. Drops the checkpoints from a number of turns on |
| `Get(key, withDetails)` | One record, or `ErrNotFound` |
| `Find(run, query)` | The records with given ids or sample keys, filtered by status, in the order the spec gives `GetSummaries`. Refuses with `ErrTooLarge`, before loading, records over the byte budget in the query |
| `List(run, filter, cursor, limit, maxBytes)` | One page of the records that match, and a cursor for the next. The page ends early, before loading, when it reaches the byte budget |
| `Turns(key, from, maxTurns, maxBytes)` | The next batch of turns in index order |
| `Ping`, `Close` | Whether the storage is reachable. Release it |

### What a backend must guarantee

| Guarantee | Why the core needs it |
|---|---|
| `Update` changes several items of one trajectory atomically: the record, turns, details and checkpoints | The write token check and the turn write must not be separated |
| Updates of one trajectory are serializable | Two writers must never both believe they hold the current token |
| The changes of one update apply in the order `fn` made them | A turn stored after a truncation in the same update must survive it |
| A change is durable when `Update` returns nil, also when the process or the storage then stops without a clean shutdown | Requirement TS-2. An in-memory backend does not give this, and conforms to the core profile only |
| A read that starts after `Update` returned sees its changes | Requirement TS-3 |
| Blobs come back byte for byte | Requirement TS-4 |
| A backend never changes what it is given and keeps no reference to it after the call returns, which for a `Tx` is `Update`. What it returns belongs to the caller | The core reuses and changes records freely |
| `Find` filters exactly as described and orders by creation time, then by the bytes of the trajectory id | Requirements TS-100 and TS-101 |
| `Find` and `List` load no record beyond their byte budget, which counts everything a record carries | One call must not be able to exhaust the server's memory, and the core must be able to send what it gets |
| `List` returns each matching record once across its cursors, and refuses a cursor that is not well-formed whatever the filter | Requirement TS-112 |
| Times come back to the microsecond. The core produces none finer | Requirements TS-8 and TS-100 |

### How the core uses it

- **A call that creates a trajectory calls `Tx.Put` before any other change,** so a backend that applies changes in the order of the calls always has the record first.
- **Every write call is one `Update`.** The core reads the record, applies the spec's checks, and writes the record back with the turn, checkpoint or details that the call changes. Two calls that merge keys into one trajectory at the same time both take effect because updates of one trajectory are serializable (TS-151).
- **An `Update` whose outcome is unknown is safe to repeat.** The caller retries when the core reports `UNAVAILABLE`. The spec's section on retrying says what a repeat of each call does.
- **Reading a trajectory** is one `Get`, then `Turns` in batches, then one more `Get`. If the revision number in the blob changed in between, turns were replaced or dropped and the core ends the stream with `ABORTED`, which is how it meets TS-92.
- **Policy versions** are kept in the blob as three values: the first version, the last version, and the index of the turn of the first agent step whose version differs from the first. The blob therefore stays the same size however long the trajectory is.
- **The last agent step** is kept in the blob as the index of its turn and the length of its token sequence. A turn with results is checked against the tool calls of that step (TS-127): the core reads that turn and the turns after it back in one `Tx.Turns` call, the first for the tool calls and the rest for the calls that are answered already. In a trajectory written one turn per model call that is one turn. A writer that stores many turns after one agent step makes each such write read all of them, inside the update. The tool call ids are not kept in the blob, so that it stays small whatever they are.
- **Replacing and dropping turns** takes the blob back to the turns that are kept. The core reads turns back from the end until it has found the last step and the last agent step that are kept, which is most often one read.
- **Stored turns** are the `Turn` message of the interface, with the step ids and the time that the core set.
- **The limits on a request** are checked by the core before it calls the backend, so a backend sees only names and references within them. Five limits depend on what is stored: the labels a trajectory has after a merge, the size of its details and of its metrics after a merge, its checkpoints and its turns. The core checks those inside `Update`, before it writes anything.

### Stored data from another version

The stored record is tied to the version of the interface. This repository does not migrate it. The PostgreSQL backend records a version of its tables and of what they hold, and a store that finds another version refuses to start. The version is 2. [The user guide](../../docs/trajectory-store.md#install-on-kubernetes) has the procedure for an operator: drop the schema or use a new one.

A backend of your own that keeps data across versions of the server core needs the same guard, since the core does not read blobs that an earlier core wrote.

### Errors

| A backend returns | The core reports |
|---|---|
| `server.ErrNotFound` from `Get` | `NOT_FOUND` |
| `server.ErrBadCursor` from `List`, for a cursor that is not well-formed | `INVALID_ARGUMENT` |
| `server.ErrTooLarge` from `Find` | `RESOURCE_EXHAUSTED` |
| An error that carries a gRPC status | That status. Use it when you know the right code, such as `DATA_LOSS` for stored data that cannot be read. Do not use `INVALID_ARGUMENT`: the core checks every input before it calls the backend, so data that your storage rejects is a fault of the store, and `INTERNAL` says so |
| An error wrapped with `server.Unavailable(err)` | `UNAVAILABLE`, which tells callers to retry. Use it for lost connections, timeouts and conflicts that a retry gets past |
| An error that wraps `context.Canceled` or `context.DeadlineExceeded` | `CANCELLED` or `DEADLINE_EXCEEDED`, whatever else the error carries. The caller gave up, the storage did not fail |
| Any other error | `INTERNAL`. Callers do not retry it, so wrap what a retry may get past |

### Serving it

Build a server from your backend with `server.New(backend)` and register it on a gRPC server. [`cmd/trajectory-store`](../../cmd/trajectory-store) shows the few lines this takes. Configure the gRPC server to accept and send messages of at least 32 MiB (TS-10), and pass the size it can send as `server.MaxResponseBytes`. The core hands it to the backend as the byte budget of `Find` and `List`. `server.MaxConcurrentReads` sets how many `GetSummaries` and `ListTrajectories` calls build a response at one time, which bounds the memory that reads take.

## Prove that it conforms

The conformance suite checks an implementation through the interface only. It works on any implementation at either level.

Run it from this repository against a server that is already running:

```bash
go run ./cmd/trajectory-store-conformance --target HOST:PORT
```

The image built from [`images/trajectory-store`](../../images/trajectory-store) also carries it as `/trajectory-store-conformance`.

It runs one check per requirement of the spec and prints which passed, which failed and which were not checked. Add `--json` for a report a program can read. Each result names its requirement, for example `TS-43`. The command exits with a status other than 0 when a check fails. The suite connects without TLS or credentials. It writes under a run id of its own each time and leaves that data behind, since the interface has no delete call. Point it at a store you can discard.

| Flag | Meaning |
|---|---|
| `--target` | Address of the implementation |
| `--profile` | `core` or `durable`. The default is `core`. A restart phase selects `durable` |
| `--json` | Print the report as JSON |
| `--restart-phase` | `write` or `verify`, for the restart check below |
| `--run-id` | The run id the two restart phases share. Use a new one for each pair of runs |
| `--timeout` | How long the whole run may take. The default is 30 minutes |
| `--wait` | How long to wait for the implementation to answer before the checks start. The default is not to wait |

The durable profile adds the restart check (TS-2). It takes two steps, with a restart of your implementation in between. Make that restart a hard one: stop the implementation without a clean shutdown, and restart its storage too. The write step only stores the data of the restart check. The verify step checks that data and runs every other check, so its report is the report of the durable profile.

```bash
go run ./cmd/trajectory-store-conformance --target HOST:PORT --restart-phase write --run-id R
# restart your implementation here
go run ./cmd/trajectory-store-conformance --target HOST:PORT --restart-phase verify --run-id R
```

From a Go test, when your implementation is in Go:

```go
func TestConformance(t *testing.T) {
	client := startYourServer(t) // a pb.TrajectoryStoreClient
	conformancetest.Run(t, client)
}
```

`conformancetest.Run` checks the core profile and reports each requirement as a subtest. `conformancetest.Start(t, impl)` serves a `pb.TrajectoryStoreServer` on a local port for the length of the test and returns a client for it. Both are in the package `conformance/conformancetest`, apart from the suite, so that a program that runs the suite does not link Go's testing package.

An implementation conforms to a profile of `v1alpha1` when every check of that profile passes.

## What you may not change

The proto file, the meaning of any field, and any numbered requirement. The spec lists [what an implementation may decide](SPEC.md#what-implementations-may-decide). If a requirement cannot be met on your infrastructure, report it. That is feedback on the spec.
