# Alvenia

[![CI](https://github.com/Alvenia-AM/alvenia/actions/workflows/ci.yml/badge.svg)](https://github.com/Alvenia-AM/alvenia/actions/workflows/ci.yml) [![Quality gate](https://sonarcloud.io/api/project_badges/measure?project=alvenia-am_alvenia&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=alvenia-am_alvenia) [![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/Alvenia-AM/alvenia/badge)](https://scorecard.dev/viewer/?uri=github.com/Alvenia-AM/alvenia) [![OpenSSF Best Practices](https://www.bestpractices.dev/projects/17682/badge)](https://www.bestpractices.dev/projects/17682) [![License: EUPL-1.2](https://img.shields.io/badge/license-EUPL--1.2-blue)](LICENSE) [![CLA assistant](https://cla-assistant.io/readme/badge/Alvenia-AM/alvenia)](https://cla-assistant.io/Alvenia-AM/alvenia)

European artifact repository manager: it stores, proxies and serves build artifacts and packages, as an alternative to Sonatype Nexus and JFrog Artifactory. Architecture decisions are in [PROJECT.md](PROJECT.md), changes in [CHANGELOG.md](CHANGELOG.md), how to report a vulnerability in [SECURITY.md](.github/SECURITY.md), and the rules of the community in [CODE_OF_CONDUCT.md](.github/CODE_OF_CONDUCT.md). The configuration of the tools (lint, release, Sonar, Renovate) lives under `.github/`.

A format has up to three kinds of repositories: **hosted** (what you publish), **proxy** (a cache of a public registry) and **group** (one URL resolving through several repositories, first match wins; the lists of a package's versions are merged, the first repository winning a version). APT, Yum and Alpine have no group: it would recompute and sign a whole distribution at every change of a member.

| Format      | Clients               | Repository URL                               |
|-------------|-----------------------|----------------------------------------------|
| raw         | curl, any HTTP client | `/repository/<org>/<name>/<path>`            |
| maven2      | mvn, Gradle           | `/repository/<org>/<name>/`                  |
| npm         | npm, pnpm, yarn       | `/repository/<org>/<name>/`                  |
| docker      | docker, podman        | `<host>/<org>/<name>/<image>:<tag>` (`/v2/`) |
| pypi        | pip, twine            | `/repository/<org>/<name>/simple/`           |
| helm        | helm, curl            | `/repository/<org>/<name>/` (`index.yaml`)   |
| go          | go (GOPROXY), curl    | `/repository/<org>/<name>/`                  |
| gitlfs      | git, git-lfs          | `/repository/<org>/<name>/info/lfs`          |
| r           | R, curl               | `/repository/<org>/<name>/` (`src/contrib/`) |
| conda       | conda, mamba, curl    | `/repository/<org>/<name>/` (a channel)      |
| composer    | composer, curl        | `/repository/<org>/<name>/`                  |
| cargo       | cargo                 | `sparse+/repository/<org>/<name>/`           |
| nuget       | dotnet, nuget         | `/repository/<org>/<name>/index.json`        |
| conan       | conan 2               | `/repository/<org>/<name>/`                  |
| rubygems    | gem, bundler          | `/repository/<org>/<name>/`                  |
| apt         | apt                   | `/repository/<org>/<name>/` (`dists/`)       |
| yum         | dnf, yum              | `/repository/<org>/<name>/` (`repodata/`)    |
| terraform   | terraform, tofu       | `/repository/<org>/<name>/v1/`               |
| alpine      | apk                   | `/repository/<org>/<name>/<branch>/<repo>/`  |
| swift       | swift                 | `/repository/<org>/<name>/`                  |
| huggingface | hf, huggingface_hub   | `/repository/<org>/<name>` (`HF_ENDPOINT`)   |

One instance serves several **organizations**, arranged in a tree (a ministry, its directorates, their services), each with its own repositories, blob stores, members and administrators; an installation starts with one, `default`, administered by the account `create-admin` makes, and every repository address names its organization. The **platform administrator** creates the organizations, manages the accounts and names each organization's administrators, but reaches no repository nor blob store of an organization they are not a member of. An **organization administrator** manages its repositories, blob stores, members and permissions, and those of every organization below it. A blob store serves the repositories of its organization and, when the organization shares it, of every organization below or of those it chooses and the ones under them; of two with one name, the nearest serves. Withdrawing a share leaves the repositories already in the blob store working, and names them. A member reaches the repositories a permission or anonymous read opens to them. A token is issued for one organization and reaches it and those below it only.

## Running it

Alvenia is one binary (`alvenia`) with one command per role, backed by PostgreSQL. The image runs `serve` by default. The web interface needs HTTPS, usually from a reverse proxy, or `localhost`: its session cookie is never sent over plain HTTP. Build tools, which use tokens, work either way.

Every command but `healthcheck` and `version` reads the keys folder, `/etc/alvenia/keys` by default, which the first step creates once:

```sh
mkdir keys && for k in kek-1 index-1; do head -c 32 /dev/urandom | base64 > keys/$k; done && sudo chown -R 65532 keys && sudo chmod 0400 keys/*
```

```sh
docker run --rm -v "$PWD/keys:/etc/alvenia/keys:ro" -e ALVENIA_DATABASE_URL=postgres://alvenia:secret@db:5432/alvenia alvenia migrate --pre
```

```sh
echo 'a-long-admin-password' | docker run --rm -i -v "$PWD/keys:/etc/alvenia/keys:ro" -e ALVENIA_DATABASE_URL=postgres://alvenia:secret@db:5432/alvenia alvenia create-admin admin
```

`create-admin --password-file <path>` reads the password from a file instead, such as a mounted secret, and `--if-none` creates the administrator only while the platform has none, exiting 0 otherwise: what a Kubernetes Job running at each install and upgrade needs.

```sh
docker run -d -p 8081:8081 -v "$PWD/keys:/etc/alvenia/keys:ro" -e ALVENIA_DATABASE_URL=postgres://alvenia:secret@db:5432/alvenia alvenia
```

```sh
docker run -d -v "$PWD/keys:/etc/alvenia/keys:ro" -e ALVENIA_DATABASE_URL=postgres://alvenia:secret@db:5432/alvenia alvenia worker
```

| Command        | Role                                                              |
|----------------|-------------------------------------------------------------------|
| `migrate`      | `--pre` before a rollout, `--post` after it; see Upgrading below  |
| `create-admin` | creates a platform administrator, the password from stdin or file |
| `serve`        | serves the repositories, the API and the web interface            |
| `worker`       | runs the cleanup passes, answering `/healthz` on `ALVENIA_LISTEN` |
| `rotate-keys`  | renews every key now, under the newest key files of the folder    |
| `key-status`   | reports the keys in use, the unused key files and the keys due    |
| `healthcheck`  | exits 0 when the local `serve` or `worker` is healthy             |
| `version`      | prints the version                                                |

| Variable                       | Default             | Meaning                                                                  |
|--------------------------------|---------------------|--------------------------------------------------------------------------|
| `ALVENIA_DATABASE_URL`         |                     | PostgreSQL connection string, required                                   |
| `ALVENIA_KEYS_DIR`             | `/etc/alvenia/keys` | master keys and blind index keys that seal values at rest                |
| `ALVENIA_KEY_MAX_AGE`          | `8760h`             | age past which `worker` renews an organization key or a data key         |
| `ALVENIA_LISTEN`               | `:8081`             | address `serve` binds, and `worker` for its health check alone           |
| `ALVENIA_WORKER_INTERVAL`      | `1h`                | time between two cleanup passes of `worker`                              |
| `ALVENIA_PROXY_ALLOW_NETWORKS` |                     | internal networks proxies may reach, such as `10.0.0.0/8,192.168.1.0/24` |
| `ALVENIA_BLOB_ROOT`            | `/data/blobs`       | holds a folder per organization for its file stores, the image's volume  |
| `ALVENIA_FILE_BLOB_STORES`     | `true`              | allows file blob stores; `false` on a hosted offer storing all in S3     |
| `ALVENIA_MAX_UPLOAD`           |                     | ceiling of the upload limit of every repository, such as `2GiB`          |

### Keys

The names of the accounts and organizations, the configuration of the blob stores (S3 keys, endpoints, buckets, paths) and the signing keys of the repositories are sealed in the database with AES-256-GCM: a copy of the database alone reveals none of them. Each row has its own data key, wrapped by its organization's key, itself wrapped by a master key of the keys folder; a user's data key is wrapped by the master key directly. Deleting an organization deletes its key, and with it whatever copy of its values remains.

The keys folder holds `kek-<n>` files, the master keys, and `index-<n>` files, the keys that find an account by name without storing it in clear. Each holds 32 random bytes in base64, readable by the image's user (uid 65532); a Kubernetes Secret mounted on `/etc/alvenia/keys` fits. Of each kind, the highest number serves new values and every file present opens or finds old ones. **Keep a copy of the folder apart from the database backups: without it, the sealed values are lost for good.**

Keys are renewed on three levels:

- **Organization keys and data keys**: `worker` renews those older than `ALVENIA_KEY_MAX_AGE`, once a year by default, an organization per transaction and accounts by batches of 500; renewing a data key seals its values again. Nothing to do by hand.
- **Master key**: add `kek-<n+1>` on every instance and restart them; the next `worker` pass, or `alvenia rotate-keys` at once, wraps every key under it.
- **Index key**: add `index-<n+1>` on every instance, restart them, then run `alvenia rotate-keys`, which indexes every name again in one transaction; until then, names are looked up under both keys.

`alvenia key-status` then lists the older key files nothing uses anymore. Remove them from the instances, but **archive them as long as the database backups that need them are kept**: restoring an older backup needs the keys it was sealed with.

Several `serve` instances can share the database and an S3 blob store, behind a load balancer with no sticky sessions: a Docker upload in progress is kept in the database and the blob store, so any instance continues it, and `worker` ends the uploads idle for a week. The home and folder pages refresh themselves through a WebSocket on `/ws`, fed by every instance through PostgreSQL notifications: a reverse proxy must pass the `Upgrade` and `Connection` headers there, as `docker/dev-stack/nginx/default.conf.template` does.

### Upgrading

The schema changes in two steps, so the old and the new version run side by side during a rollout:

1. `alvenia migrate --pre` with the new version, before the rollout: it only adds tables, columns and data.
2. Roll out `serve` and `worker`.
3. `alvenia migrate --post` once the rollout is over: it removes what no version reads any more. It refuses while a pre-migration is missing, or while a `serve` or `worker` of an older version has been seen in the last 90 seconds; every instance records the schema it reads every 30 seconds.

Roll back before step 3: once the post-migrations are applied, the previous version cannot run against the database any more. Both commands are safe to run from several places at once, and a second run applies nothing.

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

A proxy also takes `not_found_cache_seconds`, how long it remembers a path its remote lacks without asking it again (3600 by default, an index no longer than its max age), and `remote_auth`, the credentials it sends its remote: `{"type": "basic", "username", "password"}` or `{"type": "bearer", "token"}`, sealed and never returned, sent to the remote's host only and, for Docker, to the token service the remote names, which gives a Docker Hub proxy the limits of its account; `{"type": "none"}` removes them, and an update without `remote_auth` keeps them. A remote asking for mutual TLS takes `remote_certificate`, `{"certificate", "private_key"}`: the PEM chain, the leaf first, and its unencrypted PEM key, sealed and never returned, presented to the remote's host only; an expired certificate, or one whose extended key usage leaves out client authentication, is refused. The repository then reads its subject, expiry and SHA-256 fingerprint; `{"remove": true}` removes it, and an update without it keeps it. After 3 failures in a row of its remote (unreachable, 5xx or 429), a proxy stops asking it on every instance and serves its cached files, then tries it again after 30 seconds, a wait doubled at each failure up to 15 minutes; the first answer unblocks it. Each outage is kept, with its failures and last error, listed under `/organizations/{org}/repositories/{name}/outages` and on the repository's page.

A file a proxy lacks is sent to the client as its remote sends it, without waiting for the end of the download, which every client asking for it meanwhile follows from its start; it is cached once whole, atomically as ever. Until then it has no ETag, and a download that fails aborts the response, so that no client takes a truncated file for a whole one. Indexes, which the formats read before answering, are served once fetched.

Blob stores, repositories, users and permissions are also read, changed and deleted through the API, and each user lists and revokes their own tokens under `/api/v1beta/me/tokens`. What says where data lives never changes: the path of a file blob store, the endpoint, bucket and prefix of an S3 one, and the blob store of a repository; only an S3 store's credentials and access settings do. A repository's name, format and type stay too. A deleted repository leaves the groups it belongs to. A blob store still used by a repository or holding blobs cannot be deleted, an organization is deleted only once it has no sub-organization, repository nor blob store left, and the last active platform administrator can neither be deleted, nor lose the role, nor be disabled. A platform administrator disables an account, `"disabled": true` on `PUT /users/{username}` or from its page, but not their own: it can then neither sign in nor use a web session it opened, and keeps its memberships and permissions for when it is enabled again.

A hosted or group repository of a format whose clients check signatures signs its indexes with an OpenPGP key of its own, sealed in the database like the blob store secrets. At creation, Alvenia generates one with `signing_algorithm`, `ed25519` by default, or takes the armored private key given in `signing_key`, without a passphrase, such as the organization's own. Ed25519 needs GnuPG 2.1 or later on the clients: choose `rsa4096` for older systems whose tools read only RSA keys. Clients import the public key from `public.key` in the repository, and the repository lists the fingerprints in `signing_keys`. `POST .../repositories/<name>/signing-keys` replaces the key, generated or given, and chooses how: `transition_days` lets the old key sign on beside the new one for a planned rotation, so clients import the new key in time, and `public.key` serves both meanwhile; with none, as after a leak, every older key goes at once. A proxy passes its remote's signatures on.

A proxy never connects to a loopback, private or link-local address, even when its remote redirects there, so a compromised remote cannot make Alvenia read the internal network. A remote, or an HTTP proxy, hosted on that network is allowed with `ALVENIA_PROXY_ALLOW_NETWORKS`.

The API is described by its OpenAPI 3.1 contract, [`api/openapi.yaml`](api/openapi.yaml), from which the server is generated: a running Alvenia serves it at `/api/v1beta/openapi.json` and renders it at `/api/v1beta/docs`, and each release carries it. Errors are problem details ([RFC 9457](https://www.rfc-editor.org/rfc/rfc9457)), served as `application/problem+json`. Go programs can use the client generated from the same contract, `github.com/alvenia-am/alvenia/api/client`.

Clients authenticate with HTTP Basic, the password or a token (`alv_...`) as password, or with `Authorization: Bearer <token>`. The web interface at `/` lists the repositories you may read, browses them, searches files by path and shows each repository's client setup; `/guide` explains how Alvenia works, `/tokens` lets each user issue and revoke their tokens, `/admin/<org>/` gives an organization's administrators its repositories, members and blob stores, and `/platform/` gives the platform administrator the organizations and accounts. Each section has a filterable list, a step-by-step creation and a page to change or delete one, applying the same rules as the API; a hosted, proxy and group trio per ecosystem is set up in one click.

The web interface speaks English and French: the language chosen in its selector, kept on the account and in a cookie, else the browser's (`Accept-Language`), else English, with the dates, sizes and decimal separator of each. Its messages live in `internal/i18n/locales/`, one go-i18n JSON file per language, embedded in the binary: adding a language is adding a file, and a test fails when one misses a message of the English catalog. The refusals of the forms are translated too; the API keeps their English text in `detail` and adds their stable id in `code`.

## Configuring the clients

Maven, in `~/.m2/settings.xml`, with the group as mirror and the hosted repository in the project's `distributionManagement`:

```xml
<mirrors><mirror><id>alvenia</id><mirrorOf>*</mirrorOf><url>https://repo.example.org/repository/default/maven-public/</url></mirror></mirrors>
<servers><server><id>alvenia</id><username>me</username><password>alv_...</password></server></servers>
```

A group merges the `maven-metadata.xml` of its repositories: every version in Maven's order, the highest `latest` and `release`, every plugin prefix and the newest snapshot of a version, with the SHA-1, MD5, SHA-256 and SHA-512 of the merged file.

npm, in `.npmrc`; the token line must name the exact repository path:

```ini
registry=https://repo.example.org/repository/default/npm-all/
//repo.example.org/repository/default/npm-all/:_authToken=alv_...
```

A hosted repository takes `npm publish`, never over a version published before, even unpublished since, as npm does; publications of one package sent at once are applied one after the other. `npm dist-tag`, `npm deprecate` and `npm unpublish` work against it, a deprecation changing nothing of a version but its message; an unpublished version's tarball is deleted, and latest moves to the highest version left. `npm audit` through a group or a proxy asks the remote of its first proxy; a repository of hosted packages answers that it knows no advisory. A group merges a package's versions, dates and dist-tags from its repositories, the first winning each.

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

The index speaks HTML or JSON (PEP 691), as the client asks: `/simple/` lists the projects and a project page its files, those of a group's repositories merged (the first winning a file name), and a project page gives each file's sha256, the Python versions it installs on and, for a wheel, its core metadata at `<file>.metadata` (PEP 658), which pip reads without downloading the wheel. A file of a hosted repository is deleted by `DELETE` on its URL, its project's page then rewritten.

Helm, which reads the group's `index.yaml`; a chart is uploaded under the name `helm package` gives it, and a version once uploaded never changes:

```sh
echo "$ALVENIA_TOKEN" | helm repo add alvenia https://repo.example.org/repository/default/charts-all/ --username me --password-stdin
```

```sh
helm package my-chart && curl -u me --upload-file my-chart-1.0.0.tgz https://repo.example.org/repository/default/charts/
```

A proxy serves the charts its remote's index links under the remote's address, and caches them; a chart the remote's index links on another host is downloaded from there by the client.

Go modules, with the group as `GOPROXY`; the go command sends credentials only over HTTPS, from `~/.netrc`, and checks every module against the checksum database, so a private module is named in `GONOSUMDB`:

```sh
go env -w GOPROXY=https://repo.example.org/repository/default/go-all/ GONOSUMDB=example.com/private
```

The go command has no publish verb: a version is the three files `go mod download` caches, uploaded once each to the hosted repository, which checks that the `.info` names the version and the `.mod` the module, and lists a version once its three files are there:

```sh
for f in v1.0.0.info v1.0.0.mod v1.0.0.zip; do curl -u me --upload-file "$f" "https://repo.example.org/repository/default/go-hosted/example.com/private/lib/@v/$f"; done
```

Git LFS, in the project's `.lfsconfig`, naming the hosted repository its large files are pushed to; a group serves them too, to download. An object is kept only if its content hashes to its name, and the locking API is not served, which git-lfs reports before carrying on:

```ini
[lfs]
	url = https://repo.example.org/repository/default/lfs/info/lfs
```

R, in `~/.Rprofile`, with the group as repository; a hosted repository receives source packages at `src/contrib/`, each version once, and lists them in the `PACKAGES` it computes from their `DESCRIPTION`:

```r
options(repos = c(alvenia = "https://repo.example.org/repository/default/r-all/"))
```

```sh
R CMD build mypkg && curl -u me --upload-file mypkg_1.0.0.tar.gz https://repo.example.org/repository/default/r-hosted/src/contrib/
```

Conda, with the repository as a channel in `~/.condarc`; a hosted channel receives `.conda` and `.tar.bz2` packages at `<subdir>/`, each once, and computes each subdir's `repodata.json` from their `info/index.json`. A proxy passes its remote's repodata on as it is, compressed forms included; a group streams the repodata of its channels into one, serving no compressed form:

```yaml
channels:
  - https://repo.example.org/repository/default/conda-all/
```

```sh
curl -u me --upload-file mypkg-1.0.0-0.conda https://repo.example.org/repository/default/conda-hosted/noarch/
```

Composer, with the group as a repository of the project's `composer.json` and Packagist turned off; a hosted repository receives each version as a zip at `packages/<vendor>/<name>/<version>.zip`, once, and lists it in the metadata it computes from the zip's `composer.json`. A group expands Packagist's minified metadata to merge it; a package from Packagist is downloaded from where Packagist links it, such as GitHub:

```json
{"repositories": [{"type": "composer", "url": "https://repo.example.org/repository/default/composer-all/"}], "repositories-packagist": false}
```

```sh
composer config --global http-basic.repo.example.org me alv_... && git archive --format=zip -o lib.zip v1.0.0 && curl -u me --upload-file lib.zip https://repo.example.org/repository/default/composer-hosted/packages/acme/lib/1.0.0.zip
```

Cargo, by the sparse protocol, with the group replacing crates.io and a token as credential (Cargo sends it alone in the `Authorization` header, which Alvenia accepts); `cargo publish` sends a version to a hosted registry once, and the index is computed from what it describes. Yanking is not served:

```toml
# ~/.cargo/config.toml
[registry]
global-credential-providers = ["cargo:token"]

[registries.alvenia]
index = "sparse+https://repo.example.org/repository/default/cargo-all/"

[source.crates-io]
replace-with = "alvenia"

[source.alvenia]
registry = "sparse+https://repo.example.org/repository/default/cargo-all/"
```

```sh
cargo login --registry alvenia && cargo publish --registry alvenia
```

NuGet, by the V3 protocol, with the group as a package source; `dotnet nuget push` sends a version to a hosted feed once, its token as the API key, and the version lists are computed from the pushed packages. Searching, unlisting and deleting are not served:

```sh
dotnet nuget add source https://repo.example.org/repository/default/nuget-all/index.json --name alvenia --username me --password alv_... && dotnet nuget push MyLib.1.0.0.nupkg --source https://repo.example.org/repository/default/nuget-hosted/index.json --api-key alv_...
```

Conan 2, with the group as a remote; Conan logs in with a token as the password, which Alvenia hands back as the token Conan sends from then on. `conan upload` stores the files of each recipe and package revision in a hosted repository, which computes the latest revisions and the lists Conan reads; a package's settings stay in its `conaninfo.txt`, so `conan list` of a hosted package shows no settings:

```sh
conan remote add alvenia https://repo.example.org/repository/default/conan-all && conan remote login alvenia me -p alv_... && conan install --requires=zlib/1.3.1 -r alvenia
```

RubyGems, with the group as the source of a Gemfile, for Bundler by the compact index and for `gem install`, whose Marshal specification Alvenia writes; `gem push` sends a gem to a hosted repository once per name, version and platform, its token as the API key:

```sh
bundle config set --global https://repo.example.org/repository/default/rubygems-all/ me:alv_... && GEM_HOST_API_KEY=alv_... gem push mygem-1.0.0.gem --host https://repo.example.org/repository/default/rubygems-hosted
```

APT, hosted and proxy, with no group: a group would recompute and sign the whole of a distribution such as Debian's, hundreds of MB, at every change of a member, so clients list the hosted repository and the proxy as two sources. A `.deb` is sent by PUT with its distribution, and its component when not `main`; the hosted repository files it under `pool/`, computes `InRelease`, `Release` and the `Packages` lists from the packages it holds, and signs them with its key, served at `public.key`. A proxy passes its remote's indexes and signatures on, checked with the remote's own key. An `auth.conf` line without its scheme matches https only:

```sh
curl -u me --upload-file hello_1.0-1_amd64.deb 'https://repo.example.org/repository/default/apt-hosted/hello_1.0-1_amd64.deb?distribution=bookworm' && curl -fsSL -u me https://repo.example.org/repository/default/apt-hosted/public.key | sudo gpg --dearmor -o /usr/share/keyrings/alvenia.gpg && echo 'machine https://repo.example.org/repository/default/ login me password alv_...' | sudo tee /etc/apt/auth.conf.d/alvenia.conf && printf 'Types: deb\nURIs: https://repo.example.org/repository/default/apt-hosted/\nSuites: bookworm\nComponents: main\nSigned-By: /usr/share/keyrings/alvenia.gpg\n' | sudo tee /etc/apt/sources.list.d/alvenia.sources && sudo apt-get update
```

Yum and dnf, hosted and proxy, with no group for the reason APT has none. An `.rpm` is sent by PUT; the hosted repository files it under `Packages/`, computes `repomd.xml` and the `primary`, `filelists` and `other` metadata from the packages it holds, and signs `repomd.xml` with its key, served at `public.key`. A proxy passes its remote's metadata on, its packages checked with their distribution's key:

```sh
curl -u me --upload-file hello-1.0-1.x86_64.rpm https://repo.example.org/repository/default/yum-hosted/hello-1.0-1.x86_64.rpm && printf '[alvenia]\nname=Alvenia\nbaseurl=https://repo.example.org/repository/default/yum-hosted/\nusername=me\npassword=alv_...\nrepo_gpgcheck=1\ngpgkey=https://repo.example.org/repository/default/yum-hosted/public.key\n' | sudo tee /etc/yum.repos.d/alvenia.repo && sudo dnf install hello
```

Swift, hosted, proxy and group, by the Swift Package Registry protocol (SE-0292): a release is published by `swift package-registry publish`, once per version, and resolved by `.package(id:)`. Scopes and names compare case-insensitively. No URL is mapped to a package identifier, Alvenia validating no repository ownership:

```sh
swift package-registry set https://repo.example.org/repository/default/swift-all/ && swift package-registry login https://repo.example.org/repository/default/swift-all/ --username me --token alv_... && swift package-registry publish acme.LinkedList 1.0.0 --url https://repo.example.org/repository/default/swift-hosted/
```

Hugging Face, hosted, proxy and group, by the Hub's protocol that `huggingface_hub` and the libraries on it (transformers, datasets, vLLM) speak, `HF_ENDPOINT` naming the repository and `HF_TOKEN` carrying a token. One repository holds many models, datasets and spaces, each versioned as the Hub versions it, by commits, branches and tags; `hf upload` or `upload_folder` commits to a hosted repository, and a commit changing nothing returns its head. Large files go through Xet or Git LFS, whichever the client has, and Alvenia is the Xet service of its repositories: it stores the xorbs once their chunks hash to them, records a file once its chunks hash to its Xet hash and every term carries its verification hash, reads its content back for its SHA-256, rebuilds it for a client without Xet, and offers a deduplicating client only the chunks of files it may read, their hashes keyed. A commit names content its repository received, or that its client may read, never content of the blob store it only knows the SHA-256 of. A proxy of the Hub (`https://huggingface.co`) keeps the information on a branch and the tree of a revision for the index max age, fetches a large file through the Hub's Xet service into xorbs of its own, refused unless it hashes to its Xet hash and to the SHA-256 the Hub lists, and serves what it keeps while the Hub is down. The branch `main` of each project shows on the pages as its files; the cleanup of unused files leaves revisions alone, and the Hub's pull requests and discussions are not served.

```sh
HF_ENDPOINT=https://repo.example.org/repository/default/huggingface-hosted HF_TOKEN=alv_... hf upload acme/llm ./model && HF_ENDPOINT=https://repo.example.org/repository/default/huggingface-all HF_TOKEN=alv_... hf download acme/llm
```

Alpine, hosted and proxy, with no group for the reason APT has none. A `.apk` is sent by PUT into the folder of its architecture, under the name its `.PKGINFO` gives; the hosted repository computes each folder's `APKINDEX.tar.gz` and signs it the way apk verifies, with RSA keys, as apk reads no other: `keys/` lists them, the current one first, and each goes into `/etc/apk/keys` under its name. apk takes credentials in the repository's address. A proxy passes its remote's indexes on, checked with Alpine's own keys:

```sh
curl -u me --upload-file tree-2.1.1-r0.apk https://repo.example.org/repository/default/alpine-hosted/v3.21/main/x86_64/tree-2.1.1-r0.apk && wget -qO- https://me:alv_...@repo.example.org/repository/default/alpine-hosted/keys/ | while read k; do wget -qO /etc/apk/keys/"$k" https://me:alv_...@repo.example.org/repository/default/alpine-hosted/keys/"$k"; done && echo https://me:alv_...@repo.example.org/repository/default/alpine-hosted/v3.21/main >>/etc/apk/repositories && apk update && apk add tree
```

Terraform and OpenTofu, hosted, proxy and group, for modules and providers. A `host` block in `~/.terraformrc` gives a repository a registry name of its own, used in `source`; with no configuration, `<host>/<organization>__<repository>__<namespace>/<name>/<system>` reaches it through the server's discovery document, when the organization and the repository names hold no `__` nor dot and the whole stays within the 64 characters a namespace allows. A module's `.tar.gz` and a provider's `.zip` are sent by PUT, a provider's plugin protocols in `?protocols=` (5.0 by default); a hosted repository signs each provider version's `SHA256SUMS` with its key. A proxy keeps the archives its remote links, a module on GitHub as its tag's tarball. Terraform downloads an archive without the registry's token, so the registry answers an address signed for that file and valid ten minutes; a `.netrc` entry for the host works as well. The `network_mirror` installation method serves every provider from Alvenia without changing their `source`:

```sh
printf 'host "terraform-all.alvenia" {\n  services = {\n    "modules.v1" = "https://repo.example.org/repository/default/terraform-all/v1/modules/"\n    "providers.v1" = "https://repo.example.org/repository/default/terraform-all/v1/providers/"\n  }\n}\ncredentials "terraform-all.alvenia" {\n  token = "alv_..."\n}\n' >> ~/.terraformrc && curl -u me --upload-file vpc.tar.gz https://repo.example.org/repository/default/terraform-hosted/modules/acme/vpc/aws/1.0.0.tar.gz
```

## Developing

The [dev stack](docker/dev-stack/README.md) runs the whole application locally with docker compose. Go is run from its image; the database tests need a PostgreSQL and are skipped without `TEST_DATABASE_URL`. They use the dev stack's, each test in a throwaway schema, with `POSTGRES_PASSWORD` as set in `docker/dev-stack/.env`.

```sh
docker run --rm --network host -u "$(id -u):$(id -g)" -e HOME=/tmp -e TEST_DATABASE_URL="postgres://alvenia:$POSTGRES_PASSWORD@127.0.0.1:55433/alvenia?sslmode=disable" -v "$PWD:/src" -w /src golang:1.27 go test -race ./...
```

A change of the API starts in `api/openapi.yaml`; `go generate ./...` then regenerates the server interface (`internal/api/openapi.gen.go`) and the client (`api/client/client.gen.go`), and the compiler points at every handler left to adapt. `test/clients/run.sh` runs the real clients (curl, mvn, npm, docker, pip, twine, helm, go, git, git-lfs, R, conda, composer, cargo, dotnet, conan, gem and bundler) against a fresh server in containers; it needs Docker and Internet access. The browser script of the web interface is tested in a simulated DOM (jsdom) with Node: `docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD:/repo" -w /repo/test/js node:26-alpine sh -c 'npm ci --ignore-scripts && npm test'`. The linters run with `golangci-lint run --config .github/golangci.yml ./...`. On every push and pull request, the CI checks that the module is tidy, runs go vet, golangci-lint, checks that the generated code matches the API contract, lints the contract and refuses a breaking change of it, runs the tests with the race detector against PostgreSQL 17, the browser script tests and govulncheck, checks that every file declares its licence ([REUSE](https://reuse.software)) and that every dependency is under a licence the EUPL can include, then runs the SonarQube Cloud analysis. Dependencies, actions and base images are pinned and kept up to date by Renovate.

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
