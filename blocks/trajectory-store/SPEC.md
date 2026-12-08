# Trajectory Store: specification

Version: `v1alpha1`. Interface: [`trajectory_store.proto`](../../proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto).

This document says what any implementation of the Trajectory Store must do. It describes only what a caller can observe through the interface. It does not say how an implementation stores or computes anything. [What a block is](../../docs/blocks.md) explains how a spec, the conformance suite and implementations relate.

"Must" marks a requirement. Each requirement has a number and says how the conformance suite checks it: *yes* (directly), *stress* (by many attempts), *restart* (across a restart of the implementation), or *no*.

## Purpose

A Trajectory Store is a durable record of agent episodes, saved one model call at a time. When a process that was running an episode is lost, another process reads the record and continues, and a restarted job finds the episodes that already finished.

## Terms

| Term | Meaning |
|---|---|
| run | One training or evaluation run. Its id stays the same when the run restarts |
| trajectory | One episode of one agent, identified by a run id and a trajectory id |
| turn | One model call in a trajectory: the messages added since the previous call, the model's reply, and optionally the reply's tokens. Turns are numbered from 0 |
| summary | Everything the store holds about a trajectory except its turns |
| task id | The caller's name for the task the episode attempts |
| group id | The caller's name for a set of sibling trajectories sampled from one task, which some algorithms compare |
| sample key | A name for a sample that a caller can compute again after a restart. Several trajectories may share one, when an episode was started more than once |
| labels | Key and value strings the caller attaches to a trajectory, to filter on |
| policy version | The caller's name for the model weights that produced a turn's reply |
| score, outcome | The final numeric result of an episode, and a free-form reason for its final status |
| extra | Opaque data owned by the caller. A turn has one map of it and a summary has another |
| checkpoint | A caller's reference to a snapshot kept outside the store, such as a sandbox image, with the number of turns it matches |
| write token | A non-empty string that `OpenTrajectory` returns. Its content belongs to the implementation. An empty `write_token` field means "no token" |
| writer | The caller that holds a trajectory's current write token |
| takeover | A token being issued for a trajectory that already had one |
| finished | A trajectory whose status is `COMPLETED`, `TRUNCATED`, `INFRA_FAILED` or `CANCELLED` |

A trajectory that is not finished has status `PENDING` until a token is first issued for it, and `RUNNING` afterwards.

### Who calls what

Two roles write to a store. One component may play both.

| Role | Knows | Calls |
|---|---|---|
| Turn writer. The component every model call passes through | The content of each turn | `OpenTrajectory`, `AppendTurn`, `TruncateTrajectory`, `RecordCheckpoint`, `GetTrajectory` |
| Episode owner. The component that starts episodes | Which task, group and sample an episode belongs to, and its score | `RegisterTrajectory`, `FinishTrajectory`, `GetSummaries` |

This is why describing a trajectory and writing its turns are separate calls, and why either may come first.

## Conformance profiles

| Profile | Requirements |
|---|---|
| core | All except TS-2 |
| durable | All |

## General requirements

| # | Requirement | Checked |
|---|---|---|
| TS-1 | Every call must reject an empty `run_id`, every call on one trajectory must reject an empty `trajectory_id`, and an empty label key must be rejected wherever a request carries one, all with `INVALID_ARGUMENT`. A NUL character must be rejected the same way in any of the strings listed under "Strings" below | yes |
| TS-2 | A write that returned success must survive a restart of the implementation. That includes a restart it did not shut down cleanly for, and a restart of its storage | restart |
| TS-3 | Reads and writes of one trajectory must be strongly consistent: a call that starts after a write returned success must see that write | yes |
| TS-4 | Every field a caller set on a turn or a trajectory must be returned exactly as written. The store must not interpret messages, tokens or `extra` data. Of a turn it reads only `index`, `policy_version` and `model` | yes |
| TS-5 | When several error conditions hold at once, the store must report the first that applies in this order: `INVALID_ARGUMENT`, `RESOURCE_EXHAUSTED`, `NOT_FOUND`, `FAILED_PRECONDITION`, `ABORTED`, `OUT_OF_RANGE`. The one exception is a request message too large to be received: it may give `RESOURCE_EXHAUSTED` before anything in it is checked | yes |
| TS-6 | A call that fails must change nothing | yes |
| TS-7 | A summary must carry the trajectory's `extra` data only in the response to a read that set `include_extra`. Responses to writes must never carry it | yes |
| TS-8 | `create_time` of a trajectory must be set when it is created and never change. `update_time` must never be earlier than `create_time` and must never move backwards. The store sets all times and ignores any a caller sends | yes |

