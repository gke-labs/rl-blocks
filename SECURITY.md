# Security

## Reports

Report a vulnerability in private, through GitHub's private vulnerability reporting for this repository: open the **Security** tab and choose **Report a vulnerability**. Do not open a public issue or pull request for it.

- **Include:** the block and version, what an attacker can do, and the steps to reproduce it.
- **Response:** a maintainer answers in the report thread, and the fix and the advisory are published together.

## Scope

- **Covered:** the interfaces, the server cores and backends, the clients, the manifests under `deploy/` and the build scripts.
- **Not provided by a block:** authentication, authorization and quotas. Each spec lists what it leaves out. Run a block only on a network you trust, or behind a component that authenticates callers.

## Changes

Every pull request answers the "Security impact" section of the [template](.github/PULL_REQUEST_TEMPLATE.md).
