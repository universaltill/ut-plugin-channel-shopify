//go:build !wasip1

package app_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// ut-docs#7848, ADR-0243 decision 2: with category_path in `changed` the item's
// category change (last writer) overwrites productType and moves the product to
// the new leaf's MANUAL collection. Without it the old fill-only rule stays.

func catOp(id, variant, path, wasPath, at string) channel.OutboxOp {
	body := fmt.Sprintf(`{"cloud_id":"c","external_id":%q,"name":"n","status":"active","category_path":%s,"changed":{"category_path":{"was":%s,"at":%q}},`+
		`"variants":[{"external_id":%q,"cloud_id":"c","price_minor":810,"currency":"GBP","tax_included":true}]}`, variant, path, wasPath, at, variant)
	return channel.OutboxOp{ID: id, Kind: channel.OpListingUpsert, ExternalID: variant, Payload: json.RawMessage(body)}
}

func TestCategoryChangeOverwritesTypeAndMovesToTheNewCollection(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Mugs", "", "Mugs", "Gifts")
	e.shop.SetCategory(e.shop.ProductIDs()[3], "Mugs", "", "Mugs") // a second member: a move, not a rename (ut-docs#7848)
	e.shop.AddManagedCollection("Mugs")                            // one the plugin made: the move may leave it
	a := e.outbox(catOp("k1", v, `["Kitchen","Cups"]`, `["Kitchen","Mugs"]`, earlier))["k1"]
	if a.Error != nil || a.ExternalID != v {
		t.Fatalf("ack %+v", a)
	}
	if got := e.shop.ProductType(p); got != "Cups" {
		t.Errorf("product type %q, want Cups (overwritten)", got)
	}
	// Left the manual collection of the replaced type; the merchant's other one stays; joined the new leaf's.
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Gifts", "Cups"}) {
		t.Errorf("collections %v, want [Gifts Cups]", got)
	}
	// Collections are never deleted.
	if n := e.shop.CollectionCount(); n < 3 {
		t.Errorf("%d collections: one was lost", n)
	}
}

func TestCategoryChangeNeverLeavesASmartCollectionNorClearsOnAnEmptyPath(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.AddCollection("Mugs", true) // smart: rule-based, the product is "in" it by rule
	e.shop.SetCategory(p, "Mugs", "", "Mugs")
	if a := e.outbox(catOp("k2", v, `["Cups"]`, `["Mugs"]`, earlier))["k2"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Mugs", "Cups"}) {
		t.Errorf("collections %v: a smart collection must be kept", got)
	}
	w := e.shop.Writes()
	if a := e.outbox(catOp("k3", v, `[]`, `["Cups"]`, earlier))["k3"]; a.Error != nil || e.shop.Writes() != w {
		t.Errorf("an empty path must write nothing: %+v writes %d -> %d", a, w, e.shop.Writes())
	}
	if e.shop.ProductType(p) != "Cups" {
		t.Errorf("type %q", e.shop.ProductType(p))
	}
}

func TestCategoryChangeIsSkippedWhenShopifyWasEditedLater(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Merchant type", "") // edited in Shopify after the item's change at "earlier"
	if a := e.outbox(catOp("k4", v, `["Cups"]`, `["Mugs"]`, earlier))["k4"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.ProductType(p); got != "Merchant type" {
		t.Errorf("type %q: Shopify's later edit must stand", got)
	}
	if len(e.shop.Collections(p)) != 0 {
		t.Errorf("collections %v", e.shop.Collections(p))
	}
}

func TestCategoryChangeRepeatedIsANoOpAndWithoutChangedKeyStaysFillOnly(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	if a := e.outbox(catOp("k5", v, `["Cups"]`, `[]`, earlier))["k5"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	w := e.shop.Writes()
	if a := e.outbox(catOp("k6", v, `["Cups"]`, `[]`, earlier))["k6"]; a.Error != nil || e.shop.Writes() != w {
		t.Errorf("a repeat wrote: %+v writes %d -> %d", a, w, e.shop.Writes())
	}
	// An op with a path and NO category_path in changed (older cloud) never overwrites an existing type.
	if a := e.outbox(upsertWithCategory("k7", v, `["Other"]`))["k7"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.ProductType(p); got != "Cups" {
		t.Errorf("type %q: legacy ops stay fill-only", got)
	}
}

func TestCollectionRefusedDoesNotUndoTheTypeWrite(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.RefuseCollections(true)
	a := e.outbox(catOp("k8", v, `["Cups"]`, `[]`, earlier))["k8"]
	if a.Error != nil || e.shop.ProductType(p) != "Cups" {
		t.Errorf("ack %+v type %q", a, e.shop.ProductType(p))
	}
}
