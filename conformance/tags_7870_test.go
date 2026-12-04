//go:build !wasip1

package conformance_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/conformance"
	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

// tagRules is the Shopify-specific rule for a manifest whose push_fields lists
// "tags" (0.11.0, ut-docs#7870): an imported listing carries the additive
// `collections` key, and a listing.upsert whose payload carries `tags` is
// accepted (acked with the variant gid) with no write but a collection create
// and a collection add: never a removal, never a delete, never a product write.
// It lives here, not in suite.go, which stays a copy of the demo repo's suite.
var tagWrites = map[string]bool{"CollectionCreate": true, "CollectionAddProducts": true}

func tagRules(t testing.TB, tg conformance.Target) []string {
	t.Helper()
	var v []string
	shop := tg.NewShop()
	fake := shop.(*fakeshop.Shop)
	product, variant := fake.ProductIDs()[2], fake.VariantIDs(3)[0]
	fake.SetCategory(product, "Mugs", "", "VIP", "Sale")
	em := conformance.NewEmulator(t, tg.Handlers, shop, tg.Account, tg.CredentialHeader, tg.Credential)
	for i := 0; i < 40; i++ {
		r := em.Ask(channel.AskImport, struct{}{})
		if r.Err != nil {
			return append(v, "import ask: "+r.Err.Error())
		}
		var ans struct {
			Done bool `json:"done"`
		}
		if _ = json.Unmarshal(r.Answer, &ans); ans.Done {
			break
		}
	}
	found := false
	for _, b := range em.Host.Submitted {
		if b.Kind != channel.KindListing {
			continue
		}
		for _, raw := range b.Records {
			var l struct {
				ExternalID  string   `json:"external_id"`
				Collections []string `json:"collections"`
			}
			if json.Unmarshal(raw, &l) == nil && l.ExternalID == product {
				found = strings.Join(l.Collections, "|") == "VIP|Sale"
			}
		}
	}
	if !found {
		v = append(v, "the imported listing must carry collections [VIP Sale]")
	}
	seen := len(em.Seen())
	em.Host.Outbox = append(em.Host.Outbox, channel.OutboxOp{ID: "tags-ok", Kind: channel.OpListingUpsert, ExternalID: variant,
		Payload: json.RawMessage(`{"cloud_id":"c","external_id":"` + variant + `","name":"n","status":"active","tags":["Sale","Gifts"],` +
			`"changed":{"tags":{"was":[],"at":"2026-10-23T00:00:00Z"}},` +
			`"variants":[{"external_id":"` + variant + `","cloud_id":"c","price_minor":810,"currency":"GBP","tax_included":true}]}`)})
	if r := em.Ask(channel.AskOutbox, struct{}{}); r.Err != nil {
		return append(v, "outbox ask: "+r.Err.Error())
	}
	if a, ok := em.Host.Acks["tags-ok"]; !ok || a.Error != nil || a.ExternalID != variant {
		v = append(v, "an upsert with tags must be acknowledged with the variant's gid")
	}
	for _, s := range em.Seen()[seen:] {
		if strings.EqualFold(s.Method, "DELETE") || (isMutation(s) && !tagWrites[opName(s)]) {
			v = append(v, "a tag send sent a write that is not a collection add: "+s.Method+" "+opName(s))
		}
	}
	if got := strings.Join(fake.Collections(product), "|"); got != "VIP|Sale|Gifts" {
		v = append(v, "the product must stay in VIP and Sale and join Gifts, got "+got)
	}
	return v
}

func TestTheRealAdapterSendsTagsAsCollectionAddsOnly(t *testing.T) {
	if got := tagRules(t, shopifyTarget()); len(got) != 0 {
		t.Fatal(got)
	}
}

// The self-test: an adapter that drops the collections on import and takes the
// product out of a collection on a tag send fails it.
func TestTagRulesCatchAnAdapterThatRemovesMembership(t *testing.T) {
	tg := broken(channel.Handlers{
		channel.AskImport: func(channel.Event) (any, error) { return map[string]any{"done": true}, nil },
		channel.AskOutbox: func(channel.Event) (any, error) {
			ops, _ := channel.OutboxNext(10)
			for _, op := range ops {
				post("CollectionRemoveProducts", `mutation CollectionRemoveProducts($id: ID!, $productIds: [ID!]!) { collectionRemoveProducts(id: $id, productIds: $productIds) { job { id } userErrors { field } } }`,
					map[string]any{"id": "gid://shopify/Collection/700001", "productIds": []string{"gid://shopify/Product/1003"}}, 10)
				_ = channel.OutboxAck(op.ID, channel.Ack{ExternalID: "gid://shopify/Product/9"})
			}
			return nil, nil
		}})
	got := tagRules(t, tg)
	wantViolation(t, got, "must carry collections")
	wantViolation(t, got, "variant's gid")
	wantViolation(t, got, "not a collection add")
	wantViolation(t, got, "join Gifts")
}
