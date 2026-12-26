# 0.13.0: order webhooks and the bucket report (ut-docs#7772, #4914, #4774, #4934)

Independent review: 2026-12-24, findings H1, H3, M4 and three of the low ones concern this repo; fixed below.

## What changed
- `channel.webhook.register.ask` also subscribes `orders/create`, `orders/updated` and `app/uninstalled`.
  Before this only products and stock were subscribed, so a new order waited for the 15 minute tick,
  which reads 4 orders at a time.
- Every request after the first of an ask reports Shopify's cost bucket to the host.
- README: the redirect URL a shop registers in its own Shopify app.
- Tests that a cancel or refund made in Shopify is read through the doorbell. This already worked; no code changed for it.

## Risks
- **Personal data.** A full order webhook carries the buyer's name, address, email and phone. The order
  topics are subscribed only with a field filter, and fail when Shopify refuses it. A subscription that
  already exists at our own address is left as it is, so one made by hand could still send the full body;
  the plugin reads the id only and the cloud stores no body.
- **Scopes and permissions are unchanged**, so no shop has to connect again. The release changes, so each
  connection registers its webhooks once more.
- **Pacing.** A wrong report can only slow a run or end it with a retryable refusal. The report is dropped
  after each ask.
- **Load.** More doorbells mean more single-order reads. Each is bounded by the ask's budget.

## Tests
`go test ./...`, `go vet` (native and wasip1), `scripts/validate.sh`. At that time tested only against the fake shop (see the development store run below); the
README rows "Order webhooks" and "Bucket report" are to be checked on the development store.
Red first: `request 1 reported <nil>, want the bucket of the answer before it`;
`orders/create: {State:unsupported Code:}, want registered`.

## After the independent review
- **H3** The first sweep started at the shop's oldest order, 4 per 15 minutes. It now starts at the
  connect time the host names, skips older orders, and answers `more` when orders are left.
  Red: `the first tick submitted 4 orders (...), want the one placed after the connect`;
  `4 orders in 1 ticks, want 9 in 3`.
- **H1** The tick counts old orders that are still open when the host asks. The host decides what to do.
  Red: `open orders <nil>, want an exact count`.
- **M4** Deactivated locations are asked for and listed as not active.
  Red: `locations [{... 7001 ...}], want the second one listed and inactive`.
- **Low** `uri` instead of the deprecated `callbackUrl`; an uninstall carries `occurred_at` from
  `X-Shopify-Triggered-At`, so the host can ignore one from before a reconnect.

**Known limit.** Without `read_all_orders` Shopify shows 60 days of orders. An older order that is still
open is not counted.

## Prove on a development store first
1. The filtered webhooks register with only the three fields, and no other field arrives.
2. The real cost of each query (`extensions.cost`), first `Orders` and `OpenOrders`.
3. An order open at the connect, with both starting stocks (own count, Shopify's stock).
4. A partial refund with and without restock, a cancel after shipping, order edits, tips, duties.
5. Uninstall, `shop/redact`, reconnect.
6. A bulk edit of 200 orders while a second shop takes orders.

## Release order
ut-cloud, then ut-my-shop, this plugin last. Merging here releases 0.13.0.

## Not changed
The tick still reads at most 4 orders per ask, because Shopify's real query cost was never measured.

## Second review (2026-12-24): test gaps
Three of the reviewer's 13 mutations survived. Tests now kill all 13.
- A capped count (`AT_LEAST`) is reported as a lower bound (`more`). Before, a mutation dropping it survived.
- A tick stopped by its budget answers `more`.
- Only an uninstall carries `occurred_at`; an order event with the header does not.
- The first order of an ask always fits the ask's cap (560 + 2 x 250 = 1060 of 1800 points), so a catch-up
  can never stop at the same order on every ask. A test pins this, so a later cost change cannot break it unnoticed.
No code changed in this round, tests only. The full ten-step development store plan is in ut-docs
`reference/provider-sandboxes.md`.

## Third review (2026-12-24, R1)
- **R1** A create that finds the shop's own product by SKU only linked it, but its answer said nothing about that, so
  the cloud took the product for one it made and offered it the shelf's number (Shopify had 7, 3 in an old open
  order; it would be told 10). The ack now says `linked: true` for a link and `linked: false` for a product the
  plugin made or resumed (sales-channel-v1 §8.5, Proposed). Red: `TestACreateSaysWhetherItLinkedOrMadeTheProduct`
  (`Linked:<nil>`). Needs the SDK's `Ack.Linked` (universal-till#3152). go.mod points at that PR's commit until it
  is merged, then it is pinned to main. The cloud must be deployed first: an older host refuses the unknown field.

