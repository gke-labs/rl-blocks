# rl-blocks

rl-blocks is a set of composable, single-purpose building blocks for reinforcement learning post-training of foundation models.

Each block is one small interface with a specification, a conformance suite and at least two implementations. An existing RL framework can adopt one block without taking the rest, and anyone can implement a block on their own infrastructure. [What a block is](docs/blocks.md) defines the pattern.

## Blocks

| Block | What it does | Status |
|---|---|---|
| [Trajectory Store](docs/trajectory-store.md) | A durable record of agent episodes, saved one model call at a time, so episodes and finished rollouts survive the loss of the processes that produced them | early development |

## Layout

| Path | Contents |
|---|---|
| `proto/` | Interface definitions. The source of truth for every interface |
| `blocks/<block>/` | The block's specification, implementing guide, conformance suite, server core and backends |
| `api/` | Go code generated from `proto/`, and Go client code such as the ATIF mapping |
| `cmd/` | Go commands: the servers and the conformance commands |
| `python/` | Python clients |
| `internal/` | Go helpers shared by the blocks' tests |
| `integrations/` | Adapters that connect an RL framework to the blocks. [Miles](docs/miles.md) |
| `deploy/` | Kubernetes manifests |
| `images/` | Dockerfiles |
| `docs/` | The block pattern and the user guides |
| `Makefile`, `hack/` | The build and test entry point, its scripts and the pinned tool versions |
| `.agents/skills/` | Step-by-step workflows for coding agents |

## Contributing

This project is licensed under the [Apache 2.0 License](LICENSE).

We welcome contributions! Please see [CONTRIBUTING.md](CONTRIBUTING.md) for more information.

We follow [Google's Open Source Community Guidelines](https://opensource.google.com/conduct/).

## Disclaimer

This is not an officially supported Google product.

This project is not eligible for the Google Open Source Software Vulnerability Rewards Program.
