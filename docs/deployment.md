# Deployment and operation

One Linux server with Docker. Caddy terminates HTTPS. Names and addresses below are examples: the real ones are set in `.env`.

Two independent choices in `.env`:

| Setting | Values |
|---|---|
| `CREATE_ACCESS` | `public` — anyone may create notes on the public name; no VPN and no internal entrance. `network` — notes are created only from a VPN or LAN on a separate internal entrance |
| `TLS_MODE` | `acme` — Caddy obtains and renews the certificate of the public name from Let's Encrypt itself. `files` — ready certificate files (section 3). The internal entrance always uses files |

## 0. Quick path: a server without a VPN

`CREATE_ACCESS=public`, `TLS_MODE=acme`, one name, for example `sweepy.example.com`. The home page shows a description of the service and a "Create a note" button; recipient links are `/n/…`, management links `/m/…`.

1. A VPS with Docker Engine 28+ and Compose 2.24+ (section 1). Find its addresses: `ip -br addr`. If the provider gives the public address through NAT (common in clouds: the interface has a private address), put the interface address into `PUBLIC_BIND`.
2. DNS: an `A` record for the name pointing to the server's IPv4 and, if it has one, `AAAA` pointing to its IPv6. Check with `dig +short sweepy.example.com A` and `AAAA` from any machine. If AAAA points to an address the service does not listen on, Let's Encrypt and some clients will not reach it.
3. Firewall: only 22, 80 and 443 are open (section 4). Port 80 is needed for the Let's Encrypt challenge and the redirect to HTTPS.
4. Installation:

   ```sh
   git clone <repository> /srv/sweepy && cd /srv/sweepy
   cp deploy/env.example .env && chmod 600 .env
   sed -i "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$(openssl rand -hex 24)/" .env
   # in .env: PUBLIC_HOST=<name>, PUBLIC_BIND=<IPv4> [<IPv6>]
   docker compose config --quiet
   docker compose up -d --build
   docker compose logs -f proxy-public   # wait for "certificate obtained successfully"
   deploy/status.sh
   ```

5. From another machine: `PUBLIC_HOST=sweepy.example.com PUBLIC_ADDRS="<IPv4> <IPv6>" deploy/verify.sh public`. The script creates and reads test notes, including one of 25 MiB.
6. Monitoring and backups: sections 7 and 8.

Until DNS is set up, Caddy keeps retrying, and Let's Encrypt may temporarily refuse after repeated failures. For trial runs you can use the staging CA: `ACME_CA=https://acme-staging-v02.api.letsencrypt.org/directory` (browsers do not trust it). Before switching to the real CA, remove the line and run `docker compose up -d`; certificates from the staging CA stay in the `sweepy_caddy` volume and do no harm.

**Creation is open to the whole internet.** Anyone can upload up to 25 MiB per note. The limits are `CREATE_RATE_PER_MINUTE` (10 per address in the example), `MAX_CONCURRENT_UPLOADS`, `STORAGE_QUOTA_BYTES` and `STORAGE_MIN_FREE_BYTES`. Choose the quota well below the free disk space; above it creation answers 507, while reading keeps working. Notes are deleted when they expire, so the space comes back by itself.

Switching the mode: `docker compose down`, edit `.env`, `docker compose up -d`. `down` is needed to stop the internal proxy: Compose does not touch services of a disabled profile. Data in the volumes is kept.

## Mode with a VPN

The remaining sections also cover the `network` mode. For it, uncomment `CREATE_HOST`, `INTERNAL_BIND` and `CREATE_ALLOWED_NETWORKS` in `.env`.

```
internet ──► 203.0.113.10:443, [2001:db8::10]:443 ──► proxy-public ───► app:8080  read, status, revoke
VPN, LAN ──► 10.0.0.2:443 ─────────────────────────► proxy-internal ─► app:8081  create
                                                                        app ─► db, content volume
```

The creation boundary rests on several independent layers:

1. the internal proxy listens only on the internal address;
2. the firewall lets only the internal interface and the employees' networks reach it;
3. Caddy and the application each check the client address against `CREATE_ALLOWED_NETWORKS`;
4. the public proxy does not know the creation port, and the application answers creation on the public port with 404;
5. the ports of the application and the database are not published.

