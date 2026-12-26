//go:build !wasip1

package app_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
	"github.com/universaltill/ut-plugin-channel-shopify/src/app"
)

// ut-docs#7870 (item tags). Import: a listing carries EVERY collection title the
// product is in (`collections`), the one category stays the old rule. Send: the
// item's tags (`tags`, only with changed.tags) become add-only membership of
// manual collections. Nothing is ever removed from a collection and the Shopify
// product tag field is never written. Expected values are named, not computed.

// listingWire is the submitted listing with the additive `collections` key.
type listingWire struct {
	ExternalID   string   `json:"external_id"`
	CategoryPath []string `json:"category_path"`
	Collections  []string `json:"collections"`
}

func importedWire(e *env) (map[string]listingWire, map[string]map[string]json.RawMessage) {
	e.t.Helper()
	e.importAll()
	out, raws := map[string]listingWire{}, map[string]map[string]json.RawMessage{}
	for _, raw := range e.submitted(channel.KindListing) {
		var l listingWire
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &l); err != nil {
			e.t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &m)
		out[l.ExternalID], raws[l.ExternalID] = l, m
	}
	return out, raws
}

func TestImportListsAllCollectionsNotOnlyFirst(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	ids := e.shop.ProductIDs()
	e.shop.SetCategory(ids[0], "", "", "Shirts", "Sale", "Summer 2026") // no type: the first manual collection BY TITLE is the category (ADR-0244)
	e.shop.SetCategory(ids[1], "Tees", "", "Shirts", "Sale", "Summer 2026")
	e.shop.SetCategory(ids[2], "", "")
	got, raws := importedWire(e)
	all := []string{"Shirts", "Sale", "Summer 2026"} // Shopify's order
	if g := got[ids[0]]; !reflect.DeepEqual(g.Collections, all) || !reflect.DeepEqual(g.CategoryPath, []string{"Sale"}) {
		t.Errorf("product 1: collections %v category %v, want %v and [Sale]", g.Collections, g.CategoryPath, all)
	}
	if g := got[ids[1]]; !reflect.DeepEqual(g.Collections, all) || !reflect.DeepEqual(g.CategoryPath, []string{"Tees"}) {
		t.Errorf("product 2: collections %v category %v, want %v and [Tees] (the product type still decides)", g.Collections, g.CategoryPath, all)
	}
	if _, ok := raws[ids[2]]["collections"]; ok {
		t.Errorf("a product in no collection must not carry the key: %s", raws[ids[2]]["collections"])
	}
}

func TestImportCollectionsClippedAndCapped(t *testing.T) {
	long := strings.Repeat("é", 120)
	nodes := []string{`{"title":"  "}`, fmt.Sprintf(`{"title":%q}`, long), `{"title":" Sale "}`, `{"title":"sale"}`}
	for i := 0; i < 51; i++ {
		nodes = append(nodes, fmt.Sprintf(`{"title":"C%02d"}`, i))
	}
	js := `{"id":"gid://shopify/Product/1","title":"T","status":"ACTIVE","updatedAt":"2026-10-24T00:00:00Z","productType":"",` +
		`"allCollections":{"nodes":[` + strings.Join(nodes, ",") + `]},` +
		`"variants":{"pageInfo":{"hasNextPage":false},"nodes":[{"id":"gid://shopify/ProductVariant/1","updatedAt":"2026-10-24T00:00:00Z","price":"1.00","taxable":true}]}}`
	out, reason := app.MapProductJSON(js, true)
	if reason != "" {
		t.Fatal(reason)
	}
	var l listingWire
	if err := json.Unmarshal([]byte(out), &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Collections) != 50 {
		t.Fatalf("%d collections, want the cap 50", len(l.Collections))
	}
	if l.Collections[0] != strings.Repeat("é", 100) {
		t.Errorf("a 120-rune title must be cut to 100 runes on a rune boundary, got %d runes", len([]rune(l.Collections[0])))
	}
	if l.Collections[1] != "Sale" || l.Collections[2] != "C00" {
		t.Errorf("collections[1:3] %v, want [Sale C00] (trimmed, the blank and the case twin dropped)", l.Collections[1:3])
	}
	if last := l.Collections[49]; last != "C47" {
		t.Errorf("last %q, want C47", last)
	}
}

