//go:build !wasip1

package app_test

import (
	"reflect"
	"testing"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// ut-docs#7848 fix round 2 (reviewer M4/M5/S3, tester W1). Expected values are named.

func TestCreateStockIsWrittenAtTheMappedLocationNotTheDefault(t *testing.T) {
	e := newEnv(t, fakeshop.Options{Locations: 2})
	second := e.shop.Locations()[1]
	op := editedCreate(t, "single", "loc-1", func(p map[string]any) {
		v := variantsOf(p)[0].(map[string]any)
		v["stock"], v["stock_location"] = 7, second
	})
	a := e.outbox(op)["loc-1"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Stock(a.ExternalID, second); got != 7 {
		t.Errorf("stock at the mapped location %d, want 7", got)
	}
	if got := e.shop.Stock(a.ExternalID, e.shop.Locations()[0]); got == 7 {
		t.Errorf("stock also written at the default location: double stock")
	}
}

func TestCreateWithAMalformedStockLocationIsInvalidPayloadWithNoRequest(t *testing.T) {
	e := newEnv(t, fakeshop.Options{Locations: 2})
	op := editedCreate(t, "single", "loc-2", func(p map[string]any) {
		v := variantsOf(p)[0].(map[string]any)
		v["stock"], v["stock_location"] = 7, "not-a-gid"
	})
	a := e.outbox(op)["loc-2"]
	if a.Error == nil || a.Error.Code != "invalid_payload" || a.Error.Retryable || len(e.shop.Requests()) != 0 {
		t.Errorf("ack %+v, %d requests", a, len(e.shop.Requests()))
	}
}

func TestCategoryMoveRetryAfterARetryableCollectionFailureStillCompletes(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Mugs", "", "Mugs")
	e.shop.SetCategory(e.shop.ProductIDs()[3], "Mugs", "", "Mugs") // a second member: a move, not a rename (ut-docs#7848)
	e.shop.AddManagedCollection("Mugs")
	e.shop.FailNext("CollectionAddProducts", 1)
	first := e.outbox(catOp("r1", v, `["Cups"]`, `["Mugs"]`, earlier))["r1"]
	if first.Error == nil || !first.Error.Retryable {
		t.Fatalf("first ack %+v, want a retryable failure", first)
	}
	if got := e.shop.ProductType(p); got != "Cups" {
		t.Fatalf("type %q after the first try, want Cups already written", got)
	}
	second := e.outbox(catOp("r2", v, `["Cups"]`, `["Mugs"]`, earlier))["r2"]
	if second.Error != nil {
		t.Fatalf("retry %+v", second)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Cups"}) {
		t.Errorf("collections %v, want [Cups]: joined the new one and left the managed old one", got)
	}
}

func TestGalleryRetryDoesNotAddATwin(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetImage(p, "https://x.example/m.png", "")
	first := e.outbox(galleryOp("t1", v, shaB, 2))["t1"]
	again := e.outbox(galleryOp("t2", v, shaB, 2))["t2"]
	if first.Error != nil || again.Error != nil {
		t.Fatalf("acks %+v %+v", first, again)
	}
	if n := len(e.shop.Media(p)); n != 2 {
		t.Errorf("%d media, want 2 (the primary and ONE gallery image)", n)
	}
	if again.ExternalID != first.ExternalID {
		t.Errorf("repeat acked %q, want the first media %q", again.ExternalID, first.ExternalID)
	}
}

func TestGalleryImageWithAnAltAlreadyOnTheProductIsNotAddedAgain(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetImage(p, "https://x.example/m.png", "")
	e.shop.AddImage(p, "https://shopify.example/cdn/side.png", "side view") // made by a send whose answer was lost
	want := e.shop.Media(p)[1].ID
	op := galleryOp("t3", v, shaB, 2)
	op.Payload = []byte(string(op.Payload[:len(op.Payload)-1]) + `,"alt":"side view"}`)
	a := e.outbox(op)["t3"]
	if a.Error != nil || a.ExternalID != want {
		t.Errorf("ack %+v, want the existing media %s", a, want)
	}
	if n := len(e.shop.Media(p)); n != 2 {
		t.Errorf("%d media, want 2", n)
	}
}
