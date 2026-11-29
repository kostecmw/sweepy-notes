# Sweepy Notes protocol v1

The contract between the browser and the server: links, secrets, the encrypted container, the HTTP API and the states of a note. If the code disagrees with this document, either the code is wrong or the document must be changed deliberately.

The technical short name `sweepy` is part of the protocol (key derivation labels, header names) and stays as it is.

Notation: `‖` is byte concatenation; `u8`, `u16`, `u32` are unsigned integers in big-endian byte order; `b64u` is base64url without `=`; label strings are ASCII.

## 1. Identifier, secrets and links

The author's browser creates everything with `crypto.getRandomValues`:

| Value | Size | Secret | Purpose |
|---|---|---|---|
| `id` | 16 bytes, 22 `b64u` characters | no | Identifier in the path and in requests |
| `S` | 32 bytes, 43 characters | yes | Recipient secret |
| `M` | 32 bytes, 43 characters | yes | Management secret, independent of `S` |

Links are built from `PUBLIC_BASE_URL`:

```
/n/<id>#v1.<S>    recipient
/m/<id>#v1.<M>    management
```

The fragment is exactly 46 characters: `v1.` and 43 `b64u` characters. Decoding is strict: another alphabet, another length or non-zero unused bits in the last character are errors. The client checks the fragment before any request. An unknown version is an error.

Secrets and keys never go into the path, the query string, logs, `localStorage` or `sessionStorage`.

## 2. Key derivation

HKDF-SHA-256 (RFC 5869), `salt = id` (16 bytes), output length 32 bytes:

| Value | IKM | info |
|---|---|---|
| Encryption key `K` | `S` | `sweepy/v1/encryption` |
| Read token `R` | `S` | `sweepy/v1/read` |
| Management token `T` | `M` | `sweepy/v1/manage` |

The server stores only `SHA-256(R)` and `SHA-256(T)`. On creation it receives the hashes, not the tokens. `K` and `S` are never sent to the server, and they cannot be derived from `R`. Plain SHA-256 is enough because the tokens have 256 bits of entropy. Hashes are compared in constant time.

Consequence: with a truncated or altered `S` the token does not match, and the server refuses without consuming the note.

## 3. Container

One AES-256-GCM call per note, 128-bit tag:

```
header    = "SWPY" ‖ u8(1)                         5 bytes
iv        = 12 random bytes
aad       = "sweepy/v1/container" ‖ id ‖ header
container = header ‖ iv ‖ AES-256-GCM(K, iv, aad, plaintext)
```

`id` in the AAD prevents substituting the container of another note. The key is used for one encryption; a retried creation request sends the same bytes.

```
plaintext = u32(len(text)) ‖ text
          ‖ u8(n)
          ‖ n × ( u16(len(name)) ‖ name ‖ u32(size) )
          ‖ file contents one after another, in the same order
```

`text` and `name` are valid UTF-8. The client rejects strings with unpaired surrogates instead of silently replacing them. Parsing is strict: all lengths are within limits, and there are no extra bytes at the end. Decode with `fatal: true` and `ignoreBOM: true`, otherwise a leading BOM of the text is lost. No MIME type is transmitted. Not a single byte is shown before the tag is verified.

### Limits

| What | Limit | Checked by |
|---|---|---|
| Text | 4096 bytes | client |
| Files | 10 | client |
| File name | 1–255 bytes | client |
| Total of files | 26 214 400 bytes | client |
| Text and files | at least one is not empty: text ≥ 1 byte or files ≥ 1 | client |
| Container | 39–26 221 144 bytes | server |

Maximum: `33 + 4 + 4096 + 1 + 10 × (2 + 255 + 4) + 26 214 400 = 26 221 144`, where 33 = header 5 + iv 12 + tag 16. A proxy must pass at least this much. The client checks the limits both on creation and on parsing.

## 4. States

```
available ──read──────────► issued
          ──revoke────────► revoked
          ──expires_at────► expired
          ──restore───────► closed
```

All other transitions are forbidden; a final state never changes. Exactly one operation ends a note.

- The only source of time is the database clock. `expires_at` = time creation completed + lifetime.
- A note with `expires_at <= clock_timestamp()` is `expired` on any access, even if cleanup has not run yet. `ended_at` is then equal to `expires_at`.
- An operation first locks the row (`SELECT ... FOR UPDATE`), then checks the state and the time.
- `issued` is committed to the database before the first byte of content. If the lifetime runs out or the connection breaks after that, the state does not change.
- Seven days after `ended_at` the status is deleted, and the note is indistinguishable from a nonexistent one.

## 5. HTTP API

