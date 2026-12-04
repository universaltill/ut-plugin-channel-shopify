package app

import (
	"encoding/json"
	"strings"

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

// ensureCollection finds the manual collection with exactly this title (case
// insensitive, never a smart one) or creates it.
func ensureCollection(title, key string) (string, *channel.Ack) {
	q, ok := searchTerm("title", title)
	if !ok {
		a := fail("invalid_payload", false)
		return "", &a
	}
	// The search is fuzzy and index-lagged: page through the hits and match the exact
	// title on the nodes, so a title buried behind other hits is still found.
	after := ""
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
			if c.manual() && sameTitle(c.Title, title) {
				return c.ID, nil
			}
		}
		if !d.Collections.PageInfo.HasNext || d.Collections.PageInfo.End == "" {
			break
		}
		after = d.Collections.PageInfo.End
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
