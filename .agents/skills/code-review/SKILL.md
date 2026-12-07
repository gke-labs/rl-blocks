---
name: code-review
description: Review a change with a fresh reviewer that has not seen the conversation that produced it, against this repository's documents and the bar below. Use before opening or updating a pull request.
---

# Code review

A reviewer with no prior context reads the change and reports whether it meets the bar.

## Steps

1. Identify the change: the diff against `main`, and the documents under `docs/` and the proto files that state what the code should do.
2. Start one reviewer as a subagent with a fresh context. Give it only: how to see the diff, read access to this repository, and the bar below. Do not pass on the conversation, your own summary, or what you expect it to find.
3. The reviewer verifies each finding against the code before reporting it.
4. Fix each finding, or say why not. After fixes, run the review again with a new reviewer. Stop after three rounds and report what remains.
5. Put a summary of the findings and their resolutions in the pull request description.

If you cannot start a subagent with a fresh context, say so and stop.

## The bar

A change is ready when it improves the overall health of the code, even if it is not perfect. The reviewer looks at the six areas below.

### 1. Design

- The change belongs where it is, and each piece of logic lives in one place.
- It is no more complex than its purpose needs. Nothing is built for a future that is not planned.
- It contains nothing its stated purpose does not require.

### 2. Behavior

- The code does what the documents and proto comments say, including every error case. Report anything promised and not done, and anything done and not documented.
- Look for inverted conditions, off-by-one errors, unhandled edge cases and mishandled errors.
- Concurrency: two callers on the same record, a call repeated after a timeout, a call that arrives after the record has moved on. Prefer removing a race at the point of the write over adding copies for readers.
- Failure: what happens on a restart, a dependency outage, a slow or stalled client, and input at the size limits.
- Compatibility: data written and requests sent by the previous version keep working.

### 3. API

For proto changes, the reference is the [API Improvement Proposals](https://aip.dev/). For Kubernetes resources it is the [Kubernetes API conventions](https://github.com/kubernetes/community/blob/main/contributors/devel/sig-architecture/api-conventions.md).

- Changes within a version are backwards compatible: fields are added, never removed, renumbered or given a new meaning ([AIP-180](https://aip.dev/180)).
- Every field and every enum value has a comment that states its meaning and its default.
- No value means two things. A zero value that stands for "not set" must not also be a valid value with another meaning.
- Each error condition has one documented status code, chosen so that a client can tell "retry" from "stop" without reading the message ([AIP-193](https://aip.dev/193)).
- A call that can be repeated says what a repeat does. List calls are paged ([AIP-158](https://aip.dev/158)).

### 4. Tests

- Tests check the behavior that matters and would fail if that behavior broke.
- New behavior and each fixed bug has a test. Error paths and concurrent paths are covered where they are the point of the change.
- Tests run in the repository's build pipeline. A test that nothing runs does not count.
- Tests are not added only to raise coverage.

### 5. Security and operations

- Input from callers is validated. No injection paths.
- No secrets in the repository or in logs.
- Nothing lets one caller exhaust the service for others without a limit.
- Manifests have probes, resource requests and a restrictive security context. Dependencies and images are pinned where the pipeline relies on them.

### 6. Clarity

- Go code follows [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments).
- Names say what a thing is. One term has one meaning across code, proto and documents.
- Comments explain why. They are accurate, and they do not narrate what the code plainly does.
- Documents describe the current behavior and match the code.

Generated files are not reviewed line by line.

## What the reviewer reports

1. A verdict in one line: meets the bar, meets it with fixes, or does not.
2. Findings, most severe first. Each has a severity (bug, contract mismatch, risk or nit), the file and line, what is wrong, a concrete scenario that triggers it, and a suggested fix.
3. Questions for the author.

No padding. What is fine is not listed. A nit never blocks a change.
