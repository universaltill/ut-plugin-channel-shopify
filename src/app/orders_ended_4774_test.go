//go:build !wasip1

package app_test

import (
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// ut-docs#4774: what the merchant does in Shopify's admin (cancel, refund with
// or without restock) comes back through the order doorbell as the order's
// whole state, so a second or late delivery of the same webhook says the same.
func TestACancelOrRefundMadeInShopifyIsReadThroughTheDoorbell(t *testing.T) {
	const id = "gid://shopify/Order/5003"
	read := func(e *env) order {
		t.Helper()
		e.ask(channel.AskFetch, channel.FetchInput{ResourceIDs: []string{id}})
		all := e.orders()
		if len(all) == 0 || all[len(all)-1].ExternalID != id {
			t.Fatalf("the order was not submitted: %+v", all)
		}
		return all[len(all)-1]
	}
	for _, c := range []struct {
		name                string
		do                  func(*fakeshop.Shop)
		status              string
		refunded, restocked int64
	}{
		{"cancelled", func(s *fakeshop.Shop) { s.RefundLine(id, 0, 1, "CANCEL"); s.CancelOrder(id) }, "cancelled", 1, 1},
		{"refund with restock", func(s *fakeshop.Shop) { s.RefundLine(id, 0, 1, "RETURN") }, "partially_refunded", 1, 1},
		{"refund without restock", func(s *fakeshop.Shop) { s.RefundLine(id, 0, 1, "NO_RESTOCK") }, "partially_refunded", 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, fakeshop.Options{})
			before := read(e)
			if before.Status != "new" {
				t.Fatalf("the fixture order is %q, want new", before.Status)
			}
			c.do(e.shop)
			writes := e.shop.Writes()
			first, second := read(e), read(e)
			l := first.Lines[0]
			if first.Status != c.status || l.RefundedQuantity != c.refunded || l.RestockedQuantity != c.restocked || l.Qty != before.Lines[0].Qty {
				t.Errorf("status %q, line %+v", first.Status, l)
			}
			if first.ExternalVersion != second.ExternalVersion || first.RefundTotalMinor != second.RefundTotalMinor || second.Lines[0] != l || second.Status != first.Status {
				t.Errorf("the second delivery differs: %+v and %+v", first, second)
			}
			if e.shop.Writes() != writes {
				t.Error("reading an order wrote to the shop")
			}
		})
	}
}
