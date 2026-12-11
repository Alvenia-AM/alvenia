# Changelog

Every notable change of Alvenia is listed here, newest first, in the format of [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html): until 1.0.0, a minor version may break compatibility, and its notes say how. Each release lists the vulnerabilities it fixes, with their identifiers.

## [Unreleased]

### Added

- RubyGems repositories, hosted, proxy (of rubygems.org in the quick start) and group, for Bundler and `gem install`: `gem push` sends a gem to a hosted repository once, which computes the compact index and each gem's Marshal specification from it; a proxy passes its remote's files on; a group merges the info files and appends its hosted gems to its remote's versions file.
- Conan 2 repositories, hosted, proxy (of ConanCenter in the quick start) and group: `conan upload` stores the files of each recipe and package revision in a hosted repository, which computes the latest revisions and the file lists from them; a proxy passes its remote's lists and files on; a group answers from the first repository holding a reference and merges revision lists. A token given as the password is handed back as Conan's session token.
- NuGet feeds by the V3 protocol, hosted, proxy (of nuget.org in the quick start) and group: `dotnet nuget push` sends a version to a hosted feed once, which computes the version lists from the pushed packages; a proxy fetches from the package base address of its remote's service index; a group merges the version lists. A token is also accepted as a NuGet API key.
- Cargo registries by the sparse protocol, hosted, proxy (of crates.io in the quick start) and group: `cargo publish` sends a version to a hosted registry once, which computes the index from it; a proxy caches its remote's index files and crates; a group merges the index files. A token is also accepted alone in the `Authorization` header, as Cargo sends it.
- Composer repositories, hosted, proxy (of Packagist in the quick start) and group: a hosted repository receives each version as a zip by PUT at `packages/<vendor>/<name>/<version>.zip`, once, and computes the `p2` metadata Composer 2 reads from the zip's `composer.json`; a proxy passes its remote's metadata on; a group merges them, Packagist's minified ones expanded.
- Conda channels, hosted, proxy (of conda-forge in the quick start) and group: a hosted channel receives `.conda` and `.tar.bz2` packages by PUT at `<subdir>/`, each once, and computes each subdir's `repodata.json` from their `info/index.json`; a proxy passes its remote's repodata on as it is, its compressed forms included; a group streams the repodata of its channels into one.
- R repositories, hosted, proxy (of CRAN, `https://cloud.r-project.org`, in the quick start) and group, laid out as CRAN is: a hosted repository receives source packages by PUT at `src/contrib/<package>_<version>.tar.gz`, each version once, and computes `PACKAGES` and `PACKAGES.gz` from their `DESCRIPTION`; a group merges the `PACKAGES` of its repositories.
- Git LFS repositories, hosted and group, at `<repository>/info/lfs`: the batch API and the basic transfer, an object kept only if its content hashes to its name and never replaced; a batch asking to download needs read permission only. The locking API is not served.
- Go module repositories, hosted, proxy (of `https://proxy.golang.org` in the quick start) and group, for `GOPROXY`: a hosted repository receives a version's `.info`, `.mod` and `.zip` by PUT, once each, the `.info` naming its version and the `.mod` its module, and lists a version once its three files are there; a group lists the versions of all its repositories.
- Helm repositories, hosted, proxy and group: `helm repo add` reads `index.yaml`, a chart is uploaded by PUT at the name `helm package` gives it (`curl --upload-file`) and never changes once there. A hosted repository computes its index from the database, so a deleted or cleaned up chart leaves it at once; a proxy serves its remote's index with the charts under the remote made its own, cached; a group merges the indexes of its repositories, the first listing a version winning.

