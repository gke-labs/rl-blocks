# How to contribute

We'd love to accept your patches and contributions to this project.

## Before you begin

### Sign our Contributor License Agreement

Contributions to this project must be accompanied by a
[Contributor License Agreement](https://cla.developers.google.com/about) (CLA).
You (or your employer) retain the copyright to your contribution; this simply
gives us permission to use and redistribute your contributions as part of the
project.

If you or your current employer have already signed the Google CLA (even if it
was for a different project), you probably don't need to do it again.

Visit <https://cla.developers.google.com/> to see your current agreements or to
sign a new one.

### Review our community guidelines

This project follows
[Google's Open Source Community Guidelines](https://opensource.google.com/conduct/).

## Contribution process

### Development process

The process is the same for a person and for a coding agent. Point your agent
at these files too.

- **Rules:** [AGENTS.md](AGENTS.md) holds the constraints, the workflow and the
  commands. It also says which constraints `make ci` enforces.
- **Blocks:** [docs/blocks.md](docs/blocks.md) defines what a block is. A change
  to a block starts with its `SPEC.md`.
- **Steps:** the skills under [.agents/skills/](.agents/skills/) are checklists:
  `change-block`, `verify`, `design-review` and `code-review`.
- **Checks:** run `make ci` before you open a pull request. It needs only
  `make`, `bash` and Docker.
- **Pull requests:** fill every section of the template. A maintainer merges.
- **Security:** report a vulnerability as [SECURITY.md](SECURITY.md) says, not
  in a public issue.

### Code reviews

All submissions, including submissions by project members, require review. We
use GitHub pull requests for this purpose. Consult
[GitHub Help](https://help.github.com/articles/about-pull-requests/) for more
information on using pull requests.
