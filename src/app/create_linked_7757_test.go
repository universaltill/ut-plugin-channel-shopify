//go:build !wasip1

package app_test

import (
	"strings"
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

// review round 4 M1: a product this cloud made in an earlier connection (its
// tag is still at the shop, the cloud's listing was erased) is the shop's
// product now: a new create links it (linked true) and writes nothing to it.
// Only the create that made it, or an earlier attempt of the same item the
// cloud names, resumes it. All data is invented.
func TestAProductOfAnEarlierLifeIsLinkedNotResumed(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := createFixture(t, "single")
	first := e.outbox(op)[op.ID]
	if first.Error != nil || first.Linked == nil || *first.Linked {
		t.Fatalf("first create %+v", first)
	}
	before := e.shop.Writes()
	later := createFixture(t, "single")
	later.ID = "op-of-a-later-life"
	a := e.outbox(later)[later.ID]
	if a.Error != nil || a.ExternalID != first.ExternalID || a.Linked == nil || !*a.Linked {
		t.Fatalf("later life %+v (linked %v), want the same variant, linked true", a, a.Linked)
	}
	if e.shop.Writes() != before || e.shop.Creates() != 1 {
		t.Fatalf("a linked product was written (writes %d -> %d, creates %d)", before, e.shop.Writes(), e.shop.Creates())
	}
}

// An earlier attempt of the same item that the cloud names (an op superseded
// after its answer was lost) is resumed: it is ours.
func TestAnEarlierAttemptTheCloudNamesIsResumed(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.LoseAnswer("ProductCreate", 1)
	op := createFixture(t, "single")
	if a := e.outbox(op)[op.ID]; a.Error == nil || !a.Error.Retryable {
		t.Fatalf("first %+v", a)
	}
	next := createFixture(t, "single")
	next.ID = "op-superseding"
	next.Payload = []byte(strings.Replace(string(next.Payload), `{`, `{"attempts":["`+op.ID+`"],`, 1))
	a := e.outbox(next)[next.ID]
	if a.Error != nil || a.Linked == nil || *a.Linked || e.shop.Creates() != 1 {
		t.Fatalf("named attempt %+v (linked %v) creates %d, want a resume", a, a.Linked, e.shop.Creates())
	}
}

// review round 4 (low): a host that does not list linked refuses an ack that
// carries it (-4), which would block the queue: the plugin leaves it out.
func TestAnOlderHostGetsNoLinked(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := createFixture(t, "single")
	a := e.outboxOlderHost(op)[op.ID]
	if a.Error != nil || a.ExternalID == "" || a.Linked != nil {
		t.Fatalf("older host: %+v (linked %v), want no linked", a, a.Linked)
	}
}

// review round 5: the same rule on the SKU search, when Shopify's tag index has
// not caught up: a product of an earlier connection found by its SKU, still
// carrying our item tag, is linked, not resumed. All data is invented.
func TestAnEarlierLifeFoundBySKUIsLinkedNotResumed(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := createFixture(t, "single")
	first := e.outbox(op)[op.ID]
	if first.Error != nil {
		t.Fatalf("first create %+v", first)
	}
	before := e.shop.Writes()
	e.shop.HideFromSearch(e.shop.ProductOfVariant(first.ExternalID), 1)
	later := createFixture(t, "single")
	later.ID = "op-of-a-later-life"
	a := e.outbox(later)[later.ID]
	if a.Error != nil || a.ExternalID != first.ExternalID || a.Linked == nil || !*a.Linked {
		t.Fatalf("found by SKU %+v (linked %v), want the same variant, linked true", a, a.Linked)
	}
	if e.shop.Writes() != before || e.shop.Creates() != 1 {
		t.Fatalf("a linked product was written (writes %d -> %d, creates %d)", before, e.shop.Writes(), e.shop.Creates())
	}
}

// The named attempt's product found by its SKU (the tag index lags) is still
// resumed: the op-tag check lets our own attempt through.
func TestANamedAttemptFoundBySKUIsResumed(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := createFixture(t, "single")
	if a := e.outbox(op)[op.ID]; a.Error != nil {
		t.Fatalf("first %+v", a) // its answer never reached the cloud, which names it below
	}
	ids := e.shop.ProductsWithTag("ut:op:" + op.ID)
	if len(ids) != 1 {
		t.Fatalf("setup: products %v", ids)
	}
	e.shop.HideFromSearch(ids[0], 1)
	next := createFixture(t, "single")
	next.ID = "op-superseding"
	next.Payload = []byte(strings.Replace(string(next.Payload), `{`, `{"attempts":["`+op.ID+`"],`, 1))
	a := e.outbox(next)[next.ID]
	if a.Error != nil || a.Linked == nil || *a.Linked || e.shop.Creates() != 1 {
		t.Fatalf("named attempt by SKU %+v (linked %v) creates %d, want a resume", a, a.Linked, e.shop.Creates())
	}
}
