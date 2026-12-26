package app

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/universaltill/universal-till/sdk/plugin/channel"
)

const maxOutboxRounds = 20

// pullOrdersAfterDrain is set by a stale stock.set: orders explain the
// difference, and one pull per ask is enough however many ops were stale.
var pullOrdersAfterDrain bool

// overBudget is checked BETWEEN operations only, so an operation that was
// started is always finished and acknowledged; an operation not started stays
// pending in the outbox for the next ask. The drain's budgets (budget.go) are
// sized so a worst-case ask, the order pull after it included, finishes well
// inside the host's 30 second deadline for this ask at Shopify's throttle.
func overBudget() bool {
	return spent.http >= drainHTTPBudget || spent.host >= drainHostBudget || spent.cost >= drainCostBudget
}

// drainOutbox performs the pending outbound operations one at a time and
// acknowledges each. The adapter has no delete: an operation it cannot or will
// not do is dead-lettered with a non-retryable error. Writes that are safe to
// repeat carry the operation id as their idempotency key; the fulfilment and
// cancel writes are made safe by reading the order first instead (see fulfil,
// orderCancel, refundCreate in writeback.go).
func drainOutbox(ev channel.Event) (any, error) {
	// The optional ack fields this host lists (ut-docs#7757 review round 4): a
	// host that does not list linked refuses an ack carrying it (-4), and the
	// same operation would come back for ever, so it is left out.
	var ask struct {
		AckFields []string `json:"ack_fields"`
	}
	_ = ev.Decode(&ask) // an older host sends {}: no optional field
	hostLinked := slices.Contains(ask.AckFields, "linked")
	done := 0
	var firstErr error
rounds:
	for round := 0; round < maxOutboxRounds && !overBudget(); round++ {
		spent.host++
		ops, err := channel.OutboxNext(channel.MaxOutboxBatch)
		if err != nil {
			firstErr = err
			break
		}
		if len(ops) == 0 {
			break
		}
		acked := 0
		for _, op := range ops {
			if overBudget() {
				hostLog(channel.LevelInfo, "outbox.budget_reached", map[string]any{"done": done})
				break rounds // the rest stays queued for the next ask
			}
			ack := perform(op)
			if !hostLinked {
				ack.Linked = nil
			}
			spent.host++
			if err := channel.OutboxAck(op.ID, ack); err != nil {
				// The op was performed but not acknowledged. Stop: another
				// round would hand the same op out and perform it again.
				logErr("outbox.ack_failed", err)
				break rounds
			}
			acked++
			done++
		}
		if acked == 0 {
			break
		}
	}
	if spent.multiVariantSkipped > 0 {
		hostLog(channel.LevelInfo, "listing.name_skipped_multi_variant", map[string]any{"count": spent.multiVariantSkipped})
	}
	if pullOrdersAfterDrain {
		if _, _, err := pullOrders(); err != nil {
			logErr("outbox.stale_orders_failed", err)
		}
	}
	if firstErr != nil && done == 0 {
		return nil, firstErr
	}
	return map[string]any{"done": done}, nil
}

func fail(code string, retryable bool) channel.Ack {
	return channel.Ack{Error: &channel.AckError{Code: code, Retryable: retryable}}
}

// failFor classifies a transport, status or GraphQL error. A 4xx can never
// succeed on retry; a 5xx, a throttle or a lost host call can.
func failFor(err error) channel.Ack {
	var se *statusError
	var ge *gqlError
	switch {
	case errors.Is(err, errThrottled), errors.Is(err, channel.ErrQuota):
		return fail("rate_limited", true)
	case errors.As(err, &se):
		switch {
		case se.Status >= 500 || se.Status == 408 || se.Status == 423:
			return fail("channel_error", true)
		case se.Status == 401 || se.Status == 402 || se.Status == 403:
			return fail("unauthorized", false)
		}
		return fail("rejected_by_channel", false)
	case errors.As(err, &ge):
		// A schema or validation error (a wrong field name) fails every op of
		// that kind: leave one stable code for the operator.
		hostLog(channel.LevelWarn, "outbox.graphql_error", map[string]any{"code": ge.Code})
		if ge.Code == "ACCESS_DENIED" {
			return fail("access_denied", false)
		}
		return fail("rejected_by_channel", false)
	case errors.Is(err, channel.ErrDenied):
		return fail("egress_denied", false)
	}
	return fail("channel_unreachable", true)
}

func perform(op channel.OutboxOp) channel.Ack {
	if !opIDRe.MatchString(op.ID) {
		return fail("invalid_payload", false)
	}
	switch op.Kind {
	case channel.OpStockSet:
		return stockSet(op)
	case channel.OpFulfilmentCreate:
		return fulfil(op)
	case channel.OpListingUpsert:
		return listingUpsert(op)
	case channel.OpOrderCancel:
		return orderCancel(op)
	case channel.OpRefundCreate:
		return refundCreate(op)
	case channel.OpListingUnpublish:
		return listingUnpublish(op)
	case channel.OpImageUpsert:
		return imageUpsert(op)
	}
	// Nothing else is done; the op is dead-lettered with a logged code.
	hostLog(channel.LevelWarn, "outbox.unsupported_op", map[string]any{"kind": clip(strings.ToValidUTF8(op.Kind, ""), 40)})
	return fail("unsupported_op", false)
}

