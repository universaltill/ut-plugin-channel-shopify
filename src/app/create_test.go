//go:build !wasip1

package app_test

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
	"github.com/universaltill/ut-plugin-channel-shopify/src/app"
)

// Product creation (ut-docs#7358, ADR-0232, contract 8.7). Everything runs on
// the fake shop: no name here is proven against a real store.

const (
	singleCloudID  = "c0a8f3d2-2b1e-4c55-9d6e-1a2b3c4d5e6f"
	groupedCloudID = "c0a8f3d2-2b1e-4c55-9d6e-1a2b3c4d5e70"
)

// createFixture loads one of the two normative golden payloads as an op.
func createFixture(t *testing.T, name string) channel.OutboxOp {
	t.Helper()
	b, err := os.ReadFile("testdata/create_payload_" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var op channel.OutboxOp
	if err := json.Unmarshal(b, &op); err != nil {
		t.Fatal(err)
	}
	return op
}

// editedCreate loads a fixture, lets fn change its payload, and gives it a new op id.
func editedCreate(t *testing.T, name, id string, fn func(p map[string]any)) channel.OutboxOp {
	t.Helper()
	op := createFixture(t, name)
	var p map[string]any
	if err := json.Unmarshal(op.Payload, &p); err != nil {
		t.Fatal(err)
	}
	fn(p)
	b, _ := json.Marshal(p)
	op.Payload, op.ID = b, id
	return op
}

func variantsOf(p map[string]any) []any { return p["variants"].([]any) }

// reqOps lists the operation names the shop was asked, in order.
func reqOps(e *env) []string {
	var out []string
	for _, r := range e.shop.Requests() {
		out = append(out, r.Op)
	}
	return out
}

func productIDOf(t *testing.T, e *env, variantGID string) string {
	t.Helper()
	id := e.shop.ProductOfVariant(variantGID)
	if id == "" {
		t.Fatalf("no product holds %s", variantGID)
	}
	return id
}

func TestCreateSingleDraftSequenceAndAck(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	before := e.shop.ProductCount()
	op := createFixture(t, "single")
	a := e.outbox(op)[op.ID]
	if a.Error != nil || !app.OKGID("ProductVariant", a.ExternalID) || a.ExternalVersion == "" {
		t.Fatalf("ack %+v", a)
	}
	want := []string{"ShopCurrency", "FindByTag", "FindVariants", "FindVariants", "ProductCreate", "VariantPrices", "CollectionFind", "CollectionCreate", "CollectionAddProducts", "ProductVariants"}
	if got := reqOps(e); !reflect.DeepEqual(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
	if e.shop.ProductCount() != before+1 || e.shop.Creates() != 1 {
		t.Fatalf("products %d -> %d, creates %d", before, e.shop.ProductCount(), e.shop.Creates())
	}
	pid := productIDOf(t, e, a.ExternalID)
	pi, _ := e.shop.Product(pid)
	if pi.Title != "Plain mug" || pi.Status != "DRAFT" || pi.ProductType != "Mugs" || pi.DescriptionHTML != "<p>Stoneware</p>" ||
		!reflect.DeepEqual(pi.Tags, []string{"ut:" + singleCloudID, "ut:op:" + op.ID}) {
		t.Errorf("product %+v", pi)
	}
	vs := e.shop.VariantsOf(pid)
	if len(vs) != 1 || vs[0].ID != a.ExternalID || vs[0].SKU != "MUG-1" || vs[0].Barcode != "5012345678900" || vs[0].Price != "8.00" || !vs[0].Tracked {
		t.Errorf("variants %+v", vs)
	}
	// ProductCreate carries no Idempotency-Key (the host would re-send it), the price write does.
	for _, r := range e.shop.Requests() {
		_, has := r.Header["Idempotency-Key"]
		if (r.Op == "ProductCreate" && has) || (r.Op == "VariantPrices" && !has) {
			t.Errorf("%s idempotency header present=%v", r.Op, has)
		}
	}
}

func TestCreateActiveIsDraftFirstThenActivatedAfterTheVariants(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "act-1", func(p map[string]any) { p["publish_status"] = "active" })
	a := e.outbox(op)[op.ID]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	ops := reqOps(e)
	var created map[string]any
	for _, r := range e.shop.Requests() {
		if r.Op == "ProductCreate" {
			_ = json.Unmarshal(r.Variables["product"], &created)
		}
	}
	if created["status"] != "DRAFT" {
		t.Errorf("ProductCreate status %v, want DRAFT first", created["status"])
	}
	if last := ops[len(ops)-2]; last != "ProductType" { // the productUpdate, then the final read
		t.Errorf("requests %v: the activation must come after the variants and before the final read", ops)
	}
	if st := e.shop.Status(productIDOf(t, e, a.ExternalID)); st != "ACTIVE" {
		t.Errorf("status %s", st)
	}
}

func TestCreateAbsentOrDraftPublishStatusStaysDraftAndOthersAreRefused(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "d-1", func(p map[string]any) { delete(p, "publish_status") })
	a := e.outbox(op)[op.ID]
	if a.Error != nil || e.shop.Status(productIDOf(t, e, a.ExternalID)) != "DRAFT" {
		t.Fatalf("%+v", a)
	}
	for i, v := range []string{"archived", "ACTIVE", "published", "x"} {
		e2 := newEnv(t, fakeshop.Options{})
		id := fmt.Sprintf("ps-%d", i)
		o := editedCreate(t, "single", id, func(p map[string]any) { p["publish_status"] = v })
		if a := e2.outbox(o)[id]; a.Error == nil || a.Error.Code != "invalid_payload" || a.Error.Retryable || len(e2.shop.Requests()) != 0 {
			t.Errorf("%q: %+v, %d requests", v, a, len(e2.shop.Requests()))
		}
	}
}

