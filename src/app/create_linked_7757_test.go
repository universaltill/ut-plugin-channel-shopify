//go:build !wasip1

package app_test

import (
	"testing"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// ut-docs#7757, third review R1: a create that finds the shop's own product by
// SKU links it. The ack must say so, or the cloud takes the product for one it
// made: while the shop starts from Shopify's stock, Shopify had 7 (3 in an old
// open order) and would be told the shelf's 10. All data is invented.
func TestACreateSaysWhetherItLinkedOrMadeTheProduct(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	_, vid := e.shop.AddProduct("Merchant's mug", "MUG-1", "", "ACTIVE")
	op := createFixture(t, "single")
	a := e.outbox(op)[op.ID]
	if a.Error != nil || a.ExternalID != vid || a.Linked == nil || !*a.Linked {
		t.Fatalf("linked by SKU: %+v (linked %v), want the shop's variant and linked true", a, a.Linked)
	}
	e = newEnv(t, fakeshop.Options{})
	op = createFixture(t, "single")
	a = e.outbox(op)[op.ID]
	if a.Error != nil || a.ExternalID == "" || a.Linked == nil || *a.Linked {
		t.Fatalf("made: %+v (linked %v), want a new variant and linked false", a, a.Linked)
	}
}
