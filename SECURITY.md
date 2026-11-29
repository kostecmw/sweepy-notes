# Security policy

Sweepy Notes exists to keep secrets, so security reports are welcome and handled first.

## Reporting a vulnerability

**Do not open a public issue.** Report privately through GitHub:
[Security → Report a vulnerability](https://github.com/kostecmw/sweepy-notes/security/advisories/new).

Please include the version or commit, the configuration (`CREATE_ACCESS`, `TLS_MODE`, a proxy in front, if any), steps to reproduce and the impact you expect. You should get a reply within a week. Once a fix is released, the advisory is published, with credit if you wish.

## Supported versions

Only the latest release and the `main` branch receive fixes.

## Scope

In scope, for example:

- reading, decrypting or consuming a note without its link, or reading it twice;
- recovering the key, the recipient secret or a token from the server, its database, logs or backups;
- creating notes from outside the allowed networks in `CREATE_ACCESS=network` mode;
- bypassing the `Origin` and Fetch Metadata checks, the CSP or the rate limits;
- weaknesses in the protocol ([docs/protocol.md](docs/protocol.md)) or its implementation;
- unsafe defaults in the deployment kit (`deploy/`).

Known limitations, described in the [threat model](docs/protocol.md#6-threat-model), are not vulnerabilities by themselves:

- the operator of the server can serve modified JavaScript and obtain future keys;
- whoever opens a leaked recipient link first gets the content;
- the server sees metadata: times, states and the approximate size of a note;
- a note is lost if the connection breaks after it was issued;
- in `public` mode creation is protected only by rate limits and quotas;
- a compromised device of the author or the recipient.
