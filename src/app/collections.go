package app

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/universaltill/universal-till/sdk/plugin/channel"
)

// Category <-> manual collection (ut-docs#7848, ADR-0243 decision 2). The leaf of
// a Universal Till category path is written as productType AND as membership of a
// MANUAL collection with that title (found, else created). Rules:
//   - a collection with a rule set (smart) is never written;
//   - a collection is never deleted and never emptied;
//   - a product leaves a collection only in a MOVE (moveCollection), and only one
//     THIS plugin created (metafield unitill.managed=1) titled like the product
//     type this write replaces; the merchant's own collections are add-only;
//   - everything is read first, a repeat is a no-op, a failure after the product
//     write is logged and does not fail the op (the product type is already there
//     and the next category change repeats the membership).

type collRef struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	RuleSet *struct {
		Disjunctive bool `json:"appliedDisjunctively"`
	} `json:"ruleSet"`
	Managed *struct {
		Value string `json:"value"`
	} `json:"managed"` // metafield unitill.managed: the plugin made this collection
	Count *struct {
		Count int `json:"count"`
	} `json:"productsCount"` // members; a rename is only provable for a one-member collection (category.go)
}

// ours: a manual collection this plugin created itself (it carries the marker).
// A product only ever LEAVES such a collection; a merchant's own is never touched.
func (c collRef) ours() bool { return c.manual() && c.Managed != nil && c.Managed.Value == collMarker }

const (
	collKey      = "managed" // metafield unitill.managed
	collMarker   = "1"
	maxCollPages = 6 // 6 x 50 search hits: far more than any shop has under one title
)

func (c collRef) manual() bool { return c.RuleSet == nil && okGID(tCollection, c.ID) }

// productCollections lists the collections a product is in (first 50).
func productCollections(productID string) ([]collRef, *channel.Ack) {
	var d struct {
		Node *struct {
			Collections struct {
				Nodes []collRef `json:"nodes"`
			} `json:"collections"`
		} `json:"node"`
	}
	if err := run(qProductCollections, map[string]any{"id": productID, "ns": imgNamespace, "key": collKey}, "", &d); err != nil {
		a := failFor(err)
		return nil, &a
	}
	if d.Node == nil {
		return nil, nil
	}
	return d.Node.Collections.Nodes, nil
}

