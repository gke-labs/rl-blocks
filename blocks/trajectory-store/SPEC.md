# Trajectory Store: specification

Version: `v1alpha1`. Interface: [`trajectory_store.proto`](../../proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto).

This document says what any implementation of the Trajectory Store must do. It describes only what a caller can observe through the interface. It does not say how an implementation stores or computes anything. [What a block is](../../docs/blocks.md) explains how a spec, the conformance suite and implementations relate.

"Must" marks a requirement. Each requirement has a number. The conformance suite has a test for every requirement marked *checked*.

## Purpose

A Trajectory Store is a durable record of agent episodes, saved one model call at a time. When a process that was running an episode is lost, another process reads the record and continues, and a restarted job finds the episodes that already finished.

## Terms

| Term | Meaning |
|---|---|
| run | One training or evaluation run. Its id stays the same when the run restarts |
| trajectory | One episode of one agent, identified by a run id and a trajectory id |
| turn | One model call in a trajectory: the messages added since the previous call, the model's reply, and optionally the reply's tokens. Turns are numbered from 0 |
| writer | The caller that currently holds a trajectory's write token |
| write token | A non-empty string that `OpenTrajectory` returns. Its content belongs to the implementation. An empty `write_token` field means "no token" |
| finished | A trajectory whose status is `COMPLETED`, `TRUNCATED`, `INFRA_FAILED` or `CANCELLED` |
| sample key | A name for a sample that a caller can compute again after a restart. Several trajectories may share one |
| summary | Everything about a trajectory except its turns |

## General requirements

| # | Requirement | Checked |
|---|---|---|
| TS-1 | Every call must reject an empty `run_id`, and every call on one trajectory must reject an empty `trajectory_id`, with `INVALID_ARGUMENT` | yes |
| TS-2 | A write that returned success must survive a restart of the implementation | by the restart mode of the suite |
| TS-3 | A read that starts after a write returned success must reflect that write | yes |
| TS-4 | Messages, tokens, labels and `extra` data must be returned exactly as they were written. The store must not interpret them | yes |
| TS-5 | When several error conditions hold at once, the store must report the first that applies in this order: `INVALID_ARGUMENT`, `NOT_FOUND`, `FAILED_PRECONDITION`, `ABORTED`, `OUT_OF_RANGE` | yes |

## Limits

An implementation must accept at least the following. It may accept more. Beyond its own limit it must fail with `INVALID_ARGUMENT` or `RESOURCE_EXHAUSTED` and store nothing.

| # | Limit | Minimum | Checked |
|---|---|---|---|
| TS-6 | Size of one turn, serialized | 16 MiB | yes |
| TS-7 | Total size of a trajectory's `extra` data | 16 MiB | yes |
| TS-8 | Length of an id, a sample key, a label key or a label value | 256 bytes | yes |
| TS-9 | Ids plus sample keys in one `GetSummaries` call | 1000 | yes |

## RegisterTrajectory

Sets the descriptive fields of a trajectory: sample key, task id, group id and labels.

| # | Requirement | Checked |
|---|---|---|
| TS-10 | If the trajectory does not exist it must be created with status `PENDING`. No write token is involved | yes |
| TS-11 | A non-empty field in the request must replace the stored value. An empty field must leave the stored value. Labels must be merged by key | yes |
| TS-12 | Repeating a call must give the same stored result | yes |
| TS-13 | A finished trajectory must not be changed. The call must succeed and return the stored summary | yes |

## OpenTrajectory

Makes the caller the writer of a trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-20 | If the trajectory does not exist it must be created. For a trajectory that is not finished, the call must return a non-empty write token and set the status to `RUNNING` | yes |
| TS-21 | Every token returned earlier for that trajectory must stop working when the call returns. A token must never be issued twice for one trajectory | yes |
| TS-22 | The returned summary must show the turns already stored. `takeovers` must be the number of times a token was issued for the trajectory after the first | yes |
| TS-23 | For a finished trajectory the call must succeed, return no write token and change nothing | yes |
| TS-24 | The descriptive fields in the request must be applied as in TS-11 | yes |

## AppendTurn

Stores one turn.

| # | Requirement | Checked |
|---|---|---|
| TS-30 | A request with no write token, or with no turn, must fail with `INVALID_ARGUMENT` whatever the state of the trajectory | yes |
| TS-31 | A trajectory that does not exist must give `NOT_FOUND` | yes |
| TS-32 | A finished trajectory must give `FAILED_PRECONDITION` | yes |
| TS-33 | A token that is not the trajectory's current token must give `ABORTED`, and nothing must be stored | yes |
| TS-34 | A turn whose index equals the number of turns stored must be appended. The response must carry the new number of turns | yes |
| TS-35 | A turn whose index is the last stored index must replace that turn. The number of turns must not change | yes |
| TS-36 | Any other index must give `OUT_OF_RANGE`, and nothing must be stored | yes |
| TS-37 | The store must set the turn's `create_time` | yes |
| TS-38 | Whatever callers do at the same time, the stored turns of a trajectory must always be numbered 0 to n-1 with none missing, and every stored turn must have been written with the token that was current at that moment | yes |

