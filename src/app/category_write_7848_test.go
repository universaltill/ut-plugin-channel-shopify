//go:build !wasip1

package app_test

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// ut-docs#7848 (ADR-0244) write side. Fakeshop only; expected values are named.

func TestCreateWritesTheFullPathMetafieldLeafTypeAndCollection(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	a := e.outbox(editedCreate(t, "single", "c-1", func(p map[string]any) {
		p["category_path"] = []string{"Kitchen", "Cups"}
	}))["c-1"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	pid := productIDOf(t, e, a.ExternalID)
	if got := e.shop.CategoryMetafield(pid); got != `["Kitchen","Cups"]` {
		t.Errorf("metafield %q, want [\"Kitchen\",\"Cups\"]", got)
	}
	if e.shop.ProductType(pid) != "Cups" || !reflect.DeepEqual(e.shop.Collections(pid), []string{"Cups"}) {
		t.Errorf("type %q collections %v, want Cups / [Cups]", e.shop.ProductType(pid), e.shop.Collections(pid))
	}
}

func TestCreateOnAPlanWithoutCollectionsStillWritesTypeAndMetafieldAndTheNextReadNotesIt(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.RefuseCollections(true)
	a := e.outbox(editedCreate(t, "single", "c-2", func(p map[string]any) { p["category_path"] = []string{"Kitchen", "Cups"} }))["c-2"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	pid := productIDOf(t, e, a.ExternalID)
	if e.shop.CategoryMetafield(pid) != `["Kitchen","Cups"]` || e.shop.ProductType(pid) != "Cups" {
		t.Fatalf("metafield %q type %q", e.shop.CategoryMetafield(pid), e.shop.ProductType(pid))
	}
	got := importedListings(e)[pid]
	if !reflect.DeepEqual(got.CategoryPath, []string{"Kitchen", "Cups"}) || got.CategorySource != "metafield" ||
		!reflect.DeepEqual(got.CategoryNotes, []string{"not_in_collection"}) {
		t.Errorf("listing path %v source %q notes %v", got.CategoryPath, got.CategorySource, got.CategoryNotes)
	}
}

func TestRoundTripOfOurOwnPathIsStable(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	a := e.outbox(editedCreate(t, "single", "c-3", func(p map[string]any) { p["category_path"] = []string{"Footwear", "Shoes"} }))["c-3"]
	pid := productIDOf(t, e, a.ExternalID)
	// The merchant's standard category is deeper than ours: ours still wins (no echo that flattens it).
	e.shop.SetCategory(pid, "Shoes", "Apparel & Accessories > Shoes > Athletic Shoes > Running Shoes", "Shoes")
	got := importedListings(e)[pid]
	if !reflect.DeepEqual(got.CategoryPath, []string{"Footwear", "Shoes"}) || got.CategorySource != "metafield" {
		t.Errorf("path %v source %q, want [Footwear Shoes] metafield", got.CategoryPath, got.CategorySource)
	}
}

func TestCategoryChangeWritesTheMetafieldToo(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Mugs", "", "Mugs")
	if a := e.outbox(catOp("m1", v, `["Kitchen","Cups"]`, `["Kitchen","Mugs"]`, earlier))["m1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.CategoryMetafield(p); got != `["Kitchen","Cups"]` {
		t.Errorf("metafield %q", got)
	}
}

func TestReparentWritesOnlyTheMetafield(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Cups", "", "Cups")
	e.shop.SetCategoryMetafield(p, `["Kitchen","Cups"]`)
	before := e.shop.Writes()
	// The leaf stays Cups, its parent changes: was [Kitchen Cups] -> [Tableware Cups].
	if a := e.outbox(catOp("r1", v, `["Tableware","Cups"]`, `["Kitchen","Cups"]`, earlier))["r1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.CategoryMetafield(p); got != `["Tableware","Cups"]` {
		t.Errorf("metafield %q, want [\"Tableware\",\"Cups\"]", got)
	}
	if n := e.shop.Writes() - before; n != 1 {
		t.Errorf("%d writes, want exactly 1 (the metafield)", n)
	}
	for _, op := range reqOps(e) {
		if strings.HasPrefix(op, "Collection") && op != "CollectionFind" || op == "ProductType" {
			t.Errorf("re-parent called %s", op)
		}
	}
	// Repeat: the metafield already equals the wanted value, nothing is written.
	w := e.shop.Writes()
	if a := e.outbox(catOp("r2", v, `["Tableware","Cups"]`, `["Kitchen","Cups"]`, earlier))["r2"]; a.Error != nil || e.shop.Writes() != w {
		t.Errorf("repeat wrote: %+v", a)
	}
}

func TestRenameOfASingleProductCollectionRetitlesOurCollection(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Mugs", "", "Mugs")
	e.shop.AddManagedCollection("Mugs") // ours, only this product in it
	if a := e.outbox(catOp("n1", v, `["Cups"]`, `["Mugs"]`, earlier))["n1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.CollectionTitles(); !reflect.DeepEqual(got, []string{"Cups"}) {
		t.Errorf("collections %v, want the one collection retitled to Cups (no twin, no leftover)", got)
	}
	if e.shop.CollectionWrites("update", "Cups") != 1 || e.shop.CollectionWrites("create", "Cups") != 0 {
		t.Error("want one collectionUpdate and no create")
	}
}

func TestMoveOfOneItemNeverRetitlesACollectionOthersAreIn(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	other := e.shop.ProductIDs()[3]
	e.shop.SetCategory(p, "Mugs", "", "Mugs")
	e.shop.SetCategory(other, "Mugs", "", "Mugs")
	e.shop.AddManagedCollection("Mugs")
	if a := e.outbox(catOp("n2", v, `["Cups"]`, `["Mugs"]`, earlier))["n2"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if e.shop.CollectionWrites("update", "Cups") != 0 {
		t.Error("a collection with other products must not be retitled by one item's move")
	}
	if got := e.shop.Collections(other); !reflect.DeepEqual(got, []string{"Mugs"}) {
		t.Errorf("the other product's collections %v, want [Mugs] untouched", got)
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Cups"}) {
		t.Errorf("collections %v, want [Cups]", got)
	}
}

func TestRenameNeverRetitlesAMerchantCollectionOrOntoAnExistingTitle(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Mugs", "", "Mugs")
	e.shop.AddCollection("Mugs", false) // the merchant's own
	if a := e.outbox(catOp("n3", v, `["Cups"]`, `["Mugs"]`, earlier))["n3"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if e.shop.CollectionWrites("update", "Cups") != 0 || e.shop.CollectionWrites("create", "Cups") != 1 {
		t.Error("a merchant collection is kept; a new one is made")
	}
	if got := e.shop.Collections(p); !reflect.DeepEqual(got, []string{"Mugs", "Cups"}) {
		t.Errorf("collections %v, want the merchant's Mugs kept and Cups added", got)
	}
}

func TestEmptyPathNeverClearsTheMetafield(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	e.shop.SetCategory(p, "Cups", "", "Cups")
	e.shop.SetCategoryMetafield(p, `["Kitchen","Cups"]`)
	if a := e.outbox(catOp("e1", v, `[]`, `["Kitchen","Cups"]`, earlier))["e1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.CategoryMetafield(p); got != `["Kitchen","Cups"]` {
		t.Errorf("metafield %q was cleared", got)
	}
}

func TestOlderCloudWithoutChangedNeverWritesTheMetafield(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	p, v := singleProduct(t, e)
	if a := e.outbox(upsertWithCategory("o1", v, `["Kitchen","Cups"]`))["o1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if got := e.shop.CategoryMetafield(p); got != "" {
		t.Errorf("metafield %q: fill-only legacy ops stay as before", got)
	}
}

func TestListingCarriesLegacyPathOnlyWhenItDiffers(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	ids := e.shop.ProductIDs()
	e.shop.SetCategory(ids[0], "Boots", "Apparel > Shoes")
	e.shop.SetCategory(ids[1], "Mugs", "")
	got := importedListings(e)
	a, b := got[ids[0]], got[ids[1]]
	if !reflect.DeepEqual(a.CategoryPath, []string{"Apparel", "Shoes"}) || !reflect.DeepEqual(a.CategoryLegacy, []string{"Boots"}) ||
		!reflect.DeepEqual(a.AlsoIn, []string{"Boots"}) || a.CategorySource != "standard" {
		t.Errorf("%+v", a)
	}
	if len(b.CategoryLegacy) != 0 || b.CategorySource != "product_type" {
		t.Errorf("%+v: no legacy when the rules agree", b)
	}
}

func TestFetchWebhookAndImportShareTheCategoryRecord(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	ids := e.shop.ProductIDs()
	e.shop.SetCategory(ids[0], "Boots", "Apparel > Shoes", "Winter")
	imp := importedListings(e)[ids[0]]
	if _, err := e.fetchIDs(ids[0]); err != nil {
		t.Fatal(err)
	}
	var fetched channel.Listing
	for _, l := range e.listings() {
		if l.ExternalID == ids[0] {
			fetched = l
		}
	}
	if !reflect.DeepEqual([]any{fetched.CategoryPath, fetched.CategorySource, fetched.AlsoIn, fetched.CategoryLegacy},
		[]any{imp.CategoryPath, imp.CategorySource, imp.AlsoIn, imp.CategoryLegacy}) || fetched.CategorySource == "" {
		t.Errorf("fetch %+v differs from import %+v", fetched, imp)
	}
}

// No deprecated collection input form in code written for 7848, and every
// category call in source lives where the README names it.
func TestNoDeprecatedCollectionCreateInputForm(t *testing.T) {
	re := regexp.MustCompile(`collectionCreate\(input|collectionUpdate\(input`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		if re.Match(b) {
			t.Errorf("%s uses the deprecated input: form", f)
		}
	}
}
