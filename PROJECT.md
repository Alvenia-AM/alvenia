# Alvenia

European artifact repository manager: an alternative to Sonatype Nexus (US) and JFrog Artifactory (Israel). It stores, proxies and serves build artifacts and packages.

## Scope

Reference scope is Nexus OSS: for each format, **hosted** (artifacts published here), **proxy** (cache of a remote repository) and **group** (one URL aggregating several repositories) repositories, file system and S3 blob stores, users, roles and tokens, cleanup tasks, a web UI and a REST API.

| Stage     | Formats                                                    | Estimate |
|-----------|------------------------------------------------------------|---------:|
| Prototype | Maven, npm, Docker/OCI, PyPI, raw                          |   ~370 h |
| Parity    | + Helm, NuGet, Go, Composer, Cargo, RubyGems, apt, yum, HA |  ~1850 h |

Most of the cost is compatibility with the real clients (`mvn`, `npm`, `docker`, `pip`, ...), not storage.

## Decisions

- **Backend in Go.** Streaming multi-GB blobs and proxying an upstream download to a client at the same time are native (`io.Reader`, goroutines). Single static binary, small image. Most modern registries are Go (CNCF `distribution`, Harbor, Zot, Athens, Gitea/Forgejo packages), so protocol code can be reused; check each license before reusing.
- **Frontend in Go `html/template` + htmx**, embedded in the binary with `embed`. The UI is lists, search, detail and admin forms: no client state worth a JS framework, no Node toolchain, and every rule stays server-side. A Svelte component may be added for one screen that genuinely needs it.
- **Modular monolith.** One repository, one Go module, one binary. Formats share storage, permissions, metadata and the proxy cache, so splitting them into services would only add network calls and distributed consistency. Scale out by running several stateless instances on shared PostgreSQL and S3, with an optional `worker` role (same binary, other command) for background tasks.
- **Formats are compile-time modules, not runtime plugins.** Each format is an internal package implementing a common `Format` interface and registered at build time. Go's `plugin` package is Linux-only and requires the exact same toolchain and dependency versions as the host binary, which rules it out for extensions.
- **Repository named after the product** (`alvenia`), like `gitea/gitea` or `goharbor/harbor`: it holds the whole product (server, UI, deployment, client tests), not only a backend. Future tools get their own repositories next to it (`cli`, `terraform-provider-alvenia`, `docs`).

- **Organizations in one instance, named in the path.** A hosted offer serves many customers, and an on-premise one splits into departments, from one deployment: organizations form a tree, an administrator of one administers those below, and an account belongs to several with a role in each. The organization is a path segment (`/repository/<org>/<name>/`), never a subdomain, so one certificate and one DNS name serve every customer and Docker image names stay valid. Each organization owns its blob stores, and decides whether they also serve the organizations below it, all or chosen ones, so a customer brings its own bucket and a ministry lends its storage to the directorates it picks; files on the server's disks are allowed on premises and refused by a hosted offer (`ALVENIA_FILE_BLOB_STORES`). The platform administrator runs organizations and accounts but reaches no organization's repositories or storage without being a member of it.
- **Values sealed at rest, by envelope.** Customers' storage secrets and the names that identify accounts and organizations must not leak with a copy of the database. Each row has its own data key, wrapped by its organization's key, itself wrapped by a master key kept out of the database (`ALVENIA_KEYS_DIR`); a user's data key is wrapped by the master key, accounts belonging to no single organization. Deleting an organization's key leaves its values unreadable, and rotating the master key only rewraps keys. The worker renews the organization keys and data keys past a maximum age (a year by default; the ANSSI recommendation often cited for it is not verified), an organization per transaction so a stopped pass resumes; each key's last renewal is dated in its row, which tells what is due without decoding anything. AES-256-GCM from Go's standard library, for its FIPS 140-3 mode and its standing with public customers; a byte in front of each value names the algorithm, so AES-GCM-SIV can follow. An account is found by a blind HMAC index of its name, under an index key of its own rather than one derived from the data keys: a login looks the account up before knowing which it is. Index keys are versioned too; a name is looked up under each, and a new one indexes every name again in one transaction, the uniqueness of names resting on a single key.

## Layout

```
cmd/alvenia/          entry point (serve, worker, migrate)
internal/core/         hosted/proxy/group repositories, resolution, component lifecycle
internal/blob/         BlobStore interface: file system, S3
internal/meta/         metadata in PostgreSQL, migrations
internal/auth/         users, roles, tokens, OIDC/LDAP
internal/format/       Format interface, one package per format (maven, npm, oci, pypi, raw, ...)
internal/task/         scheduled tasks (cleanup, index rebuild)
internal/web/          templates + htmx (embedded)
internal/api/          REST administration API
test/clients/          compatibility tests against the real clients, in containers
deploy/                Dockerfile, Helm chart
```
