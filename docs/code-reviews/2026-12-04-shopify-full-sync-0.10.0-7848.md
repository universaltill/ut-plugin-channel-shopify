# Code review: 0.10.0 create extras, category, collections, stock doorbell (ut-docs#7848, 2026-12-04, final)

- **Reviewer**: Sonnet 5.5 (combined Reviewer; not the Dev). Different-model second opinion: Opus 5.5.
- **Scope**: uncommitted diff on branch feat/7848-full-sync in ut-plugin-channel-shopify.
- **Pre-flight**: read-only review; go vet clean and package tests pass (cloud channelalloc/channelsync/catalogwrite, plugin src/app); TDD revert proofs not re-run (Tester). Full list: temp/fast-1204/reviewer-report-2.md.
- **Verdict**: CHANGES REQUESTED (two items) before 0.10.0 goes to the owner.

## Round-1 items now FIXED
- #5 image.upsert `position` 2..10 honoured (gallery image never primary, validated).
- #6 category overwrite needs a parseable `at`, a readable `was` and Shopify not later; empty category never clears.
- #7 only collections this plugin created (metafield unitill.managed=1) are ever left; merchant collections are add-only.
- #11 exact-title scan pages up to 6x50 (twin collections still possible, low).

## Open
- must-fix M4: create ignores `stock_location` (create.go:799 passes ""): with a non-default mapped location the quantity is written at the default location and the engine pushes it again = double stock.
- must-fix M5: a category move whose collection step failed retryably never completes on retry (type already equals the wanted one, Shopify updatedAt is later than `at`, so shopifyLater disables write and move).
- should-fix S3: galleryImage has no idempotency key; a retry after a lost ack adds a twin image.
- nit: deprecated collection mutations need a dev-store run before release; doorbell reuses product_changed (fine).
