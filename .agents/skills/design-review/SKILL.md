---
name: design-review
description: Review a design document with fresh reviewers that have not seen the conversation that produced it. Use before implementing a change to an interface or a stored format.
---

# Design review

Reviewers with no prior context read the design document and the source it refers to, and report what is missing, unclear or wrong.

## Steps

1. Take the path of the design document, for example a service's document under `docs/` or a proto file with its comments.
2. Start each reviewer below as a separate subagent with a fresh context. Give it only: the document's path, read access to this repository, and its instructions from this file. Do not pass on the conversation, your own summary, or your opinion of the design.
3. Collect the findings. Do not drop or soften any.
4. Present the findings to the author, most severe first. For each one the author decides: change the design, or say why not.

If you cannot start subagents with a fresh context, say so and stop.

## Reviewers

| Reviewer | Question it answers |
|---|---|
| Comprehension | Can someone new to the project say what will be built and why, from this document alone? List every term, component or decision that is used without being explained |
| Design critic | Is this the right design? Look for a simpler one, for goals the design does not meet, and for scope that the goals do not require |
| Interfaces and data | Is every call fully specified: inputs, outputs, error codes, repeated calls, concurrent callers? Does it keep existing interfaces and stored data compatible? Check it against the API rules in [code-review](../code-review/SKILL.md) |
| Failure behavior | For each component: what happens when it stops, restarts, or is slow? What is lost, and who notices? |
| Fit with the code | Does the document match the code as it is today? Report every claim about existing behavior that the code contradicts |
| Implementation readiness | Could an engineer start from this document without asking the author anything? List what they would have to ask |

## What a finding contains

- Severity: blocker, should fix, or question.
- The section of the document it concerns.
- What is wrong or missing, with the file and line when it refers to code.
- A concrete suggestion.

A reviewer reports only what it has checked. An uncertain point is reported as a question.
