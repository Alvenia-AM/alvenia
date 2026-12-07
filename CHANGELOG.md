# Changelog

Every notable change of Alvenia is listed here, newest first, in the format of [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html): until 1.0.0, a minor version may break compatibility, and its notes say how. Each release lists the vulnerabilities it fixes, with their identifiers.

## [Unreleased]

### Added

- Hosted, proxy and group repositories for Maven, npm, PyPI, Docker (OCI) and raw files, on file system or S3 blob stores, with content stored once per digest.
- Users, administrators, per-repository read and write permissions, anonymous read, and tokens usable by every client.
- Cleanup of assets unused for a set number of days, and of the blobs no asset references, by the `worker` command.
- REST administration API under `/api/v1/`.
- Web interface: repositories, folders, files with their digest and client setup, search, a guide to how Alvenia works, token management, administration with a one-click quick start, light and dark themes.
- Live refresh of the home and folder pages over a WebSocket, fed by every instance through PostgreSQL notifications.
