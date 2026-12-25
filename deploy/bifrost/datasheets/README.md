# Pinned Bifrost datasheets

`pricing.json` and `model-parameters.json` are the two datasheets that Bifrost needs on a first start with an
empty database. They are unmodified copies from the Bifrost repository.

**They are the vendor's small sample, not the full vendor datasheets.** Both files hold the same five models:
`claude-sonnet-4-20250514`, `gpt-4.1`, `gpt-4o`, `gpt-4o-mini` and `text-embedding-3-small`. That is enough for
Bifrost to start and for the mock upstream, whose models are in neither file. Before a real model is configured,
the full datasheets must be obtained, reviewed and pinned here the same way.

| | |
|---|---|
| Source repository | <https://github.com/maximhq/bifrost> |
| Tag and commit | `transports/v2.9.2`, `8dd4e5ce78e8571546a0020561ae66b141cc4ceb` |
| Directory | `examples/configs/withlocalpricingfiles` |
| Copied on | 2026-12-24 |
| Checksums | [`SHA256SUMS`](./SHA256SUMS); check with `sha256sum -c SHA256SUMS` |
| Copyright and licence | Copyright 2025 H3 Labs Inc., Apache License 2.0; the text is in [`LICENSE.bifrost`](./LICENSE.bifrost). The source repository has no `NOTICE` file. |

The licence text covers these two files only. It says nothing about the licence of BDRouter.

BDRouter does not price anything from these files. Bifrost uses them for its own cost records, for the behaviour
of the compatibility plugin and for the handling of cancelled requests.

## Updating

1. Replace the files, record the source, the date and the new `SHA256SUMS`, and have the change reviewed.
2. Run `make bifrost-lint` and `make test-contract`.
3. Restart Bifrost under drain mode. It applies the files in the background after the start.

Bifrost only adds and updates rows. A model that is removed from a file keeps its old rows in the `bifrost`
database until they are removed there.