- APT repositories, hosted and proxy (of deb.debian.org in the quick start), with no group: a `.deb` is sent by PUT with `?distribution=`, and `?component=` when not `main`; a hosted repository files it under `pool/`, computes `InRelease`, `Release` and the `Packages` lists from the packages it holds and signs them with its key; a proxy passes its remote's indexes and signatures on. A format can now offer no group: creating one is refused, and its quick start creates the hosted and proxy repositories only.
- A signing key per hosted or group repository of a format that signs its indexes, for APT, Yum and Terraform to come: generated at creation (Ed25519 by default, RSA 4096 for older clients) or given by an administrator, sealed in the database and renewed with the other data keys, its public part served at `public.key`. `POST .../signing-keys` replaces it at once, as after a leak, or with a transition during which both keys sign, for a planned rotation; the administration does the same from the repository's page.
- An upload limit per hosted repository, `max_upload_bytes` in the API and a readable size such as `500MiB` in the administration: past it, an upload is answered 413, a Docker layer being counted over all its chunks. Empty, the format's default applies (Docker 10 GiB, npm 256 MiB, PyPI 100 MiB, 1 GiB otherwise), and `ALVENIA_MAX_UPLOAD` caps every limit for a hosted offer.
- API routes to read, change and delete blob stores, to change repositories, to read the permissions on a repository, to read, change and delete users, and for each user to list and revoke their own tokens. Where data lives (a blob store's location, a repository's blob store) never changes; the last administrator cannot be deleted or demoted; a new password ends the user's web sessions.
- The API tells what each repository holds (files and their size) and each blob store (distinct blobs and their size).
- Web administration in sections, with a side menu: repositories, blob stores and users each have a filterable list, a step-by-step creation, and a page to change or delete one, applying the same rules as the API. A refused deletion names what still depends on the object.
- Organizations: one instance serves several, arranged in a tree, each with its repositories, blob stores, members and administrators; an administrator of an organization administers those below it, and a blob store serves the organization's repositories, and those below it that the organization shares it with (all of them, or those it chooses), under `/organizations/{org}/blob-stores/{name}/sharing`. The platform administrator creates the organizations, manages the accounts and names each organization's administrators, without reaching the repositories and blob stores of one they are not a member of. API routes under `/api/v1beta/organizations`, web administration under `/admin/<org>/` and `/platform/`.
- `ALVENIA_FILE_BLOB_STORES` (`true` by default) allows blob stores of type file, kept in the organization's folder of `ALVENIA_BLOB_ROOT`; a hosted offer sets it to `false` to store everything in S3.
- Values sealed at rest with AES-256-GCM: the names of the accounts and organizations and the configuration of the blob stores, under a data key per row wrapped by the organization's key and a master key of `ALVENIA_KEYS_DIR` (`/etc/alvenia/keys`). `worker` renews the organization keys and data keys older than `ALVENIA_KEY_MAX_AGE` (a year by default) and moves every key under a new master key once its file is added; `alvenia rotate-keys` renews everything at once, a new index key included, and `alvenia key-status` lists the keys in use and the key files no longer needed.
- The administration lists (repositories, blob stores, members, organizations, users) show 25 rows a page, with their position and links to the pages around, and each has a filter by name that searches the whole list, not only the page shown. Repositories and blob stores are filtered and paged by the database; members, users and organization names are sealed, so they are filtered once opened.

### Changed

- **Breaking:** `migrate` takes `--pre` or `--post`, nothing else. `--pre` applies the pre-migrations before a rollout, as `migrate` did; `--post` applies the post-migrations once it is over, and refuses while a pre-migration is missing or while a `serve` or `worker` of an older version has been seen in the last 90 seconds. Every instance records the schema it reads every 30 seconds; the dev stack runs `migrate --post` once `serve` and `worker` are healthy. See Upgrading in the README.
- **Breaking:** every command but `healthcheck` and `version` needs the keys folder `ALVENIA_KEYS_DIR`, created once before the first `migrate` (see the README); `migrate` seals the values already in the database, which cannot be read again without that folder.
- A deletion or a revocation in the web interface asks in a dialog of the page, its button named after the action, rather than in the browser's confirmation box.
- The outcome of a form is a toast at the bottom right, with a bar showing the time left: 5 seconds for a success, 30 for an error, which was an alert in the page; a click closes it. The address no longer carries the confirmation (`?done=`), and a reload no longer shows it again.
- Deleting a repository that belongs to groups is no longer refused: it leaves them, their other members keeping their order.
- **Breaking:** the API moves from `/api/v1` to `/api/v1beta`, saying what it is: a beta, which may still break, each time listed here, until it becomes the stable `/api/v1`.
- **Breaking:** every repository address names its organization, `/repository/<org>/<name>/` and, for Docker, `<host>/<org>/<name>/<image>`; the existing repositories move to the organization `default`, so a client configured for `/repository/<name>/` must add `default/`. The repository routes of the API move under `/api/v1beta/organizations/{org}/repositories`, and an organization the caller does not administer answers 404.
- **Breaking:** a token is issued for one organization, named by the new required field `organization`, and reaches it and those below it only; the existing tokens reach `default`. The users' `admin` role now administers the platform, not the repositories: the existing administrators also become administrators of `default`.
- **Breaking:** a blob store belongs to an organization, its routes moving under `/api/v1beta/organizations/{org}/blob-stores`, and a new file store or spool directory is set in the organization's folder of `ALVENIA_BLOB_ROOT`; the existing blob stores go to `default` and keep their paths.

### Fixed

- The image's health check marked every `worker` unhealthy, probing an HTTP port only `serve` opened. The worker now answers `/healthz` on `ALVENIA_LISTEN`: healthy while a cleanup pass succeeded, or the running one began, within two intervals and a minute. Run `serve` and `worker` in one network namespace (a single pod) on two different `ALVENIA_LISTEN`.

### Security

- A file blob store, like the spool directory of an S3 one, is set only inside `ALVENIA_BLOB_ROOT` (by default `/data/blobs`, a volume the image now declares), so an administrator can no longer make Alvenia write anywhere on the server; existing stores elsewhere keep working.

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
