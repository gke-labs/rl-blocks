---
name: implement-block
description: Implement an rl-blocks block on the user's own infrastructure, in the user's own repository, and prove that it conforms with the block's conformance suite. Use when someone wants their own implementation of a block rather than a change to this repository.
---

# Implement a block

The goal is an implementation of one block that passes that block's conformance suite. It lives in the user's repository. Nothing in this repository changes.

## Steps

1. **Read the definition.** Read [docs/blocks.md](../../../docs/blocks.md), then the block's `blocks/<block>/SPEC.md` and `blocks/<block>/IMPLEMENTING.md`. The spec is the definition of correct. The code in this repository is an example of it and nothing more.
2. **Find out what the infrastructure offers.** Ask the user which storage or runtime the implementation must use, which language, and how it is deployed. Compare that with what the implementing guide says each level needs.
3. **Choose a level,** with the user. The implementing guide lists the levels and when each fits. Choose the backend level when the block has one and the infrastructure can give what it asks for, since the rules of the spec are then already written. Choose the whole block otherwise.
4. **Choose a profile.** Use `durable` when the data must survive a restart, and `core` otherwise.
5. **Generate the stubs** from the block's proto file under `proto/`, in the user's repository. Never edit the proto file, and never hand-edit generated code.
6. **Implement** in the user's repository, following its conventions. Work through the spec one numbered requirement at a time. Do not copy rules from the example code: where it and the spec differ, the spec is right.
7. **Run the conformance suite** against the running implementation, as the implementing guide shows. Fix what fails and run it again, until every check of the chosen profile passes. A check that fails is never skipped, and the suite is never changed to make it pass.
8. **Report** to the user:
   - the level and the profile
   - the summary line of the final run, and its JSON report
   - every requirement that is not checked by the suite, and how the implementation meets it
   - every requirement that the infrastructure cannot satisfy, with the reason. That is feedback on the spec, so offer to raise it with the maintainers of this repository
   - the limits of the implementation where they are above the minimums

## Rules

- The proto file, the meaning of its fields and the numbered requirements are fixed. An implementation may decide only what the spec lists as its own to decide.
- The implementation does not depend on code of this repository, except for the server core when the backend level is chosen.
- Do not describe an implementation as conforming unless the suite was run against it and every check of the profile passed.
