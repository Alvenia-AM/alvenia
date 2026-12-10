# Local dev stack

Runs Alvenia as in production: `serve` and `worker` from the repository's `Dockerfile`, PostgreSQL 17, and nginx terminating HTTPS in front, with blobs on a named volume. Go is compiled into the image, so a code change needs `docker compose up -d --build alvenia worker`.

## Layout

| Service      | Image       | Role                                                                    |
|--------------|-------------|-------------------------------------------------------------------------|
| nginx        | nginx:1.29  | HTTPS on `127.0.0.1:${HTTPS_PORT:-8447}`, to `alvenia`                  |
| alvenia      | alvenia:dev | `serve`: repositories, API and web interface                            |
| worker       | alvenia:dev | `worker`: cleanup pass every `${WORKER_INTERVAL:-5m}`                   |
| migrate      | alvenia:dev | one-shot: `migrate --pre`, before `alvenia` and `worker` start          |
| migrate-post | alvenia:dev | one-shot: `migrate --post`, once `alvenia` and `worker` are healthy     |
| postgres     | postgres:17 | metadata, on `127.0.0.1:${POSTGRES_PORT:-55433}`                        |
| cert-init    | nginx:1.29  | one-shot: self-signed cert for the dev domain                           |
| blobs-init   | alpine:3.20 | one-shot: gives the blob volume to the image's nonroot user             |
| keys-init    | alpine:3.20 | one-shot: creates the keys once in the `keys` volume, never to be lost  |

## First run

1. `cp .env.example .env`, choose `POSTGRES_PASSWORD` (it has no default), and adjust the ports if they are taken.
2. Browsers resolve the dev domain `alvenia.localhost` to your machine on their own; for the command-line clients and Docker, add `127.0.0.1 alvenia.localhost` to your hosts file (`/etc/hosts`, or `C:\Windows\System32\drivers\etc\hosts` under WSL2).
3. From this directory: `docker compose up -d --build`
4. Create the administrator: `echo 'a-long-admin-password' | docker compose run -T --rm --no-deps alvenia create-admin admin`
5. Create the file blob store of the organization `default`, in its folder of the blob volume (`/data/blobs/default/blobs`): `curl -k -u admin -H 'Content-Type: application/json' -d '{"name":"default","type":"file","config":{"path":"blobs"}}' https://alvenia.localhost:8447/api/v1beta/organizations/default/blob-stores`
6. Open https://alvenia.localhost:8447 (accept the self-signed certificate), then create repositories from Administration or through the API (see the root [README](../../README.md)).

## Clients and the self-signed certificate

curl takes `-k`, npm `strict-ssl=false` in `.npmrc`, pip `--trusted-host alvenia.localhost`, and Maven `-Dmaven.wagon.http.ssl.insecure=true -Dmaven.resolver.transport=wagon`. Docker refuses an untrusted registry until the certificate is installed for it: `sudo mkdir -p /etc/docker/certs.d/alvenia.localhost:8447 && sudo cp nginx/certs/dev.crt /etc/docker/certs.d/alvenia.localhost:8447/ca.crt` (Docker Desktop: add the certificate to the Windows trust store, then restart Docker).

## Resetting

`docker compose down -v` drops the database and the blobs; the certificate in `nginx/certs/` is kept.