The proxies use the host network. Ports published by Docker bypass `ufw` and hide the addresses of IPv6 clients; ordinary sockets do neither.

## 1. Requirements

- Docker Engine 28 or newer (older versions let packets from neighbouring machines reach container addresses), Compose 2.24 or newer;
- `curl`, `openssl`, `ss` (iproute2) for the checks;
- an internal address on the server itself (a WireGuard, OpenVPN or LAN interface), distinct from the public ones. If the server is behind NAT, `PUBLIC_BIND` holds the address the NAT forwards the ports to;
- a local file system for `/var/lib/docker`; with NFS or SMB the service does not start.

One server runs one instance of the service. If another proxy stands in front of Caddy or NAT hides client addresses, the employees' networks and rate limits will not work: such a setup is not supported. The internal address is needed only for `CREATE_ACCESS=network`.

## 2. DNS

| Name | Records | Visible where |
|---|---|---|
| `sweepy.example.com` | A and AAAA pointing to the public addresses | everywhere |
| `sweepy-create.example.com` | A pointing to the internal address, no public AAAA | only for `network`: internal DNS; better not created in public DNS |

VPN clients must route the internal address into the tunnel. With split tunnelling, add it to the routes. Inside the network the public name may point to the public address: reading does not need the VPN.

## 3. Certificates

With `TLS_MODE=acme` Caddy obtains the certificate of the public name itself via HTTP-01 or TLS-ALPN-01 and keeps it in the `sweepy_caddy` volume; it renews 30 days before expiry without a restart. DNS must point to `PUBLIC_BIND`, and ports 80 and 443 must be open from the internet. The volume may be backed up, but losing it is harmless: the certificate is issued again, and the Let's Encrypt limits (5 identical certificates per week) are not reached in normal operation. The files below are then needed only by the internal entrance.

With `TLS_MODE=files`:

```
/etc/sweepy/certs/public/fullchain.pem     /etc/sweepy/certs/public/privkey.pem
/etc/sweepy/certs/internal/fullchain.pem   /etc/sweepy/certs/internal/privkey.pem
```

Owned by root, keys `0600`. They must be real files: certbot's symbolic links pointing outside the directory do not work in the container. Browsers must trust both certificates. In this mode Caddy contacts neither ACME nor any other server.

After the files are updated (for example, in a certbot deploy hook), reload them at a quiet time. Transfers in progress continue, but the end of a transfer to a slow client that already sits entirely in the server's buffers may be lost when the HTTP/2 connection is closed:

```sh
install -m 644 "$RENEWED_LINEAGE/fullchain.pem" /etc/sweepy/certs/public/fullchain.pem
install -m 600 "$RENEWED_LINEAGE/privkey.pem" /etc/sweepy/certs/public/privkey.pem
cd /srv/sweepy && docker compose exec -T proxy-public caddy reload --force \
  --config /etc/caddy/public.Caddyfile --address unix//run/caddy/admin.sock
```

For the internal entrance use `internal` and `proxy-internal`, `/etc/caddy/internal.Caddyfile`.

## 4. Firewall

`ufw`, if everything else is denied by default:

```sh
ufw default deny incoming && ufw allow OpenSSH   # if not configured yet; otherwise you lose SSH
ufw allow in to 203.0.113.10 port 80,443 proto tcp
ufw allow in to 2001:db8::10 port 80,443 proto tcp
ufw allow in on wg0 from 10.0.0.0/24 to 10.0.0.2 port 80,443 proto tcp   # only for network
ufw enable
```

If the VPS provider has its own firewall in the control panel, open the same 80 and 443 there.

The rule for the internal entrance must name the interface: Linux answers on the address of one interface through another one too. With nftables and without `ufw`, use `deploy/firewall.nft`. Ports 8080, 8081 and 5432 need not be opened.

## 5. Starting

```sh
git clone <repository> /srv/sweepy && cd /srv/sweepy
cp deploy/env.example .env && chmod 600 .env   # fill it in
docker compose config --quiet                  # check it
docker compose up -d --build
deploy/status.sh
```