Two listeners. Internal: the creation page, `GET /api/config` and `PUT /api/notes/{id}`. Public: the pages `/n/{id}` and `/m/{id}` and the three POST methods below. Routes of the other listener, unknown paths under `/api/` and other methods answer `404 unavailable`. `GET /healthz` exists on both: `200 {"status":"ok"}` or `503 temporarily_unavailable`.

The whole internal listener, except `/healthz`, answers `403 forbidden` if the client address is not in the allowed networks (by default nobody is allowed) or `Host` does not match `CREATE_BASE_URL`.

With `CREATE_ACCESS=public` there is one listener: routes of both on one address, `/` is the creation page (script `/create.js`), `CREATE_BASE_URL` equals `PUBLIC_BASE_URL`. The client network and `Host` are not checked; the `Origin` and Fetch Metadata checks on creation remain.

The pages `/n/{id}` and `/m/{id}` are identical for any `id`: the server does not check whether the note exists when serving them.

The token is sent as `Authorization: Bearer <b64u>`, 43 characters. Errors are JSON `{"error":"<code>"}`. Times are integer Unix seconds. Compression and caching are disabled (`Cache-Control: no-store`).

### Settings: `GET /api/config` (internal)

`{"public_base_url":"…","default_ttl":300}` — for building links and the initial lifetime.

### Creation: `PUT /api/notes/{id}` (internal)

| Header | Value |
|---|---|
| `Content-Type` | `application/octet-stream` |
| `Content-Length` | required |
| `Sweepy-Read-Hash` | `b64u(SHA-256(R))` |
| `Sweepy-Manage-Hash` | `b64u(SHA-256(T))` |
| `Sweepy-TTL` | lifetime in seconds, `^[1-9][0-9]{0,11}$` |

The body is the container. A `PUT` with such headers cannot be sent from another site without a CORS preflight, which the server does not allow. In addition, otherwise `403`:

- `Sec-Fetch-Site`, if present, equals `same-origin`;
- `Origin` equals `CREATE_BASE_URL`; `null` is accepted only together with `Sec-Fetch-Site: same-origin` — this is what Firefox sends from a page with `no-referrer` and `mode: "same-origin"`.

The server checks the length, `SWPY` and the version, but not the content.

`201` — created, `200` — a retry; the body is as in the status response.

A retry is recognized by `id`: if both hashes match the stored ones, the server returns the current state without changing the container or the lifetime; otherwise `409 conflict`. The database refers to the file by a random name created by the server, so parallel requests do not overwrite each other's files. After the page is reloaded a retry is impossible: the secrets were only in memory.

The hashes of `R` and `T` must differ. Errors: `400 invalid_request`, `403 forbidden`, `408 timeout`, `409 conflict`, `411 length_required`, `413 too_large`, `415 unsupported_media_type`, `422 invalid_ttl` (including expiry later than `9999-12-31T23:59:59Z`), `429 rate_limited`, `500 internal`, `507 storage_full`.

The body is uploaded for at most 9 minutes, with pauses without data of at most 30 seconds. When refusing before reading the body (`403`, `411`, `413`, `415`, `422`, `429`) the server may close the connection, and the browser then sees a network error instead of the code; retrying creation is safe.

### Status: `POST /api/notes/{id}/status` (public)

Read or management token. Does not consume the note.

```json
{"state":"available","server_time":0,"expires_at":0,"ended_at":null}
```

`state`: `available`, `issued`, `revoked`, `expired`, `closed`. The client computes the remaining time from `server_time`, not from its own clock.

### Reading: `POST /api/notes/{id}/read` (public)

Read token only. `200`, `application/octet-stream`, `Content-Length`, the body is the container. If the note has ended — `410 ended` with a `status` field as in the status response. If the file cannot be opened or its size is wrong — `503 temporarily_unavailable`, and the state does not change. Automatic retries by the client and proxies are forbidden. The browser itself may retry the request if a reused connection broke before the response (Chrome and Firefox do this for `PUT` and `POST`); a page cannot forbid it. The content is still served only once: the retry gets `410`, and the client reports that the content may have been lost.

A transfer lasts at most an hour, with pauses without progress of at most 10 minutes; after that the connection is closed. The pause is so long because behind a proxy the server sees progress only when the buffers of the proxy and the kernel drain: at 7.5 KB/s this takes minutes. The client sees a broken transfer as a network error: fewer bytes received than `Content-Length`.

### Revocation: `POST /api/notes/{id}/revoke` (public)

Management token only. `200` with the status; for an already revoked note also `200`. For `issued`, `expired`, `closed` — `409 ended` with a `status` field.

### Common errors of the public methods