## TruncateTrajectory

Drops the turns from a given index on.

| # | Requirement | Checked |
|---|---|---|
| TS-40 | The token and state checks of TS-30 to TS-33 must apply, with a negative `num_turns_to_keep` as a further `INVALID_ARGUMENT` | yes |
| TS-41 | Turns with an index at or above `num_turns_to_keep` must be dropped, and the response must carry the new number of turns. A value at or above the number stored must change nothing | yes |
| TS-42 | Checkpoints recorded for more turns than are kept must be dropped | yes |

## Policy versions

| # | Requirement | Checked |
|---|---|---|
| TS-50 | The summary's `first_policy_version` and `last_policy_version` must be the `policy_version` of the first and of the last stored turn, and empty when there are no turns | yes |
| TS-51 | `mixed_policy_versions` must be true exactly when the stored turns carry more than one distinct `policy_version`. An empty value counts as a value. Both fields must follow replacement and truncation | yes |

## RecordCheckpoint

Notes that a snapshot outside the store matches the state after a number of turns.

| # | Requirement | Checked |
|---|---|---|
| TS-60 | The reference must be stored and returned in the summary's `checkpoints`, in order of `num_turns`. Recording again for the same `num_turns` must replace the reference | yes |
| TS-61 | The call must fail with `INVALID_ARGUMENT` for an empty reference or a negative `num_turns`, `NOT_FOUND` for an unknown trajectory, `FAILED_PRECONDITION` for a finished one, and `OUT_OF_RANGE` when `num_turns` is above the number of turns stored | yes |
| TS-62 | The write token is optional. When one is given and it is not the current token the call must fail with `ABORTED` | yes |

## FinishTrajectory

Closes a trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-70 | A status that is not a finished status must give `INVALID_ARGUMENT`. An unknown trajectory must give `NOT_FOUND` | yes |
| TS-71 | On a trajectory that is not finished, the status, score, outcome and `extra` data must be stored and `finish_time` set. The write token is optional. When one is given and it is not the current token the call must fail with `ABORTED` | yes |
| TS-72 | On a trajectory already finished with the same status, nothing must change, the response must carry the stored summary with `already_finished` set, and the write token must not be checked | yes |
| TS-73 | On a trajectory already finished with another status the call must fail with `FAILED_PRECONDITION` | yes |

Callers must finish a trajectory only after its writer has stored the last turn. A turn that arrives after the finish is rejected by TS-32.

## GetTrajectory

Streams one trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-80 | The stream must carry the summary first, then the turns in ascending order starting at `from_turn`. With `summary_only` it must carry the summary alone | yes |
| TS-81 | An unknown trajectory must give `NOT_FOUND` | yes |
| TS-82 | The summary must include `extra` data only when `include_extra` is set | yes |
| TS-83 | If turns are replaced or dropped while the stream is open, the stream must either end with `ABORTED` or carry turns that all belong to one state of the trajectory. It must never succeed with a mixture. Turns appended meanwhile may or may not be included | no |

## GetSummaries

Looks up specific trajectories.

| # | Requirement | Checked |
|---|---|---|
| TS-90 | The response must hold every trajectory of the run whose id is in `trajectory_ids` or whose non-empty sample key is in `sample_keys`, and whose status is in `statuses` when that is not empty. Each must appear once, oldest first | yes |
| TS-91 | Each non-empty id and key in the request that matched no returned trajectory must be listed once as missing. Empty strings must be ignored | yes |
| TS-92 | Summaries must include `extra` data only when `include_extra` is set | yes |

## ListTrajectories

Browses a run.

| # | Requirement | Checked |
|---|---|---|
| TS-100 | Only trajectories that match every filter given must be returned: task id, group id, one of the statuses, and all of the labels | yes |
| TS-101 | A page must hold at most `page_size` summaries, or at most 100 when it is 0. `next_page_token` is an opaque string, empty on the last page. Following the tokens must return every matching trajectory exactly once, provided none is created meanwhile | yes |
| TS-102 | Summaries must never include `extra` data | yes |

## Error codes

| Code | Meaning | What a caller does |
|---|---|---|
| `INVALID_ARGUMENT` | The request can never succeed as sent | Fix the request |
| `NOT_FOUND` | The trajectory does not exist | |
| `FAILED_PRECONDITION` | The trajectory is finished | Stop writing to it |
| `ABORTED` | The write token is stale, or a read overlapped a change | A replaced writer stops writing. A reader reads again |
| `OUT_OF_RANGE` | A turn index or a checkpoint is not where the record is | Read the summary and continue from its number of turns |
| `RESOURCE_EXHAUSTED` | The request or the response is larger than the implementation allows | Ask for less per call |
| `UNAVAILABLE` | The implementation cannot reach its storage right now | Retry |

An implementation may return other standard codes for failures of its own, such as `INTERNAL`.

## What implementations may decide

- How and where data is stored, and in what form.
- The content of write tokens and page tokens.
- Limits above the minimums.
- How authentication, quotas and retention work. This version of the spec does not cover them.
