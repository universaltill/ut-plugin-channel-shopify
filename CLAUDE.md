# ut-plugin-channel-shopify — rules for working in this repo

The **Shopify sales-channel** adapter (ADR-0169, ut-docs#4773; contract
`ut-docs/reference/contracts/sales-channel-v1.md`). WASM `channel` plugin
(ADR-0009 one-repo-per-plugin, ADR-0001) in Go on the official guest SDK
`github.com/universaltill/universal-till/sdk/plugin/channel` — never
hand-rolled `//go:wasmimport` lines. It runs only in the ut-cloud channel host
(`hosts: ["cloud"]`); a till lists it and refuses to run it. The sibling
`ut-plugin-channel-demo` is the reference adapter; keep the layout in step.

- **No secret, no client id, no real shop data**, ever (ADR-0169 section 5; the
  repo is public). Tokens and secrets in `internal/fakeshop` are invented
  constants. **Never point a test or code at a real store** (not even the
  owner's development store); no credential exists in this repo or its CI.
- **The plugin never holds a credential or its own account.** Network is
  `channel.HTTP` only, one URL: `https://{account}/admin/api/<APIVersion>/graphql.json`;
  the host fills the account in, adds the access token and strips it from
  answers. Never add a second network path, a `DELETE`, a Shopify storage/CDN
  URL, or anything that reads a secret. `.golangci.yml` denies `net/http`, `os`,
  `time` and friends in `src/`.
- **GraphQL variables only.** Query texts are constants in `queries.go`; an id,
  cursor, amount or filter is a variable, never interpolated. Ids pass `okGID`
  (typed `gid://shopify/<Type>/<digits>`) before any request. The tests pin
  both (`security_test.go`).
- **No customer name, address, email or phone** in a submitted `order`, a
  cursor, a log field or an ack. Order queries do not select them; `qContact`
  is the one place that does, for the `contact` answer only. The `customer`
  object is not selected at all: it needs `read_customers`, which the app does
  not hold (ut-docs#4920).
- **Nothing is ever deleted.** No delete/destroy/remove operation text; the
  mutation allow-list in `security_test.go` is exact (`OrderCancel` and
  `RefundCreate` are the only ones that may name cancel/refund, and only they).
  `listing.unpublish` sets a single-variant product to DRAFT, never ARCHIVED. "Already
  done" (fulfilled, cancelled, refunded to the target) is success.
- **Cancel and refund are READ FIRST, never blind** (`writeback.go`): no
  mutation until the order shows the effect is not there; a refund is the
  delta to `refunded_to`, is refused BEFORE sending if Shopify's suggested
  amount exceeds `max_amount_minor`, refuses another currency, never notifies
  the buyer, and its note is a constant (no customer text). Extra payload
  fields are tolerated, not required.
- **No `order.cancel` / `refund.create` on a real shop until the `orderCancel`,
  `job`, `suggestedRefund`, `refundCreate` (+ `@idempotent`) README rows pass on
  a dev-store order** (money, names from memory). Cancel is acked only once the
  order shows cancelled: job polled once, still running = retryable
  `cancel_pending`, ended uncancelled = `cancel_failed`.
- **Images (code 0.7.0, ADR-0212, ut-docs#6843 S5; DECLARED since 0.9.1: "image" in push_fields, capabilities.images "both", ADR-0212 Accepted 2026-12-03 via ut-docs#7821; still DORMANT in practice until the cloud has CHANNEL_IMAGE_SIGNING_KEY_FILE and the switch channel_outbound_images_enabled is on; the till must allow "image" in channelPushFields first or it rejects the whole manifest, ut-docs#6975).** `image.upsert` `{cloud_id, external_id, sha256,
  content_type, fetch_url, alt?}`: the plugin hands the cloud's signed `fetch_url` to
  `productCreateMedia(originalSource)` and never sees bytes; only Shopify fetches it, so no egress
  host is added. The URL is never logged or put in an ack. The sha256 of the last pushed image is
  kept in the product metafield `unitill.image_sha256`; same sha and a first media that has not
  FAILED = skip (acked with that media id). Otherwise create the media, store the sha, move it to
  position 0. Old media are never deleted. Bad payload = `invalid_payload`; a payload without any
  image key (old shape) or another kind = `unsupported_op`. Import reads `Product.media(first: 10)`
  (since 0.8.1, ut-docs#7101: every image in the merchant's order, `position` 1..10, alt text clipped to 512, https URL only,
  variant pointer `variant_image_index` from `media(first: 1)`); `featuredMedia` is only the fallback when `media` is absent. The cloud
  downloads and hashes each image itself from `cdn.shopify.com`; the plugin never fetches one.
- **Product doorbell and webhook registration (code 0.8.0, ut-docs#7084, ADR-0217).** `products/create|update|delete` answer the neutral event `product_changed`; the ONLY body field read is the product id (`admin_graphql_api_id`, or the numeric `id` of a delete body turned into a typed gid; `productIDFromBody`). `channel.fetch.ask` routes by gid type: product gids are re-read in batches of 3 (5 before 0.12.0) through ONE `nodes(ids:)` query (`qProductsByID`, same fields as the import, so a re-read row equals an import row), a null node is skipped, no stock is submitted, and ids over the budget come back as `deferred_ids`. `channel.webhook.register.ask` (`webhooks.go`) ensures the three product subscriptions through `webhookSubscriptionCreate/Update` for the host's callback address: list first, same address = `already`, OUR subscription (same host and same plugin segment under `/hooks/channel/`, `sameHookOwner`) at another address = repointed in place, never a foreign one, **never a delete** (mode `remove` is `unsupported`). The address and Shopify's userError text are never logged or answered; failures are stable codes. Manifest 0.8.0 declared `images: pull`; 0.9.1 declares `images: both` (inbound pull is kept: the cloud reads pull or both) and keeps `permissions` and `scopes` unchanged.
- **Order webhooks (0.13.0, ut-docs#7772; `webhooks.go`).** `orders/create`, `orders/updated` and `app/uninstalled` are registered too. An order topic is subscribed ONLY with `includeFields` (ids and `updated_at`): never fall back to the full body, it carries the buyer's name, address, email and phone (`personalTopics`, `fields_refused`). The privacy topics are app configuration, never a subscription.
- **Category, collections, create extras, stock doorbell (0.10.0, ut-docs#7848, ADR-0243; `collections.go`, `create.go` `createExtras`, `stock.go` `observeItems`).** `push_fields` also lists `category_path`, `capabilities.categories` is `both`. A `changed.category_path` overwrites `productType` with the leaf and moves the product to the manual collection titled with it (`moveCollection`): a smart collection (one with a `ruleSet`) is never written, a collection is never deleted or emptied, the product leaves ONLY a collection THIS plugin created (marker metafield `unitill.managed=1` set at `collectionCreate`; a merchant's own collection, same title or not, is add-only; collections made before the marker existed are never left), an empty path never clears, and Shopify's later edit wins (`shopifyLater`). The overwrite and move need PROOF: a parseable `changed.category_path.at`; without it the write is fill-only (empty type) and no move. A malformed `was` counts as Shopify-later (no write). `ensureCollection` pages the `collections(first: 50, query)` hits (max 6 pages) and matches the exact title on the nodes (never a twin). `image.upsert` with `position` 2..10 is a GALLERY image (`galleryImage`): added and placed at index position-1 when that many media exist, else left at the end; never primary, primary metafields untouched; position outside 2..10 = `invalid_payload`. Create stock is written at `variants[].stock_location` (a Location gid, validated, else `invalid_payload`; `inventoryActivate` + `inventorySetQuantities` THERE), and at the shop's one location when the field is absent (`location_required` with several = skipped, logged). A category retry whose type already equals the wanted one is ours: the idempotent collection step still runs (the collection left is the `changed.category_path.was` leaf). A gallery image already on the product (sha:media recorded in metafield `unitill.gallery_shas`, or a media with the same non-empty alt) is acked, not added again. A payload with a path and no `changed.category_path` (older cloud) stays fill-only. The three collection mutations (`CollectionCreate`, `CollectionAddProducts`, `CollectionRemoveProducts`, Deprecated on shopify.dev 2026-10 but served) are on the `security_test.go` allow-list for this reason and no other. A create carries `variants[].stock` (absolute, per variant, `setStock`), `images[]` (as `productCreate` media; the sha is stored in the metafield so a later `image.upsert` is a skip) and the collection; every extra is soft (logged `listing.create_extra_skipped`, only a retryable failure resumes the create) and comes BEFORE ACTIVE. `inventory_levels/update` is a doorbell: the body's `inventory_item_id` only, answered `product_changed` with an `InventoryItem` gid, and `channel.fetch.ask` re-reads that item's levels and submits `stock_observed` (same identity/version as the sweep). Whether the cloud applies it is the cloud's switch, never the plugin's.
- **Categories two ways (0.11.0, ut-docs#7848, ADR-0244; ALL category logic is in `category.go`).** Import/pull/doorbell read ONE path per product with `pickCategory` (order: UT's own metafield `unitill.category_path` when valid and its last level equals the productType; else the longer of the standard category's `fullName` and the productType, a tie to the productType; else the first manual collection by title; a smart collection is never a source) and carry `category_source`, `also_in`, `category_legacy` (the pre-0.11 single name, only when it differs) and `category_notes` (`not_in_collection`) on the listing; the cloud's switch decides which it uses. Every category write also sets the metafield (`writeMetaPath`; a create sends it in `productCreate`); a re-parent (same leaf, new parent) writes ONLY the metafield; an empty path never clears it. `renameCollection` retitles a collection with `collectionUpdate(collection:)` only when it is ours (marker), manual, holds this product as its only member, and no collection has the new title: the cloud sends the same `changed.category_path` for a rename and for one item moving, so a collection with other members is never retitled by one item (move instead). `collectionCreate` uses `collection:` (the `input:` form is deprecated; a test pins it); add/remove membership stays on the deprecated mutations until the successor input is verified on a dev store. Names normalise through `foldName` (NFC, whitespace, case-insensitive). Product queries carry the metafield read through variables (`withCatMeta`), never a literal.
- **Item tags (0.12.0, ut-docs#7870, ADR-0246; `collections.go` `addTags`/`payloadTags`, `catalogue.go` `titles`).** Import and doorbell rows carry `collections` (every collection title, max 50 x 100 runes; `single()` still picks the ONE category; the field lives on `outListing` until the SDK has it). `push_fields` lists `tags`; a `listing.upsert` writes them ONLY with `changed.tags` (an empty `changed` still costs no request), a create whenever the payload has them. A tag is ADD-ONLY membership of the manual collection titled with it (merchant's own reused, exact spelling before a case twin; smart never written; new ones get `unitill.managed=1`). **A tag send never removes a product from a collection, never deletes one, and never writes the Shopify product `tags` field** (merchant tags and our `ut:` marker live there; `ut:` labels are skipped). No tag mutation (`tagsAdd`, `tagsRemove`) and no new mutation exists: the send reuses `CollectionCreate`/`CollectionAddProducts`. At most 6 joins per op (`tags_pending`, retryable, resumes by reading). The cloud's switch `channel_tags_outbound_enabled` (default OFF) decides whether tags are sent at all; the plugin has no switch. The products query asks `allCollections: collections(first: 50)` beside the category read of ut-docs#7848 (`collections(first: 10, sortKey: TITLE)`, which `pickCategory` keeps to itself), so `productPage` and `productsPerRead` are 3 and both product queries cost 747 (249 a product; 4 would be 996): do not raise either without recounting. Release only after the till and cloud validators allow `tags` in `push_fields` (`scripts/check-push-fields.sh`, ut-docs#6975 precedent).
- **`min_pos_version` is `0.37.1` since 0.12.0 (ut-docs#7870):** the first till release whose validator lists the `tags` push field (planned; it must name the release that really carries universal-till's `channelPushFields` with `tags`, the same number as ut-cloud `SaveItemTagsMinTillVersion`). An older till refuses the manifest as "incompatible POS version" instead of rejecting an unknown token (ut-docs#6975), and the cloud does not offer the release to it. The adapter itself runs only in the cloud.
- **`items` is `both`; `push_fields` is `["price","name","description","sku","barcodes","image","category_path","tags"]`** (image declared since 0.9.1, ADR-0212; release 0.9.1 only after the till allows it, ut-docs#6975; description/sku/barcodes 0.6.0, ut-docs#6843, ADR-0202 amendment 2026-11-23) (owner requirement
  2026-11-20, ADR-0202, ut-docs#5014: the name syncs both ways, the later
  change wins; `scripts/validate.sh` pins the list). Beyond the price the adapter
  writes the product title (single-variant products only) and DRAFT/ACTIVE
  status, driven by the cloud's additive payload key `changed: {field: {was, at}}`
  (`listingUpsert`): absent = price only (older cloud); empty = ack with no
  request; only fields in `changed` are written; a field is skipped when Shopify
  already has it or Shopify's value differs from `was` and `updatedAt` is later
  than `at`. One read decides every field (a write bumps `updatedAt`). ARCHIVED is
  never touched; a merchant-drafted product is re-published only when `changed`
  has `active`. description (escaped `<p>` paragraphs via `descriptionHtml`, compared on
  `NormalizeText`; markup in the item text is dropped per line before escaping, and the description is READ as `descriptionHtml`, never `Product.description`, which glues paragraphs: live 2026-11-23, 0.7.1), the variant sku (`inventoryItem.sku`) and the FIRST barcode are
  written the same way (only when in `changed`, never cleared by an empty value,
  never over a later Shopify edit, no request when Shopify already holds the
  value); an op from an older cloud (no `changed`) writes none of them. The cloud queues
  `listing.upsert` only for push/both, so `pull` would leave the variant-price
  push unreachable (ADR-0169 criterion 6; `scripts/validate.sh` pins `both`).
  The op's external id is the Shopify VARIANT id (the cloud's listing id): the
  adapter reads the variant (and its product), pushes that one variant's price
  and acks the variant id unchanged. Price <= 0 is `invalid_price`; `tax_included: true` while the shop's prices exclude tax is `tax_basis_mismatch` (the opposite is a legitimate non-taxable variant); the rest of
  the record is ignored (logged once per ask, successes only, no PII).
- **Create (0.9.0, ut-docs#7358, ADR-0232, contract 8.7; `create.go`; manifest `item_create: "push"`).**
  An upsert without an external id creates, in this order and no step before its
  predecessor succeeded: validate everything (no request on a bad payload), the shop
  currency, tax basis (`tax_included` is the Universal Till price basis and must equal the shop's `taxesIncluded`, either direction, else `tax_basis_mismatch`, non-retryable, before any mutation), look first (our tag `ut:<cloud_id>`, then SKU, then first barcode:
  read-only, exact compare in code, one match = LINK and write nothing, several / archived /
  mismatching = `ambiguous_match`), `productCreate` always as DRAFT with our tag and WITHOUT an
  Idempotency-Key, the id into the bounded `create.pending` cursor at once (cannot write = retryable,
  never success without a durable id), re-write the first variant's absolute values on every resume,
  `productVariantsBulkCreate` for the rest, `productUpdate` to ACTIVE last, ack from a final read.
  Search terms are variables, escaped in ONE helper (`searchTerm`). Never delete, never archive;
  a failure after the product exists leaves the draft. A product carrying our tag is made
  ACTIVE only through the payload's `publish_status`, never through `changed.active`; a
  `listing.unpublish` sets it to DRAFT (any variant count, never ARCHIVED) so "Unpublish" in my. takes it off sale.
  Never add a field, mutation or scope to a create without the README row first
  (`productCreate`, `productVariantsBulkCreate` are the two allowed create mutations in `security_test.go`; a create also writes through `inventoryActivate`/`inventorySetQuantities`, `metafieldsSet` and the collection mutations above).
- **Records are deterministic** (`external_version` = Shopify's `updatedAt`) so
  the host's idempotency gives "zero changes" on a second run. No clocks.
- **The orders record is the SDK's `channel.Order`**, which carries the
  contract's full record (universal-till#2146, ut-docs#4994). Never add an
  adapter-local copy; `TestSubmittedOrderBytesAreStable` pins the wire bytes.
- **Money** is integer minor units by string arithmetic (`money.go`); a
  mismatching currency is refused, never converted.
- **Mutations**: a write that is safe to repeat carries the op id as
  `Idempotency-Key` header (a signal to the HOST that a re-send is safe;
  Shopify ignores it) and (inventory) as the `@idempotent` variable; the
  fulfilment write carries no key and is made retry-safe by reading first.
- **Per-ask budgets** (`src/app/budget.go`) are call-count and point accounting
  inside the plugin that keep an ask small against the host's 30 s deadline
  (import 5 min) and caps (2,000 HTTP, 5,000 host calls, 20,000 records). The
  host paces by `cost_hint` against the bucket the plugin reports with each
  request (`throttle`, from the answer before it; ut-docs#4914): never drop the
  report, never carry it into the next ask. Stops fall between units of work, a started op is always acked, an
  ack failure ends the drain, a budget-limited ask resumes from its cursor. The
  order page constants are unmeasured (dev-store row in README). Count every host
  call (`hostLog`, `cursorSet`), never call `channel.Log` or `channel.CursorSet`
  directly.
- **Fulfilment**: one `fulfillmentCreate` per location (fulfilment orders of
  different locations cannot share one).
- **Text in a record goes through `clip`** (rune boundary, invalid bytes
  dropped): the cloud refuses a line title over 256 bytes after JSON decoding.
- **An order is refused, logged, if the contract's total formula does not
  hold** (`order.refused.total_mismatch`), never submitted for the cloud to drop.
- **`AccountSuffix` in `src/app/api.go` equals `channel.account_suffix`** and the
  scopes equal ADR-0169's list (`scripts/validate.sh` checks both).
- **The suite must be able to fail:** every check in `conformance/suite.go` has a
  deliberately broken adapter in `conformance/selftest_test.go`. TODO checks
  name the card they wait for and `t.Skip`; never delete one or make it pass
  vacuously. `conformance/` is a copy of the demo repo's suite plus GraphQL
  extensions: change the two together.
- **Every from-memory Shopify name lives in `queries.go`** (one block, pinned by
  `TestFromMemoryShopifyNamesLiveInOnePlace`); README "Verify first on the dev
  store" lists each with what failing looks like.
- **Field and input names are unverified against Shopify** until the owner's
  development-store run; do not "fix" them from memory without checking the
  Admin API 2026-10 reference.
- **Tests run natively on the SDK `FakeHost`** behind `conformance.Emulator`
  (`*_test.go` are `//go:build !wasip1`). TDD: failing test first.

## Before committing

`gofmt -l .` (no output), `go vet ./...`, `GOOS=wasip1 GOARCH=wasm go vet ./...`,
`scripts/build.sh`, `go test ./...`, `scripts/validate.sh`, `scripts/package.sh`,
`shellcheck scripts/*.sh`, `scripts/check-workflows.sh`, `scripts/check-version-bump.test.sh`. Feature branch;
review record in `docs/code-reviews/<date>-<topic>.md`; then merge.

## Releases

Release = tag `v<version>` matching `manifest.json`, cut by `auto-tag-release.yml`
on merge. **Any PR that changes what ships — `manifest.json`, `README.md`,
`LICENSE`, anything under `src/`, `go.mod`/`go.sum`, `scripts/build.sh` or `scripts/package.sh` — must
bump `manifest.json`'s `version` in the same PR** (ut-docs#1940), enforced by
`scripts/check-version-bump.sh`. The marketplace signs the release at approval;
the plugin repo holds no signing key.