// splitStockID reads a stock.set external id: a variant, or a variant and a
// location joined with "@" (the id of the observation the cloud saw).
func splitStockID(id string) (variant, location string, ok bool) {
	variant, location, hasLoc := strings.Cut(id, "@")
	if !okGID(tVariant, variant) || (hasLoc && !okGID(tLocation, location)) {
		return "", "", false
	}
	return variant, location, true
}

type stockTarget struct {
	Node *struct {
		Item *struct {
			ID      string `json:"id"`
			Tracked bool   `json:"tracked"`
			Levels  struct {
				Nodes []struct {
					Location struct {
						ID string `json:"id"`
					} `json:"location"`
					Quantities []struct {
						Quantity int64 `json:"quantity"`
					} `json:"quantities"`
				} `json:"nodes"`
			} `json:"inventoryLevels"`
		} `json:"inventoryItem"`
	} `json:"node"`
	Locations struct {
		Nodes []struct {
			ID string `json:"id"`
		} `json:"nodes"`
	} `json:"locations"`
}

func (t *stockTarget) level(loc string) (qty int64, ok bool) {
	for _, l := range t.Node.Item.Levels.Nodes {
		if l.Location.ID == loc && len(l.Quantities) == 1 {
			return l.Quantities[0].Quantity, true
		}
	}
	return 0, false
}

func stockSet(op channel.OutboxOp) channel.Ack {
	variant, loc, ok := splitStockID(op.ExternalID)
	var p struct {
		Available *int64 `json:"available"`
		Location  string `json:"location"`
	}
	if !ok || json.Unmarshal(op.Payload, &p) != nil || p.Available == nil || *p.Available < 0 || *p.Available > 1_000_000_000 {
		return fail("invalid_payload", false)
	}
	if p.Location != "" {
		if !okGID(tLocation, p.Location) || (loc != "" && loc != p.Location) {
			return fail("invalid_payload", false)
		}
		loc = p.Location
	}
	return setStock(op.ID, op.ExternalID, variant, loc, *p.Available, op.Expect)
}

// setStock is the absolute quantity write of a stock.set op and of a create that
// carries a quantity (ADR-0243): keyBase makes the idempotency keys, externalID is
// what the ack carries, loc may be "" (the one location the item holds or the shop
// has; never a guess between several), expect the compare-and-set value or nil.
func setStock(keyBase, externalID, variant, loc string, available int64, expect *int64) channel.Ack {
	var t stockTarget
	if err := run(qStockTarget, map[string]any{"id": variant}, "", &t); err != nil {
		return failFor(err)
	}
	if t.Node == nil || t.Node.Item == nil || !okGID(tInvItem, t.Node.Item.ID) {
		return fail("not_found", false)
	}
	if !t.Node.Item.Tracked {
		return fail("not_tracked", false)
	}
	if loc == "" { // never guess between locations
		var held []string
		for _, l := range t.Node.Item.Levels.Nodes {
			held = append(held, l.Location.ID)
		}
		switch {
		case len(held) == 1:
			loc = held[0]
		case len(held) == 0 && len(t.Locations.Nodes) == 1:
			loc = t.Locations.Nodes[0].ID
		default:
			return fail("location_required", false)
		}
	}
	if !okGID(tLocation, loc) {
		return fail("invalid_payload", false)
	}
	_, held := t.level(loc)
	if !held { // an inactive inventory level must be activated before it can be set
		var a struct {
			Activate struct {
				Errors []json.RawMessage `json:"userErrors"`
			} `json:"inventoryActivate"`
		}
		// Its own key: a different mutation from the set below (ut-docs#4920).
		if err := run(qInventoryActivate, map[string]any{"item": t.Node.Item.ID, "loc": loc, "key": keyBase + keyActivate}, keyBase+keyActivate, &a); err != nil {
			return failFor(err)
		}
		if len(a.Activate.Errors) > 0 {
			return fail("rejected_by_channel", false)
		}
	}
	line := map[string]any{"inventoryItemId": t.Node.Item.ID, kLocationID: loc, "quantity": available}
	input := map[string]any{"name": "available", "reason": "correction", "quantities": []any{line}}
	// Shopify 2026-10 requires changeFromQuantity on every quantity: the value
	// the cloud last saw is a compare-and-set, an explicit null is "no compare"
	// (there is no ignoreCompareQuantity field, ut-docs#4920).
	line[fCompareField] = nil
	if expect != nil && held {
		line[fCompareField] = *expect
	}
	var r struct {
		Set *struct {
			Errors []userError `json:"userErrors"`
		} `json:"inventorySetQuantities"`
	}
	// The operation id is the idempotency key: as Shopify's own idempotency
	// directive variable, and as a header that Shopify does NOT read: the header is only
	// the host's signal that this POST is safe to re-send after a lost answer.
	// Shopify refuses one key reused with different input, and a redelivery
	// after an activation compares where the first delivery did not: a set of a
	// level that was not held has its own key.
	key := keyBase
	if !held {
		key += keyNew
	}
	if err := run(qInventorySet, map[string]any{"input": input, "key": key}, key, &r); err != nil {
		return failFor(err)
	}
	if r.Set == nil { // no answer for this mutation: nothing was written, so never ack it
		return fail("bad_answer", true)
	}
	switch code := userErrCode(r.Set.Errors); {
	case code == "":
		return channel.Ack{ExternalID: externalID, ExternalVersion: strconv.FormatInt(available, 10)}
	case strings.Contains(code, "STALE"):
		return staleStock(variant, loc)
	}
	return fail("rejected_by_channel", false)
}