func TestCreateGroupedMakesOneProductWithOptionsThenTheOtherVariants(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := createFixture(t, "grouped")
	a := e.outbox(op)[op.ID]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if e.shop.Creates() != 1 || e.shop.BulkCreates() != 1 {
		t.Fatalf("creates %d, bulk creates %d", e.shop.Creates(), e.shop.BulkCreates())
	}
	var created struct {
		Options []struct {
			Name   string
			Values []struct{ Name string }
		} `json:"productOptions"`
	}
	for _, r := range e.shop.Requests() {
		if r.Op == "ProductCreate" {
			_ = json.Unmarshal(r.Variables["product"], &created)
		}
	}
	if len(created.Options) != 2 || created.Options[0].Name != "Size" || len(created.Options[0].Values) != 1 || created.Options[0].Values[0].Name != "L" ||
		created.Options[1].Name != "Colour" || len(created.Options[1].Values) != 1 || created.Options[1].Values[0].Name != "Blue" {
		t.Errorf("ProductCreate options %+v: only variant 0's values belong in it", created.Options)
	}
	pid := productIDOf(t, e, a.ExternalID)
	vs := e.shop.VariantsOf(pid)
	if len(vs) != 2 || vs[0].ID != a.ExternalID || vs[0].SKU != "LS-L-BLU" || vs[0].Barcode != "5012345678917" || vs[1].SKU != "LS-M-BLU" ||
		vs[1].Price != "35.00" || !vs[1].Tracked || vs[1].Options[0][1] != "M" {
		t.Errorf("variants %+v", vs)
	}
	if st := e.shop.Status(pid); st != "ACTIVE" {
		t.Errorf("status %s (the fixture asks for active)", st)
	}
}

