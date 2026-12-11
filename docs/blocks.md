# What a block is

rl-blocks standardizes interfaces. Each block is one interface that an RL system needs, defined so that anyone can implement it on their own infrastructure. This repository ships an implementation of every block, but the interface is the product: a caller written against a block works with any implementation that conforms.

This page defines what every block contains and when a block is finished. It applies to every block in this repository.

## The parts of a block

| Part | Path | What it is |
|---|---|---|
| Interface | `proto/rl_blocks/<block>/<version>/` | The calls and messages. Generated code and clients come from this. Where a block's job is to speak a wire format that already exists, the spec names that format in place of a proto file |
| Spec | `blocks/<block>/SPEC.md` | What a conforming implementation must do, as numbered requirements. It names no implementation |
| Conformance suite | `blocks/<block>/conformance/` | A program that takes the address of any implementation and checks it against the numbered requirements. It brings its own fixtures: stand-ins for whatever the block talks to, so that what the block does to them can be checked too |
| Implementations | `blocks/<block>/` | At least two that pass the suite. One of them needs no outside infrastructure, so that anyone can run the block in a test |
| Implementing guide | `blocks/<block>/IMPLEMENTING.md` | How to build your own implementation and prove that it conforms |

Clients live under `python/` and `api/`. Adapters for RL frameworks live under `integrations/`. Manifests live under `deploy/`.

### Blocks with a backend seam

Many blocks are rules on top of some infrastructure: a database, a sandbox runtime, an object store. For those, this repository writes the rules once and puts the infrastructure behind a small Go interface:

| Part | Path | What it is |
|---|---|---|
| Server core | `blocks/<block>/server/` | The rules of the spec, on top of a backend interface |
| Backends | `blocks/<block>/backends/<name>/` | Implementations of that interface, one of them in memory |

The backend interface is a convenience of this repository. It is not part of the standard, it has no version of its own, and it may change. What makes an implementation conform is the suite, not the interface it is built on.

## Two ways to bring your own implementation

| Level | You write | You keep | When it fits |
|---|---|---|---|
| Whole block | Everything behind the interface, in any language | Only the interface definition | You have your own platform, language or infrastructure model |
| Backend only | The block's backend interface, in Go | The server core, with all the rules of the spec | The block has a backend seam, and you only want different infrastructure underneath |

The same conformance suite checks both.

## Rules for every block

1. **The spec is normative. An implementation is an example.** Where the spec and an implementation in this repository disagree, the implementation is wrong.
2. **Every requirement has a number,** such as `TS-12`. A requirement says what can be observed through the block's interface or at the suite's fixtures. It does not say how to store or compute anything.
3. **Every requirement says how the suite checks it:** directly, by stress (many attempts, since one cannot prove it), across a restart, or not at all. The suite reports results per requirement, in a form a program can read.
4. **Limits are stated as minimums.** For example "accepts at least 1000 lookups per call". An implementation may accept more. Where performance is the point of a block, a floor on performance is a requirement like any other.
5. **Values that callers must not interpret are opaque.** A token, a page marker or a reference is a string whose content belongs to the implementation.
6. **A block depends on another block only through that block's interface, at an address it is given.** It never depends on an implementation. A block whose job does not need another block must work alone.
7. **A block does not interpret what it only stores or forwards.** Its spec lists what it reads and why.
8. **Nothing in an interface or a spec names a vendor, a product or a storage engine.** The one exception is an existing wire format that the block must speak.

## Conformance profiles

A spec may define profiles. Every block has at least these two:

| Profile | Meaning |
|---|---|
| core | Every requirement that does not depend on surviving a restart |
| durable | The core profile, plus the requirements that data survives a restart |

An implementation that keeps its state in memory conforms to the core profile. It is still useful in tests and small setups, and it proves that the spec can be implemented from scratch.

## Versions

- An interface and its spec share a version, such as `v1alpha1`. An alpha version may change without notice.
- The suite carries the version of the spec it checks.
- A requirement number is never reused. A requirement that is removed keeps its number, marked as retired.
- Requirements are rows of tables whose first column is headed `#` and that have a column headed `Checked`. That cell starts with `yes`, `stress`, `restart` or `no`. The row of a retired requirement starts its text with `Retired` and leaves the cell empty. A test in the suite compares these tables with the suite's own table of checks.
- Each block has a short prefix for its requirement numbers, listed below.

| Block | Prefix | Version |
|---|---|---|
| [Trajectory Store](../blocks/trajectory-store/SPEC.md) | TS | v1alpha1 |

## When a block is finished

- The interface, the spec and the implementing guide exist.
- The suite covers every requirement that can be checked.
- At least two implementations pass the suite: one at the durable profile, and one that needs no outside infrastructure, at the core profile or better.
- A caller written only against the interface has been run against both of those implementations.

## Adding or changing a block

A change to an interface starts with the spec. Change the requirement text first, then the interface definition, then the conformance suite, then the implementations. The [design-review](../.agents/skills/design-review/SKILL.md) skill reviews the spec, and the [code-review](../.agents/skills/code-review/SKILL.md) skill reviews the rest.