// staleStock handles a compare-and-set that lost: the channel's value is not
// the one the cloud last saw. Report what the channel holds now, ask for a pull of recent
// orders (once per ask, after the drain) (ADR-0169 section 8: orders explain the difference), and let the
// cloud recompute and requeue. Nothing was written.
func staleStock(variant, loc string) channel.Ack {
	var t stockTarget
	if err := run(qStockTarget, map[string]any{"id": variant}, "", &t); err == nil && t.Node != nil && t.Node.Item != nil {
		if qty, ok := t.level(loc); ok && qty >= 0 {
			if _, err := submit(channel.KindStockObserved, []channel.StockObserved{observed(variant, loc, qty, "read")}); err != nil {
				logErr("outbox.stale_report_failed", err)
			}
		}
	}
	pullOrdersAfterDrain = true
	return fail("stale_expect", true)
}

func orderTarget(op channel.OutboxOp) (string, bool) {
	var p struct {
		ExternalOrderID string `json:"external_order_id"`
	}
	if json.Unmarshal(op.Payload, &p) != nil {
		return "", false
	}
	id := p.ExternalOrderID
	if id == "" {
		id = op.ExternalID
	}
	if !okGID(tOrder, id) || (op.ExternalID != "" && op.ExternalID != id) {
		return "", false
	}
	return id, true
}

type fulfilmentState struct {
	Order *struct {
		CancelledAt string `json:"cancelledAt"`
		Fulfilment  string `json:"displayFulfillmentStatus"`
		FOs         struct {
			Nodes []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Loc    *struct {
					Location *struct {
						ID string `json:"id"`
					} `json:"location"`
				} `json:"assignedLocation"`
			} `json:"nodes"`
		} `json:"fulfillmentOrders"`
	} `json:"order"`
}

// fulfil ships an order: it reads the order's fulfilment orders, then
// fulfils the open ones with the tracking details. The read makes it
// retry-safe without an idempotency key: an order that is already fulfilled,
// by us on an earlier attempt or by the shop in its own admin, is success.
func fulfil(op channel.OutboxOp) channel.Ack {
	id, ok := orderTarget(op)
	var p struct {
		Carrier     string `json:"carrier"`
		Tracking    string `json:"tracking_number"`
		TrackingURL string `json:"tracking_url"`
	}
	if !ok || json.Unmarshal(op.Payload, &p) != nil {
		return fail("invalid_payload", false)
	}
	var st fulfilmentState
	if err := run(qFulfilmentOrders, map[string]any{"id": id}, "", &st); err != nil {
		return failFor(err)
	}
	if st.Order == nil {
		return fail("not_found", false)
	}
	if st.Order.CancelledAt != "" {
		return fail("order_cancelled", false)
	}
	// One group per location, in the order Shopify lists them: a fulfillment
	// may only hold fulfilment orders of one location.
	var groups [][]map[string]any
	byLoc := map[string]int{}
	onHold := false
	for _, f := range st.Order.FOs.Nodes {
		switch f.Status {
		case "OPEN", "IN_PROGRESS":
			if !okGID(tFulfOrder, f.ID) {
				continue
			}
			loc := ""
			if f.Loc != nil && f.Loc.Location != nil && okGID(tLocation, f.Loc.Location.ID) {
				loc = f.Loc.Location.ID
			}
			i, seen := byLoc[loc]
			if !seen {
				i = len(groups)
				byLoc[loc] = i
				groups = append(groups, nil)
			}
			groups[i] = append(groups[i], map[string]any{"fulfillmentOrderId": f.ID})
		case "ON_HOLD":
			onHold = true
		}
	}
	if len(groups) == 0 {
		switch {
		case st.Order.Fulfilment == "FULFILLED":
			return channel.Ack{ExternalID: id}
		case onHold:
			return fail("fulfilment_on_hold", false)
		}
		return fail("nothing_to_fulfil", false)
	}
	tracking := map[string]any{}
	if c := clip(p.Carrier, 100); c != "" {
		tracking["company"] = c
	}
	if n := clip(p.Tracking, 100); n != "" {
		tracking["number"] = n
	}
	if u := trackingURL(p.TrackingURL); u != "" {
		tracking["url"] = u
	}
	// A group that comes back with user errors does not stop the others: the
	// op fails at the end, and a retry re-reads, so a location already
	// fulfilled is never sent again.
	var failed *channel.Ack
	for _, group := range groups {
		input := map[string]any{vNotifyCustomer: false, "lineItemsByFulfillmentOrder": group}
		if len(tracking) > 0 {
			input["trackingInfo"] = tracking
		}
		var r struct {
			Create struct {
				Errors []json.RawMessage `json:"userErrors"`
			} `json:"fulfillmentCreate"`
		}
		// No Idempotency-Key here: the host would re-send a POST that may have
		// acted. A lost answer comes back as a retryable error and the next
		// attempt's read above sees what is already fulfilled.
		if err := run(qFulfillmentCreate, map[string]any{"fulfillment": input}, "", &r); err != nil {
			return failFor(err) // transport trouble: stop, the retry re-reads
		}
		if len(r.Create.Errors) > 0 && failed == nil {
			// Probably someone fulfilled it between the read and the write:
			// look again before calling it a failure.
			var again fulfilmentState
			if err := run(qFulfilmentOrders, map[string]any{"id": id}, "", &again); err == nil && again.Order != nil && groupDone(again, group) {
				continue
			}
			a := fail("rejected_by_channel", false)
			failed = &a
		} else if len(r.Create.Errors) > 0 {
			hostLog(channel.LevelWarn, "fulfil.group_rejected", map[string]any{"groups": len(groups)})
		}
	}
	if failed != nil {
		return *failed
	}
	return channel.Ack{ExternalID: id}
}

