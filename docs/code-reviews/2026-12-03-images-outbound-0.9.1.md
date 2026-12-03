# Review: Shopify outbound images, plugin 0.9.1 (ADR-0212, ut-docs#7821)

Dev record (Sonnet); combined Tester + Reviewer below.

## What changed
- `manifest.json` 0.9.1: `push_fields` + `"image"`, `capabilities.images` `pull` -> `both` (cloud `CanPull` accepts pull or both, so inbound 0.9.0 behaviour is kept).
- `scripts/check-push-fields.sh` ALLOWED + `image`; `scripts/validate.sh` pins version-shaped list and `both`.
- `src/app/manifest_7084_test.go` updated first (failed, then passed).
- CLAUDE.md / README dormant notes updated.
- No adapter code changed: `image.go` already existed.

## Checks
- sha256 validated as 64 lower-hex before any request: `TestImageUpsertRefusesBadPayloadsBeforeAnyRequest` (short, upper-case sha).
- Same sha skipped, with a fresh URL: `TestImageUpsertSameShaIsSkippedEvenWithAFreshURL`; failed media and merchant image in front are covered too.
- Signed URL never in an ack: asserted in `TestImageUpsertAddsTheMediaFromTheFetchURLAsPrimary`.

## Open
- Do not release 0.9.1 before universal-till allows `image` in `channelPushFields` (ut-docs#6975), or the till rejects the plugin.

## Combined Tester + Reviewer (2026-12-03)
- Tester: `scripts/build.sh`, `scripts/validate.sh` ("v0.9.1", push_fields accepted), `go test ./...`, `go vet` ok;
  mutation removing `image` from push_fields fails `TestManifest080...` and `validate.sh`; the ALLOWED list of
  `check-push-fields.sh` equals the till's `channelPushFields` after universal-till's change.
- Reviewer re-ran `validate.sh` and `go test ./...`: ok. Checked `images: both`: ut-cloud gates inbound on
  `CanPull("images")` (pull or both), and outbound on push_fields `image` + signing key + the
  `channel_outbound_images_enabled` switch, so 0.9.0 inbound behaviour stays and nothing is pushed while dark.
  Listing hashes do not include images (`channelrecord.Project`), so adopting 0.9.1 re-queues no listing
  upserts; the sweep key includes push_fields, so one re-evaluation pass runs (harmless).
- fetch_url: the adapter never logs it and never puts it in an ack (asserted in
  `TestImageUpsertAddsTheMediaFromTheFetchURLAsPrimary`); no adapter code changed in this batch.
- Release order (not fixed here, by design): release 0.9.1 only after a universal-till RELEASE carrying
  `image` in `channelPushFields` is out; older tills refuse the whole manifest (ut-docs#6975 symptom 1).
  Manifests have no min-till-version field to enforce this.

Pre-flight: plugin manifest: version 0.9.1 bumped, validate.sh pin updated, both validator mirrors allow `image` (till change in this batch, ut-cloud already); README/CLAUDE.md: updated (declared, dormant until key + switch); help: n/a (cloud-only plugin, no till screen); `en.json`: none; ADR: ADR-0212 Accepted, no change; review record: here; follow-ups: release order on ut-docs#6975.

Verdict: approve.
