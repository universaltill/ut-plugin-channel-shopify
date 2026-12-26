# ut-plugin-channel-shopify

The **Shopify sales channel** for Universal Till (`com.universaltill.channel-shopify`).
It connects a Shopify store to Universal Till: it imports the store's products
and variants, sends price changes and stock to the store, brings its orders in
and reports shipments with tracking, cancels and refunds back to Shopify.
Nothing in the store is ever deleted.

It is a signed **WASM plugin of type `channel`** that runs only in the ut-cloud
channel host, never on a till (ADR-0169, contract
`ut-docs/reference/contracts/sales-channel-v1.md`, card ut-docs#4773). It is the
second adapter after the demo channel (`ut-plugin-channel-demo`) and uses the
same layout, the same SDK (`github.com/universaltill/universal-till/sdk/plugin/channel`)
and the same conformance approach.

**Status: MVP. First run against the owner's development store on 2026-10-24** (ut-docs#4920): the plugin's query texts were sent straight to the real Admin API 2026-10 (not through the cloud host) and connect, variant price push, stock set, fulfil, refund and cancel were run on test data. Rows below marked *verified* passed there; the rest still ran only against `internal/fakeshop`, which now refuses what the real API refused (`internal/fakeshop/realapi.go`).
Everything in this repository is invented data.

## What it does

| Ask | Behaviour |
|---|---|
| `channel.connect.test.ask` | Reads the shop name, granted access scopes, locations and counts of products and orders. Writes nothing. |
| `channel.oauth.callback.ask` | Parses the install parameters the host already verified; checks the shop domain; returns account and scopes. The host does the code exchange and the HMAC check; the plugin never sees a token or a secret. |
| `channel.webhook.ask` | Parses a webhook the host already verified: topic, shop domain and webhook id from the headers, the order's global id from an order webhook. GDPR topics: the body is not read, except `customers/redact`, where only `customer.id` (as `resource_ids`) and `orders_to_redact` (as `order_ids`, each a positive integer, else the body is refused; at most 10,000 distinct ids are kept, in payload order, and `order_ids_truncated` is set when more were named) are read; email and phone never are. No tenant context. |
| `channel.import.ask` | Pages through products with variants (Admin GraphQL, cursor paging) and submits `listing` records only. Resumable through the `import.products` cursor; records are deterministic (`external_version` is Shopify's `updatedAt`) so a second import is byte-identical and the host reports zero changes. It reads and submits no stock: the host refuses `stock_observed` in a pull (ut-docs#6821). |
| `channel.fetch.ask` | Re-fetch named orders and submit contract `order` records with **no customer name, address, email or phone**. |
| `channel.tick` | Input `{since?, count_open?}` (ut-docs#7757). With `count_open` the answer names `open_orders: {count, more}`: orders placed before `since` that are neither archived, cancelled nor completely fulfilled (a failed count is left out, never zero; without `read_all_orders` Shopify shows the last 60 days only). Sweep orders updated since the `orders.since` cursor (same record), then, only with the ask's cost budget left, a resumable stock sweep: the available quantity of every tracked variant at every location (first 20), submitted as `stock_observed` (the host accepts it in a tick; it feeds "use channel stock as starting count", ADR-0169 section 1.1). At most 3 stock pages (150 levels) per tick, and fewer when orders used the budget, resumed from the `tick.stock.loc` / `tick.stock.after` cursors; after a full pass the next tick starts a new one. Records are deterministic (identity variant@location, version the level's `updatedAt` and quantity), so a repeat pass is a host no-op. A tick whose orders used the budget reads no stock. Each stock page costs 300 points (hint). |
| `channel.webhook.register.ask` (orders, 0.13.0, ut-docs#7772) | Also subscribes `orders/create`, `orders/updated` (a new, cancelled or refunded order reaches the shop at once instead of at the 15 minute tick) and `app/uninstalled`. No new scope: `read_orders` is held. An order topic is subscribed **only** with `includeFields` `id, admin_graphql_api_id, updated_at`, so the buyer's name, address, email and phone never travel in a webhook; if Shopify refuses the filter the topic is `failed:fields_refused` and the tick reads the orders. The three privacy topics stay `unsupported`: they are app configuration. |
| `channel.fetch.ask` (stock, 0.10.0, ADR-0243) | A resource id of type `InventoryItem` (the id an `inventory_levels/update` webhook names, answered as the neutral event `product_changed`) re-reads that ONE item's levels (`inventoryItem(id)`, 40 points) and submits the same `stock_observed` records the tick sweep makes (identity variant@location, version the level's `updatedAt` and quantity). Untracked or unknown items submit nothing; ids over the cost budget come back as `deferred_ids`. The answer carries `stock: <n>`. |
| `channel.contact.ask` | Fetches an order's contact details live for display; never stored, submitted or logged. |
| `channel.outbox.ask` | `stock.set` (absolute, compare-and-set on `expect`, inactive levels activated, a stale `expect` reports the shop's value and pulls recent orders), `fulfilment.create` (shipped with carrier and tracking), `order.cancel` and `refund.create` (below), `listing.upsert` (one variant's price, the product title and status, and the product's `productType` from the category (see "Name and status sync" below): the op's external id is the Shopify VARIANT id, as the cloud sends it; the variant is read first, then its own product is updated; a price that already matches is acked without a write; a zero or negative price is refused `invalid_price`, another currency `currency_mismatch`, an unknown variant `not_found`, all non-retryable; other fields are ignored without error and logged once per ask, on success only, as `listing.fields_ignored`; the ack keeps the variant id; an upsert without an external id is a create since 0.9.0, see the create paragraph below). `listing.unpublish` sets a single-variant product to DRAFT (never ARCHIVED, never a multi-variant product, never a delete); a product this adapter created (our tag) is set to DRAFT whatever its variant count. Anything else is dead-lettered with `unsupported_op` and a logged `outbox.unsupported_op`: a delete. Nothing is ever deleted. |

The plugin has **no account name, no credential and no network of its own**.
Its only network path is `channel_http` to one URL,
`https://{account}/admin/api/2026-10/graphql.json`; the host fills in the
connection's verified account and adds the access token.

## Design decisions

- **GraphQL variables only.** Every query text is a compile-time constant; ids,
  cursors, prices and filter strings travel in `variables`. Ids are validated by
  resource type (`gid://shopify/Order/<digits>`) before they are used.
- **Paged import, not Shopify bulk operations.** ADR-0169 section 10 asks for
  bulk operations on a large import. The plugin does not use them because a bulk
  operation's result is a JSONL file on Shopify's storage host, which the
  contract's egress rule (`https` to the account host only) forbids the plugin
  to fetch. This differs from the accepted ADR on purpose; an ADR-0169
  amendment (bulk result fetched by the host, or paging accepted as the MVP
  path) is a **follow-up card**, and the ADR is not edited here. Page sizes keep
  the requested query cost under Shopify's 1,000 point limit; every call passes
  a cost hint for the host's pacing.
- **Money** is integer minor units by string arithmetic (no float), per currency
  exponent. A price with more decimals than the currency has is refused, not
  rounded. A price pushed in another currency than the shop's is refused.
- **Orders**: `qty` is the quantity as ordered; a unit removed by an order edit or
  refunded shows only in `refunded_quantity` (and `restocked_quantity` when it
  went back to stock). `total_minor` is Shopify's `totalPriceSet`, and the
  adapter recomputes the contract's formula for every order (lines, all
  shipping lines, `tax_added_minor`): an order whose numbers it does not
  explain (a duty, a tip, an edit that changed the original total, a rounding
  gap) is refused with the logged `order.refused.total_mismatch` (counts only),
  never submitted for the cloud to reject silently. A line's discount is the
  sum of its `discountAllocations`, so an order-level discount code (allocated
  across lines) is inside `discount_line_minor` and `order_discount_minor` is 0.
  Shipping is the sum of all shipping lines (differing tax rates:
  `order.refused.mixed_shipping_tax`; more than 10: `too_many_shipping_lines`).
  On a tax-excluded shop `tax_added_minor` is the order's own `totalTaxSet`,
  not the sum of per-line taxes. A line list longer than 60 lines is refused
  (`too_many_lines`), never truncated. Text is cut on a rune boundary: a line
  title is at most 250 bytes of valid UTF-8 (the cloud refuses over 256 bytes
  after decoding), invalid bytes are dropped. An edit-removed unit of an unpaid
  order is `refunded_quantity` but never `restocked_quantity` (no refund line
  says it went back; the stock sweep's observation only records Shopify's
  last-known level, it never changes the till's stock).
  A unit is counted once in `refunded_quantity` (the larger of the refund lines
  and the edit-removed units, never the sum). The query reads at most 5 refunds
  and 20 refund lines each; it asks for one more, and an order that overflows is
  refused with the logged reason `too_many_refunds`, never under-counted. A
  payment state that is not paid (`PARTIALLY_PAID`) is `pending`; `EXPIRED` is
  `voided`.
- **Capabilities**: `items: both`, `variants: both`, `stock: both`,
  `orders: pull`, `fulfilment: push`, `cancel: push`, `refunds: push`. `items`
  is `both` because the cloud queues `listing.upsert` only for push/both: with
  `pull` a Universal Till price edit would never be queued and could not reach
  Shopify. What the adapter then does with it: the cloud's external id for an
  imported item is the Shopify variant id, so an upsert reads that variant
  (and its product), then pushes the one variant's price (another currency is
  refused, never converted; a zero or negative price is refused as
  `invalid_price`; a variant that no longer exists is `not_found`). The item's
  category fills the product's `productType` (the leaf of `category_path`, cut
  to 60 characters) ONLY when the product has no category at all in Shopify (no
  type, no standard category, no collection): the cloud sends the category
  whenever it differs from the link baseline, which a price push does not move,
  so overwriting would undo the merchant's own change at the next price edit. Never a collection, never the standard category, never an
  overwrite; an empty path writes nothing. A refused type write is logged
  (`listing.category_rejected`) and does not fail the price push. Sibling
  variants share the product's type (the first push fills it). Changing the
  category of an already-categorised product waits for the cloud to send the
  category only when it changed (proposal on ut-docs#4942).

  **Product doorbell, webhook registration, inbound image (0.8.0, ut-docs#7084).** `products/create|update|delete` webhooks ring the host (neutral event `product_changed`, product id only); the host re-reads the named products with `channel.fetch.ask` (batched `nodes(ids:)`, `qProductsByID`) and registers the three subscriptions itself with `channel.webhook.register.ask` (`webhookSubscriptionCreate/Update`, `includeFields: id, admin_graphql_api_id, updated_at`, retried without it if refused; deliveries are signed with the app's client secret, the key the host already holds). GDPR topics stay manual; nothing is deleted. The manifest declares `capabilities.images: pull` so the cloud reads the first image inbound. Verify on the dev store: the subscription names and `includeFields` acceptance on API 2026-10, one real delivery's HMAC, and that a media-only edit fires `products/update`.

**Image sync (code in 0.7.0, ADR-0212, ut-docs#6843 S5; DECLARED since 0.9.1, ut-docs#7821).** `"image"` is in `push_fields` and `capabilities.images` is `both` (inbound pull unchanged); the till validator must allow it first (ut-docs#6975, `scripts/check-push-fields.sh` ALLOWED widened). The cloud queues nothing until it has its signing key and the `channel_outbound_images_enabled` switch is on, so the code stays dormant until then. `image.upsert` passes the cloud's
  signed, at most 15 minute `fetch_url` to Shopify as `productCreateMedia` `originalSource`
  (Shopify fetches; the plugin never gets bytes; no egress host added; the URL is never logged).
  The pushed sha256 is stored in the product metafield `unitill.image_sha256`; an identical sha
  with a live first media is skipped, a different one adds the new image first (old media are never
  deleted). A media Shopify marked FAILED is pushed again. Import sends the product's first image
  URL (`featuredMedia`) as `images[0]`; the cloud fetches and hashes it.

  **Description, SKU and barcode sync (0.6.0, ut-docs#6843, ADR-0202 amendment
  2026-11-23).** `push_fields` is now `["price","name","description","sku","barcodes"]`.
  Same `changed` rules as the name (only named fields, skipped when Shopify
  already holds the value or edited it later than `at`, nothing from an older
  cloud). `description`: the item text is written as escaped `<p>` paragraphs
  (one per line; `&`, `<`, `>` escaped, no item markup) through
  `productUpdate` `descriptionHtml`; both sides are compared on `NormalizeText`
  (tags stripped, entities decoded, whitespace collapsed), so merchant
  formatting survives. `sku` goes to `inventoryItem.sku` and `barcodes` to
  `barcode` of `productVariantsBulkUpdate`, with the price in one request;
  Shopify has one barcode, so only the item's FIRST is used. An empty wanted
  value never clears a Shopify value; a SKU or barcode over 255 characters or a
  description over 5,000 refuses the op `invalid_payload` before any request.
  Import reads sku, barcode (trimmed) and description (read as `descriptionHtml` and normalised: Shopify's plain `Product.description` glues paragraphs together, "<p>a</p><p>b</p>" reads "ab", which made every two-paragraph description read back changed; 0.7.1).
  Each variant also carries its own `updatedAt` as `variants[].external_version` (0.7.3, ut-docs#6985; additive contract field, product `external_version` unchanged).
  **0.8.1 (ut-docs#7099/#7101, additive contract fields; needs SDK fields `Variant.Taxable`, `Listing.Kind`, `Listing.VariantImageIndex`, `Image.Alt`).** `tax_included` is now the shop's price basis for every variant (it was `shop.taxesIncluded && taxable`, which made the cloud gross a non-taxable price up by the default rate); the variant's own `taxable` goes out as `variants[].taxable`. `Product.isGiftCard` goes out as `kind: "gift_card"` (absent = product). The import reads `Product.media(first: 10)` (MediaImage only, https only, alt text, merchant order) into `images[]` with `alt`, and `ProductVariant.media(first: 1)` as `variants[].variant_image_index` (a single-variant listing also carries it at listing level). The cloud decides what to do with them behind `CHANNEL_INBOUND_IMAGES_ENABLED` and `CATALOG_GALLERY_ENABLED`; outbound images stay off. Verified on shopify.dev Admin GraphQL 2026-10 (2026-11-26, docs only, not a live store): `Product.media`, `Product.isGiftCard`, `MediaImage.alt`, `ProductVariant.media` (`ProductVariant.image` is deprecated). Live dev-store check by the Tester.

  **Name and status sync (0.5.0, owner requirement 2026-11-20, ADR-0202,
  ut-docs#5014).** The manifest declares `push_fields: ["price", "name"]`: the
  item name syncs both ways and the later change wins. The cloud says which
  fields of an upsert changed with the additive payload key
  `changed: {field: {was, at}}` (`was` = the channel's last known value, `at`
  = when the item's value changed). Rules, all decided from ONE read of the
  product (a write bumps `updatedAt`):
  - `changed` absent (an older cloud): the old behaviour, the price only.
  - `changed` empty: acked with NO Shopify request (a push_fields re-hash
    queues one upsert per listing; it must cost two host calls, not a read).
  - Only the fields in `changed` are written: `price` (variant price),
    `name` (the product title, trimmed, 1 to 255 characters, otherwise the op is
    refused `invalid_payload` before any request), `active` (see below).
  - A field is not written when Shopify already has the value, or when
    Shopify's value differs from `was` AND the product's `updatedAt` is later
    than `at` (Shopify was edited after the item: the next re-read applies
    Shopify's value, the later change wins). A missing or unreadable `was` or
    `at` is never proof, so the write goes ahead.
  - The title is written to a SINGLE-variant product only: a multi-variant
    item is named `Title (Blue, M)`, so pushing it would rename the product and
    every sibling item. Those names are skipped, acked and counted once per ask
    as `listing.name_skipped_multi_variant` (a limit: a rename of a
    multi-variant item never reaches Shopify).
  - Status: `changed.active` with payload `status` `active` sets ACTIVE on a
    DRAFT product; `listing.unpublish` (or `status` not `active`) sets DRAFT on
    an ACTIVE one. Never ARCHIVED (untouched), never a multi-variant product,
    never on an ordinary upsert (a product the merchant drafted is not
    re-published by a price edit). Title and status go in one `productUpdate`.
  - A refused `productUpdate` (a `userErrors` answer) never dead-letters a price
    that was already written (logged `listing.product_update_rejected`); when
    nothing else was written it is `rejected_by_channel`, so the refusal
    surfaces instead of a silent ack.
  Description, sku and barcodes are still ignored (acknowledged as success;
  `listing.fields_ignored` is logged once per ask, for successes only): not
  loop-safe yet (Shopify derives the plain-text description from its HTML; the
  cloud's inbound apply never takes sku or barcodes), follow-up card. The
  (Superseded in 0.10.0: `category_path` IS declared and overwrites, see "Capabilities by field".)
  category is not declared because its write is fill-only: declaring it would
  re-queue every item whose Shopify category differs from Universal Till's. A
  category set in Universal Till on a product that has none in Shopify is
  therefore filled at the item's next push, not on its own, and never reaches a
  product that already has a category in Shopify. Pushes do not move the link's
  category baseline; the next re-read does. The first sweep after this release
  re-hashes every listing once and queues one upsert per published listing; with
  an empty `changed` each costs no Shopify request. Needs the ut-cloud that
  sends `changed` deployed first; without it the adapter pushes prices only.
  Only the rows of "Verify first on the dev store" marked verified have run against a real store.
- **Create (0.9.0, ut-docs#7358, ADR-0232, contract 8.7).** A `listing.upsert` without an
  external id makes a product (`src/app/create.go`; manifest `item_create: "push"`). Everything is checked before
  any request (title, description, SKU/barcode, price > 0 `invalid_price`, shop currency, tax basis (`tax_included` must equal the shop's taxes-included flag, else `tax_basis_mismatch`),
  at most 3 options and 100 variants `variant_limit`, option/variant shape `invalid_payload`). Then it
  LOOKS first, read-only and compared exactly in code (trimmed, case-insensitive): our own tag
  `ut:<cloud id>`, then the first variant's SKU, then its first barcode (a product that is not ours
  is LINKED and nothing is written to it). A tagged product is RESUMED only when it also carries
  `ut:op:<op id>` of this operation or of an earlier attempt the cloud names in `attempts`; one from an earlier
  connection is LINKED like a foreign one (ut-docs#7757 review round 4). The ack says `linked` true or false,
  only to a host that lists it in the outbox ask's `ack_fields`. More than one match, SKU and barcode on different variants, an
  archived hit, a second tagged product, more than two result pages, or (grouped) a SKU hit on another
  variant: `ambiguous_match`, nothing written. Otherwise `productCreate` as a DRAFT with our tag and the first
  variant's option values only (no Idempotency-Key: a retry finds the product by cursor `create.pending`
  (bounded: 50 entries, 8 KiB) or by tag), the first variant's absolute price/SKU/barcode/tracking
  (`productVariantsBulkUpdate`, with the op id as key; re-run on every resume), the other variants in chunks of 50
  (`productVariantsBulkCreate`), `productUpdate` to ACTIVE last when `publish_status` is `active`, and the ack
  (first variant gid, `updatedAt` from a final read). A refusal after the product exists leaves it as a draft:
  nothing is ever deleted. A product with our tag is made ACTIVE only by the payload's
  `publish_status` (any variant count, never ARCHIVED); `changed.active` leaves it alone, and a
  `listing.unpublish` sets it to DRAFT (the owner took it off the channel in my.).
  The import reports our tag as `ut_cloud_id`. Stock follows by the cloud's `stock.set`. Names below ran on the dev store on 2026-11-29 (see "Verify first"); before that they were from memory: `productCreate(product: ProductCreateInput!)` and its `productOptions`,
  `tags`, `status` input, `productVariantsBulkCreate` with `optionValues {optionName, name}`, the
  `tag:`/`sku:`/`barcode:` search syntax of `products(query:)` and `productVariants(query:)`, `Product.tags`.
- **Known limits**: a created grouped product is one-way (later edits of its variants are not pushed); no
  stock on a grouped product; no images on create (`image.upsert` follows when it is on).
- **Per-ask budgets** (`src/app/budget.go`). The host gives every ask but import
  a 30 second deadline (import 5 minutes) and kills a run at it. The budgets are
  call-count and Shopify-point accounting **inside the plugin**. On top of them
  the host paces: every request after the first of an ask carries the bucket
  Shopify named in the answer before it (`throttle`, from
  `extensions.cost.throttleStatus`) beside its `cost_hint`, and the host waits
  for the points before it sends (ut-docs#4914; ut-cloud
  `channelhost/pacing.go`). A wait that does not fit the deadline is refused
  (`-5`), acked `rate_limited` and retried later. The first request of an ask
  carries no report, so there the host's back-off on `THROTTLED` remains. Every stop is between units of
  work: the outbox drain stops starting operations after 40 requests, 150 host
  calls (logs and cursor writes included) or 600 points; the order pull that
  follows a stale `stock.set` (once per ask) adds at most 2 pages of 2 orders,
  and no ask requests more than about 1,800 points. A started operation is
  always acknowledged; one not started stays pending. An ack failure ends the
  drain (a repeat would perform the same op again). A tick reads at most 2
  pages of 2 orders per ask and resumes from `orders.after`: a page that would
  not fit the cost cap is read again next ask, never skipped. The first sweep
  starts when the shop connected (`since` in the tick input, kept as the
  `orders.from` cursor) and reads only orders placed since then, never the
  shop's history. When orders are left the answer says `more: true` and the
  host asks again at its next pass (2 minutes) instead of after 15: up to
  2,880 orders a day until the dev store run raises those numbers (below). A fetch takes up to 250 ids (the host's cap), reads what
  its budget allows and leaves the rest to the next tick sweep
  (`fetch.deferred_to_tick`). Import stops near 9,000 points per ask and
  resumes from its cursor. A tick sweeps stock only after its orders and
  only while it stays inside the 1,500 point budget, at most 3 pages. A failing stock page is logged (`stock.sweep_failed`) and does not fail the tick; the sweep resumes after its last good page.
- **Locations**: the stock sweep reads the first 20; a shop with more logs
  `stock.locations_truncated` (once per pass).
- **Fulfilment** reads the order's fulfilment orders first and fulfils the open
  ones with the tracking details, one `fulfillmentCreate` per location (Shopify
  refuses a fulfillment spanning locations). If one location is refused the
  others are still fulfilled, the op is acked failed, and a retry re-reads and
  sends only what is still open. An order Shopify already shows as fulfilled
  (by us earlier, or by the shop in its own admin) is success. The customer is
  not notified by this call (a setting is future work).
- **Cancel** (`order.cancel`) reads the order first. An already-cancelled order
  (by us earlier or by the shop) is success; one whose fulfilment has begun
  (`FULFILLED`, `PARTIALLY_FULFILLED`, `IN_PROGRESS`) is refused for good as
  `order_fulfilled`, with no mutation sent. The contract's reason maps to
  Shopify's (`customer_request` CUSTOMER, `out_of_stock` INVENTORY, `fraud`
  FRAUD, `other` OTHER); `restock` is the op's flag; the buyer is **not**
  notified; the money is refunded (`refund: true`, which is what the cloud's
  confirmation assumes: every unit refunded); the staff note is a constant.
  Shopify runs a cancel as a job, so success is acknowledged only when the order
  **shows cancelled**: a job not done in the answer is polled once (`job(id:)`);
  still running is a retryable `cancel_pending` (the retry reads first and finds
  it cancelled), a job that ended with the order not cancelled is
  `cancel_failed` (non-retryable), and a user error saying a cancel is already
  in progress is `cancel_pending` too, never a dead letter. No
  `Idempotency-Key` is sent: a re-sent cancel would be a user error hiding the
  first one's success; a lost answer is retryable and the retry finds the order
  cancelled or pending.
- **Refund** (`refund.create`) is by quantity. It reads the order first (its
  currency, cancellation, fulfilment, location and what each line already shows
  refunded): if every named line is at least at its `refunded_to` it is success
  (our earlier attempt, or the shop's own refund); otherwise it refunds only
  the delta still owed (never more than the line's `quantity`), then asks
  Shopify what those units come to (`suggestedRefund`) and **refuses, before
  sending anything, an amount above the cap** (`refund_exceeds_ceiling`,
  non-retryable). The cap is `max_amount_minor` less any money refunded in the
  Shopify admin since the op was queued: `max_amount_minor - max(0,
  totalRefundedSet now - refunded_before_minor)`, never below 0 (contract
  section 8.4). An op without `refunded_before_minor` (queued before the cloud
  sent it) uses a baseline of 0, the conservative choice; a value outside
  0..999999999999 is `invalid_payload`; an unreadable or foreign-currency
  refunded total is `rejected_by_channel`, before any mutation. After a
  successful `refundCreate` the money the refund moved (`refund.totalRefundedSet`)
  is acked as `refunded_amount_minor`; if the answer cannot be read the refund
  is acked without it (the cloud then counts the ceiling) and `refund.amount_unread`
  is logged. The "already refunded" and race-then-reread successes carry no
  amount; so does a `refundCreate` answered with a GraphQL error whose re-read
  shows nothing owed (the refund was made, a field of the answer failed), which
  is never dead-lettered. A currency other than the shop's is `currency_mismatch`. A
  line is restocked only when every owed unit of it is to go back: an
  unfulfilled order restocks as `CANCEL`, a fulfilled one as `RETURN` to the
  one location it shipped from (`location_required` if there are several, never
  a guess), a part-fulfilled one is refused `restock_not_supported`. The op id
  is sent as Shopify's own `@idempotent` key and as the host's
  `Idempotency-Key`; exactly-once across attempts rests on the read. Extra
  payload fields (`unit_price_minor`, `discount_line_minor`, a reported-refund
  baseline) are tolerated, not required; Shopify works the money out. No
  customer data is read, sent or logged; the note is a constant.
- **Out of scope here** (ut-docs#4774): editing collections or the standard category, pushing compare-at
  (the contract's upsert does not carry it), cost (`unitCost`, no contract field), images, customers, product creation, `productSet`.

## The shop's own Shopify app: redirect URL

A shop connects through its own Shopify app. The app must allow this redirect
URL, or Shopify refuses the connection: the address of my. followed by
`/ui/app/channels/oauth/callback`. In production that is
`https://my.universaltill.com/ui/app/channels/oauth/callback`. The Connect form
in my. shows the exact address to copy (ut-docs#4934).

## Capabilities by field (0.11.0, ut-docs#7848, ADR-0243 and ADR-0244; tags 0.12.0, ut-docs#7870, ADR-0246)

| Field | Shopify to Universal Till | Universal Till to Shopify |
|---|---|---|
| name, price, description, sku, first barcode | import and doorbell re-read | `changed` map, later edit wins |
| image | primary + gallery (cloud switch) | `image.upsert` (with `position` 2..10 = a gallery image: added, placed at position-1 if possible, never primary, primary bookkeeping untouched); a create carries `images[]` as media, stores the sha so the next `image.upsert` is a skip |
| category | `productType`, else standard category, else first collection | `category_path` (declared): overwrites `productType` AND moves the product to the manual collection titled with the leaf (find or create, exact title matched over up to 6 pages of search hits; never a smart collection; never deleted; created ones carry the metafield `unitill.managed=1` and the product leaves ONLY such a collection of the replaced type, the merchant's own are add-only); needs `changed.category_path.at` (without it: fill-only, no move); empty path never clears; skipped when Shopify edited the category later or `was` is malformed |
| tags (0.12.0) | `collections`: EVERY collection title the product is in (manual and smart, the shop's order, at most 50 titles of at most 100 runes, blank titles and case twins dropped), on the import and the doorbell re-read. The cloud turns the ones that are not the category into item tags (its `seen_collections` baseline keeps a tag the owner removed from coming back). Shopify's own product tags are NOT imported | `tags` (declared in `push_fields`; the cloud sends them only with its switch `channel_tags_outbound_enabled` on, default OFF): written ONLY when the `changed` map has `tags`. Each tag = ADD-ONLY membership of the manual collection titled with it (the merchant's own is reused, exact spelling before a case twin; never a smart collection; none = a new one with `unitill.managed=1`). **Never removes a product from any collection, never deletes a collection, never writes the Shopify product `tags` field** (it holds the merchant's tags and our `ut:<cloud id>` marker; a label starting `ut:` is skipped). A tag removed in Universal Till leaves Shopify as it was. At most 20 tags of at most 40 runes; at most 6 new memberships per op, the rest is the retryable `tags_pending`. A refusal (a plan without collections) is `rejected_by_channel` once when nothing else was written, else logged `listing.tags_rejected` and the op is acked. A create carries `tags` the same way (a soft extra) |
| stock | `stock_observed` by tick sweep and by the `inventory_levels/update` doorbell (the cloud decides whether to apply it, switch `channel_stock_inbound_enabled`) | `stock.set`; a create carries `variants[].stock` (per variant, at `stock_location` when sent, else the shop's one location) |
| create | | title, description, productType, SKU, barcode, price, tracked, quantity (written at `variants[].stock_location` when the cloud sends it, else the shop's one location, ut-docs#7848), images, collection (extras that fail are logged and do not fail the create) |

## Verify first on the dev store

These Shopify names and behaviours were written from the Admin API 2026-10
reference as remembered and have only run against `internal/fakeshop`. The
names are defined once, in `src/app/queries.go` (a correction is one line),
and a test keeps them there. First run on the development store, in this order:

> **Do not queue real stock ops on a shop until the first two rows pass:** a
> schema error there dead-letters every `stock.set` non-retryably (log code
> `outbox.graphql_error`).
>
> **Do not queue `order.cancel` or `refund.create` on a real shop until the
> `orderCancel`, `job`, `suggestedRefund` and `refundCreate` (+ `@idempotent`)
> rows pass on a dev-store order:** they move customer money, and every name in
> them is from memory.

| Name / assumption | Where | What failing looks like |
|---|---|---|
| *Verified 2026-11-29 on the dev store (ut-docs#7358, real 0.9.0 wasm through the real cloud send path).* The create names ran without a single `userErrors`/schema error: `productCreate(product: ProductCreateInput!)` with `productOptions`, `tags`, `status` DRAFT; `productVariantsBulkUpdate` for the first variant's absolute price/SKU/barcode; `productVariantsBulkCreate` with `optionValues {optionName, name}` (3 variants Size S/M/L); `productUpdate` `{id, status}` DRAFT to ACTIVE; the `tag:` and `sku:` search syntax of `products(query:)` / `productVariants(query:)`; `Product.tags`. A product with the same SKU was LINKED and left untouched (updatedAt unchanged); two products with one SKU gave `ambiguous_match`, nothing written; a second send made no product. Not exercised live: the `barcode:` search, a barcode-only link, images on create, an archived hit, stock on a created product | `queries.go` create names, `create.go` | Create answers `rejected_by_channel` with a logged `outbox.graphql_error`, a product without its tag, or a second product for the same item. Report: `temp/shopify-create/report.md`. |
| *Verified 2026-10-24.* `productVariant(id:) { id product { id productType category { name } collections(first: 1) { nodes { title } } } price }` returns the variant's own product, the product's category fields and the price as a decimal string (the price push reads it first, because the cloud's external id is the variant id) | `mVariantLookup`, `qVariantPrice` | Edit the price of an imported item in Universal Till and wait for the sweep: failing looks like the op dead-lettering `not_found` for a variant that exists, or every price op dead-lettering `rejected_by_channel` with a logged `outbox.graphql_error`. Also check a second identical push makes no change (the read sees the same price and sends no write). |
| *Verified 2026-10-24.* `productVariantsBulkUpdate(productId:, variants: [{id, price}])` takes a bare decimal `price` and changes only that field (compare-at is untouched) | `qVariantPrices` | Edit the Universal Till price of an imported product (one that came from Shopify), wait for the sweep, then read the variant price in Shopify (admin or `productVariant(id:) { price compareAtPrice }`). Failing looks like the op dead-lettering (`rejected_by_channel` with a logged `outbox.graphql_error`, or `currency_mismatch` when the shop currency differs from the till's) or the price not changing. Also check the compare-at price: the adapter does NOT refuse a pushed price above the variant's compare-at, so look in the admin for a product that now shows a nonsensical "sale" (compare-at below the price) and decide whether the shop should clear it, and that every real push logs `listing.fields_ignored` once per ask (the cloud always sends name, description, status, sku and barcodes; the count is of those content fields only, never of structural keys) while the price still changes. A payload that says `tax_included: true` while the shop's prices exclude tax dead-letters `tax_basis_mismatch` and writes nothing. An item published from Universal Till (no Shopify id) must show a `create_not_supported` dead letter and nothing new in Shopify. |
| *Verified 2026-10-24.* `changeFromQuantity` is REQUIRED on every quantity of `inventorySetQuantities` (an integer is a compare-and-set, an explicit `null` is no compare); there is no `ignoreCompareQuantity` field; `@idempotent(key:)` is accepted; `inventoryActivate` also needs `@idempotent`. A key is remembered per mutation: the same key with different input is refused (`IDEMPOTENCY_KEY_PARAMETER_MISMATCH`), so an activation uses `<op>:activate` and the set of a level that was not held uses `<op>:new` | `fCompareField`, `keyActivate`, `keyNew` | Failing looks like every `stock.set` rejected (INVALID_VARIABLE / INVALID_FIELD_ARGUMENTS), an activation refused with BAD_REQUEST, or a redelivered op dead-lettered `rejected_by_channel`. A stale value gives `CHANGE_FROM_QUANTITY_STALE`. |
| *Verified 2026-10-24.* `@idempotent(key:)` on `inventorySetQuantities` | `dIdempotent` | A GraphQL error "directive not defined" on every `stock.set`. The `Idempotency-Key` header is **not** a Shopify feature: it only tells the host the POST may be re-sent. |
| *Verified 2026-10-24 (read-only).* `Product.productType` (String), `Product.category { name }` (TaxonomyCategory, an object: a bare `category` is refused) and `collections(first: 1) { nodes { title } }` (needs `first`) are read on import and by the price push; the ONE category is `productType`, else the standard category's name, else the first collection, else none (ut-docs#4944). The dev store's page of 4 products (few variants) had a requested cost of 59; the 700 hint stays the upper bound for 50 variants each | `fCategory`, `gqlCategorised.single` | Import with an empty Category column for products that have a type, a standard category or a collection, or every import failing with a schema error. Check one product with a type, one with only a standard category, one with only collections, one with nothing; and that a product in two collections imports the first only. |
| *Verified 2026-10-24 (read-only).* `ProductVariant.compareAtPrice` is a decimal string or null | `fCompareAt` | The compare-at price missing on an item that has one in Shopify. |
| `Location.isActive` (Boolean) and `locations(first: 50) { nodes { id name isActive } }` answer the connect test's `location_list` (`id` = the location gid, `name`, `active`; ut-docs#5008). Needs `read_locations`, which the app holds. The 70 cost hint is an estimate (about 50 points for the connection plus the rest): compare it with the requested cost in the response's `extensions.cost` | `fLocationActive`, `qConnectTest` | The connect test failing with a schema error on `isActive` (then my. shows no location picker and falls back to a typed location id, `not_supported`), or `location_list` empty although the shop has locations (every gid refused by `okGID`), or a location missing although it is active. The connect test asks with `includeInactive: true` ([locations](https://shopify.dev/docs/api/admin-graphql/2026-10/queries/locations)), so a deactivated location is listed with `active: false`; the stock sweep (`qLocations`) keeps the default and reads active ones only. Check the dev store's Settings > Locations against the list, and that the requested cost is under 70. |
| `Product.variantsCount { count }`, `Product.title`, `Product.status` (enum `ACTIVE` / `DRAFT` / `ARCHIVED`) and `Product.updatedAt` read with the variant, and `productUpdate(product:)` with `{id, title}` / `{id, status}` (0.5.0, ut-docs#5014). **From memory, never run against Shopify** | `fProductState`, `sActive`, `sDraft`, `sArchived`, `kTitle`, `kStatus`, `listingUpsert`, `listingUnpublish` | Every price op dead-lettering `rejected_by_channel` with a logged `outbox.graphql_error` after the update (a wrong `variantsCount` shape), or a rename never reaching a single-variant product (count read as 0: names are skipped as multi-variant and `listing.name_skipped_multi_variant` is logged for every one), or Shopify refusing the title (userErrors: `listing.product_update_rejected`). Check `status` accepts `DRAFT`/`ACTIVE` in `productUpdate` on 2026-10 and that `updatedAt` moves when a merchant edits the title in the admin. Run on the dev store before the release is approved. |
| `productUpdate(product: ProductUpdateInput!)` with `{id, productType}`; its `userErrors` are `UserError` (`field`, `message`, no `code`). **Schema-verified by introspection only; no mutation has been run** | `mProductType`, `kProductType`, `keyType` | Change the category of an imported item in Universal Till and wait for the sweep: failing looks like `rejected_by_channel` with a logged `outbox.graphql_error`, or the product type not changing, or a collection changed (it must never be). Needs `write_products`, which the app holds. Run this on the dev store before a real shop's first category fill. |
| `Refund.totalRefundedSet { shopMoney { amount currencyCode } }` (a `MoneyBag`) on `refundCreate`'s `refund` is the money that refund moved; `Order.totalRefundedSet` is the order's refunded total (this one already verified on the orders read) | `fTotalRefunded`, `mRefundCreate`, `qRefundState` | Do a refund of one unit on a dev-store order: failing looks like a GraphQL schema error on every `refund.create` (`rejected_by_channel` with a logged `outbox.graphql_error`), or the op acked WITHOUT `refunded_amount_minor` and a `refund.amount_unread` log (answer missing or in another currency). Also refund 5.00 in the admin after queueing an op with `refunded_before_minor` 0 and check a refund above `max_amount_minor - 5.00` is refused `refund_exceeds_ceiling`. With a gateway whose refund stays pending, check what `refund.totalRefundedSet` reads (0 is acked as 0; the next op's cap re-reads the order total, so this is safe, but note it). |
| `discountAllocations { allocatedAmountSet }` on a line is the COMPLETE list of discounts (the line's own and its share of an order-level code) | `fLineAllocations` | `order.refused.total_mismatch` or `bad_line` for an order with a discount code. Check one order with a line discount and one with a code. |
| `totalTaxSet` is the order's tax and, with prices excluding tax, `totalPriceSet` = lines after discount + shipping + `totalTaxSet` | `fOrderTax`, `mapOrder` | `order.refused.total_mismatch` on every tax-excluded order (a cent off from rounding, or duties/tips in the total). |
| `shippingLines(first:)` `discountedPriceSet` (ex tax) lists every shipping line | `fShippingLines` | `order.refused.total_mismatch` on an order with two shipping lines; `mixed_shipping_tax` when their rates differ. |
| Duties and tips are not in `totalPriceSet`, or the formula refuses them | `mapOrder` | `order.refused.total_mismatch` for an order with a tip or duties; decide with the cloud whether the contract needs a field for them. |
| `totalPriceSet` is the ORIGINAL total (before edits), matching `quantity` as ordered; an edit that adds or removes units does not change it | `mapOrder` | `order.refused.total_mismatch` on an edited order (then the contract formula needs `currentTotalPriceSet` with current quantities, a design change). |
| `currentQuantity` = quantity minus every unit an edit removed AND every refunded unit | `mapOrder` (`max(refunded, removed)`) | `refunded_quantity` too low (an edit-removal plus a separate refund) or too high. |
| An edit-removed unit of an UNPAID order has no refund line, and Shopify restocks it (or not) by its own rule | `mapOrder` | `restocked_quantity` stays 0 for it by design. Failing looks like Universal Till stock staying below Shopify's by the removed units after the next tick (no stock observation corrects it): then the mapping needs the edit's restock choice. |
| *Verified 2026-10-24.* `customer` on an order needs `read_customers`, which the app does not hold, so no order query selects it; orders arrive without a `customer` ref (the contract makes it optional). The contact answer takes its name from the shipping address | `orderFields`, `qContact` | Failing looks like every order read answering ACCESS_DENIED. Add the scope deliberately before ever selecting `customer` again. |
| `read_all_orders` is not in the scope list | `manifest.json` | Orders older than 60 days are invisible: an import of history stays empty. |
| `refunds(first: 6)` / `refundLineItems(first: 21)`, `locations(first: 21)` cost and shape | `queries.go` | Throttling, or `order.refused.too_many_refunds` for ordinary orders. |
| *Measured 2026-12-26:* `Orders` (2 orders) requested 50, actual 7 to 14; `Order` requested 48, actual 9 to 12. The hints (560 and 300) are far too high, so a tick reads 4 orders and a doorbell fetch 5 where many more would fit. Order query cost and page size | `orderPage`, `maxOrderPages` (`budget.go`), `Cost:` in `queries.go` | Read `extensions.cost.actualQueryCost` of one `Orders` query, then raise `orderPage`/`maxOrderPages` and lower the cost hint. Until then a tick reads 4 orders and the host repeats it every 2 minutes while more are left. |
| *Verified 2026-12-26 on the dev store (real 0.13.0 wasm in the real cloud host).* One open, one partly fulfilled, one on hold, one cancelled and one fulfilled order: the answer was 3, exact. Requested cost 10. Open orders at connect (0.13.0, ut-docs#7757). [`ordersCount(query, limit) { count precision }`](https://shopify.dev/docs/api/admin-graphql/2026-10/queries/ordersCount) with `created_at:<'...' status:open -fulfillment_status:fulfilled` (filters on that page; `-` from [search syntax](https://shopify.dev/docs/api/usage/search-syntax)). Orders older than 60 days need `read_all_orders` ([access scopes](https://shopify.dev/docs/api/usage/access-scopes#orders-permissions)), which the app does not ask for | `countOpenOrders`, `qOpenOrders` (cost hint 10 is a guess) | Leave one order unfulfilled, one partly fulfilled, one on hold, one cancelled and one fulfilled before connecting: my. must say 3. Any other number means the search is read differently than its page says. |
| *Verified 2026-12-26 on the dev store (real 0.13.0 wasm in the real cloud host).* A second registration answered `already` for all seven topics. Webhook `uri` (0.13.0): input and field `uri` replace the deprecated `callbackUrl` and `endpoint` ([WebhookSubscriptionInput](https://shopify.dev/docs/api/admin-graphql/2026-10/input-objects/WebhookSubscriptionInput)). The field a "taken" userError names is not documented | `ensureTopic` | A second registration answers `failed:shopify_error` instead of `already`. |
| `assignedLocation { location { id } }` on a fulfilment order | `fFOLocation` | A GraphQL error on every `fulfil` (non-retryable), or one fulfillment per order not per location (userErrors on multi-location orders). |
| *Verified 2026-10-24.* `orderCancel(orderId, reason, restock, refund, notifyCustomer, staffNote)`, its `job { id done }`, `orderCancelUserErrors` / `userErrors`, and the reasons `CUSTOMER` `INVENTORY` `FRAUD` `OTHER` | `mOrderCancel`, `reason*` | A GraphQL schema error on every `order.cancel` (ops dead-letter as `rejected_by_channel`, log `outbox.graphql_error`); or Shopify requires `@idempotent` on it (then add `dIdempotent` and a `key` variable). |
| *Verified 2026-10-24.* `job(id:) { id done }` answers the cancel job's state; a job has no error field, so a failed job (for example the gateway refund) shows as done with the order NOT cancelled | `rJob`, `mCancelJob`, `confirmCancel` | `cancel_pending` on an order that cancels fine, until the cloud dead-letters the op with that code after about 31 minutes (six retryable failures; staff then Retry or Mark as done) (the job query errors: log `outbox.graphql_error`), or `cancel_failed` for an order that IS cancelled a moment later (cancelledAt lags the job). Cancel an order with a real payment on the dev store and one whose gateway refund fails. |
| orderCancel's user error while a cancel of the same order runs contains `in progress` | `cancelInProgressText` | A retry while the job runs dead-letters as `rejected_by_channel`; read the real message and correct the text. |
| *Verified 2026-10-24.* `refund: true` on a cancel refunds the whole payment | `vRefund` | A cancelled order that shows no refund in Shopify, while Universal Till shows it refunded. |
| *Verified 2026-10-24.* `Order.suggestedRefund(refundLineItems:)` with `amountSet` and `suggestedTransactions { gateway parentTransaction { id } amountSet { shopMoney presentmentMoney } }`; shipping is not refunded by default | `fSuggestedRefund` | Every `refund.create` dead-letters as `rejected_by_channel` (schema error), or a refund is refused `refund_exceeds_ceiling` because the suggestion includes shipping. |
| *Verified 2026-10-24.* `refundCreate(input: RefundInput!)` with `orderId`, `note`, `notify`, `refundLineItems { lineItemId quantity restockType locationId }`, `transactions { orderId parentId kind gateway amount }`, plus `@idempotent(key:)`; `userErrors { field }` | `mRefundCreate`, `k*` | Every `refund.create` fails `rejected_by_channel` with a userError, or a schema error. Then correct the names; check `transactions.amount` is in the presentment currency. |
| `restockType` `RETURN` needs the `locationId`; `CANCEL` is for unfulfilled lines; `NO_RESTOCK` | `restock*` | A refund with restock refused by Shopify (userErrors) on a fulfilled or an unfulfilled order. |
| Lines of a `PARTIALLY_FULFILLED` order cannot be restocked by this adapter | `refundItems` | Staff must refund without restock, or mark the operation done after doing it in the admin. |
| A refund the cloud queued while the shop had refunded some units itself is refunded for the difference only. **Accepted race:** read, then `suggestedRefund`, then `refundCreate` are separate round trips with no compare-and-set; Shopify caps a refund at the refundable maximum, so the worst case is bounded | `owed` | Over-refund: one more unit refunded than staff intended when staff refund the same line in the admin within the same few seconds. Compare the refund in Shopify with `refunded_to` in the op. |
| The cloud's ceiling (floor of the discount share, ceiling of the tax) and Shopify's proportional refund agree to the minor unit | `refundTransactions` | A spurious `refund_exceeds_ceiling` dead letter (fail closed, no money moves) on an odd-priced 3-unit line with a discount code. Try exactly that on the dev store; if it happens the cloud ceiling needs a one-unit allowance per line. |
| Description, SKU and barcode push (0.6.0, ut-docs#6843): `Product.description` read with the variant, `descriptionHtml` in `productUpdate(product:)`, `barcode` and `inventoryItem { sku }` in `ProductVariantsBulkInput`. **From memory, never run against Shopify** | `mVariantLookup`, `kDescriptionHTML`, `listingUpsert` | `rejected_by_channel` on a field push (wrong input name), a description rewritten after every re-read (plain-text vs HTML compare drift), or a SKU not changing. On the dev store: edit description, SKU and barcode in Universal Till, sweep: all three land once and the next re-read plus sweep queues nothing; edit them in Shopify: the item takes them. Run before the release is approved. |
| Image push (0.7.0, ADR-0212): `productCreateMedia(productId:, media: [{originalSource, alt, mediaContentType: IMAGE}])` (**deprecated by Shopify in favour of productUpdate/productSet, but still present**), `productReorderMedia(id:, moves: [{id, newPosition: "0"}])`, `metafieldsSet` of `unitill.image_sha256` (`single_line_text_field`), `Product.media(first:1){nodes{id status}}`, `featuredMedia { ... on MediaImage { image { url } } }`. Names checked against shopify.dev docs 2026-11-23, never run against Shopify | `qProductImage`, `qProductCreateMedia`, `qProductReorderMedia`, `qMetafieldsSet`, `fFeatured` | Set a photo in Universal Till, sweep: it appears first on the product (status moves UPLOADED to READY) and a second sweep adds nothing. Change the photo: the new one is first, the old one stays. Failing looks like `rejected_by_channel` on `image.upsert`, the image not first, or a duplicate on every sweep (metafield not stored: the manifest needs no extra scope for a product metafield, unverified). Check Shopify can reach the signed URL (it must be public HTTPS). |
| Collections and category move (0.10.0, ADR-0243): `collections(first:, query:)`, `collectionCreate(input: {title})`, `collectionAddProducts(id:, productIds:)`, `collectionRemoveProducts(id:, productIds:)` (the last three are marked **Deprecated** on shopify.dev 2026-10 in favour of `collectionUpdate` with sources, checked 2026-12-04, still served), `Collection.ruleSet` null = manual, `Product.collections(first: 50)`; `productCreate(product:, media:)` with `media { nodes { id } }`; `inventoryItem(id){ tracked variant{id} inventoryLevels }`; webhook topic `INVENTORY_LEVELS_UPDATE` with `includeFields` `inventory_item_id, location_id, updated_at`. Never run against Shopify | `qCollectionFind`, `qCollectionCreate`, `qCollectionAddProducts`, `qCollectionRemoveProducts`, `qProductCollections`, `qItemLevels`, `mProductCreate`, `registrable` | Change a category in Universal Till on a linked item: `productType` changes, the product is in a manual collection of the new name and has left the one of the old type. Create an item with stock and a photo: quantity and media are on the draft. Edit stock in Shopify: a `stock_observed` arrives within seconds. Failing looks like `rejected_by_channel` in the log lines `listing.collection_*`, a twin collection per category, or an unaccepted `includeFields` (the adapter retries without it). Plan for `collectionUpdate` if Shopify removes the deprecated mutations. |
| Categories two ways (0.11.0, ut-docs#7848, ADR-0244): names verified on shopify.dev 2026-12-04 (not yet on a dev store): `Product.category` is `TaxonomyCategory` with `name` and `fullName` (both `String!`); `Product.collections(first:, sortKey: TITLE)` (`sortKey` is a `CollectionSortKeys`); `Product.metafield(namespace:, key:)` read through the alias `catMeta`; `collectionCreate(collection: CollectionCreateInput!)` (replaces the deprecated `input: CollectionInput`) and `collectionUpdate(collection: CollectionUpdateInput!)` with `{id, title}` (`CollectionUpdateInput` has `title`, `sourcesToCreate/Update/Delete`; it documents NO product add/remove field, so membership stays on the deprecated `collectionAddProducts`/`collectionRemoveProducts`, still served); `Collection.productsCount { count }`; `productCreate(product: {metafields: [MetafieldInput!]})`; `metafieldsSet` with type `json` for `unitill.category_path`. `Collection.ruleSet` is itself marked deprecated (successor `sources`): read only. Never run against Shopify | `fCategory`, `qCollectionUpdate`, `qCollectionCreate`, `category.go` (`pickCategory`, `writeMetaPath`, `renameCollection`) | Import a product whose standard category is deeper than its type: the item gets the full path and `category_source` says `standard`. Create from Universal Till "Footwear > Shoes": the product holds type `Shoes`, metafield `["Footwear","Shoes"]`, a `Shoes` collection; a re-read gives the same path with source `metafield`. Rename the category in Universal Till when it holds one product: the collection is retitled in place (a collection with several members is moved, never retitled). Failing looks like `listing.category_metafield_rejected`, `listing.collection_rename_rejected`, or `selectionMismatch` on the product query (check `sortKey`, `fullName`, `productsCount`). Cost: each product read now lists up to 10 collections; measure `actualQueryCost` and lower `first: 10` if the import page nears 1,000 points. |
| *Verified 2026-12-26 on the dev store (real 0.13.0 wasm in the real cloud host).* All seven topics registered without a protected customer data request; order bodies held only `id`, `admin_graphql_api_id` and `updated_at`; a new order, a fulfilment, a cancel and a refund each rang `orders/updated`. `app/uninstalled` registered; no delivery of it was seen. Order webhooks (0.13.0, ut-docs#7772). Names from shopify.dev, Admin API 2026-10, read 2026-12-24: topics `ORDERS_CREATE`, `ORDERS_UPDATED` (scope `read_orders`) and `APP_UNINSTALLED` ([WebhookSubscriptionTopic](https://shopify.dev/docs/api/admin-graphql/latest/enums/WebhookSubscriptionTopic)); `includeFields` ([webhookSubscriptionCreate](https://shopify.dev/docs/api/admin-graphql/latest/mutations/webhookSubscriptionCreate)). The app may also need protected customer data access, requested in the Dev Dashboard; custom apps get it without a review ([protected customer data](https://shopify.dev/docs/apps/launch/protected-customer-data)) | `webhooks.go` | my. shows a topic as failed (`topic_not_allowed`, `fields_refused`), or a new order arrives only after up to 15 minutes. Also check that a cancel and a refund made in Shopify's admin each ring `orders/updated`. |
| Bucket report (0.13.0, ut-docs#4914): `extensions.cost.throttleStatus {maximumAvailable, currentlyAvailable, restoreRate}` ([rate limits](https://shopify.dev/docs/apps/build/apis/graphql-admin/rate-limits)) | `api.go` `bucketOf` | The host never waits and `THROTTLED` retries show in its log. |
| Item tags (0.12.0, ut-docs#7870). **Only run against the fake:** `allCollections: collections(first: 50) { nodes { title } }` (an alias beside the category read of the row above) inside the import and `nodes(ids:)` queries (requested cost now 747 for 3 products, 249 each; the import page and the doorbell read 3 products a request, were 4 and 5); the tag send reuses the collection names of the row above (`collectionCreate`, `collectionAddProducts`: Deprecated, still served). Unknown: whether adding a product to a collection changes `Product.updatedAt` (the listing's `external_version`) and fires `products/update` | `fCategoryAll`, `collectionsAsked`, `addTags`, `joinCollection` | A schema error on every import page (`import` fails) or a requested cost over 1,000 (throttled/refused): lower `collectionsAsked`. A product added to a collection in Shopify whose new tag never reaches the item: `updatedAt` did not move, so the cloud saw an unchanged version; then the cloud must compare `collections` itself. A tag send answering `rejected_by_channel`: the shop's plan has no collections, or `collectionAddProducts` is gone (move both the category and the tag write to `collectionUpdate`). On the dev store: put a product in three collections, import, see two tags; add a tag in Universal Till with the switch on, see ONE manual collection with the product in it and the product's own Shopify tags unchanged; remove the tag, see the product still in the collection. |
| `push_fields: ["price","name"]` plus the `changed` payload key sync the name both ways without a loop (ut-docs#5014, ADR-0202; needs the ut-cloud that sends `changed`) | `manifest.json` `channel.push_fields`, `listingUpsert` | Rename a single-variant published item in Universal Till, run the sweep: the product title changes once, and a re-read plus the sweep queue nothing. Rename the product in Shopify: the item takes the name, nothing is pushed back. Edit both: the later one wins. A multi-variant item rename stays in Universal Till only (logged `listing.name_skipped_multi_variant`). Mark an item inactive: the product becomes DRAFT (never an ARCHIVED one); activate it again: ACTIVE. Failing looks like a title ping-pong (an upsert queued after every re-read) or a merchant edit overwritten. Then set a category in Universal Till on an item whose Shopify product has none, change its price and sweep: `productType` is filled, and the next re-read plus sweep queues nothing. Expect one upsert per published listing on the first sweep after the release (re-hash), then none. |
| The requested costs (`Cost:` per query) | `queries.go` | Shopify's `extensions.cost.requestedQueryCost` is above the hand count: raise the hint. |
| *Verified 2026-11-27 (read-only, dev store, API 2026-10).* `Product.isGiftCard` (Boolean), `Product.media(first: 10) { nodes { id ... on MediaImage { alt image { url } } } }` (`alt` String, `image` null for non-READY media) and `ProductVariant.taxable` / `ProductVariant.media(first: 1) { nodes { id } }` all validate; requested cost 102, actual 46 for 10 products x 5 variants. No dev-store variant had media assigned, so the variant-to-media match by id was not seen non-empty | `fMedia`, `fVariantMedia`, `fGiftCard`, `variantFields` | A schema error on any of the four fields, or `variant_image_index` never set for a variant with its own image. Assign an image to a variant in the admin and re-import. |
| Product create (0.9.0, ut-docs#7358, ADR-0232). **From memory, never run against Shopify:** `productCreate(product: ProductCreateInput!) { product { id updatedAt variants(first: 1) { nodes { id } } } userErrors { field } }` with `title`, `descriptionHtml`, `productType`, `status`, `tags`, `productOptions: [{name, values: [{name}]}]` (the first variant is made from the first value of each option); `productVariantsBulkCreate(productId:, variants: [{price, barcode, inventoryItem: {sku, tracked}, optionValues: [{optionName, name}]}])` (does it add a NEW option value, and what code says a duplicate?); `Product.tags`; the search syntax `tag:"ut:<uuid>"`, `sku:"..."`, `barcode:"..."` in `products(query:)` and `productVariants(query:)` (is the tag searchable at once or after an index lag, is `OR` accepted, how are `"` and `\` escaped); a product made as DRAFT then `productUpdate` to ACTIVE | `mProductCreate`, `mVariantsBulk`, `fProductVariantsRead`, `qFindByTag`, `qFindVariants`, `qProductVariants`, `qProductCreate`, `qVariantsBulkCreate`, `tagPrefix`, `kProductOptions`, `kOptionValues` | On the dev store only (`taskrunner-test-dev-store`, never a real shop): send one plain item, one with 2 options and 3 variants, one whose SKU matches an existing product. Failing looks like `rejected_by_channel` with a logged `listing.create_rejected` or `listing.variants_rejected`, a second product after a retry (index lag: the tag search missed the first), the options or variants not as sent, or a product left as a DRAFT without its variants. Check the product appears with the `ut:<uuid>` tag, DRAFT, and that ACTIVE does not put it on the Online Store sales channel by itself (no `write_publications` scope). Remove the test products in the Shopify admin by hand: the adapter never deletes. Run before the release is approved. |

## Layout

```
manifest.json            channel block, hosts ["cloud"], permissions ["net:{account}"]
locales/                 en-US.json (the plugin shows a shop owner no text of its own)
src/                     main.go (channel.Run) and app/ (the asks)
internal/fakeshop/       the invented Shopify (GraphQL subset, webhooks, throttling, hostile modes)
conformance/             the suite (Run) and the host emulator it runs an adapter on
scripts/                 build, validate, package, publish, approve
.golangci.yml            import guard: the shipped module may not reach for net/http, os, time ...
```

## Develop

```
go vet ./... && GOOS=wasip1 GOARCH=wasm go vet ./...
scripts/build.sh                 # bin/plugin.wasm
go test ./...                    # unit tests on the SDK's FakeHost + the conformance suite
scripts/validate.sh && scripts/package.sh
```

Tests run natively against `internal/fakeshop` behind the conformance emulator
(egress rules, credential injection and redaction, 429 and GraphQL `THROTTLED`
retry, per-call caps). The emulator is **not** the cloud sandbox; the sandbox's
own limits are pinned by ut-cloud `internal/channelhost`.

## The conformance suite

`conformance.Run(t, conformance.Target{...})` runs the checks of contract
section 6 against this adapter and its own fake server. This repository copied
the suite from `ut-plugin-channel-demo` and extended it for a GraphQL channel
(a read is a POST, so a write is told by the operation; GraphQL deletes by
mutation; cost hints; ids never reach a request body). Implemented: 1 (connect
test reads and writes nothing), 2 (adapter side: a second import submits only
what the first did, byte for byte), 7 (no outbox operation deletes) and 9 (a
hostile shop cannot make the adapter leave `{account}`, leak the credential or
overrun the caps). Checks 3, 4, 5, 6 and 8 are `t.Skip` TODOs naming the card
they wait for (#4762, #4767, #4771); their adapter side is pinned in
`src/app/*_test.go`. `conformance/selftest_test.go` runs the checks against
deliberately broken adapters.

## Release

A release is the tag `v<manifest version>`, cut on merge to `main`. The workflow
packages `dist/<id>_<version>_universal.tar.gz`, uploads it to the marketplace
(`scripts/publish.sh`, placeholder `MARKETPLACE_BASE_URL=https://cloud.universaltill.com`)
and, on the dev marketplace, approves it (`scripts/approve.sh`), which is where
the marketplace **signs** it. Any change to what ships must bump
`manifest.json`'s `version` (`scripts/check-version-bump.sh`).

## Security

No secret, client id or real shop data lives in this repo (ADR-0169 section 5).
The app's client id and secret are entered by the operator in my. and sealed per
tenant in the cloud; the test store's credentials live in Key Vault and private
CI only. Every token and secret in the tests is an invented constant. Never
point a test at a real shop.

MIT licensed, see `LICENSE`.

**Verified live 2026-11-23 (0.7.1, ut-docs#6843, dev store, API 2026-10).** The real adapter, driven through the conformance emulator with the shop side on the dev store, wrote and read back title, price, `descriptionHtml` (escaped `<p>`), `inventoryItem.sku`, `barcode`, and `productCreateMedia` + `metafieldsSet` + `productReorderMedia` (media READY, primary at position 0, a repeat of the same sha adds no media, a media that FAILED is repaired by the next push); a repeated identical `listing.upsert` sends no mutation; the import returned the values edited in Shopify. Every input name was accepted by Shopify (no rejected shape). One defect found and fixed: the plain-text `Product.description` glued paragraphs.
