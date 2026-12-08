# rl-blocks

rl-blocks is a set of composable, single-purpose services for reinforcement learning post-training of foundation models. Each service sits behind one small interface defined in `proto/`.

These instructions apply to every coding agent that works in this repository. `CLAUDE.md` imports this file.

## Constraints

- **The proto files are the source of truth.** Every interface is defined under `proto/`. Within a version, changes are additive only: do not remove or renumber fields, and do not change what an existing field means.
- **Generated files are read-only.** Never hand-edit `*.pb.go` or `*_pb2*.py*`. Change the proto file and regenerate with `hack/cloudbuild.yaml`.
- **Services hold no references to each other.** A service never calls another service. Only clients and adapters hold addresses.
- **A service does not interpret what it stores or forwards** unless its interface says so.
- **Every source file carries the Apache 2.0 license header.**

## Workflow

1. **Understand the change before writing code.** Establish what it is for, which interfaces and stored formats it touches, and how it will be verified. Ask about anything that is missing.
2. **For a change to an interface or a stored format, write the design down first.** Put it in the service's document under `docs/`, in the same pull request or an earlier one. Review it with fresh reviewers by following [design-review](.agents/skills/design-review/SKILL.md).
3. **Implement the agreed scope.** Add or update tests for the behavior the change states. Do not add tests only for coverage.
4. **Before opening or updating a pull request,** follow [verify](.agents/skills/verify/SKILL.md), then [code-review](.agents/skills/code-review/SKILL.md). Fix or answer every finding. Report the commands you ran and their results, including failures and checks that could not run.
5. **A maintainer merges.** Agents do not merge.

## Fresh-context review

A reviewer must know nothing that this repository does not say. It is a new session, started in a clean checkout, given a fixed prompt and nothing else, and it runs on a different model from the writer when one is available. The [code-review](.agents/skills/code-review/SKILL.md) skill states the rules.

If you cannot start such a reviewer, say so and stop. Do not review your own work in the same context and call it a review.

## What agents may do

- **Allowed:** read the code and GitHub state, edit files, run the documented build and test commands, commit locally.
- **Ask first:** pushing to any branch, opening a pull request, changes under `.github/`, dependency upgrades.
- **Never without an explicit instruction for that action:** merging, pushing to `main`, rewriting pushed history, and anything public under a person's identity such as comments, reviews or labels.

## Commands

Build, code generation and tests run in containers and need no local toolchain:

```
gcloud builds submit --config hack/cloudbuild.yaml .
```

The Go tests need a real PostgreSQL and read its address from `TEST_POSTGRES_URL`.

## Pull requests and commits

- One concern per pull request. Follow the [pull request template](.github/PULL_REQUEST_TEMPLATE.md).
- Describe what the change does and how it was verified. Leave out the history of how you got there.
- Disclose in the pull request description whether AI tools were used and how. Do not add AI co-author or similar trailers to commit messages.
- The person who submits a change is its author of record and is responsible for all of it.

## Style

- Go: `gofmt` and `go vet` clean. Error messages are specific and actionable. Comments explain why, not what.
- Documentation: plain language and short sentences. Describe the current state on its own terms, with no "previously", "now" or "this PR". State each fact once, in one place.