`COMPOSE_FILE` in `.env` adds `deploy/compose.yaml`, so ordinary `docker compose` commands apply to the deployment. The other settings are described in the [README](../README.md#configuration).

| Variable | Meaning |
|---|---|
| `CREATE_ACCESS` | `public` or `network`; keep the line `COMPOSE_PROFILES=${CREATE_ACCESS}` as it is |
| `TLS_MODE` | `acme` or `files` |
| `ACME_CA` | ACME directory; Let's Encrypt by default |
| `PUBLIC_HOST`, `CREATE_HOST` | Names without a scheme; the `https://…` addresses are built from them. `CREATE_HOST` only for `network`; with `public` it must be absent |
| `PUBLIC_BIND` | Public addresses of the server separated by spaces, IPv4 and IPv6 |
| `INTERNAL_BIND` | Only for `network`: the internal address; never a public one or `0.0.0.0` |
| `CREATE_ALLOWED_NETWORKS` | Only for `network`: employees' networks separated by spaces |
| `CERT_DIR` | Certificate directory for `files` and for the internal entrance |
| `FRONT_SUBNET`, `FRONT_GATEWAY`, `FRONT_APP` | The network between the proxies and the application; change them together |

If the internal address appears later (the VPN comes up after Docker), the internal proxy keeps restarting until it can bind it, usually within a minute. The public entrance does not depend on it.

Then check the boundary **from other machines**. It cannot be checked from the server. For `public` use the command from section 0; for `network`:

```sh
export PUBLIC_HOST=sweepy.example.com CREATE_HOST=sweepy-create.example.com
export PUBLIC_ADDRS="203.0.113.10 2001:db8::10" INTERNAL_ADDR=10.0.0.2
deploy/verify.sh outside   # from the internet, without the VPN; needs IPv6 if the server has it
deploy/verify.sh inside    # from the employees' network; creates and reads test notes
```

For certificates of a corporate CA: `CURL_OPTIONS="--cacert ca.pem"`.

By hand: create a note with a file in real Chrome, Edge, Firefox and Safari, open it on a phone outside the VPN, download the file, make sure that opening it again shows "Already opened".

## 6. Updates and migrations

```sh
deploy/backup.sh /var/backups/sweepy
git pull && docker compose build && docker compose up -d
deploy/status.sh /var/backups/sweepy
```

Migrations are applied automatically at startup, each in its own transaction. There are no down migrations: the service refuses to start with a schema newer than it knows. To go back to an older version, restore the backup made before the update (section 9).

On shutdown the application waits 30 seconds for transfers in progress, then breaks them, and notes being read at that moment are lost. Update at a quiet time. A `git pull` that changes only `deploy/caddy` is applied with the `caddy reload` command from section 3.

Images are pinned by digest. When updating Caddy, read about changes of defaults, above all timeouts, and run `make check-deploy` with `SLOW=1`.

## 7. Monitoring

`deploy/status.sh [backup directory]` runs on the server, prints `PROBLEM: …` lines and exits with code 1 if there are any. An example for root's cron; mail arrives only when there are problems:

```
MAILTO=admin@example.com
*/5 * * * * cd /srv/sweepy && out=$(deploy/status.sh /var/backups/sweepy 2>&1) || echo "$out"
```

It checks the containers, the entrances, the certificates (files 14 days before expiry and that the proxy serves exactly them; with `acme`, the served certificate, which should have been renewed by then), unexpected listeners, the age of the backup and the service report:

```sh
docker compose exec -T app /sweepy status
```

| Problem in the report | Meaning | What to do |
|---|---|---|
| `cleanup_behind` | Expired notes, statuses older than seven days or unneeded files stay more than 10 minutes past their time | Look for `cleanup failed` and `content cannot be removed` in the logs. Single reading does not depend on cleanup |
| `storage_low` | Less than a fifth of the quota is left before the quota or the free space threshold | Add space or raise the quota, check who creates notes |
| `storage_full` | A note of the maximum size will not fit; creation may answer 507 | The same. Reading and cleanup keep working |
| `not_running` | The service does not hold the database lock | Look for the reason of the stop in the logs |

The report looks at the database and the files themselves, not at what cleanup believes. It contains no identifiers or hashes. From outside, availability is monitored at `https://sweepy.example.com/healthz`.

Logs: `docker compose logs app proxy-public proxy-internal`, up to 50 MB kept per container. They contain no tokens, hashes, content or client addresses; Caddy has no access log. **Do not enable it** (`log` in the site) or `debug`: headers, including hashes, and addresses would appear there. The same applies to load balancers and traffic analysis systems on the path.

| Log entry | Meaning |
|---|---|
| `delivery aborted` | A transfer broke; the note is lost |
| `content cannot be opened` | The file is missing or damaged; the note stays available until it expires |
| `database lock is lost` | The connection to the database is lost; the service will restart |
| `reason: network`, `host`, `origin` | Creation refused: network, name or a foreign page |
| Caddy: `dial tcp … connection refused` | The application is not running |

## 8. Backups

```
15 3 * * * cd /srv/sweepy && deploy/backup.sh /var/backups/sweepy 7 >/dev/null
```

Only the database is backed up: token hashes, times, sizes and states. It contains no content, keys or links. Keep backups as confidential data: they show when and how much was created. Backups older than the given number of days are deleted; statuses the service has already forgotten live in backups that much longer.

Separately keep `.env` (it holds the database password) and the certificates; the `sweepy_caddy` volume with ACME certificates is optional.

**Do not back up** `/var/lib/docker/volumes/sweepy_content`, neither with file copies nor with snapshots.

## 9. Restore

In a backup a note may be listed as available although it has already been read. So `restore.sh` restores the database and closes all available notes in one transaction, then deletes all content and leaves the service stopped. Unread notes are lost; authors see "Closed by the administrator".

```sh
deploy/restore.sh /var/backups/sweepy/sweepy-<time>.dump --yes
docker compose up -d
deploy/status.sh
```

- The backup is read completely before the service is stopped: a damaged file does not stop it.
- On an error the database stays as it was, and the service stays stopped, including after a server reboot. Fix the cause and run `restore.sh` again. To abandon the restore, run `docker compose up -d`.
- On a new server: sections 1–5, but instead of `docker compose up -d --build` run `docker compose build`, then `restore.sh`, then `up -d`.
- **Do not bring back the `content` volume** from snapshots or backups. If it came back anyway, the notes stay closed, and cleanup deletes the files.
- If the whole server or disk was restored from a snapshot rather than the database with this command, close the notes before opening access: disconnect the network, then `docker compose stop` and `docker compose run --rm app close-all`. A snapshot holds both the database and the content, so without this, notes that were already read become available again.

## 10. Limits of deletion

Deletion removes the working copy of a file but does not wipe the medium. Control separately:

| Where ciphertext may remain | What to do |
|---|---|
| Disk and VM snapshots, replication, storage copies | Exclude the `content` volume, or move `/var/lib/docker` with it to a separate disk without snapshots |
| Free disk blocks, SSD | Encrypt the disk (LUKS) |
| Memory and swap: tokens in requests, the ciphertext itself | Disable or encrypt swap, do not keep memory dumps |
| Trash folders and file system journals | Do not use file systems with automatic snapshots for `/var/lib/docker` |

There is no key on the server, so leftover ciphertext is dangerous only if the link leaks too. Links live outside the service: in browser history, mail, messengers.

A server that serves the page can also serve modified JavaScript. Access to the server, to Docker and to the image build is equivalent to access to the content of future notes. Processes on the server itself can reach the creation port directly, so do not host unrelated services on it.

## 11. Testing on a stand

```sh
make check-deploy          # about three minutes; needs Docker and a privileged container
SLOW=1 make check-deploy   # slow links too, about half an hour
```

The stand deploys this kit in a separate "server" (Docker in Docker) with internet (IPv4 and IPv6) and VPN interfaces and checks it from clients in both networks, including restore and reboot. At the end it switches to `CREATE_ACCESS=public` and `TLS_MODE=acme` with the Pebble test CA instead of Let's Encrypt and checks certificate issuance, `verify.sh public`, a restart without the CA and `status.sh`. Everything is removed after the check; `KEEP=1` keeps the stand.
