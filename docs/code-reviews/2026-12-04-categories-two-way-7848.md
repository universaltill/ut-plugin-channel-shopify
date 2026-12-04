# Code review: categories two-way sync (ut-docs#7848, 2026-12-04)

- **Reviewer**: Sonnet 5.5 (combined Reviewer, independent of Dev and Tester). No real Shopify call, nothing committed.
- **Scope**: uncommitted diff of this worktree for ut-docs#7848 (ADR-0244).
- **Pre-flight**: read-only review plus the fixes below; gofmt, vet and affected package tests re-run by the Reviewer; full gate was run once by the Tester (cat-tester-report.md).
- **Verdict**: APPROVE for the dark release (0.11.0), after one fix. Blockers before merge: the local go.mod replace to the SDK worktree must become the merged SDK pseudo-version.

## Findings
1. should-fix, FIXED (TDD, revert proof run: test fails with 'a full collections page must not claim not_in_collection'): the product read lists only the first 10 collections; a product in more of them can be in the leaf's collection beyond the page, so category_notes not_in_collection raised a false Review item per product. Now no note when the page is full (collectionsRead).
2. Checked, no defect: collections are never deleted or emptied; a rename retitles only a collection this plugin made, manual, one member, no twin title; merchant collections and smart collections are never written or a source; empty path never clears; metafield is our own namespace (write_products already covers it); no secret, no raw Shopify text logged; metafield capped 2 KiB / 8 x 60.
3. Accepted: collectionCreate moved from input: to collection: (and collectionUpdate added) on the strength of shopify.dev only; owner dev-store check first (README row says so). Query cost hints (710/890) not re-measured with collections(first:10) and the metafield; throttle risk on import, not data risk. Membership mutations still the deprecated three.
4. Merge risk with sibling fast-1204-shopify-locations-stock: manifest version 0.11.0 (second to merge takes the next number), fakeshop ops/create/realapi/shop/webhooks and README/CLAUDE.md edits. Resolve by merge, never overwrite.

## Remaining
SDK PR first, then drop the replace; dev-store verification of collectionUpdate/metafieldsSet/cost.
