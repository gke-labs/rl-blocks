---
name: change-block
description: Change a block of this repository in the right order, from the spec to the documents. Use when adding, changing or retiring a call, a field or a requirement of a block.
---

# Change a block

A change to a block touches the files below, in this order. Each step builds on the one before it, so do not start with the code. To build your own implementation in your own repository, follow [implement-block](../implement-block/SKILL.md) instead.

## Steps

1. **Spec:** edit `blocks/<block>/SPEC.md`. Write the requirement text first.
   - A new requirement takes the next unused number. A number is never reused.
   - Every row that is not retired fills the Checked column: `yes`, `stress`, `restart` or `no`.
   - A requirement that is removed keeps its row. Its text becomes `Retired.`, followed by the number that replaces it when there is one, and its Checked cell is left empty.
   - Review the spec by following [design-review](../design-review/SKILL.md) before going on.
2. **Proto:** edit the block's file under `proto/`. Give every field and enum value a comment that states its meaning and its default. `AGENTS.md` says what a version may change.
3. **Generate:** run `make generate`. Never hand-edit the generated files.
4. **Suite:** in `blocks/<block>/conformance/`, add or change the check and its row in the `requirements` table, under the requirement number. Remove the row of a retired requirement. A requirement marked `no` keeps a row without a check.
5. **Core:** put the rule in `blocks/<block>/server/`. Add a test there only for what the suite cannot see.
6. **Backends:** change every backend under `blocks/<block>/backends/`, the in-memory one included. A backend stores and returns data and applies no rule.
7. **Clients:** update the Python client under `python/`, its check `hack/python_client_check.py`, and any hand-written client code under `api/`. The generated files there come from step 3.
8. **Docs:** update `blocks/<block>/IMPLEMENTING.md` and `docs/<block>.md`. Update `docs/blocks.md` when the version or the prefix changes.
9. **Verify:** follow [verify](../verify/SKILL.md), then [code-review](../code-review/SKILL.md).
10. **Pull request:** list each requirement touched in the Requirements section of the template, and answer its Security impact section.

## Rules

- The spec, the suite's table and the checks change in the same pull request. `make test` fails when the spec's tables and the suite's table disagree.
- A check that fails is fixed in the implementation. The suite changes only when the spec changed.
- A step that does not apply is skipped, not reordered.
