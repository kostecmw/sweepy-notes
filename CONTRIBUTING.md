# Contributing

Thank you for your interest in Sweepy Notes. Bug reports, fixes and documentation improvements are welcome. For a larger change, please open an issue first to discuss it.

Security problems are reported privately, see [SECURITY.md](SECURITY.md).

## Setup

Requirements and the full list of checks are in the [README](README.md#development): Go 1.27.4, Node.js 24, GNU Make, a C compiler and Docker.

```sh
make check      # client and Go tests, build; no Docker needed
make check-db   # Go tests against a real PostgreSQL
```

For interface changes also run `make check-ui`; for changes in `deploy/` run `make check-deploy`. CI runs `make check` and `make check-db`.

## Guidelines

- Keep changes focused; one topic per pull request.
- Add or update tests together with the code. Go code is formatted with `gofmt`.
- The client stays vanilla TypeScript without a UI framework and without runtime dependencies.
- Never log content, keys, tokens, their hashes, full URLs or client addresses.
- **Protocol v1 is frozen.** Changing key derivation labels, the container format, headers or anything that changes `web/src/protocol/vectors.json` requires a new protocol version and new vectors checked by both the TypeScript and the Go implementation. See [docs/protocol.md](docs/protocol.md).
- Update the documentation in `README.md` and `docs/` when behaviour or configuration changes.

By contributing you agree that your contributions are licensed under the [MIT License](LICENSE).