func TestCreateRefusesBadPayloadsBeforeAnyRequest(t *testing.T) {
	manyValues := func(n int) []any {
		var v []any
		for i := 0; i < n; i++ {
			v = append(v, fmt.Sprintf("v%03d", i))
		}
		return v
	}
	manyVariants := func(n int) []any {
		var out []any
		for i := 0; i < n; i++ {
			out = append(out, map[string]any{"cloud_id": fmt.Sprintf("00000000-0000-4000-8000-%012d", i), "sku": fmt.Sprintf("S%d", i), "price_minor": 100, "currency": "GBP",
				"tax_included": true, "option_values": []any{fmt.Sprintf("v%03d", i)}})
		}
		return out
	}
	cases := []struct {
		name, base, code string
		fn               func(p map[string]any)
	}{
		{"four options", "grouped", "variant_limit", func(p map[string]any) {
			p["options"] = []any{map[string]any{"name": "A", "values": []any{"1"}}, map[string]any{"name": "B", "values": []any{"1"}},
				map[string]any{"name": "C", "values": []any{"1"}}, map[string]any{"name": "D", "values": []any{"1"}}}
		}},
		{"101 variants", "grouped", "variant_limit", func(p map[string]any) {
			p["options"] = []any{map[string]any{"name": "N", "values": manyValues(101)}}
			p["variants"] = manyVariants(101)
		}},
		{"value not in option", "grouped", "invalid_payload", func(p map[string]any) { variantsOf(p)[1].(map[string]any)["option_values"] = []any{"XL", "Blue"} }},
		{"duplicate combination", "grouped", "invalid_payload", func(p map[string]any) { variantsOf(p)[1].(map[string]any)["option_values"] = []any{"L", "Blue"} }},
		{"option_values length", "grouped", "invalid_payload", func(p map[string]any) { variantsOf(p)[1].(map[string]any)["option_values"] = []any{"M"} }},
		{"empty option values", "grouped", "invalid_payload", func(p map[string]any) { p["options"].([]any)[0].(map[string]any)["values"] = []any{} }},
		{"duplicate option names", "grouped", "invalid_payload", func(p map[string]any) { p["options"].([]any)[1].(map[string]any)["name"] = "size" }},
		{"single with option_values", "single", "invalid_payload", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["option_values"] = []any{"x"} }},
		{"no variants", "single", "invalid_payload", func(p map[string]any) { p["variants"] = []any{} }},
		{"single variant id is not the item", "single", "invalid_payload", func(p map[string]any) {
			variantsOf(p)[0].(map[string]any)["cloud_id"] = "00000000-0000-4000-8000-000000000001"
		}},
		{"bad cloud id", "single", "invalid_payload", func(p map[string]any) { p["cloud_id"] = "not-a-uuid" }},
		{"zero price", "single", "invalid_price", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["price_minor"] = 0 }},
		{"negative price", "single", "invalid_price", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["price_minor"] = -5 }},
		{"huge price", "single", "invalid_payload", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["price_minor"] = int64(1_000_000_000_000) }},
		{"bad currency", "single", "invalid_payload", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["currency"] = "gbp" }},
		{"empty title", "single", "invalid_payload", func(p map[string]any) { p["name"] = "   " }},
		{"long title", "single", "invalid_payload", func(p map[string]any) { p["name"] = strings.Repeat("x", 256) }},
		{"long description", "single", "invalid_payload", func(p map[string]any) { p["description"] = strings.Repeat("x", 5001) }},
		{"long sku", "single", "invalid_payload", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["sku"] = strings.Repeat("x", 256) }},
		{"control char in sku", "single", "invalid_payload", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["sku"] = "A\nB" }},
	}
	for i, c := range cases {
		e := newEnv(t, fakeshop.Options{})
		id := fmt.Sprintf("bad-%d", i)
		op := editedCreate(t, c.base, id, c.fn)
		a := e.outbox(op)[id]
		if a.Error == nil || a.Error.Code != c.code || a.Error.Retryable {
			t.Errorf("%s: %+v, want %s", c.name, a, c.code)
		}
		if n := len(e.shop.Requests()); n != 0 {
			t.Errorf("%s: %d requests before the refusal", c.name, n)
		}
	}
	// A body that is not an object, or empty, is invalid_payload too.
	e := newEnv(t, fakeshop.Options{})
	for i, body := range []string{`"nope"`, ``, `{"name":"x"}`} {
		id := fmt.Sprintf("junk-%d", i)
		a := e.outbox(channel.OutboxOp{ID: id, Kind: channel.OpListingUpsert, Payload: json.RawMessage(body)})[id]
		if a.Error == nil || a.Error.Code != "invalid_payload" || a.Error.Retryable {
			t.Errorf("%q: %+v", body, a)
		}
	}
	if len(e.shop.Requests()) != 0 {
		t.Error("junk made requests")
	}
}

func TestCreateRefusesAnotherCurrencyAndTheWrongTaxBasisBeforeAnyWrite(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "cur-1", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["currency"] = "EUR" })
	if a := e.outbox(op)["cur-1"]; a.Error == nil || a.Error.Code != "currency_mismatch" || a.Error.Retryable {
		t.Fatalf("%+v", a)
	}
	if e.shop.Writes() != 0 || !reflect.DeepEqual(reqOps(e), []string{"ShopCurrency"}) {
		t.Errorf("requests %v", reqOps(e))
	}
	e2 := newEnv(t, fakeshop.Options{TaxesExcluded: true})
	op = editedCreate(t, "single", "tax-1", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["tax_included"] = true })
	if a := e2.outbox(op)["tax-1"]; a.Error == nil || a.Error.Code != "tax_basis_mismatch" || a.Error.Retryable || e2.shop.Writes() != 0 {
		t.Fatalf("%+v writes %d", a, e2.shop.Writes())
	}
	// The other direction (ut-docs#7358, ADR-0232 8): a store whose prices exclude
	// tax must not create net prices as gross at a tax-inclusive shop.
	e3 := newEnv(t, fakeshop.Options{})
	op = editedCreate(t, "single", "tax-2", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["tax_included"] = false })
	if a := e3.outbox(op)["tax-2"]; a.Error == nil || a.Error.Code != "tax_basis_mismatch" || a.Error.Retryable || e3.shop.Writes() != 0 || !reflect.DeepEqual(reqOps(e3), []string{"ShopCurrency"}) {
		t.Fatalf("%+v writes %d requests %v", a, e3.shop.Writes(), reqOps(e3))
	}
}

