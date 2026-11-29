# Sweepy Notes

[![CI](https://github.com/kostecmw/sweepy-notes/actions/workflows/ci.yml/badge.svg)](https://github.com/kostecmw/sweepy-notes/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A self-hosted service for passing a secret text and small files to one person. The note is encrypted in the browser, the key lives only in the link, and the server hands out the ciphertext exactly once.

The short name `sweepy` is used for the binary, the protocol identifiers, the database and the Compose project.

> **Status:** MVP (v0.1). It works and is covered by tests, but it has not had an external security audit.

## Features

- **End-to-end encryption in the browser.** AES-256-GCM through Web Crypto; the secret is in the URL fragment (`#…`), which browsers never send to the server.
- **Read once.** The server marks the note as issued in the database before sending the first byte. There is no second read, even if the first one breaks.
- **Text and files.** Up to 4096 bytes of text and up to 10 files, 25 MiB in total. File names are encrypted too.
- **Lifetime chosen by the author**, 5 minutes by default.
- **A separate management link** shows whether the note was opened and lets the author revoke it. It does not contain the decryption key.
- **Two creation modes:**
  - `network`: notes are created only from an internal network or VPN on a separate entrance, while anyone with a link reads them from the internet;
  - `public`: anyone may create notes on one public name, protected by rate limits and a storage quota.
- **No accounts, no tracking, no third-party requests.** Vanilla TypeScript without a UI framework; a strict CSP.
- **A deployment kit:** Docker Compose, Caddy with automatic Let's Encrypt certificates, firewall examples, backup, restore and monitoring scripts, and an automated test stand.

## How it works

1. The author's browser generates a note id and two random secrets: one for the recipient and one for management.
2. It derives the encryption key and the access tokens from them (HKDF-SHA-256), encrypts the text and files, and uploads the ciphertext with the **hashes** of the tokens.
3. The author gets two links: `/n/<id>#v1.<secret>` for the recipient and `/m/<id>#v1.<secret>` for management.
4. The recipient sees the status of the note and presses "Read". The server atomically marks the note as issued and streams the ciphertext; the browser decrypts it locally.
5. The content is deleted after it is read, revoked or expired. The status is kept for seven days, then deleted.

The full contract is in [docs/protocol.md](docs/protocol.md).

## Security model

- The server never receives the key or the recipient secret; it stores only SHA-256 hashes of 256-bit tokens.
- A leaked database or disk exposes metadata (times, sizes, states) but not content.
- A leaked recipient link gives the content to whoever opens it first; the author then sees "Already opened".
- **The server that serves the page can serve modified JavaScript.** Whoever controls the server or its build controls future notes. Host it yourself, on a machine you trust.
- Encrypted content must never be backed up: only the database is. After a restore, all available notes are closed.
- In `public` mode creation is protected only by rate limits and quotas; there is no CAPTCHA or authentication.

See the threat model in [docs/protocol.md](docs/protocol.md#6-threat-model) and how to report vulnerabilities in [SECURITY.md](SECURITY.md).

## Quick start (local)

Requirements: Docker with Compose v2.

```sh
cp .env.example .env
# set POSTGRES_PASSWORD, for example from: openssl rand -hex 24
docker compose up --build
```

| Entrance | Address |
|---|---|
| Creation (internal) | http://create.sweepy.localhost:8081 |
| Reading and management (public) | http://sweepy.localhost:8080 |

The first page of the creation entrance shows a short description and a "Create a note" button; the form has no address of its own.

Without a VPN: set `CREATE_ACCESS=public` and leave `CREATE_BASE_URL` empty in `.env`. Then everything, creation included, works on http://sweepy.localhost:8080, and port 8081 is not used.

Ports are published on loopback only. If your browser does not resolve `*.localhost`, set `CREATE_BASE_URL=http://localhost:8081` and `PUBLIC_BASE_URL=http://localhost:8080` in `.env`: under any other name the creation page answers 403.

The creation page also answers 403 without `CREATE_ALLOWED_NETWORKS`. `.env.example` sets it to the gateway of the Compose network, for local use. If your `.env` is older, add this line.

Stop with `docker compose down`; `-v` deletes the data too.

## Deployment

A server deployment with HTTPS (Caddy, Let's Encrypt or your own certificates), with or without a VPN, firewall rules, monitoring, backups and restore is described in [docs/deployment.md](docs/deployment.md).

## Configuration

| Variable | Meaning | Default |
|---|---|---|
| `CREATE_ACCESS` | Who creates notes: `network` — only `CREATE_ALLOWED_NETWORKS` on the internal listener; `public` — anyone, on the public listener and address; the internal listener is not opened | `network` |
| `PUBLIC_BASE_URL` | Public address; links lead to it | required |
| `CREATE_BASE_URL` | Internal creation address; with `CREATE_ACCESS=public` empty or equal to `PUBLIC_BASE_URL` | required for `network` |
| `PUBLIC_LISTEN_ADDR` | Address of the public listener | `127.0.0.1:8080` |
| `CREATE_LISTEN_ADDR` | Address of the internal listener | `127.0.0.1:8081` |
| `DATABASE_URL` | PostgreSQL connection | required |
| `CONTENT_DIR` | Directory for encrypted content, on a local Linux file system | required |
| `DEFAULT_TTL_SECONDS` | Lifetime offered to the author | `300` |
| `STORAGE_QUOTA_BYTES` | Limit on the total size of content; above it creation is refused | 5 GiB |
| `STORAGE_MIN_FREE_BYTES` | Space that must stay free on the disk | 1 GiB |
| `CREATE_ALLOWED_NETWORKS` | Addresses and networks, separated by commas or spaces, allowed to use the internal listener; unused with `public` | empty: nobody |
| `TRUSTED_PROXIES` | Addresses and networks of proxies, separated by commas or spaces, trusted in `X-Forwarded-For` | empty: nobody |
| `CREATE_RATE_PER_MINUTE` | Creation requests per minute from one client | `60` |
| `PUBLIC_RATE_PER_MINUTE` | Status, read and revoke requests per minute from one client | `120` |
| `MAX_CONCURRENT_UPLOADS` | Simultaneous uploads from all clients | `16` |

In Compose some values are already set in `compose.yaml`. `http` is accepted only for localhost: on other addresses without HTTPS browsers disable Web Crypto.

## Network and proxies

With `CREATE_ACCESS=public` creation is open to everyone, and only limits protect against abuse: the rate from one address, simultaneous uploads, the quota and free space. `Origin` and Fetch Metadata are still checked: a foreign page cannot create a note on behalf of a visitor. The rest of this section is about `network`.

Creation is restricted on three levels: a separate listener, a list of networks, and checks of `Host`, `Origin` and Fetch Metadata. The listener is the main one: the internal port must not be reachable from outside. The list of networks does not replace it.

**Docker hides addresses.** Connections to loopback ports and some IPv6 connections reach the container from the gateway address. If you allow the gateway and publish port 8081 beyond loopback, creation may open to everyone. Therefore:

- without a proxy the ports stay on loopback, and `CREATE_ALLOWED_NETWORKS` holds only the gateway;
- with a proxy on the same server the ports are not published, the gateway moves to `TRUSTED_PROXIES`, and `CREATE_ALLOWED_NETWORKS` lists the employees' networks (this is how `deploy` does it). Do not allow `172.16.0.0/12` or other Docker networks.

The client address is taken from `X-Forwarded-For` from right to left up to the first untrusted entry. If a trusted proxy sent no address or a malformed one, creation is refused. Without `TRUSTED_PROXIES` all clients behind a proxy count as one and share one rate limit.

In the deployment this role is played by Caddy from `deploy`, which is configured and tested. If you use another proxy, it must:

- append to or replace `X-Forwarded-For`, never pass the client's header through unchanged; pass the original `Host`;
- not retry requests to `/api/`, above all `POST …/read`, and not accept them in TLS early data (0-RTT);
- accept bodies of at least 26 221 144 bytes;
- not break a transfer before the service does: pauses up to 10 minutes, up to an hour in total; also keep an idle HTTP/2 connection for 10 minutes, as the end of a transfer may still sit in the kernel buffer;
- pass to the client a response that arrived before the upload finished, not its own error;
- not cache or compress responses and not store them in temporary files;
- not log `Authorization`, `Sweepy-*` headers or paths.

On shutdown the service waits 30 seconds for transfers in progress, then breaks them: notes being read by slow clients at that moment are lost.

## Storage and cleanup

Metadata is stored in PostgreSQL, encrypted content in files of the `content` volume. The lifetime is checked on every access. Background cleanup runs every 30 seconds and deletes files of ended notes and statuses older than seven days; files without a database record are deleted after an hour.

Only one instance of the service runs at a time: a second one waits for the database lock for 40 seconds and exits with an error. If the lock is lost, the service stops.

`sweepy status` (in Compose: `docker compose exec app /sweepy status`) prints a report on the database, files and free space and exits with an error if cleanup is behind or space is running out.

## Backups and restore

**Never include the `content` volume in backups**, disk snapshots included. Only the database is backed up, and after a restore all available notes are closed before the service starts: in a backup a note may be listed as available although it has already been read. `deploy/backup.sh` and `deploy/restore.sh` do this; the procedure is in [docs/deployment.md](docs/deployment.md#8-backups).

`sweepy close-all` closes all available notes and deletes all content. It refuses to run while the service is running.

## Development

Requirements:

- Go 1.27.4 (a newer `go` in PATH, or automatic download with `GOTOOLCHAIN=auto`)
- Node.js 24 and npm
- GNU Make, a C compiler (for `go test -race`)
- Docker with Compose v2, for running the service and `make smoke`

| Command | What it does | Needs |
|---|---|---|
| `make check` | Client types and tests, build, gofmt, vet, Go tests with the race detector | Go, Node.js, a C compiler |
| `make check-db` | Go tests against a real PostgreSQL in a temporary container: races, failures, killing the process, the API over HTTP | Docker and the same as `make check` |
| `make check-browser` | Protocol tests in real headless browsers; `BROWSERS` sets the list, `chrome firefox` by default (`edge` is also available) | Node.js, browsers |
| `make check-ui` | Interface scenarios in real headless browsers with the built service and a temporary PostgreSQL; `BROWSERS` defaults to `chrome firefox` (`edge` and `webkit` are available) | Docker, Node.js, Chrome, Firefox from Playwright |
| `make check-deploy` | Deploys the `deploy` kit on a stand with internet and VPN networks and checks the boundary, single reading, backups, restore and logs; with `SLOW=1` also slow links | Docker with a privileged container, access to Docker Hub and the Alpine repository |
| `make smoke` | Builds and starts everything in a separate Compose project, checks the listeners, the API and the logs, and removes it | Docker, curl, openssl, free ports 8080 and 8081 |

Playwright browsers for `make check-ui` are installed into the home directory:

```sh
cd web && npx playwright-core install firefox webkit
```

WebKit is the closest substitute for Safari on Linux; it may need system libraries, which the install command lists. A single scenario: `./scripts/check-ui.sh "part of the name"` after `make build`; timings of each with `VERBOSE=1`.

See [CONTRIBUTING.md](CONTRIBUTING.md) before sending changes.

## Project layout

| Path | Contents |
|---|---|
| `cmd/sweepy` | Service entry point |
| `internal/config` | Configuration |
| `internal/database` | Connection, migrations, lock against a second instance |
| `internal/notes` | Note lifecycle, files, cleanup |
| `internal/protocol` | Protocol vectors checked by an independent implementation |
| `internal/server` | Two listeners: API, pages, limits, logs |
| `deploy` | Deployment kit: Compose, Caddy, firewall, backups, server checks |
| `scripts` | Checks; `scripts/stand` is the stand for `make check-deploy` |
| `web/ui-tests` | Interface scenarios and a proxy that records and damages requests |
| `web/src`, `web/static` | Client; the build in `web/dist` is embedded into the binary |
| `web/src/protocol` | Links, keys, container; independent of the interface |
| `docs` | Project documentation |

## License

[MIT](LICENSE) © 2026 Pavel Kostetskiy
