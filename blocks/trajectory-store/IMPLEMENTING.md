# Implementing the Trajectory Store

This guide is for building your own implementation of the Trajectory Store and proving that it conforms. Read [the specification](SPEC.md) first. It is the definition of correct. The code in this repository is one example.

## Choose a level

| Level | You write | You keep from this repository | Language |
|---|---|---|---|
| Whole service | A server for the `TrajectoryStore` gRPC service | The proto file | Any |
| Backend only | One Go interface, `server.Backend` | The server core, which implements every rule in the spec | Go |

Choose the backend level when you only want different storage underneath. It is far less work, because the write token, turn order, finish and policy version rules are already written and tested in the server core. Choose the whole service when you need another language or a storage model that the backend interface does not fit.

## Level 1: the whole service

1. Generate server code for your language from [`trajectory_store.proto`](../../proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto). Do not edit the proto file.
2. Implement the nine calls so that every requirement in the spec holds.
3. Run the conformance suite against your server until it passes. See below.

The two implementations here are worked examples: [`server/`](server) holds the rules, and [`storage/memory/`](storage/memory) is the shortest complete backend to read.

## Level 2: a backend for the server core

The server core in [`server/`](server) turns each call into a few operations on a `Backend`. A backend stores and returns data. It never interprets it and never applies a rule of the spec.

### What a backend stores

| Data | Key | Notes |
|---|---|---|
| Record | run id, trajectory id | Indexed fields the backend filters on, plus one opaque blob that the core owns |
| Extra | run id, trajectory id | One opaque blob, possibly large. Returned only when asked for |
| Turns | run id, trajectory id, turn index | One opaque blob per turn |
| Checkpoints | run id, trajectory id, number of turns | A reference string and a time |

The indexed fields of a record are: sample key, task id, group id, labels, status and creation time. Everything else about a trajectory is inside the opaque blob.

### The interface

```go
// Backend stores trajectories for the server core.
type Backend interface {
	// Update gives fn exclusive access to one trajectory. What fn changes
	// through tx becomes visible all together when fn returns nil, and not at
	// all when fn returns an error. Two Updates on the same trajectory never
	// run at the same time. When Update returns nil the changes are durable.
	Update(ctx context.Context, key Key, fn func(tx Tx) error) error

	// Get returns one record with its checkpoints, or ErrNotFound.
	Get(ctx context.Context, key Key, withExtra bool) (*Record, error)

	// Find returns the records of a run whose trajectory id is in q.IDs or
	// whose non-empty sample key is in q.SampleKeys, limited to q.Statuses
	// when that is not empty. Oldest first, each record once.
	Find(ctx context.Context, runID string, q Query) ([]*Record, error)

	// List returns up to limit records of a run that match f and whose
	// trajectory id sorts after the given one, in trajectory id order.
	List(ctx context.Context, runID string, f Filter, after string, limit int) ([]*Record, error)

	// Turns returns stored turns in index order, starting at index from. It
	// returns at most maxTurns, stops after the turn that takes the total
	// past maxBytes, and returns at least one turn when any remain.
	Turns(ctx context.Context, key Key, from int32, maxTurns int, maxBytes int64) ([][]byte, error)

	// Ping reports whether the storage is reachable.
	Ping(ctx context.Context) error
	Close()
}

// Tx is one trajectory, held exclusively during Update.
type Tx interface {
	// Record returns the stored record without its extra data, or nil when
	// the trajectory does not exist.
	Record() *Record
	// Put creates the record or replaces its indexed fields and blob.
	Put(rec *Record)
	SetExtra(extra []byte)
	PutTurn(index int32, payload []byte)
	// DeleteTurnsFrom drops every turn at or after index.
	DeleteTurnsFrom(index int32)
	PutCheckpoint(numTurns int32, reference string)
	// DeleteCheckpointsAfter drops every checkpoint above numTurns.
	DeleteCheckpointsAfter(numTurns int32)
}
```

### What a backend must guarantee

| Guarantee | Why the core needs it |
|---|---|
| `Update` is exclusive per trajectory and applies all of its changes or none | The write token check and the turn write must not be separated |
| A change is durable when `Update` returns nil | Requirement TS-2 |
| A read that starts after `Update` returned sees its changes | Requirement TS-3 |
| Blobs come back byte for byte | Requirement TS-4 |
| `Find` and `List` filter and order exactly as described | Requirements TS-90 and TS-100 to TS-101 |

### Errors

Return `server.ErrNotFound` from `Get` for a missing trajectory. Return an error that carries a gRPC status when you know the right code, for example `INVALID_ARGUMENT` for data your storage cannot hold. The core reports any other error as `UNAVAILABLE`, which tells callers to retry.

### Serving it

Build a server from your backend with `server.New(backend)` and register it on a gRPC server. [`cmd/trajectory-store`](../../cmd/trajectory-store) shows the few lines this takes.

## Prove that it conforms

The conformance suite checks an implementation through the interface only. It works on any implementation at either level.

Against a running server:

```bash
trajectory-store-conformance --target HOST:PORT
```

It runs one check per requirement in the spec and prints which passed and which failed. Add `--json` for a report a program can read. Each result names its requirement, for example `TS-33`.

Durability across a restart (TS-2) takes two steps, with a restart of your implementation in between:

```bash
trajectory-store-conformance --target HOST:PORT --restart-phase write --run-id R
# restart your implementation here
trajectory-store-conformance --target HOST:PORT --restart-phase verify --run-id R
```

From a Go test, when your implementation is in Go:

```go
func TestConformance(t *testing.T) {
	client := startYourServer(t)
	conformance.RunT(t, client)
}
```

An implementation conforms to `v1alpha1` when every check passes, including the restart check.

## What you may decide

Storage engine and layout, the content of write tokens and page tokens, limits above the minimums in the spec, and everything the spec does not cover, such as authentication, quotas and retention.

## What you may not change

The proto file, the meaning of any field, and any numbered requirement. If a requirement cannot be met on your infrastructure, report it. That is feedback on the spec.