## Fourth review (2026-12-24, M1 and low)
- **M1** A product this cloud made in an earlier connection (our tag still at the shop, the cloud's listing erased)
  was resumed and answered `linked: false`, so the cloud would treat it as its own and tell it the till's number.
  A create now also tags `ut:op:<op id>`. A tagged product is resumed only by that operation or an earlier attempt the
  cloud names in the new payload field `attempts`; otherwise it is linked (`linked: true`) and nothing is written.
  Red: `later life ... want the same variant, linked true`. `ut:op:` starts with `ut:`, so every tag reader skips
  it as it skips the item marker.
- **Low** The plugin sends `linked` only when the outbox ask lists it in `ack_fields`: an older host refuses the
  unknown field (-4) and the operation would come back for ever. Red: `older host: ... want no linked`.

## Fifth review (2026-12-24)
- The SKU search path ("not yet in the tag index") now applies the same op-tag check as the tag search: a product
  carrying our item tag is resumed only by the op that made it or an attempt the cloud names; otherwise it is linked
  (`linked: true`), nothing written (`linkedAck`, shared with the tag path). Red:
  `TestAnEarlierLifeFoundBySKUIsLinkedNotResumed` (linked false). `TestANamedAttemptFoundBySKUIsResumed` guards the
  other side; both mutations (`if false` / `if true` in place of `resumableBy`) are killed. The fake shop gained
  `HideFromSearch` to model a lagging index for one existing product.
- go.mod still pins the SDK to the PR 3152 pseudo-version; it is re-pinned to till main once 3152 merges.

## Sixth review (2026-12-25) and the pin to till main (2026-12-26)
- The independent reviewer's round 6 looked at head 236db54: tests pass there; the op-tag check on the SKU path was checked
  by reading; no open finding above Low. The verdict asked for the re-pin and a test run on the new head. It was given in
  the work session and was not written down here until now.
- go.mod now pins the SDK to universal-till main (fd6c159, contains #3152). The SDK difference: `report_not_sent` for tills,
  plugin action types, formatting of `channel.Ack`. Nothing the channel package sends changed.
- **Independent review of the head with the new pin: pending.** Against 236db54 only go.mod, go.sum, README and this file differ.

## Live cloud (a96bbb4), checked field by field
`ack_fields: ["linked"]` in the outbox ask; `linked` in the ack (refused beside an error); `attempts` in a create; `since` and
`count_open` in a tick; `more` and `open_orders {count, more}` from its answer; `occurred_at` in a webhook answer; `throttle` in a
request; every topic in the register ask, any failure code. All are in that commit. 0.12.0 keeps working on it: it sends no
`linked` (the cloud takes a create as possibly linked), and no `open_orders`, so a new connection waits for the shop's own choice.

## Development store run (2026-12-26)
Method: the built wasm in ut-cloud's channel host at a96bbb4, with the host's own pacing and credential injection, against the
real Admin API 2026-10; webhooks through a temporary tunnel, signatures verified. Outside this repo; no credential in it. Not in the path: the connect in my.,
the cloud's sync engine and webhook route, a till. Invented data only; the orders, products and subscriptions made for it are deleted.

| Plan step (ut-docs `reference/provider-sandboxes.md`) | Result |
|---|---|
| 1 webhooks | Proven, except an uninstall delivery. No buyer data arrived. A ring to a re-read order took about 1 s |
| 2 costs | Measured: connect test 32, `Orders` 50, `Order` 48, `OpenOrders` 10, `Levels` 31, `FindVariants` 16. All below the hints |
| 3 open order at connect | The count is proven (3 of 5). The two starting stocks were not run |
| 5 refunds | Proven to the submitted record: with and without restock, before and after shipping, tax included and excluded, with a discount code |
| 6 other changes | A cancel is proven. Shopify refuses a cancel after shipping. An order edit needs `write_order_edits` or a person in the admin: not run. Tips and duties: not run |
| 10 catch-up | Only the paging: 7 orders in two ticks (4, then 3), oldest first |
| 13 `ordersCount` | Proven: open, partly fulfilled and on hold count; fulfilled and cancelled do not |
| 15 link by SKU | `linked: true`, the product and its quantity untouched. The hold in the engine was not run |
| 20 lost create answer | With the cursor lost, the same operation found its product by SKU (the tag was not searchable yet) and answered `linked: false`; another operation answered `linked: true`; one naming the first answered `linked: false`. No second product |
| 4, 7, 8, 9, 11, 12, 14, 16 to 19 | Not run |

The real order intake stored two later orders and none of the three sent to it from before the connect.
A host that does not list `linked` got acks without it.

Left for a later change: lower the two order cost hints and raise the page size, now that the costs are known. Until then a
fetch of more than five orders leaves the rest to the tick.