func TestImportReadsFiftyCollectionsOfAProductFromTheShop(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	id := e.shop.ProductIDs()[0]
	var titles []string
	for i := 0; i < 51; i++ {
		titles = append(titles, fmt.Sprintf("C%02d", i))
	}
	e.shop.SetCategory(id, "", "", titles...)
	got, _ := importedWire(e)
	if n := len(got[id].Collections); n != 50 || got[id].Collections[49] != "C49" {
		t.Errorf("%d collections, want 50 ending in C49", n)
	}
	// The price push's own read keeps the category read only (ut-docs#7848: ten
	// collections by title), never the fifty of the import.
	for _, q := range app.AllQueries() {
		if strings.Contains(q, "query VariantPrice") && (!strings.Contains(q, "collections(first: 10, sortKey: TITLE)") || strings.Contains(q, "allCollections")) {
			t.Errorf("VariantPrice must keep collections(first: 10, sortKey: TITLE) and not read allCollections")
		}
	}
}

// tagOp is the cloud's upsert of an existing listing at the shop's price (8.10
// for product 3) with the item's tags. changed is the raw `changed` object ("" = absent).
func tagOp(id, variant, tags, changed string, price int64) channel.OutboxOp {
	if changed != "" {
		changed = `"changed":` + changed + `,`
	}
	body := fmt.Sprintf(`{"cloud_id":"c","external_id":%q,"name":"n","status":"active","tags":%s,%s`+
		`"variants":[{"external_id":%q,"cloud_id":"c","price_minor":%d,"currency":"GBP","tax_included":true}]}`, variant, tags, changed, variant, price)
	return channel.OutboxOp{ID: id, Kind: channel.OpListingUpsert, ExternalID: variant, Payload: json.RawMessage(body)}
}

const tagsChanged = `{"tags":{"was":[],"at":"2026-10-23T00:00:00Z"}}`

