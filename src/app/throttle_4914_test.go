//go:build !wasip1

package app_test

import (
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// ut-docs#4914: after each answer the adapter tells the host the bucket Shopify
// reported (extensions.cost.throttleStatus), so the host can wait before it
// sends instead of burning retries on THROTTLED.
func TestEveryRequestAfterTheFirstReportsShopifysBucket(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(4)
	e.shop.SetBucket(2000, 1234.9, 100)
	e.tick()
	seen := e.em.Seen()
	if len(seen) < 2 {
		t.Fatalf("only %d requests: the test needs a second one", len(seen))
	}
	if seen[0].Throttle != nil {
		t.Errorf("the first request of a run reported %+v: nothing was answered yet", *seen[0].Throttle)
	}
	for i, s := range seen[1:] {
		if s.Throttle == nil || *s.Throttle != (channel.Throttle{Available: 1234, Maximum: 2000, RestoreRate: 100}) {
			t.Fatalf("request %d reported %+v, want the bucket of the answer before it", i+1, s.Throttle)
		}
		if s.CostHint <= 0 {
			t.Errorf("request %d has no cost hint: the host cannot pace it", i+1)
		}
	}
}

// A bucket read in an earlier ask is old: reporting it would make the host wait
// for points that came back long ago.
func TestTheBucketIsNotCarriedIntoTheNextAsk(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.SetBucket(2000, 0, 100)
	e.tick()
	n := len(e.em.Seen())
	e.tick()
	if s := e.em.Seen()[n]; s.Throttle != nil {
		t.Fatalf("the first request of the next ask reported the old bucket %+v", *s.Throttle)
	}
}

func TestAnAnswerWithoutABucketIsNotReported(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddOrders(4)
	e.shop.SetBucket(0, 0, 0)
	e.tick()
	for i, s := range e.em.Seen() {
		if s.Throttle != nil {
			t.Fatalf("request %d reported %+v: Shopify named no bucket", i, *s.Throttle)
		}
	}
}
