# Contributing

Thank you for wanting to help. **For anything larger than a fix, open an issue first,** so we can agree on the design before you write it. Designs are RFCs in `docs/rfcs/`, and decisions are ADRs in `docs/decisions/`. Report a vulnerability privately: see [SECURITY.md](SECURITY.md).

## Building and testing

```sh
make build
go vet ./...
go test ./...
(cd sdk/rust && cargo test)
```

The tests need no Docker. The fleet's run on a Postgres named by `AW_TEST_POSTGRES=postgres://...`, each in a schema of its own that it removes, and are skipped without one. Apple containers' run with `AW_TEST_APPLE=1` on macOS 26, after `make image-apple`.

## The code

- **Plain code, written to be read.** No abstractions until a second real use needs them.
- **Every limit is enforced outside the agent** ([ADR 0004](docs/decisions/0004-enforce-boundaries-outside-the-harness.md)). A limit a sandbox cannot enforce is recorded as `policy.unenforced`.
- **No application's concepts in the core** ([ADR 0008](docs/decisions/0008-standalone-open-source-platform.md)): applications use the public API.
- **A fix comes with a test** that fails without it.

## Commits

[Conventional Commits](https://www.conventionalcommits.org): `fix: ...`, `feat(gateway): ...`. The subject is imperative and at most 72 characters, and the body says why. Pull requests are merged by rebase, so each commit stands on its own.

## License

By contributing you agree that your contributions are licensed under the [Apache License 2.0](LICENSE).
