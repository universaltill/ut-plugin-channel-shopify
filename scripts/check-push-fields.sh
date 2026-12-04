#!/usr/bin/env bash
# Fails when a plugin manifest's channel.push_fields lists a value the till's validator does not allow
# (universal-till internal/plugins/manifest_channel.go channelPushFields, ut-docs#4911). A till that rejects
# the manifest refuses the whole plugin (ut-docs#6975). Usage: check-push-fields.sh [manifest.json]
# Keep ALLOWED in step with the till; widen it only after the till's list is widened and released.
set -euo pipefail
m="${1:-$(dirname "$0")/../manifest.json}"
python3 - "$m" <<'PY'
import json, sys
# "tags" (ut-docs#7870, plugin 0.11.0, ADR-0245): the till validator (universal-till internal/plugins/manifest_channel.go)
# and the cloud validator (ut-cloud pkg/manifest/channel.go) gain it in the item-tags core and cloud batches of the same
# card; neither was on its main branch on 2026-12-04. Release 0.11.0 only after BOTH are released: the first till
# release that lists it is the manifest's min_pos_version (0.36.10 planned; keep the two in step).
ALLOWED = ["name", "description", "sku", "barcodes", "price", "compare_at", "category_path", "image", "tags"]
m = json.load(open(sys.argv[1]))
pf = (m.get("channel") or {}).get("push_fields", [])
bad = [f for f in pf if f not in ALLOWED]
dup = sorted({f for f in pf if pf.count(f) > 1})
if bad or dup:
    print(f"FAIL: channel.push_fields unknown to the till: {bad}, duplicated: {dup} (allowed: {', '.join(ALLOWED)})")
    sys.exit(1)
print("ok push_fields are all accepted by the till validator")
PY
