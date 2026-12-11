---
name: code-review
description: Review a change with a fresh reviewer that has not seen the conversation that produced it, against this repository's documents and the bar below. Use before opening or updating a pull request.
---

# Code review

A reviewer with no prior context reads the change and reports whether it meets the bar.

## Steps

1. Identify the change: a base ref, normally `main`, and a head ref.
2. Start the reviewer as described under "The reviewer" below, with [the reviewer prompt](reviewer-prompt.md) and the two refs. Nothing else.
3. Fix each finding, or say why not. After fixes, review again with a new reviewer. Stop after three rounds and report what remains.
4. Put in the pull request description: a summary of the findings and their resolutions, how many rounds ran, and which model reviewed.

If you cannot start a reviewer that meets "The reviewer", say so and stop.

## The reviewer

The value of this review is that the reviewer knows nothing the repository does not say. Each rule below protects that.

- **A new session each time.** Never continue a reviewer from an earlier round, and never reuse the session that wrote the code.
- **Started in a clean checkout of this repository,** so that the only instructions and memory it loads are this repository's. A helper running inside the writer's session can inherit that session's memory, and does not qualify unless it is known to start empty.
- **The prompt is the reviewer prompt file, word for word.** Do not add a summary, the history of the change, what earlier reviews found, where to look, or what to leave out. Anything the reviewer should know belongs in the repository, where the next reader will find it too.
- **Limits you have accepted go in the documents, not in the prompt.** If a finding is known and accepted, state it in the spec or the code. A reviewer that then reports it is telling you the documents do not say it clearly.
- **A different model from the one that wrote the code, when one is available.** A fresh context catches what was never written down. A different model also catches what the writer's model tends to get wrong.
- **Read only.**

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
- Compatibility: data written and requests sent by the previous version keep working. Only an alpha version may break this, and the change then says so and says what an operator does.

### 3. API

For proto changes, the reference is the [API Improvement Proposals](https://aip.dev/). For Kubernetes resources it is the [Kubernetes API conventions](https://github.com/kubernetes/community/blob/main/contributors/devel/sig-architecture/api-conventions.md).

- From beta on, changes within a version are backwards compatible: fields are added, never removed, renumbered or given a new meaning ([AIP-180](https://aip.dev/180)). An alpha version may change in place.
- Every field and every enum value has a comment that states its meaning and its default.
- No value means two things. A zero value that stands for "not set" must not also be a valid value with another meaning.
- Each error condition has one documented status code, chosen so that a client can tell "retry" from "stop" without reading the message ([AIP-193](https://aip.dev/193)).
- A call that can be repeated says what a repeat does. List calls are paged ([AIP-158](https://aip.dev/158)).

### 4. Tests

- Tests check the behavior that matters and would fail if that behavior broke.
- New behavior and each fixed bug has a test. Error paths and concurrent paths are covered where they are the point of the change.
- Tests run in `make ci`. A test that nothing runs does not count.
- Tests are not added only to raise coverage.

### 5. Security and operations

- Input from callers is validated. No injection paths.
- No secrets in the repository or in logs.
- Nothing lets one caller exhaust the service for others without a limit.
- Manifests have probes, resource requests and a restrictive security context. Dependencies and images are pinned where the build relies on them.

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
