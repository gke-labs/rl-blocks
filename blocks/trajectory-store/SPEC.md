# Trajectory Store: specification

Version: `v1alpha1`. Interface: [`trajectory_store.proto`](../../proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto).

This document says what any implementation of the Trajectory Store must do. It describes only what a caller can observe through the interface. It does not say how an implementation stores or computes anything. [What a block is](../../docs/blocks.md) explains how a spec, the conformance suite and implementations relate.

"Must" marks a requirement. Each requirement has a number and says how the conformance suite checks it: *yes* (directly), *stress* (by many attempts), *restart* (across a restart of the implementation), or *no*.

## Purpose

A Trajectory Store is a durable record of agent episodes, saved one model call at a time. When a process that was running an episode is lost, another process reads the record and continues, and a restarted job finds the episodes that already finished.

The record is in the Agent Trajectory Interchange Format (ATIF), the trajectory format of the Harbor project. The store returns any trajectory as an ATIF document, so tools that read ATIF read the store's trajectories. This version speaks ATIF v1.8, as defined by [Harbor's trajectory format RFC](https://github.com/harbor-framework/harbor/blob/main/rfcs/0001-trajectory-format.md).

## Terms

| Term | Meaning |
|---|---|
| run | One training or evaluation run. Its id stays the same when the run restarts |
| trajectory | One episode of one agent, identified by a run id and a trajectory id |
| step | One ATIF step: a system message, a user message, or one agent reply with its tool calls, its observation and its metrics. The store numbers the steps of a trajectory from 1 |
| turn | What one `AppendTurn` call stores: the steps added since the previous turn. Turns are numbered from 0 |
| prior observation | Results of the tool calls of the last agent step stored before a turn. They arrive after that step was stored, so the next turn carries them |
| summary | Everything the store holds about a trajectory except its turns |
| description | The fields a caller sets to describe a trajectory: session id, sample key, task id, group id, group index, attempt, labels, continuation reference, and the details |
| details | The parts of the description that can be large: the agent, the notes and the `extra` data. A summary carries them only on request |
| session id | ATIF's `session_id`: the caller's name for the agent run a trajectory belongs to. A trajectory, its subagents and its continuations may share one |
| task id | The caller's name for the task the episode attempts |
| group id | The caller's name for a set of sibling trajectories sampled from one task, which some algorithms compare |
| group index | The position of the trajectory among the siblings of its group |
| sample key | A name for a sample that a caller can compute again after a restart. Several trajectories may share one, when an episode was started more than once |
| attempt | The caller's count of how many times the episode was started, from 1 |
| labels | Key and value strings the caller attaches to a trajectory, to filter on |
| continuation reference | ATIF's `continued_trajectory_ref`: where the trajectory continues, when an agent split one episode into several trajectories |
| agent | ATIF's description of the agent system: its name, its version, its default model and the definitions of its tools |
| policy version | The caller's name for the model weights that produced an agent step |
| total reward, outcome | The final numeric result of an episode, and a free-form reason for its final status |
| final metrics | ATIF's totals for a trajectory, with an `extra` object for any other metric. They can be set at any time, also after the trajectory is finished |
| `extra` | A JSON object owned by the caller. ATIF has one on the trajectory, the agent, each step, each tool call, each observation result, each subagent reference, the metrics and the final metrics |
| checkpoint | A caller's reference to a snapshot kept outside the store, such as a sandbox image, with the number of turns it matches |
| write token | A non-empty string that `OpenTrajectory` returns. Its content belongs to the implementation. An empty `write_token` field means "no token" |
| writer | The caller that holds a trajectory's current write token |
| takeover | A token being issued for a trajectory that already had one |
| finished | A trajectory whose status is `COMPLETED`, `TRUNCATED`, `INFRA_FAILED` or `CANCELLED` |

A trajectory that is not finished has status `PENDING` until a token is first issued for it, and `RUNNING` afterwards.

### Who calls what

Three roles write to a store. One component may play several.

| Role | Knows | Calls |
|---|---|---|
| Turn writer. The component every model call passes through | The content of each turn | `OpenTrajectory`, `AppendTurn`, `TruncateTrajectory`, `RecordCheckpoint`, `GetTrajectory` |
| Episode owner. The component that starts episodes | Which task, group and sample an episode belongs to, and its total reward | `RegisterTrajectory`, `FinishTrajectory`, `GetSummaries` |
| Metrics writer. Any component that measures a trajectory, such as a trainer that has consumed it | Values computed from the trajectory | `UpdateMetrics` |

This is why describing a trajectory and writing its turns are separate calls, and why either may come first.

### Model calls as ATIF steps

A turn writer sees model calls: the messages sent to the model and the reply. It does not see the steps an agent takes between calls. It stores one turn per model call, built from what that call added to the conversation:

| What the model call added | Where it goes in the turn |
|---|---|
| A system message | A step with source `SYSTEM` |
| A user message | A step with source `USER` |
| The results of the previous reply's tool calls | The turn's prior observation, one result per tool call |
| The reply, with its reasoning and tool calls | One step with source `AGENT`, the last step of the turn, with `llm_call_count` 1 |
| Token counts, generated token ids and log-probabilities | The `metrics` of the agent step |
| Input token ids | `prompt_suffix_token_ids` of the agent step: the input tokens after the prefix shared with the previous call, whose length is `prompt_prefix_len`. This keeps the history from being stored again in every turn. ATIF's `prompt_token_ids` holds the whole input, for a writer that prefers it |
| The weight version | The `policy_version` of the agent step |

ATIF keeps the results of a tool call in the `observation` of the agent step that made the call. A turn writer learns those results one model call later, when that step is already stored. The prior observation lets it store them without rewriting the earlier turn: the turn carries them, and `ExportTrajectory` writes them where ATIF expects them (TS-132).

A writer that knows more may store more. A turn may hold steps without an agent step, for example the environment's last message after the final reply, and an agent step may carry its own `observation`.

## Conformance profiles

| Profile | Requirements |
|---|---|
| core | All except TS-2 |
| durable | All |

## General requirements

| # | Requirement | Checked |
|---|---|---|
| TS-1 | Every call must reject an empty `run_id`, every call on one trajectory must reject an empty `trajectory_id`, and an empty label key must be rejected wherever a request carries one, all with `INVALID_ARGUMENT`. A NUL character must be rejected the same way in any of the names listed under "Strings" below | yes |
| TS-2 | A write that returned success must survive a restart of the implementation. That includes a restart it did not shut down cleanly for, and a restart of its storage | restart |
| TS-3 | Reads and writes of one trajectory must be strongly consistent: a call that starts after a write returned success must see that write | yes |
| TS-4 | Every field a caller set on a turn or a trajectory must be returned exactly as written. A JSON object is returned with equal keys and values, in any key order. The store must not interpret messages, token ids or `extra` data. It reads only what the requirements of this document name | yes |
| TS-5 | When several error conditions hold at once, the store must report the first that applies in this order: `INVALID_ARGUMENT`, `RESOURCE_EXHAUSTED`, `NOT_FOUND`, `FAILED_PRECONDITION`, `ABORTED`, `OUT_OF_RANGE`. The one exception is a request message too large to be received: it may give `RESOURCE_EXHAUSTED` before anything in it is checked | yes |
| TS-6 | A call that fails must change nothing | yes |
| TS-7 | Retired. TS-9 replaces it | |
| TS-8 | `create_time` of a trajectory must be set when it is created and never change. `update_time` must never be earlier than `create_time` and must never move backwards. The store sets all times and ignores any a caller sends, except the `timestamp` of a step, which belongs to the caller | yes |
| TS-9 | A summary must carry the trajectory's details only in the response to a read that set `include_details`. Responses to writes must never carry them | yes |

### Strings

A request carries two kinds of strings.

| Kind | Strings | Rule |
|---|---|---|
| Names | Run id, trajectory id, session id, sample key, task id, group id, label key, label value, continuation reference, checkpoint reference, outcome, and a step's `model_name` and `policy_version` | Must not hold a NUL character (TS-1) |
| Content | Every other string of a step, the agent, the notes, and the keys and string values of every `extra` object | May hold anything, NUL included, and is returned exactly (TS-4) |

Write tokens and page tokens are neither. TS-43 and TS-112 say what a string that is not a token gives. Tokens are not proof of anything: an implementation need not be able to tell a token it issued from a string of the same form.

## Limits

An implementation must accept at least the following. It may accept more. A request beyond the implementation's own limit must fail with `RESOURCE_EXHAUSTED`. So must a call whose response would be larger than the implementation can send.

| # | Limit | Minimum | Checked |
|---|---|---|---|
| TS-10 | Size of one request or response message | 32 MiB | yes, for responses |
| TS-11 | Size of one turn, serialized | 16 MiB | yes |
| TS-12 | Retired. TS-19 replaces it | | |
| TS-13 | Length of a run id, a trajectory id, a session id, a task id, a group id, a sample key, a label key, a label value, or a step's `model_name` or `policy_version`, in bytes of UTF-8 | 256 | yes |
| TS-14 | Turns in one trajectory | 10,000 | no |
| TS-15 | Labels on one trajectory | 32 | yes |
| TS-16 | Non-empty ids plus non-empty sample keys in one `GetSummaries` call | 1000 | yes |
| TS-17 | Length of a checkpoint reference, a continuation reference or an outcome, in bytes of UTF-8 | 4096 | yes |
| TS-18 | Checkpoints on one trajectory | 100 | yes |
| TS-19 | Size of a trajectory's details, serialized | 16 MiB | yes |
| TS-150 | Size of a trajectory's final metrics, serialized | 64 KiB | yes |

An implementation that limits TS-13, TS-15, TS-17, TS-18 and TS-150 keeps every summary without details small enough to send, whatever callers store.

Callers must configure their gRPC client to send and receive messages of the size they use. Many clients default to 4 MiB.

## RegisterTrajectory

Sets the description of a trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-20 | If the trajectory does not exist it must be created with status `PENDING`. No write token is involved | yes |
| TS-21 | A field of the description that the request sets must replace the stored value, and one it leaves unset must leave it. Unset means empty for a string, 0 for the attempt, and absent for the group index and the agent. Each label in the request must be set, replacing a stored label with the same key. Each top-level key of the request's `extra` must be set the same way. No call clears a field, removes a label or removes a key. A negative attempt or group index must give `INVALID_ARGUMENT` | yes |
| TS-22 | Repeating a call must leave every field as it was, except `update_time` | yes |
| TS-23 | The description of a finished trajectory must not be changed. The call must succeed and return the stored summary | yes |

## OpenTrajectory

Makes the caller the writer of a trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-30 | If the trajectory does not exist it must be created. For a trajectory that is not finished, the call must return a write token and set the status to `RUNNING` | yes |
| TS-31 | Every token returned earlier for that trajectory must stop working when the call returns | yes |
| TS-32 | A token must never be issued twice for one trajectory | stress |
| TS-33 | The returned summary must show the turns and the steps already stored. `takeovers` must count the takeovers of the trajectory | yes |
| TS-34 | For a finished trajectory the call must succeed, return no write token and change nothing | yes |
| TS-35 | The description in the request must be applied as in TS-21 | yes |

## AppendTurn

Stores one turn.

| # | Requirement | Checked |
|---|---|---|
| TS-40 | A request with no write token, with no turn, or with a negative turn index must fail with `INVALID_ARGUMENT` whatever the state of the trajectory. So must a turn that breaks a rule of TS-120 to TS-127 | yes |
| TS-41 | A trajectory that does not exist must give `NOT_FOUND` | yes |
| TS-42 | A finished trajectory must give `FAILED_PRECONDITION` | yes |
| TS-43 | A token that is not the trajectory's current token must give `ABORTED`. That includes a string that was never a token | yes |
| TS-44 | A turn whose index equals the number of turns stored must be appended. The response must carry the new number of turns | yes |
| TS-45 | A turn whose index is the last stored index must replace that turn. The number of turns must not change. Checkpoints recorded for that number of turns must be dropped, since they no longer match | yes |
| TS-46 | Any other index that is not negative must give `OUT_OF_RANGE` | yes |
| TS-47 | The turn's `create_time` must be the time the store last wrote that turn | yes |
| TS-48 | Whatever callers do at the same time, the stored turns of a trajectory must always be numbered 0 to n-1 with none missing, and every stored turn must have been written with the token that was current at that moment | stress |
| TS-49 | The store must set the `step_id` of every stored step: the steps of a trajectory, taken turn by turn in the order written, are numbered from 1 with none missing. A `step_id` sent by a caller must be ignored. The summary's `num_steps` must be the number of steps stored | yes |

## Steps

The rules a turn must meet so that the trajectory is valid ATIF. A turn that breaks one of TS-120 to TS-127 is rejected with `INVALID_ARGUMENT` (TS-40). TS-128 depends on what is stored and has its own code.

| # | Requirement | Checked |
|---|---|---|
| TS-120 | A turn must hold at least one step or a prior observation. It must hold at most one step with source `AGENT`, and that step must be its last | yes |
| TS-121 | The source of every step must be `SYSTEM`, `USER` or `AGENT` | yes |
| TS-122 | `model_name`, the reasoning effort, `reasoning_content`, `tool_calls` and `metrics` must be set only on a step with source `AGENT` | yes |
| TS-123 | `llm_call_count` must not be negative. An agent step whose `llm_call_count` is 0 must carry no `metrics` and no `reasoning_content` | yes |
| TS-124 | A content must set its text or its parts, not both. Every content part must be a text, an image or an audio part. The media type of an image must be `image/jpeg`, `image/png`, `image/gif` or `image/webp`. The media type of an audio part must be `audio/wav`, `audio/mpeg`, `audio/mp4`, `audio/aac`, `audio/ogg`, `audio/flac`, `audio/webm` or `audio/aiff`, and its duration must not be negative | yes |
| TS-125 | A subagent reference must set its `trajectory_id` or its `trajectory_path` | yes |
| TS-126 | A result in the `observation` of a step that sets `source_call_id` must name a tool call of that same step | yes |
| TS-127 | No number in a request may be NaN or infinite, since JSON cannot hold either. Neither the `extra` of a step nor the `extra` of a trajectory may have the top-level key `rl_blocks`, which `ExportTrajectory` uses. This requirement applies to every call that writes | yes |
| TS-128 | A turn with a prior observation needs an agent step stored before it, which for a turn that replaces the last turn means before that turn. Each result of the prior observation that sets `source_call_id` must name a tool call of the last such step. Otherwise the call must fail with `OUT_OF_RANGE` | yes |

## TruncateTrajectory

Drops the turns from a given index on.

| # | Requirement | Checked |
|---|---|---|
| TS-50 | The checks of TS-41 to TS-43 must apply. A request with no write token or a negative `num_turns_to_keep` must fail with `INVALID_ARGUMENT` | yes |
| TS-51 | Turns with an index at or above `num_turns_to_keep` must be dropped with their steps, and the response must carry the new number of turns. A value at or above the number stored must change nothing | yes |
| TS-52 | Checkpoints recorded for more turns than are kept must be dropped | yes |

## Policy versions

| # | Requirement | Checked |
|---|---|---|
| TS-60 | Retired. TS-63 replaces it | |
| TS-61 | Retired. TS-64 replaces it | |
| TS-62 | Retired. TS-65 replaces it | |
| TS-63 | The summary's `first_policy_version` and `last_policy_version` must be the `policy_version` of the first and of the last stored step with source `AGENT`, and empty when there is none | yes |
| TS-64 | `mixed_policy_versions` must be true exactly when the stored agent steps carry more than one distinct `policy_version`. An empty value counts as a value | yes |
| TS-65 | TS-63 and TS-64 must hold after a turn is replaced and after turns are dropped | yes |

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
| TS-81 | On a trajectory that is not finished, the status, the total reward and the outcome must be stored and `finish_time` set. Each top-level key of the request's `extra` must be set in the trajectory's `extra`, as in TS-21. The write token is optional. When one is given and it is not the current token the call must fail with `ABORTED` | yes |
| TS-82 | On a trajectory already finished with the same status, nothing must change, the response must carry the stored summary with `already_finished` set, and the write token must not be checked | yes |
| TS-83 | On a trajectory already finished with another status the call must fail with `FAILED_PRECONDITION` | yes |

Callers must finish a trajectory only after its writer has stored the last turn. A turn that arrives after the finish is rejected by TS-42.

## UpdateMetrics

Sets final metrics of a trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-140 | Each total that the request sets must replace the stored total. Each top-level key of the request's `extra` must be set in the stored `extra`, replacing a stored key of the same name. Everything else must stay. No call removes a total or a key | yes |
| TS-141 | The call must work in every status, finished included. It needs no write token, and it must change nothing else of the trajectory except `update_time` | yes |
| TS-142 | A request with no metrics, or with a negative total, must give `INVALID_ARGUMENT`. An unknown trajectory must give `NOT_FOUND` | yes |

Every summary carries the final metrics.

## GetTrajectory

Streams one trajectory.

| # | Requirement | Checked |
|---|---|---|
| TS-90 | The stream must carry the summary first, then the turns in ascending order starting at `from_turn`. With `summary_only` it must carry the summary alone. A negative `from_turn` must give `INVALID_ARGUMENT` | yes |
| TS-91 | An unknown trajectory must give `NOT_FOUND` | yes |
| TS-92 | If turns are replaced or dropped while the stream is open, the stream must either end with `ABORTED` or carry turns that all belong to one state of the trajectory. It must never succeed with a mixture. Turns appended meanwhile may or may not be included | no |

## ExportTrajectory

Streams one trajectory as an ATIF document.

| # | Requirement | Checked |
|---|---|---|
| TS-130 | The stream must carry chunks of bytes that, joined in order, are one JSON document in UTF-8: a trajectory that is valid ATIF v1.8. A trajectory in any status may be exported. An unknown trajectory must give `NOT_FOUND`. A trajectory with no steps has no ATIF form and must give `FAILED_PRECONDITION` | yes |
| TS-131 | The root of the document must hold the fields of the table "Root of the document" below, and no other | yes |
| TS-132 | `steps` must hold every stored step in order, each with the fields of the table "Steps of the document" below. The results of a turn's prior observation must be written in the `observation` of the last agent step before that turn, after the results that step already has | yes |
| TS-133 | A field that ATIF does not have must be written in the object `rl_blocks` of the `extra` object beside it, as the two tables say. A field that is not set must be left out, not written as `null` | yes |
| TS-134 | If turns are replaced or dropped while the stream is open, TS-92 applies to the document | no |

### Root of the document

| ATIF field | Value |
|---|---|
| `schema_version` | `ATIF-v1.8` |
| `trajectory_id` | The trajectory id |
| `session_id`, `notes`, `continued_trajectory_ref` | The session id, the notes and the continuation reference. Each is left out when empty |
| `agent` | The agent. `name` and `version` are empty strings when the caller never set them, since ATIF requires both |
| `steps` | The steps |
| `final_metrics` | The final metrics. Left out when none is set |
| `extra` | The trajectory's `extra` data, plus the key `rl_blocks` |

`extra.rl_blocks` of the root holds, under these names: `run_id`, `sample_key`, `task_id`, `group_id`, `group_index`, `attempt`, `labels`, `status`, `total_reward`, `outcome`, `num_turns`, `first_policy_version`, `last_policy_version`, `mixed_policy_versions`, `takeovers`, `checkpoints`, `create_time`, `update_time` and `finish_time`. `status` is the name of the status without its prefix, such as `COMPLETED`. Each checkpoint is an object with `num_turns`, `reference` and `create_time`.

### Steps of the document

| ATIF field | Value |
|---|---|
| `step_id` | The step's number, from 1 |
| `timestamp` | The step's `timestamp` when the caller set one, otherwise the `create_time` of its turn |
| `source` | `system`, `user` or `agent` |
| `message` | The text, or the array of content parts when the step has parts. An empty string when the step has neither, since ATIF requires the field |
| `model_name`, `reasoning_content`, `llm_call_count`, `is_copied_context` | As stored |
| `reasoning_effort` | The label as a string, or the score as a number |
| `tool_calls` | As stored. `arguments` is an empty object when the caller set none, since ATIF requires the field |
| `observation` | The step's results, then the results of TS-132. The `content` of a result follows the rule of `message` |
| `metrics` | As stored: `prompt_tokens`, `completion_tokens`, `cached_tokens`, `cost_usd`, `prompt_token_ids`, `completion_token_ids`, `logprobs` and `extra` |
| `extra` | The step's `extra` data, plus the key `rl_blocks` |

`extra.rl_blocks` of a step holds, under these names: `turn_index`, `policy_version`, `reward`, `done`, `prompt_prefix_len` and `prompt_suffix_token_ids`.

Every time is a string in RFC 3339 form, in UTC. Every other number is a JSON number. Arrays of token ids and of log-probabilities are JSON arrays of numbers.

The document never holds `subagent_trajectories`. A subagent is a trajectory of its own in the store. A subagent reference names it by `trajectory_id`, and a reader exports it with a second call.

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
| `UpdateMetrics` | Gives the same result | Yes |

## Error codes

| Code | Meaning | What a caller does |
|---|---|---|
| `INVALID_ARGUMENT` | The request can never succeed as sent | Fix the request |
| `RESOURCE_EXHAUSTED` | The request or the response is larger, or the trajectory holds more, than the implementation allows | For a size, send or ask for less per call. For a count of turns, labels or checkpoints, the trajectory is full: stop adding to it |
| `NOT_FOUND` | The trajectory does not exist | |
| `FAILED_PRECONDITION` | The trajectory is finished, or it has no steps to export | Stop writing to it |
| `ABORTED` | The write token is stale, or a read overlapped a change | A replaced writer stops writing. A reader reads again |
| `OUT_OF_RANGE` | A turn index, a prior observation or a checkpoint is not where the record is | Read the summary and continue from its number of turns |
| `UNAVAILABLE` | The implementation cannot reach its storage right now | Retry |

An implementation may return other standard codes for failures of its own, such as `INTERNAL`, `DATA_LOSS`, `CANCELLED` and `DEADLINE_EXCEEDED`.

## Not covered by this version

- Noticing that a writer has died. A trajectory whose writer is gone stays `RUNNING` until someone opens or finishes it.
- Deleting trajectories, and how long they are kept.
- Authentication and quotas.
- Handing complete groups to a trainer.
- Reading an ATIF document into the store. A caller that holds one writes its steps with `AppendTurn`.
- Embedding subagent trajectories in an exported document.
- Storing the image and audio files that content parts name. The store keeps their paths.

## What implementations may decide

- How and where data is stored, and in what form.
- The content of write tokens and page tokens.
- Limits above the minimums.
- The order of `ListTrajectories`.
- The size of the chunks of `ExportTrajectory`, and the layout of the JSON text.
- Everything listed as not covered.
