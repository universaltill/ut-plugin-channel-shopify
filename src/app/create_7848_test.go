//go:build !wasip1

package app_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// ut-docs#7848, ADR-0243 decision 3: a create carries stock, images and the
// category's manual collection. Expected values are named, not computed.

func withExtras(p map[string]any) {
	p["images"] = []any{
		map[string]any{"sha256": shaA, "content_type": "image/png", "fetch_url": "https://cloud.example/i/a?sig=1", "alt": "front"},
		map[string]any{"sha256": shaB, "content_type": "image/jpeg", "fetch_url": "https://cloud.example/i/b?sig=2"},
	}
	variantsOf(p)[0].(map[string]any)["stock"] = 7
}

func TestCreateCarriesStockImagesAndCollection(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "x-1", withExtras)
	a := e.outbox(op)["x-1"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	pid := productIDOf(t, e, a.ExternalID)
	if got := e.shop.Stock(a.ExternalID, e.shop.Locations()[0]); got != 7 {
		t.Errorf("stock %d, want 7", got)
	}
	ms := e.shop.Media(pid)
	if len(ms) != 2 || ms[0].Source != "https://cloud.example/i/a?sig=1" || ms[0].Alt != "front" || ms[1].Source != "https://cloud.example/i/b?sig=2" {
		t.Errorf("media %+v, want the primary first then the second", ms)
	}
	if got := e.shop.ImageSHA(pid); got != shaA {
		t.Errorf("image sha %q, want the primary's %q so a later image.upsert is a skip", got, shaA)
	}
	if got := e.shop.Collections(pid); !reflect.DeepEqual(got, []string{"Mugs"}) {
		t.Errorf("collections %v, want [Mugs]", got)
	}
	if pt := e.shop.ProductType(pid); pt != "Mugs" {
		t.Errorf("product type %q", pt)
	}
}

func TestCreateReusesAnExistingManualCollectionAndNeverASmartOne(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddCollection("Mugs", true) // a smart collection with the same title: never written
	manual := e.shop.AddCollection("mugs", false)
	op := editedCreate(t, "single", "x-2", func(p map[string]any) {})
	a := e.outbox(op)["x-2"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := e.shop.CollectionCount(); n != 2 {
		t.Errorf("%d collections, want the 2 that existed (the manual one is reused)", n)
	}
	if e.shop.Performed("collectionadd", "mugs") != 1 {
		t.Errorf("the manual collection %s did not get the product", manual)
	}
}

func TestCreateWithOnlyASmartCollectionOfThatTitleMakesAManualOne(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddCollection("Mugs", true)
	op := editedCreate(t, "single", "x-3", func(p map[string]any) {})
	if a := e.outbox(op)["x-3"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := e.shop.CollectionCount(); n != 2 {
		t.Errorf("%d collections, want smart + the new manual one", n)
	}
}

func TestCreateStockPerVariantOfAGroupedItem(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "grouped", "x-4", func(p map[string]any) {
		vs := variantsOf(p)
		vs[0].(map[string]any)["stock"] = 4
		vs[1].(map[string]any)["stock"] = 9
	})
	a := e.outbox(op)["x-4"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	loc := e.shop.Locations()[0]
	got := map[string]int64{}
	for _, v := range e.shop.VariantsOf(productIDOf(t, e, a.ExternalID)) {
		got[v.SKU] = e.shop.Stock(v.ID, loc)
	}
	want := map[string]int64{"LS-L-BLU": 4, "LS-M-BLU": 9}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stock %v, want %v", got, want)
	}
}

func TestCreateUntrackedVariantGetsNoQuantity(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "x-5", func(p map[string]any) {
		v := variantsOf(p)[0].(map[string]any)
		v["stock"], v["track_stock"] = 5, false
	})
	a := e.outbox(op)["x-5"]
	if a.Error != nil || e.shop.HasLevel(a.ExternalID, e.shop.Locations()[0]) {
		t.Fatalf("ack %+v, level held %v", a, e.shop.HasLevel(a.ExternalID, e.shop.Locations()[0]))
	}
}

func TestCreateWithBadStockOrImageIsInvalidPayloadWithNoRequest(t *testing.T) {
	cases := map[string]func(p map[string]any){
		"negative stock": func(p map[string]any) { variantsOf(p)[0].(map[string]any)["stock"] = -1 },
		"http image": func(p map[string]any) {
			p["images"] = []any{map[string]any{"sha256": shaA, "content_type": "image/png", "fetch_url": "http://x/i"}}
		},
		"bad sha": func(p map[string]any) {
			p["images"] = []any{map[string]any{"sha256": "zz", "content_type": "image/png", "fetch_url": "https://x/i"}}
		},
		"bad type": func(p map[string]any) {
			p["images"] = []any{map[string]any{"sha256": shaA, "content_type": "text/html", "fetch_url": "https://x/i"}}
		},
	}
	for name, fn := range cases {
		e := newEnv(t, fakeshop.Options{})
		op := editedCreate(t, "single", "x-6", fn)
		a := e.outbox(op)["x-6"]
		if a.Error == nil || a.Error.Code != "invalid_payload" || a.Error.Retryable || len(e.shop.Requests()) != 0 {
			t.Errorf("%s: ack %+v, %d requests", name, a, len(e.shop.Requests()))
		}
	}
}

func TestCreateSurvivesARefusedCollectionAndKeepsTheProduct(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.RefuseCollections(true)
	op := editedCreate(t, "single", "x-7", withExtras)
	a := e.outbox(op)["x-7"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.Stock(a.ExternalID, e.shop.Locations()[0]); got != 7 {
		t.Errorf("stock %d: a refused collection must not stop the stock", got)
	}
}

func TestCreateTwiceDoesNotDuplicateMediaOrCollection(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "x-8", withExtras)
	a := e.outbox(op)["x-8"]
	op2 := editedCreate(t, "single", "x-9", withExtras) // same cloud id: found by tag, resumed
	b := e.outbox(op2)["x-9"]
	if a.Error != nil || b.Error != nil || a.ExternalID != b.ExternalID {
		t.Fatalf("%+v %+v", a, b)
	}
	pid := productIDOf(t, e, a.ExternalID)
	if e.shop.Creates() != 1 || len(e.shop.Media(pid)) != 2 || !reflect.DeepEqual(e.shop.Collections(pid), []string{"Mugs"}) {
		t.Errorf("creates %d media %d collections %v", e.shop.Creates(), len(e.shop.Media(pid)), e.shop.Collections(pid))
	}
	if strings.Contains(strings.Join(reqOps(e), ","), "ProductCreateMedia") {
		t.Error("a create must not call productCreateMedia")
	}
}
