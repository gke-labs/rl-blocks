# rl-blocks

rl-blocks is a set of composable, single-purpose building blocks for reinforcement learning post-training of foundation models. Each block is one small interface with a specification, a conformance suite and implementations. [docs/blocks.md](docs/blocks.md) is the definition of a block. Read it first.

These instructions apply to every coding agent that works in this repository. `CLAUDE.md` imports this file.

## Which task is this?

| Task | Follow |
|---|---|
| Implementing a block on your own infrastructure, in your own repository | [implement-block](.agents/skills/implement-block/SKILL.md). The rest of this file is about changing this repository and does not apply |
| Changing this repository | The constraints and the workflow below |

## Constraints

- **The spec is normative.** Each block's `blocks/<block>/SPEC.md` says what an implementation must do. Where it and the code disagree, the code is wrong.
- **The proto files are the source of truth for the interface.** Every interface is defined under `proto/`. An alpha version may change in place. From beta on, changes within a version are additive only: do not remove or renumber fields, and do not change what an existing field means.
- **Generated files are read-only.** Never hand-edit `*.pb.go` or `*_pb2*.py*`. Change the proto file and regenerate with `make generate`.
- **The rules of a block live in one place.** For a block with a backend seam that is its server core, `blocks/<block>/server/`. A backend stores and returns data and applies no rule.
- **Every requirement that can be checked has a check** in the block's conformance suite, `blocks/<block>/conformance/`. The suite uses only the generated client and the client code under `api/`.
- **Blocks hold no references to each other.** A block never calls an implementation of another block. Only clients and adapters hold addresses.
- **A block does not interpret what it stores or forwards** unless its spec says so.
- **Nothing in a proto file, a spec or `docs/blocks.md` names a vendor, a product or a storage engine.**
- **Every source file carries the Apache 2.0 license header.**

### Enforcement

`make ci` catches a broken constraint only where this table names a target. The others need care from the author and the reviewer.

| Constraint | Enforced by |
|---|---|
| The spec is normative | `make test` and `make conformance`, for the requirements that the suite checks |
| The proto files are the source of truth | `make verify`, which fails when generated code differs from the proto files. The limits on changing an interface are not enforced |
| Generated files are read-only | `make verify` |
| The rules of a block live in one place | Not enforced |
| Every requirement that can be checked has a check | `make test`: `TestSuiteMatchesSpec` in the suite compares the spec's tables with the suite's table |
| What a suite may use | In part. `make verify` fails when a suite, test files included, imports its block's `server` or `backends` packages. Its other imports are not checked |
| Blocks hold no references to each other | Not enforced |
| A block does not interpret what it stores or forwards | Not enforced |
| No vendor, product or storage engine is named | Not enforced |
| Every source file carries the license header | `make verify`. Generated Python is exempt |

## Workflow

1. **Understand the change before writing code.** Establish what it is for, which interfaces and stored formats it touches, and how it will be verified. Ask about anything that is missing.
2. **For a change to an interface or a stored format, write the design down first.** A change to an interface starts with the block's `SPEC.md`: the requirement text, then the proto file, then the conformance suite, then the implementations. Put it in the same pull request or an earlier one. Review it with fresh reviewers by following [design-review](.agents/skills/design-review/SKILL.md). [change-block](.agents/skills/change-block/SKILL.md) lists every file such a change touches, in order.
3. **Implement the agreed scope.** Behavior that a caller can observe is tested in the conformance suite, under its requirement number. Other tests cover only what the suite cannot see. Do not add tests only for coverage.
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

Build, code generation and tests run in containers. They need only `make`, `bash` and Docker, and no local toolchain:

```
make ci
```

`make ci` runs these targets in order. Each can be run alone.

| Target | What it does |
|---|---|
| `make generate` | Writes the Go and Python code generated from the proto files into the tree |
| `make verify` | Checks license headers, formatting, `go vet`, `go.mod`, that no conformance suite imports an implementation, and that the generated files are what the proto files generate |
| `make test` | Runs the Go tests, with the race detector, against a PostgreSQL started for them |
| `make image` | Builds the image, tagged `trajectory-store:dev` unless `IMAGE` says otherwise |
| `make conformance` | Runs the conformance suite against the image: the durable profile on PostgreSQL, with both containers killed between the two phases, and the core profile on the in-memory backend |
| `make python-check` | Runs the Python client check on the oldest supported and the latest runtimes, against both stores |
| `make miles-unit` | Runs the tests of the Miles adapter that need no Miles, against the image on the in-memory backend |

`make miles-test` is not part of `make ci`. It runs every test of the Miles adapter in a Miles image, which is tens of gigabytes, pinned by digest in `hack/versions.env`. Run it for a change under `integrations/miles`.

`make clean` removes the containers, the network and the caches that the targets leave. The versions of every tool are pinned in `hack/versions.env`.

`go test ./...` runs the conformance suite against the server core on the in-memory backend. It also runs it on PostgreSQL when `TEST_POSTGRES_URL` holds the address of one, and fails without one when `REQUIRE_POSTGRES` is set.

## Pull requests and commits

- One concern per pull request. Follow the [pull request template](.github/PULL_REQUEST_TEMPLATE.md).
- Describe what the change does and how it was verified. Leave out the history of how you got there.
- Fill the Requirements section of the template: one line per requirement number with what happened to it, such as `TS-12 changed`, `TS-59 added`, `TS-7 retired` or `TS-14 check added`.
- When the change touches no requirement, write `None:` and the reason.
- Disclose in the pull request description whether AI tools were used and how. Do not add AI co-author or similar trailers to commit messages.
- The person who submits a change is its author of record and is responsible for all of it.

## Style

- Go: `gofmt` and `go vet` clean. Error messages are specific and actionable. Comments explain why, not what.
- Documentation: plain language and short sentences. Describe the current state on its own terms, with no "previously", "now" or "this PR". State each fact once, in one place.