func TestCreateLinksOneExactSKUOrBarcodeMatchAndWritesNothing(t *testing.T) {
	for _, c := range []struct{ name, sku, barcode string }{
		{"sku", "MUG-1", ""}, {"sku trimmed and case-insensitive", " mug-1 ", ""}, {"barcode", "", "5012345678900"},
	} {
		e := newEnv(t, fakeshop.Options{})
		_, vid := e.shop.AddProduct("Merchant's mug", c.sku, c.barcode, "ACTIVE")
		before := e.shop.Fingerprint()
		op := createFixture(t, "single")
		a := e.outbox(op)[op.ID]
		if a.Error != nil || a.ExternalID != vid || a.ExternalVersion == "" {
			t.Fatalf("%s: %+v want %s", c.name, a, vid)
		}
		if e.shop.Creates() != 0 || e.shop.Writes() != 0 || e.shop.Fingerprint() != before {
			t.Errorf("%s: a link wrote something (creates %d, writes %d)", c.name, e.shop.Creates(), e.shop.Writes())
		}
	}
}

func TestCreateRefusesAmbiguousMatchesAndWritesNothing(t *testing.T) {
	setups := map[string]func(e *env){
		"two products with the sku": func(e *env) {
			e.shop.AddProduct("A", "MUG-1", "", "ACTIVE")
			e.shop.AddProduct("B", "MUG-1", "", "ACTIVE")
		},
		"sku and barcode hit different variants": func(e *env) {
			e.shop.AddProduct("A", "MUG-1", "", "ACTIVE")
			e.shop.AddProduct("B", "OTHER", "5012345678900", "ACTIVE")
		},
		"sku hit on an archived product": func(e *env) { e.shop.AddProduct("A", "MUG-1", "", "ARCHIVED") },
		"two tagged products": func(e *env) {
			p1, _ := e.shop.AddProduct("A", "X1", "", "DRAFT")
			p2, _ := e.shop.AddProduct("B", "X2", "", "DRAFT")
			e.shop.AddTag(p1, "ut:"+singleCloudID)
			e.shop.AddTag(p2, "ut:"+singleCloudID)
		},
		"tagged archived product": func(e *env) {
			p1, _ := e.shop.AddProduct("A", "X1", "", "ARCHIVED")
			e.shop.AddTag(p1, "ut:"+singleCloudID)
		},
	}
	for name, setup := range setups {
		e := newEnv(t, fakeshop.Options{})
		setup(e)
		before := e.shop.Fingerprint()
		op := createFixture(t, "single")
		a := e.outbox(op)[op.ID]
		if a.Error == nil || a.Error.Code != "ambiguous_match" || a.Error.Retryable {
			t.Errorf("%s: %+v", name, a)
		}
		if e.shop.Writes() != 0 || e.shop.Fingerprint() != before {
			t.Errorf("%s: wrote something", name)
		}
	}
}

func TestCreateGroupedSkuHitOnAnotherVariantIsAmbiguous(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.AddProduct("Merchant's", "LS-M-BLU", "", "ACTIVE") // matches the SECOND variant of the payload
	op := createFixture(t, "grouped")
	a := e.outbox(op)[op.ID]
	if a.Error == nil || a.Error.Code != "ambiguous_match" || e.shop.Writes() != 0 {
		t.Fatalf("%+v writes %d", a, e.shop.Writes())
	}
}

func TestCreateIgnoresFuzzySearchResultsAndComparesExactly(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.SetFuzzySearch(true)
	e.shop.AddProduct("Near", "MUG-10", "50123456789000", "ACTIVE") // contains MUG-1 and the barcode, equals neither
	op := createFixture(t, "single")
	a := e.outbox(op)[op.ID]
	if a.Error != nil || e.shop.Creates() != 1 {
		t.Fatalf("%+v creates %d", a, e.shop.Creates())
	}
}

func TestCreateWithNeitherSkuNorBarcodeIsFoundAgainByItsTag(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	strip := func(p map[string]any) {
		v := variantsOf(p)[0].(map[string]any)
		delete(v, "sku")
		delete(v, "barcodes")
	}
	a := e.outbox(editedCreate(t, "single", "nosku-1", strip))["nosku-1"]
	if a.Error != nil || len(e.shop.ProductsWithTag("ut:"+singleCloudID)) != 1 {
		t.Fatalf("%+v", a)
	}
	// No SKU and no barcode: no variant search at all.
	if n := countOp(e, "FindVariants"); n != 0 {
		t.Errorf("%d variant searches for an item with no code", n)
	}
	// The same item again (a redelivery under another op id) resumes the tagged product; nothing new.
	a2 := e.outbox(editedCreate(t, "single", "nosku-2", strip))["nosku-2"]
	if a2.Error != nil || a2.ExternalID != a.ExternalID || e.shop.Creates() != 1 {
		t.Fatalf("second %+v first %+v creates %d", a2, a, e.shop.Creates())
	}
}

