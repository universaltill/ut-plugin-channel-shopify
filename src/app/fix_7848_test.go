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

// ut-docs#7848 fix round (tester D1/D5, reviewer #5 #6 #7 #11 #12). Expected
// values are named, never computed.

func galleryOp(id, variant, sha string, position int) channel.OutboxOp {
	op := imageOp(id, variant, sha, "image/png", urlFor(sha, position), "gallery")
	var m map[string]any
	_ = json.Unmarshal(op.Payload, &m)
	m["position"] = position
	op.Payload, _ = json.Marshal(m)
	return op
}

func TestGalleryImageNeverReplacesThePrimaryAndLandsAtItsPosition(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	// The primary goes through the normal op, then two gallery images are already there.
	if a := e.outbox(imageOp("g0", v, shaA, "image/png", urlFor(shaA, 1), ""))["g0"]; a.Error != nil {
		t.Fatalf("primary %+v", a)
	}
	e.shop.AddImage(p, "https://x.example/g1.png", "")
	e.shop.AddImage(p, "https://x.example/g2.png", "")
	primary := e.shop.Media(p)[0].ID
	a := e.outbox(galleryOp("g1", v, shaB, 2))["g1"]
	if a.Error != nil || a.ExternalID == "" {
		t.Fatalf("gallery ack %+v", a)
	}
	ms := e.shop.Media(p)
	if len(ms) != 4 || ms[0].ID != primary || ms[1].ID != a.ExternalID {
		t.Errorf("media %+v: want the primary %s first and the position-2 image second (index 1)", ms, primary)
	}
	if got := e.shop.ImageSHA(p); got != shaA {
		t.Errorf("stored primary sha %q, want %q untouched by a gallery image", got, shaA)
	}
}

func TestGalleryImageBeyondTheEndIsAppendedNotPrimary(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetImage(p, "https://x.example/merchant.png", "")
	merchant := e.shop.Media(p)[0].ID
	a := e.outbox(galleryOp("g2", v, shaB, 9))["g2"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	ms := e.shop.Media(p)
	if len(ms) != 2 || ms[0].ID != merchant || ms[1].ID != a.ExternalID {
		t.Errorf("media %+v: the merchant's primary %s must stay first, ours appended", ms, merchant)
	}
}

func TestGalleryPositionOutOfRangeIsInvalidPayload(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	_, v := singleProduct(t, e)
	for _, pos := range []int{0, 1, 11, -3} {
		id := fmt.Sprintf("gp%d", pos)
		a := e.outbox(galleryOp(id, v, shaB, pos))[id]
		if a.Error == nil || a.Error.Code != "invalid_payload" {
			t.Errorf("position %d: %+v, want invalid_payload", pos, a)
		}
	}
}

func TestCategoryWithMalformedWasNeverOverwritesAShopifyType(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Merchant type", "") // Shopify edited later; the cloud's `was` is garbage
	if a := e.outbox(catOp("m1", v, `["Cups"]`, `"not-an-array"`, earlier))["m1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.ProductType(p); got != "Merchant type" {
		t.Errorf("type %q: a malformed was must be treated as Shopify-later", got)
	}
}

func TestCategoryWithoutAChangeTimeNeverOverwritesOrMoves(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.AddManagedCollection("Shoes")
	e.shop.SetCategory(p, "Shoes", "", "Shoes")
	// changed.category_path.at empty = no proof UT changed last.
	if a := e.outbox(catOp("m2", v, `["Footwear"]`, `["Shoes"]`, ""))["m2"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.ProductType(p); got != "Shoes" {
		t.Errorf("type %q, want Shoes kept", got)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Shoes"}) {
		t.Errorf("collections %v, want [Shoes] untouched", got)
	}
}

func TestMoveNeverLeavesACollectionTheMerchantMade(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.AddCollection("Mugs", false) // merchant-made manual collection, no marker
	e.shop.SetCategory(p, "Mugs", "", "Mugs")
	if a := e.outbox(catOp("m3", v, `["Cups"]`, `["Mugs"]`, earlier))["m3"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Mugs", "Cups"}) {
		t.Errorf("collections %v, want [Mugs Cups]: the merchant's own collection stays", got)
	}
}

func TestMoveLeavesACollectionThePluginMadeAndMarked(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	if a := e.outbox(catOp("m4", v, `["Cups"]`, `[]`, earlier))["m4"]; a.Error != nil { // plugin creates Cups
		t.Fatalf("%+v", a)
	}
	if a := e.outbox(catOp("m5", v, `["Bowls"]`, `["Cups"]`, earlier))["m5"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Bowls"}) {
		t.Errorf("collections %v, want [Bowls]: the plugin-made Cups collection is left", got)
	}
}

func TestExactTitleCollectionIsFoundBeyondTheFirstPageOfFuzzyHits(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	for i := 1; i <= 60; i++ {
		e.shop.AddCollection(fmt.Sprintf("Mugs and more %d", i), false) // fuzzy hits ahead of the exact one
	}
	e.shop.AddCollection("Mugs", false)
	before := e.shop.CollectionCount() // 61
	if a := e.outbox(catOp("m6", v, `["Mugs"]`, `[]`, earlier))["m6"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.CollectionCount(); got != before {
		t.Errorf("%d collections, want %d: a twin was created", got, before)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Mugs"}) {
		t.Errorf("collections %v, want [Mugs]", got)
	}
}

func TestCreateWithMediaRefusedIsDeadLetteredAndALaterCreateMakesOneProduct(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	before := e.shop.ProductCount()
	e.shop.SetRefuseMedia(true)
	op := editedCreate(t, "single", "x-media", withExtras)
	a := e.outbox(op)["x-media"]
	if a.Error == nil || a.Error.Code != "rejected_by_channel" || a.Error.Retryable {
		t.Fatalf("ack %+v, want rejected_by_channel, not retryable", a)
	}
	if got := e.shop.ProductCount(); got != before {
		t.Errorf("%d products, want %d: a refused media create must leave none", got, before)
	}
	e.shop.SetRefuseMedia(false)
	if a := e.outbox(op)["x-media"]; a.Error != nil {
		t.Fatalf("second create %+v", a)
	}
	if got := e.shop.ProductCount(); got != before+1 {
		t.Errorf("%d products, want %d: exactly one", got, before+1)
	}
}
