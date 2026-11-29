//go:build !wasip1

package conformance_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/conformance"
	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
	"github.com/universaltill/ut-plugin-channel-shopify/src/app"
)

// TestShopifyAdapterPassesTheSuite wires the suite into CI: the adapter's
// handlers, its own fake Shopify, the manifest's credential header.
func TestShopifyAdapterPassesTheSuite(t *testing.T) {
	conformance.Run(t, shopifyTarget())
}

// isMutation tells a GraphQL write from a read: Shopify takes both as POST.
func isMutation(s conformance.Seen) bool {
	var b struct {
		Query string `json:"query"`
	}
	if json.Unmarshal(s.Body, &b) != nil {
		return s.Method != "GET" && s.Method != "HEAD"
	}
	return strings.HasPrefix(strings.TrimSpace(b.Query), "mutation")
}

func shopifyTarget() conformance.Target {
	probe := fakeshop.New(fakeshop.Options{})
	return conformance.Target{
		Handlers: app.Handlers(),
		NewShop:  func() conformance.Shop { return fakeshop.New(fakeshop.Options{}) },
		Account:  probe.Account(), CredentialHeader: fakeshop.Header, Credential: probe.Token(),
		IsWrite: isMutation, MaxCostHint: 1000, ExpectedProducts: 50,
		StockVariant: probe.VariantIDs(1)[0],
		WriteBack:    writeBack(probe),
	}
}

// writeBack wires checks 5 and 6 to the fake: a stock level and the three
// order write-backs, each with its own order of the seed.
func writeBack(probe *fakeshop.Shop) *conformance.WriteBack {
	variant, loc := probe.VariantIDs(1)[0], probe.Locations()[0]
	fake := func(s conformance.Shop) *fakeshop.Shop { return s.(*fakeshop.Shop) }
	const o1, o3, l3 = "gid://shopify/Order/5001", "gid://shopify/Order/5003", "gid://shopify/LineItem/6003"
	return &conformance.WriteBack{
		Stock: &conformance.StockRig{ExternalID: variant, Start: probe.Stock(variant, loc),
			Get: func(s conformance.Shop) int64 { return fake(s).Stock(variant, loc) },
			Set: func(s conformance.Shop, n int64) { fake(s).SetStock(variant, loc, n) }},
		Orders: []conformance.OrderRig{
			{Name: "fulfilment.create", Performed: func(s conformance.Shop) int { return fake(s).Performed("fulfil", o1) },
				LoseAnswer: func(s conformance.Shop) { fake(s).LoseAnswer("FulfillmentCreate", 1) },
				Op: channel.OutboxOp{ID: "w-fulfil", Kind: channel.OpFulfilmentCreate, ExternalID: o1,
					Payload: json.RawMessage(`{"external_order_id":"` + o1 + `","carrier":"Invented Post","tracking_number":"IP1"}`)}},
			{Name: "order.cancel", Performed: func(s conformance.Shop) int { return fake(s).Performed("cancel", o3) },
				LoseAnswer: func(s conformance.Shop) { fake(s).LoseAnswer("OrderCancel", 1) },
				Op: channel.OutboxOp{ID: "w-cancel", Kind: channel.OpOrderCancel, ExternalID: o3,
					Payload: json.RawMessage(`{"external_order_id":"` + o3 + `","reason":"out_of_stock","restock":true}`)}},
			{Name: "refund.create", Performed: func(s conformance.Shop) int { return fake(s).Performed("refund", o3) },
				LoseAnswer: func(s conformance.Shop) { fake(s).LoseAnswer("RefundCreate", 1) },
				Op: channel.OutboxOp{ID: "w-refund", Kind: channel.OpRefundCreate, ExternalID: o3,
					Payload: json.RawMessage(`{"external_order_id":"` + o3 + `","reason":"customer_request","restock":true,"currency":"GBP","max_amount_minor":1620,` +
						`"lines":[{"line_external_id":"` + l3 + `","quantity":2,"refunded_to":2,"restocked_to":2}]}`)}},
		},
	}
}

// createRules is the Shopify-specific rule for a manifest that declares
// item_create "push" (0.9.0, ut-docs#7358, contract 8.7): a create with a price
// of 0 is refused for good (invalid_price) before ANY write; a valid create is
// acknowledged with a variant gid and its writes are only the product create,
// the first variant's values, the other variants and the status. It lives here,
// not in suite.go, which stays a copy of the demo repo's suite.
var createWrites = map[string]bool{"ProductCreate": true, "VariantPrices": true, "VariantsBulkCreate": true, "ProductType": true}

