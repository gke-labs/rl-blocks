# What a block is

rl-blocks standardizes interfaces. Each block is one interface that an RL system needs, defined so that anyone can implement it on their own infrastructure. This repository ships an implementation of every block, but the interface is the product: a caller written against a block works with any implementation that conforms.

This page defines what every block contains and when a block is finished. It applies to every block in this repository.

## The parts of a block

| Part | Path | What it is |
|---|---|---|
| Interface | `proto/rl_blocks/<block>/<version>/` | The calls and messages, as protobuf. Generated code and clients come from this |
| Spec | `blocks/<block>/SPEC.md` | What a conforming implementation must do, as numbered requirements. It names no implementation |
| Conformance suite | `blocks/<block>/conformance/` | A program that takes the address of any implementation and checks it against the numbered requirements |
| Server core | `blocks/<block>/server/` | The rules of the spec, written once, on top of a small storage or backend interface |
| Backends | `blocks/<block>/storage/<name>/` | Implementations of that backend interface. At least two, one of them in memory |
| Implementing guide | `blocks/<block>/IMPLEMENTING.md` | How to build your own implementation and prove that it conforms |

Clients live under `python/` and `api/`. Adapters for RL frameworks live under `integrations/`. Manifests live under `deploy/`.

## Two ways to bring your own implementation

| Level | You write | You keep | When it fits |
|---|---|---|---|
| Whole service | Everything behind the interface, in any language | Only the proto file | You have your own platform, language or storage model |
| Backend only | The block's backend interface, in Go | The server core, with all the rules of the spec | You only want different storage or infrastructure underneath |

The same conformance suite checks both. An implementation conforms when the suite passes against it, whatever it is built from.

## Rules for every block

1. **The spec is normative. An implementation is an example.** Where the spec and an implementation in this repository disagree, the implementation is wrong.
2. **Every requirement has a number,** such as `TS-12`. Requirements say what a caller can observe through the interface. They do not say how to store or compute anything.
3. **Every requirement that can be checked through the interface has a conformance test,** named for the requirement. The suite reports results per requirement, in a form a program can read.
4. **The spec states limits as minimums.** For example "accepts at least 1000 lookups per call". An implementation may accept more.
5. **Values that callers must not interpret are opaque.** A token, a page marker or a reference is a string whose content belongs to the implementation.
6. **A block holds no reference to another block.** It never calls another block. Callers and adapters hold the addresses.
7. **A block does not interpret what it stores or forwards** unless its spec says so.
8. **Nothing in the interface or the spec names a vendor, a product or a storage engine.**

## When a block is finished

- The interface, the spec and the implementing guide exist.
- The conformance suite covers every checkable requirement.
- At least two backends pass the suite, one of them in memory.
- An adapter or client that is written only against the interface has been run against both.

## Adding or changing a block

A change to an interface starts with the spec. Change the requirement text first, then the proto file, then the conformance suite, then the implementations. The [design-review](../.agents/skills/design-review/SKILL.md) skill reviews the spec, and the [code-review](../.agents/skills/code-review/SKILL.md) skill reviews the rest.