func TestCreateAnswerLostAfterProductCreateResumesByTagWithoutASecondProduct(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.LoseAnswer("ProductCreate", 1)
	op := createFixture(t, "single")
	a := e.outbox(op)[op.ID]
	if a.Error == nil || !a.Error.Retryable || e.shop.Creates() != 1 {
		t.Fatalf("first %+v creates %d", a, e.shop.Creates())
	}
	e.em.Host.Acks = map[string]channel.Ack{}
	a = e.outbox(op)[op.ID]
	if a.Error != nil || e.shop.Creates() != 1 {
		t.Fatalf("retry %+v creates %d", a, e.shop.Creates())
	}
	vs := e.shop.VariantsOf(productIDOf(t, e, a.ExternalID))
	if len(vs) != 1 || vs[0].Price != "8.00" || vs[0].SKU != "MUG-1" || !vs[0].Tracked {
		t.Errorf("the resume must re-write the first variant: %+v", vs)
	}
}

// 7.2: a fault between ProductCreate and the variant write. The retry (search
// index still lagging, so only the cursor knows the product) ends with the
// right price, and no ack came before it.
func TestCreateFaultBeforeTheVariantWriteResumesFromTheCursor(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.SetIndexLag(1000)
	e.shop.FailNext("VariantPrices", 1)
	op := createFixture(t, "single")
	a := e.outbox(op)[op.ID]
	if a.Error == nil || !a.Error.Retryable || a.ExternalID != "" || e.shop.Creates() != 1 {
		t.Fatalf("first %+v creates %d", a, e.shop.Creates())
	}
	if len(e.em.Host.CursorKeys()) == 0 {
		t.Fatal("no cursor entry was written after ProductCreate")
	}
	e.em.Host.Acks = map[string]channel.Ack{}
	a = e.outbox(op)[op.ID]
	if a.Error != nil || e.shop.Creates() != 1 {
		t.Fatalf("retry %+v creates %d", a, e.shop.Creates())
	}
	vs := e.shop.VariantsOf(productIDOf(t, e, a.ExternalID))
	if len(vs) != 1 || vs[0].Price != "8.00" || vs[0].SKU != "MUG-1" {
		t.Errorf("variants %+v", vs)
	}
}

// 7.5: never success without a durable id. If the cursor cannot be written
// the op is retryable and nothing is acked as done.
func TestCreateAnswersRetryableWhenTheCursorCannotBeWritten(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.em.Host.Cursors["filler"] = make([]byte, channel.MaxCursorBytes) // the cursor store is full
	op := createFixture(t, "single")
	a := e.outbox(op)[op.ID]
	if a.Error == nil || !a.Error.Retryable || a.ExternalID != "" {
		t.Fatalf("%+v", a)
	}
}

func TestCreateBulkRefusalLeavesTheDraftAndDeletesNothing(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.RefuseBulkCreate(true)
	op := createFixture(t, "grouped")
	a := e.outbox(op)[op.ID]
	if a.Error == nil || a.Error.Code != "rejected_by_channel" || a.Error.Retryable {
		t.Fatalf("%+v", a)
	}
	ids := e.shop.ProductsWithTag("ut:" + groupedCloudID)
	if len(ids) != 1 || e.shop.Status(ids[0]) != "DRAFT" || len(e.shop.VariantsOf(ids[0])) != 1 {
		t.Fatalf("the product must stay as a draft with the variants it has: %v", ids)
	}
	for _, s := range e.em.Seen() {
		if strings.EqualFold(s.Method, "DELETE") {
			t.Error("DELETE sent")
		}
	}
	// Once the shop takes it, the next attempt resumes that product and adds the rest.
	e.shop.RefuseBulkCreate(false)
	e.em.Host.Acks = map[string]channel.Ack{}
	a = e.outbox(op)[op.ID]
	if a.Error != nil || e.shop.Creates() != 1 || len(e.shop.VariantsOf(ids[0])) != 2 {
		t.Fatalf("resume %+v creates %d variants %d", a, e.shop.Creates(), len(e.shop.VariantsOf(ids[0])))
	}
}

func TestCreateOfAHundredVariantsUsesTwoBulkCallsAndStaysInTheBudget(t *testing.T) {
	var vals, vars []any
	for i := 0; i < 100; i++ {
		vals = append(vals, fmt.Sprintf("v%03d", i))
		vars = append(vars, map[string]any{"cloud_id": fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), "sku": fmt.Sprintf("BIG-%03d", i), "price_minor": 250,
			"currency": "GBP", "tax_included": true, "track_stock": true, "option_values": []any{fmt.Sprintf("v%03d", i)}})
	}
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "grouped", "big-1", func(p map[string]any) {
		p["options"] = []any{map[string]any{"name": "N", "values": vals}}
		p["variants"] = vars
	})
	a := e.outbox(op)["big-1"]
	if a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := e.shop.BulkCreates(); n != 2 {
		t.Errorf("%d bulk creates, want ceil(99/50)=2", n)
	}
	if got := len(e.shop.VariantsOf(productIDOf(t, e, a.ExternalID))); got != 100 {
		t.Errorf("%d variants", got)
	}
	if app.SpentHTTP() > app.DrainHTTPBudget {
		t.Errorf("a create used %d requests, over the %d of an ask", app.SpentHTTP(), app.DrainHTTPBudget)
	}
}

