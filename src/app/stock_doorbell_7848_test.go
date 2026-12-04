//go:build !wasip1

package app_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// ut-docs#7848, ADR-0243 decision 4 (plugin side): inventory_levels/update is a
// doorbell for ONE inventory item; the fetch re-reads that item's levels and
// submits the same stock_observed records the tick sweep makes.

func TestInventoryWebhookIsProductChangedWithTheInventoryItemGID(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	v := e.shop.VariantIDs(1)[0]
	item := e.shop.ItemID(v)
	num := strings.TrimPrefix(item, "gid://shopify/InventoryItem/")
	body := []byte(fmt.Sprintf(`{"inventory_item_id":%s,"location_id":7001,"available":3,"updated_at":"2026-12-04T00:00:00Z"}`, num))
	got, err := e.productWebhook("inventory_levels/update", "wh-inv", body)
	if err != nil || got.Event != channel.EventProductChanged || len(got.ResourceIDs) != 1 || got.ResourceIDs[0] != item {
		t.Fatalf("%v %+v, want product_changed with %s", err, got, item)
	}
	for name, b := range map[string]string{"empty": `{}`, "string": `{"inventory_item_id":"1 or 2"}`, "float": `{"inventory_item_id":1.5}`, "zero lead": `{"inventory_item_id":012}`} {
		if _, err := e.productWebhook("inventory_levels/update", "wh-bad", []byte(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestFetchOfAnInventoryItemSubmitsTheSameObservationAsTheSweep(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	v, loc := e.shop.VariantIDs(1)[0], e.shop.Locations()[0]
	e.shop.SetStock(v, loc, 41)
	item := e.shop.ItemID(v)
	r := e.em.Ask(channel.AskFetch, channel.FetchInput{Event: channel.EventProductChanged, ResourceIDs: []string{item}})
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	var out map[string]any
	_ = json.Unmarshal(r.Answer, &out)
	recs := e.stockRecords()
	if len(recs) != 1 || recs[0].Variant != v || recs[0].Location != loc || recs[0].Available != 41 || recs[0].ExternalID != v+"@"+loc {
		t.Fatalf("records %+v, want one: %s at %s available 41", recs, v, loc)
	}
	if out["stock"] != float64(1) {
		t.Errorf("answer %v, want stock 1", out)
	}
	// The sweep's record for the same level is byte-identical (same identity and version).
	e.em.Host.Submitted = nil
	e.stockPass()
	for _, s := range e.stockRecords() {
		if s.Variant == v && (s.ExternalID != recs[0].ExternalID || s.ExternalVersion != recs[0].ExternalVersion) {
			t.Errorf("sweep %+v differs from doorbell %+v", s, recs[0])
		}
	}
}

func TestFetchOfAnUntrackedOrUnknownInventoryItemSubmitsNothing(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	v := e.shop.VariantIDs(1)[0]
	e.shop.SetTracked(v, false)
	for _, id := range []string{e.shop.ItemID(v), "gid://shopify/InventoryItem/99999999"} {
		if r := e.em.Ask(channel.AskFetch, channel.FetchInput{ResourceIDs: []string{id}}); r.Err != nil {
			t.Fatal(r.Err)
		}
	}
	if n := len(e.stockRecords()); n != 0 {
		t.Errorf("%d records", n)
	}
}

func TestRegisterCreatesTheInventoryTopicWithItsOwnIncludeFields(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	got, err := e.register(cb, []string{"inventory_levels/update"}, channel.WebhookModeEnsure)
	if err != nil || got.Topics["inventory_levels/update"].State != channel.TopicRegistered {
		t.Fatalf("%v %+v", err, got)
	}
	subs := e.shop.Subscriptions()
	if len(subs) != 1 || subs[0].Topic != "INVENTORY_LEVELS_UPDATE" || strings.Join(subs[0].IncludeFields, ",") != "inventory_item_id,location_id,updated_at" {
		t.Errorf("subscriptions %+v", subs)
	}
}
