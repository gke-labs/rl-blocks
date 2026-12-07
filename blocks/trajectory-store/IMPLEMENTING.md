# Implementing the Trajectory Store

This guide is for building your own implementation of the Trajectory Store and proving that it conforms. Read [the specification](SPEC.md) first. It is the definition of correct. The code in this repository is one example.

## Choose a level

| Level | You write | You keep from this repository | Language |
|---|---|---|---|
| Whole service | A server for the `TrajectoryStore` gRPC service | The proto file | Any |
| Backend only | One Go interface, `server.Backend` | The server core, which implements every rule in the spec | Go |

Choose the backend level when you only want different storage underneath and your storage can change several items of one trajectory atomically. It is far less work, because the write token, turn order, finish and policy version rules are already written and tested in the server core.

Choose the whole service when you need another language, or when your storage cannot give that atomicity, as with an object store or a key-value store limited to single-item writes. The spec can still be met on such stores, but the design is yours.

## Level 1: the whole service

1. Generate server code for your language from [`trajectory_store.proto`](../../proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto). Do not edit the proto file.
2. Implement the nine calls so that every requirement in the spec holds.
3. Run the conformance suite against your server until it passes. See below.

The code here is a worked example: [`server/`](server) holds the rules, and [`backends/memory/`](backends/memory) is the shortest complete backend to read.

## Level 2: a backend for the server core

The server core in [`server/`](server) turns each call into a few operations on a `Backend`. A backend stores and returns data. It never interprets it and never applies a rule of the spec.

The backend interface is a convenience of this repository, not part of the standard. It has no version of its own and may change. The proof that your implementation conforms is the conformance suite.

### What a backend stores

| Data | Key | Notes |
|---|---|---|
| Record | run id, trajectory id | A few indexed fields the backend filters on, plus one opaque blob that the core owns |
| Extra | run id, trajectory id | One opaque blob, possibly large. Returned only when asked for |
| Turns | run id, trajectory id, turn index | One opaque blob per turn |
| Checkpoints | run id, trajectory id, number of turns | A reference string and a time |

The indexed fields are: sample key, task id, group id, labels, status and creation time. Everything else about a trajectory is inside the blob, including what the core needs to apply the rules: the current write token, the takeover count, the policy version of each stored turn, and a revision number that the core raises whenever turns are replaced or dropped.

### The interface

```go
// Key identifies one trajectory.
type Key struct {
	RunID        string
	TrajectoryID string
}

// Record is what a backend holds about a trajectory apart from its turns.
type Record struct {
	Key
	// Indexed fields. The backend filters and orders on these.
	SampleKey  string
	TaskID     string
	GroupID    string
	Labels     map[string]string
	Status     int32
	CreateTime time.Time
	// Blob is owned by the core. Store it and return it unchanged.
	Blob []byte
	// Extra is filled in only by reads that ask for it.
	Extra []byte
	// Checkpoints is filled in by every read, in order of NumTurns.
	Checkpoints []Checkpoint
}

type Checkpoint struct {
	NumTurns   int32
	Reference  string
	CreateTime time.Time
}

// Query selects records of one run for Find.
type Query struct {
	IDs        []string
	SampleKeys []string
	Statuses   []int32 // empty means any status
	WithExtra  bool
}

// Filter selects records of one run for List. Every field that is set must match.
type Filter struct {
	TaskID   string
	GroupID  string
	Statuses []int32
	Labels   map[string]string // every one of these must be on the record
}

// Backend stores trajectories for the server core.
type Backend interface {
	// Update applies fn to one trajectory. What fn changes through tx takes
	// effect all together when Update returns nil, and is durable then.
	// Updates of one trajectory are serializable: each sees the full effect
	// of every Update that completed before it. A backend may run fn more
	// than once, for example after a conflict, so fn has no effects outside tx.
	// If fn returns an error, nothing is changed and Update returns it.
	// If Update returns any other error, the changes may or may not have been applied.
	Update(ctx context.Context, key Key, fn func(tx Tx) error) error

	// Get returns one record, or ErrNotFound.
	Get(ctx context.Context, key Key, withExtra bool) (*Record, error)

	// Find returns the records of a run whose trajectory id is in q.IDs or
	// whose non-empty sample key is in q.SampleKeys, limited to q.Statuses.
	// Each record once, ordered by CreateTime and then by trajectory id.
	Find(ctx context.Context, runID string, q Query) ([]*Record, error)

	// List returns up to limit records of a run that match f, and a cursor
	// for the records after them, or an empty cursor at the end. The order
	// and the content of the cursor are the backend's choice. A cursor it
	// did not issue gives ErrBadCursor.
	List(ctx context.Context, runID string, f Filter, cursor string, limit int) (records []*Record, next string, err error)

	// Turns returns stored turns in index order, starting at index from. It
	// returns at most maxTurns, stops after the turn that takes the total
	// past maxBytes, and returns at least one turn when any remain.
	Turns(ctx context.Context, key Key, from int32, maxTurns int, maxBytes int64) ([][]byte, error)

	// Ping reports whether the storage is reachable.
	Ping(ctx context.Context) error
	Close()
}

// Tx is one trajectory during Update.
type Tx interface {
	// Record returns the stored record with its checkpoints and without its
	// extra data, or nil when the trajectory does not exist.
	Record() *Record
	// Put creates the record or replaces its indexed fields and blob.
	Put(rec *Record)
	SetExtra(extra []byte)
	PutTurn(index int32, payload []byte)
	// DeleteTurnsFrom drops every turn at or after index.
	DeleteTurnsFrom(index int32)
	PutCheckpoint(numTurns int32, reference string, createTime time.Time)
	// DeleteCheckpointsFrom drops every checkpoint at or above numTurns.
	DeleteCheckpointsFrom(numTurns int32)
}
```