### Strings

A request carries two kinds of strings.

| Kind | Strings | Rule |
|---|---|---|
| Names | Run id, trajectory id, sample key, task id, group id, label key, label value, checkpoint reference, outcome, and a turn's `policy_version` and `model` | Must not hold a NUL character (TS-1) |
| Content | Every field of a message and of a tool call (`role`, `name`, `content`, `tool_call_id`, and a tool call's `id`, `name` and `arguments`), the `error` of a turn, and the keys and values of `extra` data | May hold anything, NUL included, and is returned exactly (TS-4). The keys of `extra` data count toward TS-12 |

Write tokens and page tokens are neither. TS-43 and TS-112 say what a string that is not a token gives. Tokens are not proof of anything: an implementation need not be able to tell a token it issued from a string of the same form.

## Limits

An implementation must accept at least the following. It may accept more. A request beyond the implementation's own limit must fail with `RESOURCE_EXHAUSTED`. So must a call whose response would be larger than the implementation can send.

| # | Limit | Minimum | Checked |
|---|---|---|---|
| TS-10 | Size of one request or response message | 32 MiB | yes, for responses |
| TS-11 | Size of one turn, serialized | 16 MiB | yes |
| TS-12 | Total size of a trajectory's `extra` data, keys plus values | 16 MiB | yes |
| TS-13 | Length of a run id, a trajectory id, a task id, a group id, a sample key, a label key, a label value, or a turn's `policy_version` or `model`, in bytes of UTF-8 | 256 | yes |
| TS-14 | Turns in one trajectory | 10,000 | no |
| TS-15 | Labels on one trajectory | 32 | yes |
| TS-16 | Non-empty ids plus non-empty sample keys in one `GetSummaries` call | 1000 | yes |
| TS-17 | Length of a checkpoint reference or an outcome, in bytes of UTF-8 | 4096 | yes |
| TS-18 | Checkpoints on one trajectory | 100 | yes |

An implementation that limits TS-13, TS-15, TS-17 and TS-18 keeps every summary small enough to send, whatever callers store.

Callers must configure their gRPC client to send and receive messages of the size they use. Many clients default to 4 MiB.

## RegisterTrajectory

Sets the descriptive fields of a trajectory: sample key, task id, group id and labels.

| # | Requirement | Checked |
|---|---|---|
| TS-20 | If the trajectory does not exist it must be created with status `PENDING`. No write token is involved | yes |
| TS-21 | A non-empty sample key, task id or group id in the request must replace the stored value, and an empty one must leave it. Each label in the request must be set, replacing a stored label with the same key. No call clears a field or removes a label | yes |
| TS-22 | Repeating a call must leave every field as it was, except `update_time` | yes |
| TS-23 | A finished trajectory must not be changed. The call must succeed and return the stored summary | yes |

## OpenTrajectory

Makes the caller the writer of a trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-30 | If the trajectory does not exist it must be created. For a trajectory that is not finished, the call must return a write token and set the status to `RUNNING` | yes |
| TS-31 | Every token returned earlier for that trajectory must stop working when the call returns | yes |
| TS-32 | A token must never be issued twice for one trajectory | stress |
| TS-33 | The returned summary must show the turns already stored. `takeovers` must count the takeovers of the trajectory | yes |
| TS-34 | For a finished trajectory the call must succeed, return no write token and change nothing | yes |
| TS-35 | The descriptive fields in the request must be applied as in TS-21 | yes |

## AppendTurn

Stores one turn.

| # | Requirement | Checked |
|---|---|---|
| TS-40 | A request with no write token, with no turn, or with a negative turn index must fail with `INVALID_ARGUMENT` whatever the state of the trajectory | yes |
| TS-41 | A trajectory that does not exist must give `NOT_FOUND` | yes |
| TS-42 | A finished trajectory must give `FAILED_PRECONDITION` | yes |
| TS-43 | A token that is not the trajectory's current token must give `ABORTED`. That includes a string that was never a token | yes |
| TS-44 | A turn whose index equals the number of turns stored must be appended. The response must carry the new number of turns | yes |
| TS-45 | A turn whose index is the last stored index must replace that turn. The number of turns must not change. Checkpoints recorded for that number of turns must be dropped, since they no longer match | yes |
| TS-46 | Any other index that is not negative must give `OUT_OF_RANGE` | yes |
| TS-47 | The turn's `create_time` must be the time the store last wrote that turn | yes |
| TS-48 | Whatever callers do at the same time, the stored turns of a trajectory must always be numbered 0 to n-1 with none missing, and every stored turn must have been written with the token that was current at that moment | stress |

## TruncateTrajectory

Drops the turns from a given index on.

| # | Requirement | Checked |
|---|---|---|
| TS-50 | The checks of TS-40 to TS-43 must apply, with a negative `num_turns_to_keep` as a further `INVALID_ARGUMENT` | yes |
| TS-51 | Turns with an index at or above `num_turns_to_keep` must be dropped, and the response must carry the new number of turns. A value at or above the number stored must change nothing | yes |
| TS-52 | Checkpoints recorded for more turns than are kept must be dropped | yes |

## Policy versions

| # | Requirement | Checked |
|---|---|---|
| TS-60 | The summary's `first_policy_version` and `last_policy_version` must be the `policy_version` of the first and of the last stored turn, and empty when there are no turns | yes |
| TS-61 | `mixed_policy_versions` must be true exactly when the stored turns carry more than one distinct `policy_version`. An empty value counts as a value | yes |
| TS-62 | TS-60 and TS-61 must hold after a turn is replaced and after turns are dropped | yes |

## RecordCheckpoint

Notes that a snapshot outside the store matches the state after a number of turns.

| # | Requirement | Checked |
|---|---|---|
| TS-70 | The reference must be stored and returned in the summary's `checkpoints`, in order of `num_turns`, each with the time the store recorded it. Recording again for the same `num_turns` must replace the reference | yes |
| TS-71 | The call must fail with `INVALID_ARGUMENT` for an empty reference or a negative `num_turns`, `NOT_FOUND` for an unknown trajectory, `FAILED_PRECONDITION` for a finished one, and `OUT_OF_RANGE` when `num_turns` is above the number of turns stored | yes |
| TS-72 | The write token is optional. When one is given and it is not the current token the call must fail with `ABORTED` | yes |

## FinishTrajectory

Closes a trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-80 | A status that is not a finished status must give `INVALID_ARGUMENT`. An unknown trajectory must give `NOT_FOUND` | yes |
| TS-81 | On a trajectory that is not finished, the status, score, outcome and `extra` data must be stored and `finish_time` set. The write token is optional. When one is given and it is not the current token the call must fail with `ABORTED` | yes |
| TS-82 | On a trajectory already finished with the same status, nothing must change, the response must carry the stored summary with `already_finished` set, and the write token must not be checked | yes |
| TS-83 | On a trajectory already finished with another status the call must fail with `FAILED_PRECONDITION` | yes |

Callers must finish a trajectory only after its writer has stored the last turn. A turn that arrives after the finish is rejected by TS-42.

## GetTrajectory

Streams one trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-90 | The stream must carry the summary first, then the turns in ascending order starting at `from_turn`. With `summary_only` it must carry the summary alone. A negative `from_turn` must give `INVALID_ARGUMENT` | yes |
| TS-91 | An unknown trajectory must give `NOT_FOUND` | yes |
| TS-92 | If turns are replaced or dropped while the stream is open, the stream must either end with `ABORTED` or carry turns that all belong to one state of the trajectory. It must never succeed with a mixture. Turns appended meanwhile may or may not be included | no |

## GetSummaries

Looks up specific trajectories.

| # | Requirement | Checked |
|---|---|---|
| TS-100 | The response must hold every trajectory of the run whose id is in `trajectory_ids` or whose non-empty sample key is in `sample_keys`, and whose status is in `statuses` when that is not empty. Each must appear once, ordered by `create_time` and then by trajectory id. The order of ids is the order of their UTF-8 bytes | yes |
| TS-101 | Each non-empty id and key in the request that matched no returned trajectory must be listed once as missing, in the order of the request. Empty strings must be ignored | yes |
| TS-102 | A status filter that holds `UNSPECIFIED` or an unknown value must give `INVALID_ARGUMENT` | yes |

## ListTrajectories

Browses a run.

| # | Requirement | Checked |
|---|---|---|
| TS-110 | Only trajectories that match every filter given must be returned: task id, group id, one of the statuses, and all of the labels. TS-102 applies to the status filter | yes |
| TS-111 | A page must hold at most `page_size` summaries, at most 100 when it is 0, and at most 1000 when it is larger than 1000. A negative `page_size` must give `INVALID_ARGUMENT` | yes |
| TS-112 | `next_page_token` is an opaque string, empty on the last page. Following the tokens with the same filters must return every matching trajectory exactly once, provided none is created or changes status meanwhile. The order is the implementation's choice. A string that is not a well-formed page token must give `INVALID_ARGUMENT`. What a well-formed token that the implementation did not issue gives is not specified | yes |

## Retrying after an unknown outcome

A caller that gets `UNAVAILABLE` or `DEADLINE_EXCEEDED`, or loses the response, does not know whether the call was applied. This is what a retry does:

| Call | A retry | Safe to retry |
|---|---|---|
| `RegisterTrajectory` | Gives the same result | Yes |
| `OpenTrajectory` | Issues a new token and counts another takeover. The token from the lost response stops working | Yes, when the caller means to be the writer. A caller that has been replaced must not retry, because it would take the trajectory back |
| `AppendTurn` | Replaces the same turn if the first attempt was applied, or appends it if not. `create_time` is that of the retry | Yes, as long as the writer has not sent a later turn |
| `TruncateTrajectory` | Changes nothing more | Yes |
| `RecordCheckpoint` | Replaces the reference with the same one | Yes |
| `FinishTrajectory` | Reports `already_finished` if the first attempt was applied. It reports the same if another caller finished the trajectory with the same status first, so the caller compares the returned summary when that matters | Yes |

## Error codes

| Code | Meaning | What a caller does |
|---|---|---|
| `INVALID_ARGUMENT` | The request can never succeed as sent | Fix the request |
| `RESOURCE_EXHAUSTED` | The request or the response is larger, or the trajectory holds more, than the implementation allows | For a size, send or ask for less per call. For a count of turns, labels or checkpoints, the trajectory is full: stop adding to it |
| `NOT_FOUND` | The trajectory does not exist | |
| `FAILED_PRECONDITION` | The trajectory is finished | Stop writing to it |
| `ABORTED` | The write token is stale, or a read overlapped a change | A replaced writer stops writing. A reader reads again |
| `OUT_OF_RANGE` | A turn index or a checkpoint is not where the record is | Read the summary and continue from its number of turns |
| `UNAVAILABLE` | The implementation cannot reach its storage right now | Retry |

An implementation may return other standard codes for failures of its own, such as `INTERNAL`, `DATA_LOSS`, `CANCELLED` and `DEADLINE_EXCEEDED`.

## Not covered by this version

- Noticing that a writer has died. A trajectory whose writer is gone stays `RUNNING` until someone opens or finishes it.
- Deleting trajectories, and how long they are kept.
- Authentication and quotas.
- Handing complete groups to a trainer.

## What implementations may decide

- How and where data is stored, and in what form.
- The content of write tokens and page tokens.
- Limits above the minimums.
- The order of `ListTrajectories`.
- Everything listed as not covered.
