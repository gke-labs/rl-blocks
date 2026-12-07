# rl-blocks

rl-blocks is a set of composable, single-purpose services for reinforcement learning post-training of foundation models.

Each service does one job behind a small interface, so an existing RL framework can adopt one without taking the rest.

## Services

| Service | What it does | Status |
|---|---|---|
| [Trajectory Store](docs/trajectory-store.md) | A durable record of agent episodes, saved turn by turn, so episodes and finished rollouts survive the loss of the processes that produced them | early development |

## Layout

| Path | Contents |
|---|---|
| `proto/` | Service definitions. The source of truth for every interface |
| `api/` | Go code generated from `proto/` |
| `cmd/`, `internal/` | Go services |
| `python/` | Python clients |
| `deploy/` | Kubernetes manifests |
| `images/` | Dockerfiles |
| `docs/` | Documentation |
| `hack/` | Build and test scripts |

## Contributing

This project is licensed under the [Apache 2.0 License](LICENSE).

We welcome contributions! Please see [docs/contributing.md](docs/contributing.md) for more information.

We follow [Google's Open Source Community Guidelines](https://opensource.google.com/conduct/).

## Disclaimer

This is not an officially supported Google product.

This project is not eligible for the Google Open Source Software Vulnerability Rewards Program.