### What a backend must guarantee

| Guarantee | Why the core needs it |
|---|---|
| `Update` changes several items of one trajectory atomically: the record, turns, extra data and checkpoints | The write token check and the turn write must not be separated |
| Updates of one trajectory are serializable | Two writers must never both believe they hold the current token |
| A change is durable when `Update` returns nil | Requirement TS-2. An in-memory backend does not give this, and conforms to the core profile only |
| A read that starts after `Update` returned sees its changes | Requirement TS-3 |
| Blobs come back byte for byte | Requirement TS-4 |
| `Find` filters and orders exactly as described | Requirements TS-100 and TS-101 |
| `List` returns each matching record once across its cursors | Requirement TS-112 |
| Times come back to the microsecond. The core produces none finer | Requirements TS-8 and TS-100 |

### How the core uses it

- **Every write call is one `Update`.** The core reads the record, applies the spec's checks, and writes the record back with the turn, checkpoint or extra data that the call changes.
- **An `Update` whose outcome is unknown is safe to repeat.** When `Update` returns an error of its own, the core reports `UNAVAILABLE` and the caller retries. The spec's section on retrying says what a repeat of each call does.
- **Reading a trajectory** is one `Get`, then `Turns` in batches, then one more `Get`. If the revision number in the blob changed in between, turns were replaced or dropped and the core ends the stream with `ABORTED`, which is how it meets TS-92.
- **Policy versions** are kept in the blob, one entry per run of equal versions. The core never needs to read turns back to answer TS-60 to TS-62.

### Errors

| A backend returns | The core reports |
|---|---|
| `server.ErrNotFound` from `Get` | `NOT_FOUND` |
| `server.ErrBadCursor` from `List` | `INVALID_ARGUMENT` |
| An error that carries a gRPC status | That status. Use it when you know the right code, such as `INVALID_ARGUMENT` for data your storage cannot hold |
| An error wrapped with `server.Unavailable(err)` | `UNAVAILABLE`, which tells callers to retry. Use it for lost connections and timeouts |
| An error that wraps `context.Canceled` or `context.DeadlineExceeded` | `CANCELLED` or `DEADLINE_EXCEEDED`, whatever else the error carries. The caller gave up, the storage did not fail |
| Any other error | `INTERNAL` |

### Serving it

Build a server from your backend with `server.New(backend)` and register it on a gRPC server. [`cmd/trajectory-store`](../../cmd/trajectory-store) shows the few lines this takes. Configure the gRPC server to accept and send messages of at least 32 MiB (TS-10).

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

The durable profile adds the restart check (TS-2). It takes two steps, with a restart of your implementation in between. The write step only stores the data of the restart check. The verify step checks that data and runs every other check, so its report is the report of the durable profile.

```bash
go run ./cmd/trajectory-store-conformance --target HOST:PORT --restart-phase write --run-id R
# restart your implementation here
go run ./cmd/trajectory-store-conformance --target HOST:PORT --restart-phase verify --run-id R
```

From a Go test, when your implementation is in Go:

```go
func TestConformance(t *testing.T) {
	client := startYourServer(t) // a pb.TrajectoryStoreClient
	conformance.RunT(t, client)
}
```

`RunT` checks the core profile and reports each requirement as a subtest. `conformance.StartT(t, impl)` serves a `pb.TrajectoryStoreServer` on a local port for the length of the test and returns a client for it.

An implementation conforms to a profile of `v1alpha1` when every check of that profile passes.

## What you may decide

Storage engine and layout, the content of write tokens and page tokens, limits above the minimums in the spec, the order of `ListTrajectories`, and everything the spec lists as not covered.

## What you may not change

The proto file, the meaning of any field, and any numbered requirement. If a requirement cannot be met on your infrastructure, report it. That is feedback on the spec.