func TestSendTagCreatesManualCollectionOnce(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	if a := e.outbox(tagOp("t1", v, `["Sale"]`, tagsChanged, 810))["t1"]; a.Error != nil || a.ExternalID != v {
		t.Fatalf("ack %+v", a)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Sale"}) {
		t.Errorf("collections %v, want [Sale]", got)
	}
	if n := e.shop.Performed("collectioncreate", "Sale"); n != 1 {
		t.Errorf("%d creates of Sale, want 1", n)
	}
	if !e.shop.CollectionManaged("Sale") {
		t.Errorf("the collection the adapter made must carry the unitill.managed marker")
	}
	// A repeat writes nothing; another product with the same tag joins the SAME collection.
	w := e.shop.Writes()
	if a := e.outbox(tagOp("t2", v, `["Sale"]`, tagsChanged, 810))["t2"]; a.Error != nil || e.shop.Writes() != w {
		t.Errorf("a repeat wrote: %+v writes %d -> %d", a, w, e.shop.Writes())
	}
	p2, v2 := e.shop.AddProduct("Other", "O-1", "", "ACTIVE")
	e.shop.SetPrice(v2, "8.10")
	if a := e.outbox(tagOp("t3", v2, `["sale"]`, tagsChanged, 810))["t3"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := e.shop.CollectionCount(); n != 1 {
		t.Errorf("%d collections, want 1 (no twin for another spelling)", n)
	}
	if got := e.shop.Collections(p2); !reflect.DeepEqual(got, []string{"Sale"}) {
		t.Errorf("second product collections %v, want [Sale]", got)
	}
}

func TestSendTagReusesMerchantCollection(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.AddCollection("SALE", false) // the merchant's own, another spelling
	e.shop.AddCollection("Sale", false) // the merchant's own, the exact title: this one wins
	if a := e.outbox(tagOp("t1", v, `["Sale"]`, tagsChanged, 810))["t1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := e.shop.CollectionCount(); n != 2 {
		t.Errorf("%d collections, want the 2 that existed", n)
	}
	if e.shop.Performed("collectionadd", "Sale") != 1 || e.shop.Performed("collectionadd", "SALE") != 0 {
		t.Errorf("the exact title must be preferred over a case twin")
	}
	if e.shop.CollectionManaged("Sale") {
		t.Errorf("a merchant's collection must not be marked as ours")
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Sale"}) {
		t.Errorf("collections %v", got)
	}
	// Only a case twin exists: it is reused, no new collection.
	e2 := newEnv(t, fakeshop.Options{})
	_, v2 := singleProduct(t, e2)
	e2.shop.AddCollection("gifts", false)
	if a := e2.outbox(tagOp("t2", v2, `["Gifts"]`, tagsChanged, 810))["t2"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := e2.shop.CollectionCount(); n != 1 || e2.shop.Performed("collectionadd", "gifts") != 1 {
		t.Errorf("%d collections, adds %d: want the merchant's `gifts` reused", n, e2.shop.Performed("collectionadd", "gifts"))
	}
}

func TestSendTagNeverWritesSmartCollection(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	_, v := singleProduct(t, e)
	smart := e.shop.AddCollection("Sale", true)
	if a := e.outbox(tagOp("t1", v, `["Sale"]`, tagsChanged, 810))["t1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := e.shop.CollectionCount(); n != 2 {
		t.Errorf("%d collections, want smart + one new manual", n)
	}
	if e.shop.Performed("collectioncreate", "Sale") != 1 || e.shop.Performed("collectionadd", "Sale") != 1 {
		t.Errorf("want one manual collection created and joined")
	}
	for _, r := range e.shop.Requests() {
		if strings.HasPrefix(strings.TrimSpace(r.Query), "mutation") && strings.Contains(fmt.Sprint(r.Variables), smart) {
			t.Errorf("a mutation named the smart collection %s", smart)
		}
	}
}

func TestSendNeverRemovesMembership(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.AddManagedCollection("Old") // one the adapter made earlier (a tag since removed on the till)
	e.shop.SetCategory(p, "Mugs", "", "VIP", "Sale", "Old")
	before := []string{"VIP", "Sale", "Old"}
	w := e.shop.Writes()
	// The owner removed every tag: nothing leaves Shopify and nothing is written.
	if a := e.outbox(tagOp("t1", v, `[]`, `{"tags":{"was":["Old","Sale"],"at":"2026-10-23T00:00:00Z"}}`, 810))["t1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, before) || e.shop.Writes() != w {
		t.Errorf("collections %v writes %d -> %d, want %v and no write", got, w, e.shop.Writes(), before)
	}
	// A new tag is added; the others (VIP the merchant's, Old ours) stay.
	if a := e.outbox(tagOp("t2", v, `["New"]`, `{"tags":{"was":["Old"],"at":"2026-10-23T00:00:00Z"}}`, 810))["t2"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"VIP", "Sale", "Old", "New"}) {
		t.Errorf("collections %v, want [VIP Sale Old New]", got)
	}
	for _, title := range []string{"VIP", "Sale", "Old", "New"} {
		if n := e.shop.Performed("collectionremove", title); n != 0 {
			t.Errorf("%d removals from %s", n, title)
		}
	}
	for _, op := range reqOps(e) {
		if op == "CollectionRemoveProducts" {
			t.Errorf("a tag send sent CollectionRemoveProducts")
		}
	}
	if n := e.shop.CollectionCount(); n != 4 {
		t.Errorf("%d collections, want 4 (none deleted)", n)
	}
}

func TestSendKeepsUtMarkerTag(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.AddTag(p, "ut:c0a8f3d2-2b1e-4c55-9d6e-1a2b3c4d5e6f")
	e.shop.AddTag(p, "merchant-tag")
	want := e.shop.Tags(p)
	// "ut:x" is reserved (the identity marker): never a collection, never a product tag.
	if a := e.outbox(tagOp("t1", v, `["Sale","ut:x","  ","Summer   Sale"]`, `{"tags":{"was":[],"at":"2026-10-23T00:00:00Z"},"price":{"was":810,"at":"2026-10-23T00:00:00Z"}}`, 999))["t1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Tags(p); !reflect.DeepEqual(got, want) {
		t.Errorf("product tags %v, want them untouched %v", got, want)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Sale", "Summer Sale"}) {
		t.Errorf("collections %v, want [Sale, Summer Sale]", got)
	}
	if e.shop.Price(v) != "9.99" {
		t.Errorf("price %s: the price of the same op must be written", e.shop.Price(v))
	}
	for _, r := range e.shop.Requests() {
		var prod map[string]json.RawMessage
		_ = json.Unmarshal(r.Variables["product"], &prod)
		if _, ok := prod["tags"]; ok && strings.Contains(r.Query, "productUpdate") {
			t.Errorf("productUpdate carried a tags key: it would overwrite the merchant's tags")
		}
		if strings.Contains(r.Query, "tagsAdd") || strings.Contains(r.Query, "tagsRemove") {
			t.Errorf("a tag mutation was sent")
		}
	}
}

func TestSendTagsOnlyWithTheChangedKey(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	// An empty changed (a push_fields re-hash): no request at all.
	n := len(e.shop.Requests())
	if a := e.outbox(tagOp("t1", v, `["Sale"]`, `{}`, 810))["t1"]; a.Error != nil || len(e.shop.Requests()) != n {
		t.Errorf("an empty changed must cost no request: %+v, %d -> %d", a, n, len(e.shop.Requests()))
	}
	// No changed at all (an older cloud) and another field's change: no collection.
	e.outbox(tagOp("t2", v, `["Sale"]`, ``, 820), tagOp("t3", v, `["Sale"]`, `{"price":{"was":820,"at":"2026-10-23T00:00:00Z"}}`, 830))
	if got := e.shop.Collections(p); len(got) != 0 || e.shop.CollectionCount() != 0 {
		t.Errorf("collections %v: tags are written only with changed.tags", got)
	}
	// A malformed tags value never fails the op: the price still goes.
	if a := e.outbox(tagOp("t4", v, `"Sale"`, `{"tags":{"was":[],"at":"2026-10-23T00:00:00Z"},"price":{"was":830,"at":"2026-10-23T00:00:00Z"}}`, 840))["t4"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if e.shop.Price(v) != "8.40" || e.shop.CollectionCount() != 0 {
		t.Errorf("price %s collections %d, want 8.40 and 0", e.shop.Price(v), e.shop.CollectionCount())
	}
}

func TestSendCollectionUserErrorIsTerminalNotLoop(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.RefuseCollections(true) // a plan without collections
	a := e.outbox(tagOp("t1", v, `["Sale","Gifts"]`, tagsChanged, 810))["t1"]
	if a.Error == nil || a.Error.Code != "rejected_by_channel" || a.Error.Retryable {
		t.Fatalf("ack %+v, want rejected_by_channel, not retryable", a)
	}
	if n, _ := countLogs(e, "listing.tags_rejected"); n != 1 {
		t.Errorf("%d listing.tags_rejected logs, want 1", n)
	}
	// With another field written in the same op the op is acked: the price is there.
	a = e.outbox(tagOp("t2", v, `["Sale"]`, `{"tags":{"was":[],"at":"2026-10-23T00:00:00Z"},"price":{"was":810,"at":"2026-10-23T00:00:00Z"}}`, 850))["t2"]
	if a.Error != nil || e.shop.Price(v) != "8.50" {
		t.Errorf("ack %+v price %s, want success and 8.50", a, e.shop.Price(v))
	}
	if len(e.shop.Collections(p)) != 0 {
		t.Errorf("collections %v", e.shop.Collections(p))
	}
}

func TestSendRetryAfterTransientCollectionFailure(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.FailNext("CollectionAddProducts", 100)
	a := e.outbox(tagOp("t1", v, `["Sale"]`, tagsChanged, 810))["t1"]
	if a.Error == nil || !a.Error.Retryable {
		t.Fatalf("ack %+v, want a retryable error", a)
	}
	e.shop.FailNext("CollectionAddProducts", 0)
	if a := e.outbox(tagOp("t1", v, `["Sale"]`, tagsChanged, 810))["t1"]; a.Error != nil {
		t.Fatalf("retry: %+v", a)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Sale"}) || e.shop.CollectionCount() != 1 {
		t.Errorf("collections %v count %d, want [Sale] and ONE collection (the retry finds it)", got, e.shop.CollectionCount())
	}
}

func TestSendTwentyTagsIsSplitOverRetriesAndCapsAtTwenty(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	var tags, want []string
	for i := 0; i < 22; i++ { // two over the item limit of 20: dropped
		tags = append(tags, fmt.Sprintf("T%02d", i))
	}
	want = tags[:20]
	raw, _ := json.Marshal(tags)
	a := e.outbox(tagOp("t1", v, string(raw), tagsChanged, 810))["t1"]
	if a.Error == nil || a.Error.Code != "tags_pending" || !a.Error.Retryable {
		t.Fatalf("first ack %+v, want retryable tags_pending", a)
	}
	if n := len(e.shop.Collections(p)); n != 6 {
		t.Errorf("%d joined in the first ask, want the per-op cap 6", n)
	}
	runs := 1
	for ; runs < 6 && a.Error != nil; runs++ {
		a = e.outbox(tagOp("t1", v, string(raw), tagsChanged, 810))["t1"]
	}
	if a.Error != nil || runs != 4 {
		t.Fatalf("ack %+v after %d runs, want success on the 4th (6+6+6+2)", a, runs)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, want) {
		t.Errorf("collections %v, want %v", got, want)
	}
}

func TestCreateCarriesTagsAsCollectionsAndOnlyOurProductTag(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "x-tags", func(p map[string]any) { p["tags"] = []any{"Sale", "Mugs", "Gifts"} })
	a := e.outbox(op)["x-tags"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	pid := productIDOf(t, e, a.ExternalID)
	if got := e.shop.Collections(pid); !reflect.DeepEqual(got, []string{"Mugs", "Sale", "Gifts"}) {
		t.Errorf("collections %v, want [Mugs Sale Gifts] (the category's, then the tags; Mugs once)", got)
	}
	if got := e.shop.Tags(pid); !reflect.DeepEqual(got, []string{"ut:c0a8f3d2-2b1e-4c55-9d6e-1a2b3c4d5e6f", "ut:op:x-tags"}) {
		t.Errorf("product tags %v, want only our markers (item and operation)", got)
	}
}

// A category move leaves the collection this adapter made for the replaced type
// (ADR-0243), but never one the item still carries as a tag.
func TestCategoryMoveNeverLeavesACollectionThatIsStillATag(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Mugs", "", "Mugs")
	e.shop.AddManagedCollection("Mugs")
	body := fmt.Sprintf(`{"cloud_id":"c","external_id":%q,"name":"n","status":"active","category_path":["Cups"],"tags":["Mugs"],`+
		`"changed":{"category_path":{"was":["Mugs"],"at":%q}},`+
		`"variants":[{"external_id":%q,"cloud_id":"c","price_minor":810,"currency":"GBP","tax_included":true}]}`, v, earlier, v)
	a := e.outbox(channel.OutboxOp{ID: "m1", Kind: channel.OpListingUpsert, ExternalID: v, Payload: json.RawMessage(body)})["m1"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Mugs", "Cups"}) {
		t.Errorf("collections %v, want [Mugs Cups]: Mugs is still a tag of the item", got)
	}
	if n := e.shop.Performed("collectionremove", "Mugs"); n != 0 {
		t.Errorf("%d removals from Mugs, want 0", n)
	}
}

// Only the tags ADDED since the channel's last known set are joined: the cloud
// sends the item's FULL set on every upsert, with `changed.tags.was` = the set
// the channel is known to hold (tags that came in from the shop's own
// collections included). Joining the full set again would undo what the
// merchant did in Shopify since: a product that dropped out of the smart
// collection "Sale" would get a manual twin "Sale", and one the merchant took
// out of their own "VIP" would be put back, on any unrelated tag edit.
func TestSendJoinsOnlyTagsAddedSinceWas(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.AddCollection("Sale", true) // smart; the product is no longer in it
	e.shop.AddCollection("VIP", false) // the merchant's; they took the product out
	e.shop.SetCategory(p, "Mugs", "")
	changed := `{"tags":{"was":["sale","VIP"],"at":"2026-10-23T00:00:00Z"}}`
	if a := e.outbox(tagOp("t1", v, `["Sale","VIP","Vegan"]`, changed, 810))["t1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got, want := e.shop.Collections(p), []string{"Vegan"}; !reflect.DeepEqual(got, want) {
		t.Errorf("collections %v, want %v: only the added tag is joined", got, want)
	}
	if n := e.shop.Performed("collectioncreate", "Sale"); n != 0 {
		t.Errorf("%d manual twins of the smart collection Sale created, want 0", n)
	}
	if n := e.shop.Performed("collectionadd", "VIP"); n != 0 {
		t.Errorf("the product was put back into VIP %d times, want 0", n)
	}
	// An unreadable or absent `was` is no proof the channel holds anything: all
	// tags are joined, as before.
	if a := e.outbox(tagOp("t2", v, `["VIP"]`, `{"tags":{"was":"x"}}`, 810))["t2"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := e.shop.Performed("collectionadd", "VIP"); n != 1 {
		t.Errorf("VIP joined %d times with an unreadable was, want 1", n)
	}
}

// Shopify's collection search is index-lagged: a collection made a moment ago
// is not found by title yet. One outbox ask that gives the same new tag to
// several items must still make ONE collection, not one per item.
func TestSendSameNewTagToSeveralItemsInOneAskMakesOneCollection(t *testing.T) {
	e := newEnv(t, fakeshop.Options{CollectionSearchLag: true})
	p, v := singleProduct(t, e)
	p2, v2 := e.shop.AddProduct("Other", "O-1", "", "ACTIVE")
	e.shop.SetPrice(v2, "8.10")
	acks := e.outbox(tagOp("t1", v, `["Vegan"]`, tagsChanged, 810), tagOp("t2", v2, `["vegan"]`, tagsChanged, 810))
	if acks["t1"].Error != nil || acks["t2"].Error != nil {
		t.Fatalf("acks %+v", acks)
	}
	if n := e.shop.CollectionCount(); n != 1 {
		t.Errorf("%d collections, want 1: the second item joins the collection this ask just made", n)
	}
	if a, b := e.shop.Collections(p), e.shop.Collections(p2); !reflect.DeepEqual(a, []string{"Vegan"}) || !reflect.DeepEqual(b, []string{"Vegan"}) {
		t.Errorf("collections %v and %v, want [Vegan] for both", a, b)
	}
}