// groupDone is true when the whole order shows fulfilled or every fulfilment
// order of the group is closed (someone else fulfilled them). A cancelled or
// held one is not "done".
func groupDone(s fulfilmentState, group []map[string]any) bool {
	if s.Order.Fulfilment == "FULFILLED" {
		return true
	}
	for _, g := range group {
		closed := false
		for _, f := range s.Order.FOs.Nodes {
			if f.ID == g["fulfillmentOrderId"] && f.Status == "CLOSED" {
				closed = true
			}
		}
		if !closed {
			return false
		}
	}
	return true
}

// trackingURL keeps a tracking link only when it is an https URL.
func trackingURL(raw string) string {
	u, err := url.Parse(raw)
	if raw == "" || len(raw) > 500 || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return raw
}

// changedField is one entry of the cloud's additive payload key
// changed: {field: {was, at}} (ut-docs#5014): was is the channel's last known
// value, at when the item's value changed (RFC 3339, absent if unknown).
type changedField struct {
	Was json.RawMessage `json:"was"`
	At  string          `json:"at"`
}

// shopifyLater is the stale-overwrite guard (design 2d): true only when Shopify
// provably edited the field AFTER the item did, i.e. its value differs from what
// the cloud last knew (was) AND the product's updatedAt is later than at. An
// absent or unreadable was, at or updatedAt is never proof, so the write goes
// ahead (value-and-time together avoid false skips from updatedAt noise).
func (c changedField) shopifyLater(differsFromWas bool, updatedAt string) bool {
	if !differsFromWas {
		return false
	}
	at, ok1 := parseStamp(c.At)
	upd, ok2 := parseStamp(updatedAt)
	return ok1 && ok2 && upd.after(at)
}

const maxTitleRunes = 255

// validTitle is the title to write: trimmed, 1..255 characters, valid UTF-8.
func validTitle(name string) (string, bool) {
	t := strings.TrimSpace(name)
	return t, t != "" && utf8.ValidString(t) && utf8.RuneCountInString(t) <= maxTitleRunes
}

// productRead is what one read of a variant says about its product.
type productRead struct {
	Variant *struct {
		ID      string `json:"id"`
		SKU     string `json:"sku"`
		Barcode string `json:"barcode"`
		Product *struct {
			ID            string   `json:"id"`
			Description   string   `json:"descriptionHtml"` // not Product.description: it glues paragraphs
			Title         string   `json:"title"`
			Status        string   `json:"status"`
			UpdatedAt     string   `json:"updatedAt"`
			Tags          []string `json:"tags"`
			VariantsCount *struct {
				Count int `json:"count"`
			} `json:"variantsCount"`
			gqlCategorised
		} `json:"product"`
		Price string `json:"price"`
	} `json:"productVariant"`
}

// single is true only when the product has exactly one variant: then, and only
// then, the item name is the product title (channelrecord/listing.go).
func (r productRead) single() bool {
	return r.Variant.Product.VariantsCount != nil && r.Variant.Product.VariantsCount.Count == 1
}

// readVariant is the one read an op decides every field from: a write bumps
// updatedAt, so deciding after the first write would see "Shopify is newer".
func readVariant(variant string) (productRead, *channel.Ack) {
	var cur productRead
	if err := run(qVariantPrice, withCatMeta(map[string]any{"id": variant}), "", &cur); err != nil {
		a := failFor(err)
		return cur, &a
	}
	if cur.Variant == nil || cur.Variant.Product == nil || cur.Variant.ID != variant || !okGID(tProduct, cur.Variant.Product.ID) {
		a := fail("not_found", false)
		return cur, &a
	}
	return cur, nil
}

// wantStatus decides the product status write of an op: DRAFT or ACTIVE, or ""
// for none. Never ARCHIVED (or any other status) is touched, a multi-variant
// product keeps its status (one variant's item going inactive is not the
// product's), and Shopify's own later edit stands.
func wantStatus(cur productRead, active bool, c changedField) string {
	pr := cur.Variant.Product
	want, from := sDraft, sActive
	if active {
		want, from = sActive, sDraft
	}
	if !cur.single() || pr.Status != from {
		return ""
	}
	var was bool
	known := json.Unmarshal(c.Was, &was) == nil
	if known && c.shopifyLater((pr.Status == sActive) != was, pr.UpdatedAt) {
		hostLog(channel.LevelInfo, "listing.status_skipped_shopify_newer", nil)
		return ""
	}
	return want
}

