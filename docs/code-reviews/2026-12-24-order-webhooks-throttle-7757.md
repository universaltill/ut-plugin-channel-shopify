# 0.13.0: order webhooks and the bucket report (ut-docs#7772, #4914, #4774, #4934)

Independent review: pending.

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
`go test ./...`, `go vet` (native and wasip1), `scripts/validate.sh`. Tested only against the fake shop; the
README rows "Order webhooks" and "Bucket report" are to be checked on the development store.
Red first: `request 1 reported <nil>, want the bucket of the answer before it`;
`orders/create: {State:unsupported Code:}, want registered`.

## Not changed
The tick still reads at most 4 orders, because Shopify's real query cost was never measured.
