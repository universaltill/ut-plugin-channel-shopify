//go:build !wasip1

package app_test

import (
	"encoding/json"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
	app "github.com/universaltill/ut-plugin-channel-shopify/src/app"
)

// ut-docs#7757, second review (low and test gaps). All data is invented.

// Shopify's count stops at the limit and says AT_LEAST: that is a lower
// bound, never an exact number (CountPrecision). The host must not take it
// for "exactly this many".
func TestACappedCountIsALowerBound(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(app.MaxOpenCount)
	a := e.tickWith(map[string]any{"since": at(100000), "count_open": true})
	if a.OpenOrders == nil || a.OpenOrders.Count != app.MaxOpenCount || !a.OpenOrders.More {
		t.Fatalf("open orders %+v, want %d and more (at least)", a.OpenOrders, app.MaxOpenCount)
	}
}

// A tick that stops at its budget says that orders are left, so the host asks
// again at its next pass instead of after 15 minutes.
func TestATickStoppedByItsBudgetSaysMore(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(1)
	var extra string
	for _, o := range e.shop.Orders() {
		extra = o.ID
	}
	withLines(e, "gid://shopify/Order/5001", 40)
	withLines(e, extra, 60)
	a := e.tickWith(map[string]any{"since": at(0)})
	if _, ok := logged(e, "orders.budget_reached"); !ok {
		t.Fatal("setup: the tick did not reach its budget")
	}
	if !a.More {
		t.Fatalf("%+v: stopped by the budget, yet no more", a)
	}
}

// The first order of an ask always fits in the ask's cap, so a catch-up never
// stops at the same order for ever: the next ask would stop there again.
func TestTheFirstOrderOfAnAskAlwaysFits(t *testing.T) {
	if app.FirstOrderCost > app.AskCostCap {
		t.Fatalf("the first order can cost %d points, the cap is %d: a long order would stop every ask at itself", app.FirstOrderCost, app.AskCostCap)
	}
}

// Only an uninstall carries the channel's time. An order event with the header
// gets none: the host dates nothing else by it.
func TestOnlyAnUninstallCarriesWhenItHappened(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	h := map[string]string{"X-Shopify-Shop-Domain": e.shop.Account(), "X-Shopify-Topic": "orders/updated", "X-Shopify-Webhook-Id": "wh-2",
		"X-Shopify-Triggered-At": "2026-12-01T10:00:00Z"}
	var got channel.WebhookResult
	if err := json.Unmarshal(e.ask(channel.AskWebhook, channel.WebhookInput{Headers: h, Body: []byte(`{"id":5001,"admin_graphql_api_id":"gid://shopify/Order/5001","updated_at":"2026-12-01T10:00:00Z"}`)}), &got); err != nil {
		t.Fatal(err)
	}
	if got.OccurredAt != "" {
		t.Fatalf("%+v: an order event carries occurred_at", got)
	}
}