// sendProductUpdate writes the fields of one productUpdate. A refusal comes back as ok=false.
func sendProductUpdate(op channel.OutboxOp, in map[string]any) (ok bool, ack *channel.Ack) {
	var r struct {
		Update struct {
			Errors []userError `json:"userErrors"`
		} `json:"productUpdate"`
	}
	// Absolute values are safe to repeat.
	if err := run(qProductType, map[string]any{"product": in}, op.ID+keyType, &r); err != nil {
		a := failFor(err)
		return false, &a
	}
	return len(r.Update.Errors) == 0, nil
}

// listingUnpublish sets a product to DRAFT when the item went inactive. It never
// deletes, never touches an ARCHIVED product, and (like the name) only a
// single-variant product. The external id is the variant id, as for an upsert.
func listingUnpublish(op channel.OutboxOp) channel.Ack {
	var p struct {
		Changed map[string]changedField `json:"changed"`
	}
	if !okGID(tVariant, op.ExternalID) || (len(op.Payload) > 0 && json.Unmarshal(op.Payload, &p) != nil) {
		return fail("invalid_payload", false)
	}
	cur, bad := readVariant(op.ExternalID)
	if bad != nil {
		return *bad
	}
	st := wantStatus(cur, false, p.Changed["active"])
	if uuidRe.MatchString(op.CloudID) && hasTag(cur.Variant.Product.Tags, ownTag(op.CloudID)) {
		// A product we made (our tag and the cloud's link): changed.active does
		// not decide for it, but an unpublish still takes it off sale. One item
		// is the whole product here, so the variant count does not matter. Only
		// ACTIVE becomes DRAFT; ARCHIVED and DRAFT are left as they are.
		st = ""
		if cur.Variant.Product.Status == sActive {
			st = sDraft
		}
	}
	if st != "" {
		ok, bad := sendProductUpdate(op, map[string]any{kProductID: cur.Variant.Product.ID, kStatus: st})
		if bad != nil {
			return *bad
		}
		if !ok {
			hostLog(channel.LevelWarn, "listing.product_update_rejected", nil)
			return fail("rejected_by_channel", false)
		}
	}
	return channel.Ack{ExternalID: op.ExternalID}
}

