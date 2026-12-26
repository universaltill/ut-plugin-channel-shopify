//go:build !wasip1

package app_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

type tickAnswer struct {
	Orders     int  `json:"orders"`
	More       bool `json:"more"`
	OpenOrders *struct {
		Count int64 `json:"count"`
		More  bool  `json:"more"`
	} `json:"open_orders"`
}

func (e *env) tickWith(in map[string]any) tickAnswer {
	e.t.Helper()
	var a tickAnswer
	if err := json.Unmarshal(e.ask(channel.AskTick, in), &a); err != nil {
		e.t.Fatal(err)
	}
	return a
}

func at(h int) string { return fakeshop.Base.Add(time.Duration(h) * time.Hour).Format(time.RFC3339) }

// ut-docs#7757 H3: a shop with years of orders is read from the moment it
// connected. Walking the history oldest first, a new order would wait days for
// the poll that is meant to be the backstop of a lost webhook.
func TestTheFirstSweepStartsAtTheConnectTime(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(60)
	e.shop.AddOrders(1) // the newest: the only one placed after the connect
	from := at(10 + 63) // three seeded orders, then 60
	a := e.tickWith(map[string]any{"since": from})
	if a.Orders != 1 || len(e.orders()) != 1 || e.orders()[0].PlacedAt < from {
		t.Fatalf("the first tick submitted %d orders (%+v), want the one placed after the connect", a.Orders, e.orders())
	}
	if a.More {
		t.Error("the sweep is complete, yet the answer says more is left")
	}
}

// An old order that is shipped after the connect is updated, not new: it stays
// at the channel and must not use the budget of the new ones.
func TestAnOldOrderUpdatedAfterTheConnectIsNotRead(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	from := at(40)
	e.shop.CancelOrder("gid://shopify/Order/5003") // updated 48 hours after Base
	if a := e.tickWith(map[string]any{"since": from}); a.Orders != 0 {
		t.Fatalf("%d orders read, want 0: %+v", a.Orders, e.orders())
	}
}

// A sweep half read under another start is not continued: its page cursor
// belongs to another query. The start is kept for the pull after a lost stock
// write, which has no tick input.
func TestTheStartIsKeptAndANewOneBeginsANewSweep(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(8)
	e.tickWith(nil) // no start named: four orders of the history, page cursor kept
	if len(e.em.Host.Cursors["orders.after"]) == 0 {
		t.Fatal("the test needs a half-read sweep")
	}
	from := at(10 + 9)
	if a := e.tickWith(map[string]any{"since": from}); a.Orders != 2 || a.More {
		t.Fatalf("%+v, want the two orders placed since the start", a)
	}
	if got := string(e.em.Host.Cursors["orders.from"]); got != from {
		t.Errorf("start kept as %q, want %q", got, from)
	}
}

// A busy shop: the answer says that the budget ended before the orders did, so
// the host asks again soon instead of in 15 minutes.
func TestATickSaysWhenOrdersAreLeft(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(9)
	from := at(10 + 3)
	in := map[string]any{"since": from}
	n, ticks := 0, 0
	for more := true; more; ticks++ {
		a := e.tickWith(in)
		n, more = n+a.Orders, a.More
		if ticks > 10 {
			t.Fatal("the sweep never finished")
		}
	}
	if n != 9 || ticks != 3 {
		t.Fatalf("%d orders in %d ticks, want 9 in 3 (four a tick)", n, ticks)
	}
}

// ut-docs#7757 H1: the host asks once the shop is connected how many orders
// placed before that are still to be shipped.
func TestTheTickCountsTheOldOrdersThatAreStillOpen(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(5)
	e.shop.CancelOrder("gid://shopify/Order/5103")
	writes := e.shop.Writes()
	want := map[string]any{"since": at(200), "count_open": true}
	a := e.tickWith(want)
	if a.OpenOrders == nil || a.OpenOrders.More || a.OpenOrders.Count < 4 {
		t.Fatalf("open orders %+v, want an exact count of at least the four added and not cancelled", a.OpenOrders)
	}
	before := a.OpenOrders.Count
	e.shop.CancelOrder("gid://shopify/Order/5104")
	if a := e.tickWith(want); a.OpenOrders == nil || a.OpenOrders.Count != before-1 {
		t.Fatalf("open orders %+v after one more was closed, want %d", a.OpenOrders, before-1)
	}
	if a := e.tickWith(map[string]any{"since": at(200)}); a.OpenOrders != nil {
		t.Errorf("counted without being asked: %+v", a.OpenOrders)
	}
	if e.shop.Writes() != writes {
		t.Error("counting wrote to the shop")
	}
}

// A count Shopify refuses is left out (the host then says "not known"); it is
// never reported as zero, and the orders are still read.
func TestARefusedCountIsNotZero(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(1)
	e.shop.FailAfter("OpenOrders", 0)
	a := e.tickWith(map[string]any{"since": at(0), "count_open": true})
	if a.OpenOrders != nil {
		t.Fatalf("a failed count was reported as %+v", a.OpenOrders)
	}
	if a.Orders == 0 {
		t.Error("the orders were not read because the count failed")
	}
}

// ut-docs#7757 M4: a location switched off in Shopify is named as such; the
// default of locations() leaves it out, and the shop would see it vanish.
func TestAnInactiveLocationIsListedAsInactive(t *testing.T) {
	e := newEnv(t, fakeshop.Options{Locations: 2})
	e.shop.SetLocationActive(2, false)
	var got channel.ConnectTestResult
	if err := json.Unmarshal(e.ask(channel.AskConnectTest, struct{}{}), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.LocationList) != 2 || !got.LocationList[0].Active || got.LocationList[1].Active {
		t.Fatalf("locations %+v, want the second one listed and inactive", got.LocationList)
	}
	// The stock sweep still leaves it alone: nothing can be sold from it.
	e.tick()
	for _, s := range e.em.Seen() {
		if strings.Contains(string(s.Body), `"Levels"`) && strings.Contains(string(s.Body), got.LocationList[1].ID) {
			t.Error("the stock of an inactive location was read")
		}
	}
}

// The time Shopify triggered an uninstall goes to the host, which ignores one
// that belongs to an earlier life of a shop that has connected again.
func TestAnUninstallCarriesWhenItHappened(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	for in, want := range map[string]string{
		"2026-12-01T10:00:00.123456789Z": "2026-12-01T10:00:00.123456789Z",
		"":                               "",
		"yesterday":                      "",
		"2026-12-01T10:00:00+02:00":      "",
	} {
		h := map[string]string{"X-Shopify-Shop-Domain": e.shop.Account(), "X-Shopify-Topic": "app/uninstalled", "X-Shopify-Webhook-Id": "wh-1"}
		if in != "" {
			h["X-Shopify-Triggered-At"] = in
		}
		var got channel.WebhookResult
		if err := json.Unmarshal(e.ask(channel.AskWebhook, channel.WebhookInput{Headers: h, Body: []byte(`{"id":1}`)}), &got); err != nil {
			t.Fatal(err)
		}
		if got.Event != channel.EventUninstalled || got.OccurredAt != want {
			t.Errorf("triggered %q: %+v, want occurred_at %q", in, got, want)
		}
	}
}