func sameTitle(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// madeCollections are the collections THIS ask created, lower-cased trimmed
// title -> id. Shopify's title search is index-lagged, so a collection made a
// moment ago is not found yet: without this, one ask giving the same new tag to
// many items would make one collection per item. Reset at the start of every
// ask (budgetedHandlers); bounded by the creates one ask can afford.
var madeCollections map[string]string

func collTitleKey(title string) string { return strings.ToLower(strings.TrimSpace(title)) }

// ensureCollection finds the manual collection with exactly this title (case
// insensitive, never a smart one) or creates it.
func ensureCollection(title, key string) (string, *channel.Ack) {
	if id, ok := madeCollections[collTitleKey(title)]; ok {
		return id, nil
	}
	q, ok := searchTerm("title", title)
	if !ok {
		a := fail("invalid_payload", false)
		return "", &a
	}
	// The search is fuzzy and index-lagged: page through the hits and match the exact
	// title on the nodes, so a title buried behind other hits is still found.
	after, twin := "", ""
	for range maxCollPages {
		var d struct {
			Collections struct {
				Nodes    []collRef `json:"nodes"`
				PageInfo struct {
					HasNext bool   `json:"hasNextPage"`
					End     string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"collections"`
		}
		vars := map[string]any{"q": q, "ns": imgNamespace, "key": collKey}
		if after != "" {
			vars["after"] = after
		}
		if err := run(qCollectionFind, vars, "", &d); err != nil {
			a := failFor(err)
			return "", &a
		}
		for _, c := range d.Collections.Nodes {
			if !c.manual() || !sameTitle(c.Title, title) {
				continue
			}
			if strings.TrimSpace(c.Title) == strings.TrimSpace(title) {
				return c.ID, nil // the exact spelling wins over a case twin (ut-docs#7870)
			}
			if twin == "" {
				twin = c.ID
			}
		}
		if !d.Collections.PageInfo.HasNext || d.Collections.PageInfo.End == "" {
			break
		}
		after = d.Collections.PageInfo.End
	}
	if twin != "" {
		return twin, nil // another spelling of the title: reused, never a second collection
	}
	var r struct {
		Create *struct {
			Collection *struct {
				ID string `json:"id"`
			} `json:"collection"`
			Errors []json.RawMessage `json:"userErrors"`
		} `json:"collectionCreate"`
	}
	// No Idempotency-Key: a repeat finds the collection by title.
	if err := run(qCollectionCreate, map[string]any{"collection": map[string]any{"title": title, "metafields": []any{
		map[string]any{"namespace": imgNamespace, "key": collKey, "type": "single_line_text_field", "value": collMarker}}}}, "", &r); err != nil {
		a := failFor(err)
		return "", &a
	}
	if r.Create == nil || len(r.Create.Errors) > 0 || r.Create.Collection == nil || !okGID(tCollection, r.Create.Collection.ID) {
		hostLog(channel.LevelWarn, "listing.collection_rejected", nil)
		a := fail("rejected_by_channel", false)
		return "", &a
	}
	if madeCollections == nil {
		madeCollections = map[string]string{}
	}
	madeCollections[collTitleKey(title)] = r.Create.Collection.ID
	return r.Create.Collection.ID, nil
}

// addToCollection makes the product a member of the manual collection titled
// title. Nothing is removed. A no-op when it is already a member.
func addToCollection(productID, title, key string, fresh bool) *channel.Ack {
	var have []collRef // a product this attempt just made is in no collection: no read
	if !fresh {
		var bad *channel.Ack
		if have, bad = productCollections(productID); bad != nil {
			return bad
		}
	}
	for _, c := range have {
		if sameTitle(c.Title, title) { // already in it (manual or not: never create a twin)
			return nil
		}
	}
	return joinCollection(productID, title, key)
}

// joinCollection finds or creates the manual collection titled title and adds
// the product to it. The caller has checked the product is not in it yet.
func joinCollection(productID, title, key string) *channel.Ack {
	id, bad := ensureCollection(title, key)
	if bad != nil {
		return bad
	}
	var r struct {
		Add *struct {
			Errors []json.RawMessage `json:"userErrors"`
		} `json:"collectionAddProducts"`
	}
	if err := run(qCollectionAddProducts, map[string]any{"id": id, "productIds": []string{productID}}, "", &r); err != nil {
		a := failFor(err)
		return &a
	}
	if r.Add == nil || len(r.Add.Errors) > 0 {
		hostLog(channel.LevelWarn, "listing.collection_add_rejected", nil)
		a := fail("rejected_by_channel", false)
		return &a
	}
	return nil
}

// moveCollection is the category change: add to the new leaf's collection, then
// leave ONLY a collection this plugin made itself (marker metafield) and that is
// titled like the product type being replaced. A merchant's own collection, even
// with the same title, is never left: the product stays in it.
func moveCollection(productID, oldTitle, newTitle, key string) *channel.Ack {
	if bad := addToCollection(productID, newTitle, key, false); bad != nil {
		return bad
	}
	if oldTitle = strings.TrimSpace(oldTitle); oldTitle == "" || sameTitle(oldTitle, newTitle) {
		return nil
	}
	have, bad := productCollections(productID)
	if bad != nil {
		return bad
	}
	for _, c := range have {
		if !c.ours() || !sameTitle(c.Title, oldTitle) {
			continue
		}
		var r struct {
			Rm *struct {
				Errors []json.RawMessage `json:"userErrors"`
			} `json:"collectionRemoveProducts"`
		}
		if err := run(qCollectionRemoveProducts, map[string]any{"id": c.ID, "productIds": []string{productID}}, "", &r); err != nil {
			a := failFor(err)
			return &a
		}
		if r.Rm == nil || len(r.Rm.Errors) > 0 {
			hostLog(channel.LevelWarn, "listing.collection_leave_rejected", nil)
			a := fail("rejected_by_channel", false)
			return &a
		}
	}
	return nil
}

// Item tags -> manual collections (ut-docs#7870, ADR-0246). Each tag of the item
// is ADD-ONLY membership of the manual collection titled with it (the merchant's
// own is reused, exact spelling first, else a case twin; a smart one is never
// written; none = a new one with the unitill.managed marker). A tag send never
// removes a product from any collection, never deletes a collection and never
// writes the Shopify product `tags` field (it holds the merchant's tags and our
// ut:<cloud id> marker; productUpdate(tags) would overwrite them). A tag removed
// in Universal Till therefore leaves Shopify as it was.
const (
	maxItemTags = 20 // tags of one item (ADR-0246); more are dropped
	maxTagRunes = 40 // runes of one tag; a longer one is skipped
	// maxTagJoinsPerOp bounds one op against the 30 s deadline: a join is up to
	// three requests (find, create, add). The rest is a retryable tags_pending;
	// the repeat reads what is there and goes on (6 + 6 + 6 + 2 for 20 new tags).
	maxTagJoinsPerOp = 6
)

// payloadTags reads the payload's `tags` (display labels). present is false for
// an absent, null or malformed value (logged, never a failed op: a price in the
// same op must still go). Labels are trimmed with inner whitespace collapsed;
// empty, over-long, control-character and reserved (ut: prefix) labels are
// skipped, case twins dropped, the list cut at maxItemTags.
func payloadTags(raw json.RawMessage) (tags []string, present bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	var in []string
	if json.Unmarshal(raw, &in) != nil {
		hostLog(channel.LevelWarn, "listing.tags_malformed", nil)
		return nil, false
	}
	seen := map[string]bool{}
	skipped := 0
	for _, s := range in {
		t := strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
		k := strings.ToLower(t)
		switch {
		case t == "" || seen[k]:
			continue
		case len([]rune(t)) > maxTagRunes, strings.HasPrefix(k, tagPrefix), strings.ContainsFunc(t, unicode.IsControl), len(tags) >= maxItemTags:
			skipped++
			continue
		}
		seen[k] = true
		tags = append(tags, t)
	}
	if skipped > 0 {
		hostLog(channel.LevelInfo, "listing.tags_skipped", map[string]any{"count": skipped})
	}
	return tags, true
}

// tagsAddedSince returns the tags of the item's full set that are not in was,
// the `changed.tags.was` of the op: the set the channel is known to hold (tags
// compared like payloadTags does, case-insensitively). An absent or unreadable
// was is no proof the channel holds anything, so every tag is returned.
func tagsAddedSince(tags []string, was json.RawMessage) []string {
	var held []string
	if len(was) == 0 || json.Unmarshal(was, &held) != nil || len(held) == 0 {
		return tags
	}
	known := make(map[string]bool, len(held))
	for _, h := range held {
		known[strings.ToLower(strings.Join(strings.Fields(h), " "))] = true
	}
	var added []string
	for _, t := range tags {
		if !known[strings.ToLower(t)] {
			added = append(added, t)
		}
	}
	return added
}

// addTags makes the product a member of the manual collection of every tag it is
// not in yet (one read first; a repeat is a no-op). Nothing is removed.
func addTags(productID string, tags []string, key string) *channel.Ack {
	have, bad := productCollections(productID)
	if bad != nil {
		return bad
	}
	joined := 0
next:
	for _, t := range tags {
		for _, c := range have {
			if sameTitle(c.Title, t) { // in it already (manual or smart): never a twin
				continue next
			}
		}
		if joined >= maxTagJoinsPerOp {
			a := fail("tags_pending", true)
			return &a
		}
		if bad := joinCollection(productID, t, key); bad != nil {
			return bad
		}
		joined++
	}
	return nil
}
