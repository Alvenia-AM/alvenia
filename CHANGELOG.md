# Changelog

Every notable change of Alvenia is listed here, newest first, in the format of [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html): until 1.0.0, a minor version may break compatibility, and its notes say how. Each release lists the vulnerabilities it fixes, with their identifiers.

## [Unreleased]

### Added

- API routes to read, change and delete blob stores, to change repositories, to read the permissions on a repository, to read, change and delete users, and for each user to list and revoke their own tokens. Where data lives (a blob store's location, a repository's blob store) never changes; the last administrator cannot be deleted or demoted; a new password ends the user's web sessions.

## [0.1.0-rc.1] - 2026-12-08

First pre-release.

### Added

- Hosted, proxy and group repositories for Maven, npm, PyPI, Docker (OCI) and raw files, on file system or S3 blob stores, with content stored once per digest.
- Users, administrators, per-repository read and write permissions, anonymous read, and tokens usable by every client; a token is issued with a password or a web session, never with another token.
- Cleanup of assets unused for a set number of days, and of the blobs no asset references, by the `worker` command.
- REST administration API under `/api/v1/`, generated from its OpenAPI 3.1 contract `api/openapi.yaml`, against which every request is validated; the contract is served at `/api/v1/openapi.json`, rendered at `/api/v1/docs` and attached to each release, and errors are problem details (RFC 9457).
- Go client of the API generated from the contract, `github.com/alvenia-am/alvenia/api/client`.
- Web interface: repositories, folders, files with their digest and client setup, search, a guide to how Alvenia works, token management, administration with a one-click quick start, light and dark themes.
- Live refresh of the home and folder pages over a WebSocket, fed by every instance through PostgreSQL notifications.
- Proxy repositories refuse to connect to loopback, private and link-local addresses, after redirects and DNS resolution included, unless `ALVENIA_PROXY_ALLOW_NETWORKS` allows their network.
- `healthcheck` command, used by the image's `HEALTHCHECK`.
- Licensed under the EUPL-1.2, with contributions under a Contributor License Agreement.