// listingUpsert pushes an EXISTING listing's fields to Shopify. The manifest
// declares items "both" and push_fields [price, name, description, sku, barcodes] (ADR-0169 criterion 6;
// ADR-0202, ut-docs#5014). The cloud's external id for an imported item is the
// Shopify VARIANT id, in op.ExternalID and in variants[0].external_id; the
// product to update is read from the variant. The cloud says which fields
// changed with the additive payload key changed: {field: {was, at}}:
//   - changed ABSENT (an older cloud): the old behaviour, price only.
//   - changed present: only the fields in it are written (price, name, active),
//     each unless Shopify already has the value, or Shopify's value differs from
//     was and was edited after at (the later change wins; the re-read then
//     applies Shopify's value to the item).
//   - changed EMPTY: acked with no Shopify request at all (a push_fields
//     re-hash queues one upsert per listing; it must cost almost nothing).
//
// The name is the product title and is written to a single-variant product only
// (a multi-variant item is "Title (Blue, M)": writing it would rename every
// sibling); status is ACTIVE/DRAFT only, ARCHIVED never. A create (no external
// id) is refused for good before any request: the adapter cannot create
// products (ut-docs#4774). A price in another currency than the shop's is
// refused, not converted (ADR-0169 section 7); a zero or negative price is
// refused (a live product must not go free). The ack keeps op.ExternalID (the
// variant id): the cloud stores it on the listing.
func listingUpsert(op channel.OutboxOp) channel.Ack {
	if op.ExternalID == "" {
		return listingCreate(op) // ut-docs#7358: a create (create.go)
	}
	var p struct {
		PublishStatus string                  `json:"publish_status"`
		Name          string                  `json:"name"`
		Description   string                  `json:"description"`
		Status        string                  `json:"status"`
		CategoryPath  []string                `json:"category_path"`
		Tags          json.RawMessage         `json:"tags"`    // ut-docs#7870: the item's tags (display labels)
		Changed       map[string]changedField `json:"changed"` // nil = absent (or null)
		Variants      []struct {
			ExternalID string   `json:"external_id"`
			SKU        string   `json:"sku"`
			Barcodes   []string `json:"barcodes"`
			PriceMinor int64    `json:"price_minor"`
			Currency   string   `json:"currency"`
			TaxIncl    bool     `json:"tax_included"`
		} `json:"variants"`
	}
	if !okGID(tVariant, op.ExternalID) || json.Unmarshal(op.Payload, &p) != nil || len(p.Variants) != 1 ||
		p.Variants[0].ExternalID != op.ExternalID || !curRe.MatchString(p.Variants[0].Currency) {
		return fail("invalid_payload", false)
	}
	want := p.Variants[0]
	if want.PriceMinor <= 0 {
		return fail("invalid_price", false)
	}
	if want.PriceMinor > 999_999_999_999 {
		return fail("invalid_payload", false)
	}
	// publish_status (ut-docs#7358): only for a product we made (it carries OUR
	// tag), any variant count, handled before the empty-changed early return.
	switch p.PublishStatus {
	case "", psDraft, psActive:
	default:
		return fail("invalid_payload", false)
	}
	pushPubStatus := p.PublishStatus != ""
	legacy := p.Changed == nil // an older cloud: price only
	chPrice, pushPrice := p.Changed["price"]
	if legacy {
		pushPrice = true
	}
	chName, pushName := p.Changed["name"]
	chActive, pushActive := p.Changed["active"]
	title, titleOK := "", true
	if pushName {
		title, titleOK = validTitle(p.Name)
	}
	// description, sku and barcodes (ut-docs#6843): only on a present key, never
	// for an older cloud. Empty wanted values are never written (a push never
	// clears a channel value); invalid ones are refused before any request.
	chDesc, pushDesc := p.Changed["description"]
	chSKU, pushSKU := p.Changed["sku"]
	chBar, pushBar := p.Changed["barcodes"]
	chCat, pushCat := p.Changed["category_path"] // ADR-0243: the channel declares category_path
	wantDesc, wantSKU, wantBar := NormalizeText(p.Description), "", ""
	descText := strings.ToValidUTF8(p.Description, "")
	skuOK, barOK := true, true
	if pushSKU {
		wantSKU, skuOK = validCode(want.SKU)
	}
	if pushBar && len(want.Barcodes) > 0 { // Shopify has one barcode: the item's first
		wantBar, barOK = validCode(want.Barcodes[0])
	}
	if !skuOK || !barOK || (pushDesc && utf8.RuneCountInString(wantDesc) > maxDescRunes) {
		return fail("invalid_payload", false)
	}
	// The ONE category goes to Shopify as productType and nothing else
	// (ut-docs#4944; collections and the standard category are never edited).
	// The leaf of the path is the category; an empty path writes nothing.
	wantType := ""
	if n := len(p.CategoryPath); n > 0 {
		wantType = categoryName(p.CategoryPath[n-1])
	}
	catWrite := pushCat && wantType != ""
	// Item tags (ut-docs#7870): only with `tags` in the changed map (an older cloud
	// and a re-hash write none), add-only. The payload is the item's FULL set; only
	// the tags not in `was` (the set the channel is known to hold) are joined, so a
	// membership the merchant ended in Shopify since is never put back and a tag that
	// came from a smart collection never gets a manual twin. An empty list writes
	// nothing (a removed tag leaves Shopify as it was).
	var itemTags, wantTags []string
	chTags, pushTags := p.Changed["tags"]
	if pushTags {
		itemTags, _ = payloadTags(p.Tags)
		wantTags = tagsAddedSince(itemTags, chTags.Was)
	}
	tagWrite := len(wantTags) > 0
	if !pushPrice && !pushName && !pushActive && !pushDesc && !pushSKU && !pushBar && !pushPubStatus && !catWrite && !tagWrite {
		logFieldsIgnored(op)
		return channel.Ack{ExternalID: op.ExternalID} // nothing of ours changed (an empty changed): no request
	}
	if pushPrice {
		var shop struct {
			Shop shopInfo `json:"shop"`
		}
		if err := run(qShopCurrency, nil, "", &shop); err != nil {
			return failFor(err)
		}
		if want.Currency != shop.Shop.Currency {
			return fail("currency_mismatch", false)
		}
		// Tax basis. variants[0].tax_included is the basis the cloud recorded for
		// this item at import (the shop's taxesIncluded AND the variant taxable) and
		// the price is in that basis (ut-cloud channelsync/outbound.go build). Only
		// one mismatch is unambiguous: the cloud says "tax included" but the shop's
		// prices now EXCLUDE tax (a stale link). Pushing would put a tax-inclusive
		// number where Shopify adds tax on top, so the customer pays tax twice.
		// "false" in a tax-included shop is legitimate (a non-taxable variant has
		// no tax to include, catalogue.go), so it is never refused.
		if want.TaxIncl && !shop.Shop.TaxesIncluded {
			return fail("tax_basis_mismatch", false)
		}
	}
	cur, bad := readVariant(op.ExternalID)
	if bad != nil {
		return *bad
	}
	pr := cur.Variant.Product
	tagged := uuidRe.MatchString(op.CloudID) && hasTag(pr.Tags, ownTag(op.CloudID))
	// Without category_path in `changed` (an older cloud): written ONLY to a product that
	// has no category at all in Shopify (no type, no standard category, no collection),
	// so a rule that overwrote would not undo a merchant's own change at the next edit.
	writeType := wantType != "" && pr.single() == ""
	// ADR-0243: with category_path in the changed map the cloud says the item's category
	// changed in Universal Till (the last writer): the type is OVERWRITTEN and the product
	// moves to the new leaf's collection, but ONLY with proof: a parseable change time `at`
	// and a readable `was`, and Shopify's category not edited later than the item's (value
	// differs from what the cloud knew AND updatedAt is later). No `at` = no proof UT changed
	// last (the item's category stamp is new): fill-only, never overwrite, never move. A
	// malformed `was` is treated as Shopify-later: no overwrite.
	moveColl, moveFrom := false, categoryName(pr.ProductType)
	if catWrite {
		if _, ok := parseStamp(chCat.At); !ok {
			hostLog(channel.LevelInfo, "listing.category_skipped_no_change_time", nil)
		} else {
			writeType, moveColl = wantType != categoryName(pr.ProductType), true
			var was []string
			switch {
			case len(chCat.Was) > 0 && string(chCat.Was) != "null" && json.Unmarshal(chCat.Was, &was) != nil:
				hostLog(channel.LevelInfo, "listing.category_skipped_bad_was", nil)
				writeType, moveColl = false, false
			default:
				wasLeaf := ""
				if n := len(was); n > 0 {
					wasLeaf = categoryName(was[n-1])
				}
				if moveFrom == wantType && wasLeaf != "" {
					moveFrom = wasLeaf // a retry: the type is written, the collection it replaced is the cloud's baseline
				}
				// A type that already equals the wanted one is ours (a retry after the type
				// write, whose updatedAt is later than `at`) or the merchant agrees: never
				// Shopify-later, so the idempotent collection step still runs.
				if chCat.shopifyLater(pr.single() != "" && pr.single() != wasLeaf && categoryName(pr.ProductType) != wantType, pr.UpdatedAt) {
					hostLog(channel.LevelInfo, "listing.category_skipped_shopify_newer", nil)
					writeType, moveColl = false, false
				}
			}
		}
	}
	cat := planCategory(catWrite, chCat, wantType, p.CategoryPath, pr.gqlCategorised, writeType, moveColl) // ut-docs#7848
	if cat.Reparent {
		writeType, moveColl = false, false // same leaf: only the metafield changes
	}
	now, priceOK := parseMoney(cur.Variant.Price, want.Currency)
	writePrice := pushPrice && (!priceOK || now != want.PriceMinor)
	if writePrice && !legacy {
		var was int64
		if json.Unmarshal(chPrice.Was, &was) == nil && chPrice.shopifyLater(priceOK && now != was, pr.UpdatedAt) {
			hostLog(channel.LevelInfo, "listing.price_skipped_shopify_newer", nil)
			writePrice = false
		}
	}
	in := map[string]any{kProductID: pr.ID}
	if writeType {
		in[kProductType] = wantType
	}
	if pushName {
		switch {
		case !cur.single():
			// Never written, so its (derived) name is not validated either.
			spent.multiVariantSkipped++
		case !titleOK:
			// A single-variant title the adapter cannot write (empty, over 255
			// characters): refused before any write, the price included.
			return fail("invalid_payload", false)
		case title == strings.TrimSpace(pr.Title):
		default:
			var was string
			if json.Unmarshal(chName.Was, &was) == nil && chName.shopifyLater(strings.TrimSpace(pr.Title) != strings.TrimSpace(was), pr.UpdatedAt) {
				hostLog(channel.LevelInfo, "listing.name_skipped_shopify_newer", nil)
			} else {
				in[kTitle] = title
			}
		}
	}
	if pushDesc && wantDesc != "" && wantDesc != NormalizeText(pr.Description) {
		var was string
		if json.Unmarshal(chDesc.Was, &was) == nil && chDesc.shopifyLater(NormalizeText(pr.Description) != NormalizeText(was), pr.UpdatedAt) {
			hostLog(channel.LevelInfo, "listing.description_skipped_shopify_newer", nil)
		} else {
			in[kDescriptionHTML] = descriptionHTML(descText)
		}
	}
	// SKU and barcode are variant fields, written with the price in the one
	// bulk update (ProductVariantsBulkInput: barcode, inventoryItem.sku).
	vin := map[string]any{"id": op.ExternalID}
	if writePrice {
		vin["price"] = formatMoney(want.PriceMinor, want.Currency)
	}
	if pushSKU && wantSKU != "" && wantSKU != strings.TrimSpace(cur.Variant.SKU) {
		var was string
		if json.Unmarshal(chSKU.Was, &was) == nil && chSKU.shopifyLater(strings.TrimSpace(cur.Variant.SKU) != strings.TrimSpace(was), pr.UpdatedAt) {
			hostLog(channel.LevelInfo, "listing.sku_skipped_shopify_newer", nil)
		} else {
			vin["inventoryItem"] = map[string]any{"sku": wantSKU}
		}
	}
	if pushBar && wantBar != "" && wantBar != strings.TrimSpace(cur.Variant.Barcode) {
		var was string
		if json.Unmarshal(chBar.Was, &was) == nil && chBar.shopifyLater(strings.TrimSpace(cur.Variant.Barcode) != strings.TrimSpace(was), pr.UpdatedAt) {
			hostLog(channel.LevelInfo, "listing.barcode_skipped_shopify_newer", nil)
		} else {
			vin["barcode"] = wantBar
		}
	}
	writeVariant := len(vin) > 1
	switch {
	case pushPubStatus:
		// Only a product with our tag and our link moves, whatever its variant
		// count; ARCHIVED never. changed.active is not used for it.
		if want := map[string]string{psDraft: sDraft, psActive: sActive}[p.PublishStatus]; tagged && pr.Status != sArchived && pr.Status != want {
			in[kStatus] = want
		}
	case pushActive && p.Status != "" && !tagged: // a product we made is moved by publish_status only
		if st := wantStatus(cur, p.Status == "active", chActive); st != "" {
			in[kStatus] = st
		}
	}
	if !writeVariant && len(in) == 1 && !moveColl && !tagWrite && cat.Meta == "" {
		logFieldsIgnored(op)
		return channel.Ack{ExternalID: op.ExternalID} // already there: no write
	}
	if writeVariant {
		var r struct {
			Update struct {
				Errors []userError `json:"userErrors"`
			} `json:"productVariantsBulkUpdate"`
		}
		inputs := []map[string]any{vin}
		// Absolute values are safe to repeat, so the host may re-send it.
		if err := run(qVariantPrices, map[string]any{"productId": pr.ID, "variants": inputs}, op.ID, &r); err != nil {
			return failFor(err)
		}
		switch code := userErrCode(r.Update.Errors); {
		case code == "":
		case strings.Contains(code, "DOES_NOT_EXIST"):
			return fail("not_found", false)
		default:
			return fail("rejected_by_channel", false)
		}
	}
	if len(in) > 1 {
		ok, bad := sendProductUpdate(op, in)
		if bad != nil {
			return *bad
		}
		_, hasTitle := in[kTitle]
		_, hasStatus := in[kStatus]
		_, hasDesc := in[kDescriptionHTML]
		hasTitle = hasTitle || hasDesc
		switch {
		case ok:
		case (hasTitle || hasStatus) && !writeVariant:
			// Nothing was written: a silent ack would move the baseline to a value
			// Shopify never took. Surface the refusal instead.
			hostLog(channel.LevelWarn, "listing.product_update_rejected", nil)
			return fail("rejected_by_channel", false)
		case hasTitle || hasStatus:
			// The price is already written and acked: a refused title or status
			// must not dead-letter it. Logged, no text.
			hostLog(channel.LevelWarn, "listing.product_update_rejected", nil)
		default:
			hostLog(channel.LevelWarn, "listing.category_rejected", nil)
		}
	}
	if cat.Meta != "" {
		if bad := writeMetaPath(pr.ID, op.ID, p.CategoryPath); bad != nil && bad.Error != nil && bad.Error.Retryable {
			return *bad
		}
	}
	if moveColl {
		// A collection the item still has as a TAG is never left (ut-docs#7870): the
		// move is then add-only, whatever the changed map says about tags.
		if !pushTags {
			itemTags, _ = payloadTags(p.Tags)
		}
		for _, t := range itemTags {
			if sameTitle(t, moveFrom) {
				moveFrom = ""
			}
		}
		if bad := moveOrRename(pr.ID, moveFrom, wantType, op.ID); bad != nil {
			if bad.Error != nil && bad.Error.Retryable {
				return *bad // the type is written; the repeat finds nothing to change but the collection
			}
			hostLog(channel.LevelWarn, "listing.collection_not_moved", nil)
		}
	}
	if tagWrite { // after the category move, so a tag titled like the collection just left is joined again
		if bad := addTags(pr.ID, wantTags, op.ID); bad != nil {
			if bad.Error != nil && bad.Error.Retryable {
				return *bad // everything else is written; the repeat only adds what is missing
			}
			// Refused for good (a plan without collections, a userError): logged once, no
			// loop. With nothing else written the refusal is the op's answer; otherwise
			// the other fields are there and the op is acked.
			hostLog(channel.LevelWarn, "listing.tags_rejected", nil)
			if !writeVariant && len(in) == 1 && !moveColl {
				return *bad
			}
		}
	}
	logFieldsIgnored(op)
	return channel.Ack{ExternalID: op.ExternalID}
}