A wrong `id`, a missing, malformed or foreign token, an unknown or deleted note — always the same `404 {"error":"unavailable"}`. For an unknown note the hashes are compared against a dummy value. Also possible are `400 invalid_request` (public requests must have an empty body), `429 rate_limited` and `500 internal`; none of them changes the state, except `500` on reading and revocation, after which the state is unknown. A `429` response carries `Retry-After` in seconds.

### Outcome of a failed request

The client trusts an error code only if the response body is JSON of this API; a proxy page or a network error means an unknown outcome. After a failed read with an unknown outcome the client requests the status and offers a retry only if the note is still available. A break after a `200` response has started means the content is lost. Creation is retried with the same bytes; revocation is safe to retry.

### Interface texts

| State | Text |
|---|---|
| `available` | Available + remaining time |
| `issued` | Already opened + time of `ended_at` |
| `expired` | Expired |
| `revoked` | Revoked by the author |
| `closed` | Closed by the administrator |
| `unavailable` | Note is unavailable |

### Logs

Allowed: method, route pattern, response code, reason of a refusal, duration, size, `id`. Forbidden: tokens and their hashes, the `Authorization` header, bodies, full URLs.

## 6. Threat model

| Threat | Protection | Residual risk |
|---|---|---|
| Reading traffic and proxy logs | Secrets in the fragment, TLS, tokens in a header | A proxy that logs `Authorization` exposes the token: the note can be consumed but not decrypted |
| Leak of the database or its backup | Only token hashes | Times, states and sizes are visible |
| Leak of files or a disk snapshot | Ciphertext without the key | If the link leaks later too, the content can be decrypted |
| The server tries to read a note | The key is never sent | The server can serve modified JavaScript and obtain the key |
| Leak of the recipient link | Single read, status "Already opened" | Whoever opens it first gets the content |
| Leak of the management link | No key and no right to read | The note can be revoked |
| Link previews by bots | Reading only by an explicit POST with the token | A bot that runs the page and presses buttons |
| Damaged link | Format and token are checked before reading | None |
| Guessing `id` or a token | 128 and 256 bits, rate limit, uniform response | None in practice |
| Creation from outside | Separate listener, network, header checks | Misconfigured proxy or firewall |
| Filling the disk | Quota, free space threshold, limits | An allowed author can exhaust the quota |
| Malicious file or text | Text shown as text, files are only downloaded, CSP | The recipient opens the file themselves |
| Break after reading | Warning, long timeouts | The content is lost; this follows from single reading |
| Reading again after a database restore | All available notes are closed | Unread notes are lost |

Out of scope: a compromised device of the author or recipient, screenshots and copies. The container size is not padded, so the approximate size of the content is visible.

## 7. Cryptography review

Standard primitives available in Web Crypto and the Go standard library are used; there are no custom constructions. Properties:

- `K`, `R` and `T` are separated by labels and source secrets; `id` in the salt binds them to the note.
- IV reuse is impossible: the key is unique to the note and encrypts once.
- AES-GCM does not provide key commitment. This does not matter here: the container is created by the same author who chooses the key.

The vector below was produced independently with Web Crypto (Node.js) and Go, and the results match byte for byte. In Go, changing each of the 52 bytes of the container and substituting `id` are rejected.

This and other vectors are in `web/src/protocol/vectors.json`: they are checked by the client and by an independent Go implementation (`internal/protocol`). Changing a vector means changing the protocol.

Input: `id` = `00…0f`, `S` = `20…3f`, `M` = `40…5f`, `iv` = `60…6b`, text `hi`, file `a.txt` containing `A`.

```
id (b64u)    AAECAwQFBgcICQoLDA0ODw
S (b64u)     ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8
M (b64u)     QEFCQ0RFRkdISUpLTE1OT1BRUlNUVVZXWFlaW1xdXl8
K            3923e375f10d0628e0ce211e75ca501ee1c71d92488f802c8d40fb6125f6b0dc
R            07d843f543305bbe175314917e9a855c3606075c2616cb15c33227747ceeffc5
T            4b9281cef6ec9191903039021e5906e7048e1ecfbf9593bc2d8ee69eb7ee9d37
SHA-256(R)   a6f091a7a12b8bdb5ef296cc3a386097c33451222ce20a9f0b16a33e2881c6df
SHA-256(T)   606732b7ab012274c95aa9f11651b10fdd8504f1f38400402a1913dc95257b91
plaintext    000000026869010005612e7478740000000141
container    5357505901606162636465666768696a6b3b15ecb2e235ff28c4fc69abca4cc70bf418145af7ebfb0bf09481523ac85a68074ca6
```
