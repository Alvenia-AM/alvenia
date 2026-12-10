# Alvenia

[![CI](https://github.com/Alvenia-AM/alvenia/actions/workflows/ci.yml/badge.svg)](https://github.com/Alvenia-AM/alvenia/actions/workflows/ci.yml) [![Quality gate](https://sonarcloud.io/api/project_badges/measure?project=alvenia-am_alvenia&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=alvenia-am_alvenia) [![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/Alvenia-AM/alvenia/badge)](https://scorecard.dev/viewer/?uri=github.com/Alvenia-AM/alvenia) [![OpenSSF Best Practices](https://www.bestpractices.dev/projects/17682/badge)](https://www.bestpractices.dev/projects/17682) [![License: EUPL-1.2](https://img.shields.io/badge/license-EUPL--1.2-blue)](LICENSE) [![CLA assistant](https://cla-assistant.io/readme/badge/Alvenia-AM/alvenia)](https://cla-assistant.io/Alvenia-AM/alvenia)

European artifact repository manager: it stores, proxies and serves build artifacts and packages, as an alternative to Sonatype Nexus and JFrog Artifactory. Architecture decisions are in [PROJECT.md](PROJECT.md), changes in [CHANGELOG.md](CHANGELOG.md), how to report a vulnerability in [SECURITY.md](.github/SECURITY.md), and the rules of the community in [CODE_OF_CONDUCT.md](.github/CODE_OF_CONDUCT.md). The configuration of the tools (lint, release, Sonar, Renovate) lives under `.github/`.

Each format has three kinds of repositories: **hosted** (what you publish), **proxy** (a cache of a public registry) and **group** (one URL resolving through several repositories, first match wins).

| Format | Clients               | Repository URL                               |
|--------|-----------------------|----------------------------------------------|
| raw    | curl, any HTTP client | `/repository/<org>/<name>/<path>`            |
| maven2 | mvn, Gradle           | `/repository/<org>/<name>/`                  |
| npm    | npm, pnpm, yarn       | `/repository/<org>/<name>/`                  |
| docker | docker, podman        | `<host>/<org>/<name>/<image>:<tag>` (`/v2/`) |
| pypi   | pip, twine            | `/repository/<org>/<name>/simple/`           |

One instance serves several **organizations**, arranged in a tree (a ministry, its directorates, their services), each with its own repositories, blob stores, members and administrators; an installation starts with one, `default`, administered by the account `create-admin` makes, and every repository address names its organization. The **platform administrator** creates the organizations, manages the accounts and names each organization's administrators, but reaches no repository nor blob store of an organization they are not a member of. An **organization administrator** manages its repositories, blob stores, members and permissions, and those of every organization below it. A blob store serves the repositories of its organization and, when the organization shares it, of every organization below or of those it chooses and the ones under them; of two with one name, the nearest serves. Withdrawing a share leaves the repositories already in the blob store working, and names them. A member reaches the repositories a permission or anonymous read opens to them. A token is issued for one organization and reaches it and those below it only.

## Running it

Alvenia is one binary (`alvenia`) with one command per role, backed by PostgreSQL. The image runs `serve` by default. The web interface needs HTTPS, usually from a reverse proxy, or `localhost`: its session cookie is never sent over plain HTTP. Build tools, which use tokens, work either way.

```sh
docker run --rm -e ALVENIA_DATABASE_URL=postgres://alvenia:secret@db:5432/alvenia alvenia migrate
```

```sh
echo 'a-long-admin-password' | docker run --rm -i -e ALVENIA_DATABASE_URL=postgres://alvenia:secret@db:5432/alvenia alvenia create-admin admin
```

```sh
docker run -d -p 8081:8081 -e ALVENIA_DATABASE_URL=postgres://alvenia:secret@db:5432/alvenia alvenia
```

```sh
docker run -d -e ALVENIA_DATABASE_URL=postgres://alvenia:secret@db:5432/alvenia alvenia worker
```

| Command        | Role                                                              |
|----------------|-------------------------------------------------------------------|
| `migrate`      | applies the database migrations, safe to run from every instance  |
| `create-admin` | creates a platform administrator, the password read from stdin    |
| `serve`        | serves the repositories, the API and the web interface            |
| `worker`       | runs the cleanup passes                                           |
| `healthcheck`  | exits 0 when the local `serve` answers, the image's health check  |
| `version`      | prints the version                                                |

| Variable                       | Default       | Meaning                                                                  |
|--------------------------------|---------------|--------------------------------------------------------------------------|
| `ALVENIA_DATABASE_URL`         |               | PostgreSQL connection string, required                                   |
| `ALVENIA_LISTEN`               | `:8081`       | address `serve` binds                                                    |
| `ALVENIA_WORKER_INTERVAL`      | `1h`          | time between two cleanup passes of `worker`                              |
| `ALVENIA_PROXY_ALLOW_NETWORKS` |               | internal networks proxies may reach, such as `10.0.0.0/8,192.168.1.0/24` |
| `ALVENIA_BLOB_ROOT`            | `/data/blobs` | holds a folder per organization for its file stores, the image's volume  |
| `ALVENIA_FILE_BLOB_STORES`     | `true`        | allows file blob stores; `false` on a hosted offer storing all in S3     |
| `ALVENIA_MAX_UPLOAD`           |               | ceiling of the upload limit of every repository, such as `2GiB`          |

Several `serve` instances can share the database and an S3 blob store. Docker uploads in progress are held by the instance that started them, so `/v2/` needs sticky sessions behind a load balancer. The home and folder pages refresh themselves through a WebSocket on `/ws`, fed by every instance through PostgreSQL notifications: a reverse proxy must pass the `Upgrade` and `Connection` headers there, as `docker/dev-stack/nginx/default.conf.template` does.

## Setting up repositories

Everything is administered through the REST API under `/api/v1beta/`. As an administrator of the organization, create a blob store, then repositories. A file blob store lives in the organization's folder of the blob root (`/data/blobs/default/` here), and a relative path starts there.

```sh
curl -u admin -H 'Content-Type: application/json' -d '{"name":"default","type":"file","config":{"path":"blobs"}}' http://localhost:8081/api/v1beta/organizations/default/blob-stores
```

```sh
curl -u admin -H 'Content-Type: application/json' -d '{"name":"maven-releases","format":"maven2","type":"hosted","blob_store":"default"}' http://localhost:8081/api/v1beta/organizations/default/repositories
```

```sh
curl -u admin -H 'Content-Type: application/json' -d '{"name":"maven-central","format":"maven2","type":"proxy","blob_store":"default","remote_url":"https://repo1.maven.org/maven2/"}' http://localhost:8081/api/v1beta/organizations/default/repositories
```

```sh
curl -u admin -H 'Content-Type: application/json' -d '{"name":"maven-public","format":"maven2","type":"group","members":["maven-releases","maven-central"]}' http://localhost:8081/api/v1beta/organizations/default/repositories
```

An organization is created under a parent by one of its administrators, or as a root by the platform administrator, who then names its first administrator:

```sh
curl -u admin -H 'Content-Type: application/json' -d '{"slug":"treasury","name":"Treasury","parent":"default"}' http://localhost:8081/api/v1beta/organizations
```

```sh
curl -u admin -X PUT -H 'Content-Type: application/json' -d '{"role":"admin"}' http://localhost:8081/api/v1beta/organizations/treasury/members/ann
```

An S3 blob store takes `{"endpoint", "region", "bucket", "prefix", "access_key", "secret_key", "insecure"}`; its secret key is never returned. A repository also takes `anonymous_read` (anyone may download), `metadata_max_age_seconds` (how long a proxy trusts a cached index, 86400 by default) and `cleanup_unused_days` (the worker deletes assets unused for that long).

Blob stores, repositories, users and permissions are also read, changed and deleted through the API, and each user lists and revokes their own tokens under `/api/v1beta/me/tokens`. What says where data lives never changes: the path of a file blob store, the endpoint, bucket and prefix of an S3 one, and the blob store of a repository; only an S3 store's credentials and access settings do. A repository's name, format and type stay too. A deleted repository leaves the groups it belongs to. A blob store still used by a repository or holding blobs cannot be deleted, an organization is deleted only once it has no sub-organization, repository nor blob store left, and the last platform administrator can neither be deleted nor lose the role.

A proxy never connects to a loopback, private or link-local address, even when its remote redirects there, so a compromised remote cannot make Alvenia read the internal network. A remote, or an HTTP proxy, hosted on that network is allowed with `ALVENIA_PROXY_ALLOW_NETWORKS`.

The API is described by its OpenAPI 3.1 contract, [`api/openapi.yaml`](api/openapi.yaml), from which the server is generated: a running Alvenia serves it at `/api/v1beta/openapi.json` and renders it at `/api/v1beta/docs`, and each release carries it. Errors are problem details ([RFC 9457](https://www.rfc-editor.org/rfc/rfc9457)), served as `application/problem+json`. Go programs can use the client generated from the same contract, `github.com/alvenia-am/alvenia/api/client`.

Clients authenticate with HTTP Basic, the password or a token (`alv_...`) as password, or with `Authorization: Bearer <token>`. The web interface at `/` lists the repositories you may read, browses them, searches files by path and shows each repository's client setup; `/guide` explains how Alvenia works, `/tokens` lets each user issue and revoke their tokens, `/admin/<org>/` gives an organization's administrators its repositories, members and blob stores, and `/platform/` gives the platform administrator the organizations and accounts. Each section has a filterable list, a step-by-step creation and a page to change or delete one, applying the same rules as the API; a hosted, proxy and group trio per ecosystem is set up in one click.

## Configuring the clients

Maven, in `~/.m2/settings.xml`, with the group as mirror and the hosted repository in the project's `distributionManagement`:

```xml
<mirrors><mirror><id>alvenia</id><mirrorOf>*</mirrorOf><url>https://repo.example.org/repository/default/maven-public/</url></mirror></mirrors>
<servers><server><id>alvenia</id><username>me</username><password>alv_...</password></server></servers>
```

npm, in `.npmrc`; the token line must name the exact repository path:

```ini
registry=https://repo.example.org/repository/default/npm-all/
//repo.example.org/repository/default/npm-all/:_authToken=alv_...
```

Docker:

```sh
docker login repo.example.org && docker pull repo.example.org/default/docker-all/library/alpine:3.20
```

pip and twine, which ask for the username and the token when the repository requires them:

```sh
pip install --index-url https://repo.example.org/repository/default/pypi-all/simple/ requests
```

```sh
twine upload --repository-url https://repo.example.org/repository/default/pypi-hosted/ dist/*
```

## Developing

The [dev stack](docker/dev-stack/README.md) runs the whole application locally with docker compose. Go is run from its image; the database tests need a PostgreSQL and are skipped without `TEST_DATABASE_URL`. They use the dev stack's, each test in a throwaway schema, with `POSTGRES_PASSWORD` as set in `docker/dev-stack/.env`.

```sh
docker run --rm --network host -u "$(id -u):$(id -g)" -e HOME=/tmp -e TEST_DATABASE_URL="postgres://alvenia:$POSTGRES_PASSWORD@127.0.0.1:55433/alvenia?sslmode=disable" -v "$PWD:/src" -w /src golang:1.27 go test -race ./...
```

A change of the API starts in `api/openapi.yaml`; `go generate ./...` then regenerates the server interface (`internal/api/openapi.gen.go`) and the client (`api/client/client.gen.go`), and the compiler points at every handler left to adapt. `test/clients/run.sh` runs the real clients (curl, mvn, npm, docker, pip and twine) against a fresh server in containers; it needs Docker and Internet access. The browser script of the web interface is tested in a simulated DOM (jsdom) with Node: `docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD:/repo" -w /repo/test/js node:26-alpine sh -c 'npm ci --ignore-scripts && npm test'`. The linters run with `golangci-lint run --config .github/golangci.yml ./...`. On every push and pull request, the CI checks that the module is tidy, runs go vet, golangci-lint, checks that the generated code matches the API contract, lints the contract and refuses a breaking change of it, runs the tests with the race detector against PostgreSQL 17, the browser script tests and govulncheck, checks that every file declares its licence ([REUSE](https://reuse.software)) and that every dependency is under a licence the EUPL can include, then runs the SonarQube Cloud analysis. Dependencies, actions and base images are pinned and kept up to date by Renovate.

Contributions are welcome: see [CONTRIBUTING.md](.github/CONTRIBUTING.md).

## Releases

A tag `vX.Y.Z` publishes the binaries for Linux, macOS and Windows, with an SBOM each, and the image `ghcr.io/alvenia-am/alvenia` for amd64 and arm64. Builds are reproducible. The checksums file and the image are signed with cosign by the release workflow, and both carry SLSA provenance:

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json --certificate-identity-regexp '^https://github.com/Alvenia-AM/alvenia/.github/workflows/release.yml@refs/tags/v' --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
```

```sh
cosign verify --certificate-identity-regexp '^https://github.com/Alvenia-AM/alvenia/.github/workflows/release.yml@refs/tags/v' --certificate-oidc-issuer https://token.actions.githubusercontent.com ghcr.io/alvenia-am/alvenia:<version>
```

```sh
gh attestation verify alvenia_<version>_linux_amd64.tar.gz --repo Alvenia-AM/alvenia
```

## License

Copyright (c) 2026 SOBER-IT. Alvenia is licensed under the [European Union Public Licence v1.2](LICENSE) only (EUPL-1.2). Contributions are accepted under the [Contributor License Agreement](.github/CLA.md). Third-party files keep their own licences, listed in [REUSE.toml](REUSE.toml) with their texts in [LICENSES/](LICENSES).