// Content fields of a listing record that this adapter does not push. Only
// these are counted: structural keys (cloud_id, external_id, variants,
// currency, price_minor, tax_included) are not fields the owner edited.
var (
	// description is counted only for a cloud that sends no changed map (it pushes nothing but the
	// price); category_path is a pushed field since 0.10.0 and the image goes by its own op.
	ignoredTop     = []string{"description", "images", "image", "tags"}
	ignoredVariant = []string{"sku", "barcodes", "compare_at_minor"}
)

// logFieldsIgnored counts, once per ask and only for an op that succeeded, the
// content fields the listing record carried that this adapter does not push.
func logFieldsIgnored(op channel.OutboxOp) {
	var all struct {
		Variants []map[string]json.RawMessage `json:"variants"`
	}
	var top map[string]json.RawMessage
	if spent.ignoredLogged || json.Unmarshal(op.Payload, &top) != nil || json.Unmarshal(op.Payload, &all) != nil {
		return
	}
	// With a changed key (a cloud that knows description, sku and barcodes)
	// those three are pushed fields, not ignored ones.
	pushed := false
	if raw, ok := top["changed"]; ok && string(raw) != "null" {
		pushed = true
	}
	n := 0
	for _, k := range ignoredTop {
		if _, ok := top[k]; ok && (!pushed || (k != "description" && k != "tags")) {
			n++
		}
	}
	for _, v := range all.Variants {
		for _, k := range ignoredVariant {
			if _, ok := v[k]; ok && (!pushed || (k != "sku" && k != "barcodes")) {
				n++
			}
		}
	}
	if n > 0 {
		spent.ignoredLogged = true
		hostLog(channel.LevelInfo, "listing.fields_ignored", map[string]any{"count": n})
	}
}