func TestSingleCreateStaysUnderElevenRequests(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "b-1", func(p map[string]any) { p["publish_status"] = "active" })
	if a := e.outbox(op)["b-1"]; a.Error != nil {
		t.Fatalf("%+v", a)
	}
	if n := len(e.shop.Requests()); n > 11 { // 8 + the category's collection (find, create, add)
		t.Errorf("%d requests: %v", n, reqOps(e))
	}
}

func TestCreateKeepsTheCloudsCapturedShapeWorking(t *testing.T) {
	// The captured pre-0.9 cloud create (no publish_status, no options) is a draft single create.
	op := loadOp(t, "cloud_create_op.json")
	op.Payload = []byte(strings.NewReplacer("INV-0001-S", "NEW-SKU-1", "5000000000010", "5000000000999").Replace(string(op.Payload))) // not a seed product's codes
	e := newEnv(t, fakeshop.Options{})
	a := e.outbox(op)[op.ID]
	if a.Error != nil || e.shop.Creates() != 1 {
		t.Fatalf("%+v", a)
	}
	if st := e.shop.Status(productIDOf(t, e, a.ExternalID)); st != "DRAFT" {
		t.Errorf("status %s", st)
	}
}

// Update path: publish_status flips only a product that carries OUR tag.
func upsertWithStatus(id, variant, cloudID, status string, changed string) channel.OutboxOp {
	body := fmt.Sprintf(`{"cloud_id":%q,"status":%q,"publish_status":%q,"changed":%s,"variants":[{"external_id":%q,"price_minor":100,"currency":"GBP"}]}`,
		cloudID, "active", status, changed, variant)
	return channel.OutboxOp{ID: id, Kind: channel.OpListingUpsert, ExternalID: variant, CloudID: cloudID, Payload: json.RawMessage(body)}
}

func TestPublishStatusFlipsOnlyAProductWithOurTagEvenWithAnEmptyChanged(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	pid, vid := e.shop.AddProduct("Ours", "O-1", "", "DRAFT")
	e.shop.AddTag(pid, "ut:"+singleCloudID)
	if a := e.outbox(upsertWithStatus("f-1", vid, singleCloudID, "active", `{}`))["f-1"]; a.Error != nil || a.ExternalID != vid {
		t.Fatalf("%+v", a)
	}
	if st := e.shop.Status(pid); st != "ACTIVE" {
		t.Fatalf("status %s: a flip with changed:{} must reach the shop", st)
	}
	// And back to draft.
	e.em.Host.Acks = map[string]channel.Ack{}
	if a := e.outbox(upsertWithStatus("f-2", vid, singleCloudID, "draft", `{}`))["f-2"]; a.Error != nil || e.shop.Status(pid) != "DRAFT" {
		t.Fatalf("%+v status %s", a, e.shop.Status(pid))
	}
	// A product with several variants is flipped too.
	e2 := newEnv(t, fakeshop.Options{})
	gop := createFixture(t, "grouped")
	gop.Payload = []byte(strings.Replace(string(gop.Payload), `"publish_status":"active"`, `"publish_status":"draft"`, 1))
	ga := e2.outbox(gop)[gop.ID]
	if ga.Error != nil {
		t.Fatalf("%+v", ga)
	}
	gp := productIDOf(t, e2, ga.ExternalID)
	if e2.shop.Status(gp) != "DRAFT" {
		t.Fatalf("status %s", e2.shop.Status(gp))
	}
	e2.em.Host.Acks = map[string]channel.Ack{}
	if a := e2.outbox(upsertWithStatus("f-3", ga.ExternalID, groupedCloudID, "active", `{}`))["f-3"]; a.Error != nil || e2.shop.Status(gp) != "ACTIVE" {
		t.Fatalf("%+v status %s", a, e2.shop.Status(gp))
	}
}

func TestPublishStatusNeverTouchesAForeignOrArchivedProduct(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	pid, vid := e.shop.AddProduct("Theirs", "T-1", "", "DRAFT") // no tag
	w := e.shop.Writes()
	if a := e.outbox(upsertWithStatus("g-1", vid, singleCloudID, "active", `{}`))["g-1"]; a.Error != nil || e.shop.Writes() != w || e.shop.Status(pid) != "DRAFT" {
		t.Fatalf("foreign: %+v writes %d -> %d status %s", a, w, e.shop.Writes(), e.shop.Status(pid))
	}
	// Somebody else's tag (another item's id) is not ours either.
	e.shop.AddTag(pid, "ut:"+groupedCloudID)
	if a := e.outbox(upsertWithStatus("g-2", vid, singleCloudID, "active", `{}`))["g-2"]; a.Error != nil || e.shop.Status(pid) != "DRAFT" {
		t.Fatalf("other tag: %+v status %s", a, e.shop.Status(pid))
	}
	p2, v2 := e.shop.AddProduct("Gone", "T-2", "", "ARCHIVED")
	e.shop.AddTag(p2, "ut:"+singleCloudID)
	if a := e.outbox(upsertWithStatus("g-3", v2, singleCloudID, "active", `{}`))["g-3"]; a.Error != nil || e.shop.Status(p2) != "ARCHIVED" {
		t.Fatalf("archived: %+v status %s", a, e.shop.Status(p2))
	}
	if a := e.outbox(upsertWithStatus("g-4", vid, singleCloudID, "bogus", `{}`))["g-4"]; a.Error == nil || a.Error.Code != "invalid_payload" {
		t.Fatalf("bad status accepted: %+v", a)
	}
}