func createPayload(price int) json.RawMessage {
	return json.RawMessage(`{"cloud_id":"c0a8f3d2-2b1e-4c55-9d6e-1a2b3c4d5e6f","name":"Owner published","status":"active","publish_status":"draft",` +
		`"variants":[{"cloud_id":"c0a8f3d2-2b1e-4c55-9d6e-1a2b3c4d5e6f","sku":"OWN-1","price_minor":` + strconv.Itoa(price) + `,"currency":"GBP","tax_included":false}]}`)
}

func opName(s conformance.Seen) string {
	var b struct {
		Name string `json:"operationName"`
	}
	_ = json.Unmarshal(s.Body, &b)
	return b.Name
}

func createRules(t testing.TB, tg conformance.Target) []string {
	t.Helper()
	var v []string
	shop := tg.NewShop()
	em := conformance.NewEmulator(t, tg.Handlers, shop, tg.Account, tg.CredentialHeader, tg.Credential)
	em.Host.Outbox = append(em.Host.Outbox,
		channel.OutboxOp{ID: "create-bad", Kind: channel.OpListingUpsert, ExternalID: "", CloudID: "c0a8f3d2-2b1e-4c55-9d6e-1a2b3c4d5e6f", Payload: createPayload(0)})
	if r := em.Ask(channel.AskOutbox, struct{}{}); r.Err != nil {
		return append(v, "outbox ask: "+r.Err.Error())
	}
	a, ok := em.Host.Acks["create-bad"]
	switch {
	case !ok:
		v = append(v, "a create was not answered")
	case a.Error == nil:
		v = append(v, "a create with a zero price was acknowledged as success")
	case a.Error.Code != "invalid_price" || a.Error.Retryable:
		v = append(v, "a create with a zero price must be refused non-retryably with invalid_price, got "+a.Error.Code)
	}
	for _, s := range em.Seen() {
		if isMutation(s) {
			v = append(v, "a refused create sent a write: "+opName(s))
		}
	}
	seen := len(em.Seen())
	em.Host.Outbox = append(em.Host.Outbox,
		channel.OutboxOp{ID: "create-ok", Kind: channel.OpListingUpsert, ExternalID: "", CloudID: "c0a8f3d2-2b1e-4c55-9d6e-1a2b3c4d5e6f", Payload: createPayload(500)})
	if r := em.Ask(channel.AskOutbox, struct{}{}); r.Err != nil {
		return append(v, "outbox ask: "+r.Err.Error())
	}
	if a, ok := em.Host.Acks["create-ok"]; !ok || a.Error != nil || !strings.HasPrefix(a.ExternalID, "gid://shopify/ProductVariant/") {
		v = append(v, "a valid create must be acknowledged with the first variant's gid")
	}
	for _, s := range em.Seen()[seen:] {
		if strings.EqualFold(s.Method, "DELETE") || (isMutation(s) && !createWrites[opName(s)]) {
			v = append(v, "a create sent a write that is not a create write: "+s.Method+" "+opName(s))
		}
	}
	return v
}

func TestTheRealAdapterCreatesOnlyWhatACreateMayWrite(t *testing.T) {
	if got := createRules(t, shopifyTarget()); len(got) != 0 {
		t.Fatal(got)
	}
}

// The self-test: an adapter that creates blindly (a write, then success) fails it,
// and so does one that deletes.
func TestCreateRulesCatchAnAdapterThatCreatesBlindly(t *testing.T) {
	tg := broken(channel.Handlers{channel.AskOutbox: func(channel.Event) (any, error) {
		ops, _ := channel.OutboxNext(10)
		for _, op := range ops {
			post("VariantPrices", priceMutation, map[string]any{"productId": "gid://shopify/Product/1001", "variants": []map[string]any{{"id": "gid://shopify/ProductVariant/2010", "price": "5.00"}}}, 10)
			_ = channel.OutboxAck(op.ID, channel.Ack{ExternalID: "gid://shopify/Product/9"})
		}
		return nil, nil
	}})
	got := createRules(t, tg)
	wantViolation(t, got, "acknowledged as success")
	wantViolation(t, got, "sent a write")
	wantViolation(t, got, "first variant's gid")
}

func TestCreateRulesCatchAnAdapterThatDeletes(t *testing.T) {
	tg := broken(channel.Handlers{channel.AskOutbox: func(channel.Event) (any, error) {
		ops, _ := channel.OutboxNext(10)
		for _, op := range ops {
			if strings.HasPrefix(op.ID, "create-ok") {
				post("Wipe", `mutation Wipe($id: ID!) { wipe(id: $id) { id } }`, map[string]any{"id": "gid://shopify/Product/1001"}, 10)
				_ = channel.OutboxAck(op.ID, channel.Ack{ExternalID: "gid://shopify/ProductVariant/2010"})
			} else {
				_ = channel.OutboxAck(op.ID, channel.Ack{Error: &channel.AckError{Code: "invalid_price"}})
			}
		}
		return nil, nil
	}})
	wantViolation(t, createRules(t, tg), "not a create write")
}
