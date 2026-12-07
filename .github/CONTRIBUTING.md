<!-- SPDX-License-Identifier: EUPL-1.2 -->
# Contributing to Alvenia

Thank you for helping. Bugs and ideas go to the [issues](https://github.com/Alvenia-AM/alvenia/issues), with the templates provided; vulnerabilities never do: follow [SECURITY.md](SECURITY.md). Everything written in the project, code, commits, pull requests and discussions, is in English, and every participant follows the [code of conduct](CODE_OF_CONDUCT.md).

## Contributor License Agreement

Alvenia is published under the [EUPL-1.2](../LICENSE) and also offered under commercial terms. To accept your pull request, we need your agreement to the [Contributor License Agreement](CLA.md): you keep the copyright of your work and grant SOBER-IT the licences to distribute it under both. On your first pull request, [CLA Assistant](https://cla-assistant.io) posts a link where you sign it with your GitHub account; your signature covers your later contributions too. SOBER-IT commits to keep every contribution available under the open source licence. If you contribute as part of your job, your employer must agree too: either it waives its rights on your contributions, or it accepts the CLA as a company, as its section 7 describes.

## Making a change

1. Open an issue first for anything beyond a small fix, so the approach is agreed before you write it.
2. Fork the repository and create a branch from `main`.
3. Write the change with its tests: a new behaviour comes with the tests that pin it, and a fix comes with a test that fails without it.
4. Run the checks locally: `go vet ./...`, `golangci-lint run --config .github/golangci.yml ./...` and the tests, as the [README](../README.md#developing) describes; the database tests need a PostgreSQL.
5. Add a line under `[Unreleased]` in [CHANGELOG.md](../CHANGELOG.md) when users can see the change.
6. Open a pull request against `main` and fill in its template. The CI must pass: tests with the race detector, linters, govulncheck, licence checks and the SonarQube Cloud quality gate.

## Conventions

- Commit messages and pull request titles follow `type(scope): imperative subject`, with `feat`, `fix`, `refactor`, `test`, `doc`, `ci`, `build`, `chore` or `perf` as type.
<!-- REUSE-IgnoreStart -->
- Every source file starts with `SPDX-License-Identifier: EUPL-1.2` in a comment; the CI checks it.
<!-- REUSE-IgnoreEnd -->
- Pull requests are merged by squash: the title becomes the commit message on `main`.