// A product we made is never moved by changed.active (the item's active flag is
// not its draft/active choice). An unpublish is different: the owner took the
// item off the channel (my. says "hidden there as a draft"), so the product
// becomes a DRAFT, never ARCHIVED, whatever its variant count; without it the
// owner would believe a product is off sale while it is still buyable.
func TestATaggedProductIgnoresChangedActiveAndIsDraftedByUnpublish(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	pid, vid := e.shop.AddProduct("Ours", "O-9", "", "ACTIVE")
	e.shop.AddTag(pid, "ut:"+singleCloudID)
	// changed.active says "inactive now": for a tagged product only publish_status writes status.
	body := fmt.Sprintf(`{"status":"inactive","changed":{"active":{"was":true}},"variants":[{"external_id":%q,"price_minor":100,"currency":"GBP"}]}`, vid)
	op := channel.OutboxOp{ID: "h-1", Kind: channel.OpListingUpsert, ExternalID: vid, CloudID: singleCloudID, Payload: json.RawMessage(body)}
	if a := e.outbox(op)["h-1"]; a.Error != nil || e.shop.Status(pid) != "ACTIVE" {
		t.Fatalf("%+v status %s", a, e.shop.Status(pid))
	}
	un := channel.OutboxOp{ID: "h-2", Kind: channel.OpListingUnpublish, ExternalID: vid, CloudID: singleCloudID}
	if a := e.outbox(un)["h-2"]; a.Error != nil || a.ExternalID != vid || e.shop.Status(pid) != "DRAFT" {
		t.Fatalf("unpublish %+v status %s", a, e.shop.Status(pid))
	}
	// Already a draft: acked with no write. Archived: never touched.
	before := e.shop.Writes()
	if a := e.outbox(channel.OutboxOp{ID: "h-2b", Kind: channel.OpListingUnpublish, ExternalID: vid, CloudID: singleCloudID})["h-2b"]; a.Error != nil || e.shop.Writes() != before {
		t.Fatalf("a draft was written again: %+v writes %d -> %d", a, before, e.shop.Writes())
	}
	pa, va := e.shop.AddProduct("Archived", "A-9", "", "ARCHIVED")
	e.shop.AddTag(pa, "ut:"+singleCloudID)
	if a := e.outbox(channel.OutboxOp{ID: "h-2c", Kind: channel.OpListingUnpublish, ExternalID: va, CloudID: singleCloudID})["h-2c"]; a.Error != nil || e.shop.Status(pa) != "ARCHIVED" {
		t.Fatalf("archived %+v status %s", a, e.shop.Status(pa))
	}
	// An untagged product still follows unpublish (behaviour unchanged).
	p2, v2 := e.shop.AddProduct("Imported", "I-1", "", "ACTIVE")
	un2 := channel.OutboxOp{ID: "h-3", Kind: channel.OpListingUnpublish, ExternalID: v2, CloudID: singleCloudID}
	if a := e.outbox(un2)["h-3"]; a.Error != nil || e.shop.Status(p2) != "DRAFT" {
		t.Fatalf("%+v status %s", a, e.shop.Status(p2))
	}
}

// Import: a product with our tag is reported with ut_cloud_id, by the import and
// by the doorbell re-read alike (same fields in both queries, ADR-0217).
func TestImportReportsOurCloudIDFromTheTag(t *testing.T) {
	e := newEnv(t, fakeshop.Options{Products: 2})
	pid, _ := e.shop.AddProduct("Made here", "MH-1", "", "DRAFT")
	e.shop.AddTag(pid, "ut:"+singleCloudID)
	other, _ := e.shop.AddProduct("Odd tags", "MH-2", "", "DRAFT")
	e.shop.AddTag(other, "ut:not-a-uuid")
	e.shop.AddTag(other, "sale")
	e.importAll()
	find := func(recs []json.RawMessage, id string) map[string]any {
		for _, r := range recs {
			var m map[string]any
			_ = json.Unmarshal(r, &m)
			if m["external_id"] == id {
				return m
			}
		}
		t.Fatalf("no record for %s", id)
		return nil
	}
	recs := e.submitted("listing")
	if got := find(recs, pid)["ut_cloud_id"]; got != singleCloudID {
		t.Errorf("import ut_cloud_id %v", got)
	}
	if _, has := find(recs, other)["ut_cloud_id"]; has {
		t.Error("an invalid tag produced ut_cloud_id")
	}
	if _, has := find(recs, e.shop.ProductIDs()[0])["ut_cloud_id"]; has {
		t.Error("an untagged product has ut_cloud_id")
	}
	e.em.Host.Submitted = nil
	e.ask(channel.AskFetch, channel.FetchInput{ResourceIDs: []string{pid}})
	if got := find(e.submitted("listing"), pid)["ut_cloud_id"]; got != singleCloudID {
		t.Errorf("doorbell ut_cloud_id %v", got)
	}
}

// Security: the search term escaping, the cursor bound, no secrets or text in logs.
func TestSearchTermEscapesQuotesAndBackslashesAndRefusesControlCharacters(t *testing.T) {
	for _, c := range []struct{ field, in, want string }{
		{"sku", `AB-1`, `sku:"AB-1"`},
		{"sku", `A"B`, `sku:"A\"B"`},
		{"barcode", `A\B`, `barcode:"A\\B"`},
		{"sku", `A\"B`, `sku:"A\\\"B"`},
	} {
		if got, ok := app.SearchTerm(c.field, c.in); !ok || got != c.want {
			t.Errorf("%s %q -> %q %v, want %q", c.field, c.in, got, ok, c.want)
		}
	}
	for _, bad := range []string{"a\nb", "a\x00b", "a\tb", "a\rb"} {
		if _, ok := app.SearchTerm("sku", bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSearchValuesTravelAsVariablesNeverInTheQueryText(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	op := editedCreate(t, "single", "q-1", func(p map[string]any) { variantsOf(p)[0].(map[string]any)["sku"] = `EVIL"} ){ id } #` })
	e.outbox(op)
	for _, r := range e.shop.Requests() {
		if strings.Contains(r.Query, "EVIL") || strings.Contains(r.Query, singleCloudID) {
			t.Errorf("%s has a value in its text", r.Op)
		}
	}
	found := false
	for _, r := range e.shop.Requests() {
		var q string
		_ = json.Unmarshal(r.Variables["q"], &q)
		if r.Op == "FindVariants" && strings.Contains(q, `EVIL\"`) {
			found = true
		}
	}
	if !found {
		t.Error("the search value did not travel escaped in the variable q")
	}
}

func TestPendingCreateCursorIsBounded(t *testing.T) {
	var list []byte
	for i := 0; i < 200; i++ {
		list = app.PendingAdd(list, fmt.Sprintf("op-%03d", i), fmt.Sprintf("gid://shopify/ProductVariant/%d", 1000000+i))
	}
	var entries []struct{ Op, V string }
	if err := json.Unmarshal(list, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 50 || len(list) > 8<<10 {
		t.Fatalf("%d entries, %d bytes", len(entries), len(list))
	}
	if entries[0].Op != "op-150" || entries[49].Op != "op-199" {
		t.Errorf("oldest must go first: %v ... %v", entries[0], entries[49])
	}
	if v, ok := app.PendingFind(list, "op-199"); !ok || v != "gid://shopify/ProductVariant/1000199" {
		t.Errorf("find %q %v", v, ok)
	}
	if _, ok := app.PendingFind(list, "op-001"); ok {
		t.Error("a dropped entry was found")
	}
	if _, ok := app.PendingFind([]byte(`junk`), "x"); ok {
		t.Error("junk found something")
	}
	// An id that is not a gid is never stored.
	if got := app.PendingAdd(nil, "op-x", "not-a-gid"); len(got) != 0 && string(got) != "[]" {
		t.Errorf("stored %s", got)
	}
}

func TestCreateLogsAndAcksCarryNoTitleSkuOrSecret(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.outbox(createFixture(t, "single"), createFixture(t, "grouped"))
	e2 := newEnv(t, fakeshop.Options{})
	e2.shop.AddProduct("A", "MUG-1", "", "ACTIVE")
	e2.shop.AddProduct("B", "MUG-1", "", "ACTIVE")
	e2.outbox(createFixture(t, "single"))
	for _, ev := range []*env{e, e2} {
		var all strings.Builder
		for _, l := range ev.em.Host.Logs {
			b, _ := json.Marshal(l)
			all.Write(b)
		}
		for _, a := range ev.em.Host.Acks {
			b, _ := json.Marshal(a)
			all.Write(b)
		}
		for _, secret := range []string{"Plain mug", "Linen shirt", "MUG-1", "LS-L-BLU", "5012345678900", "Stoneware", ev.shop.Token(), "myshopify.com"} {
			if strings.Contains(all.String(), secret) {
				t.Errorf("%q leaked into a log or an ack", secret)
			}
		}
	}
}
