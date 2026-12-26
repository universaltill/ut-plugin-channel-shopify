//go:build !wasip1

package app_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/sdk/plugin/channel"

	"github.com/universaltill/ut-plugin-channel-shopify/internal/fakeshop"
)

var orderTopics = []string{"orders/create", "orders/updated"}

// ut-docs#7772: a new order must reach the shop in seconds. Without these
// subscriptions it waits for the 15 minute tick.
func TestRegisterSubscribesTheOrderAndUninstallTopicsWithIdsOnly(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	topics := append([]string{"app/uninstalled", "customers/redact"}, orderTopics...)
	got, err := e.register(cb, topics, channel.WebhookModeEnsure)
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range append([]string{"app/uninstalled"}, orderTopics...) {
		if got.Topics[tp].State != channel.TopicRegistered {
			t.Errorf("%s: %+v, want registered", tp, got.Topics[tp])
		}
	}
	// The privacy topics are app configuration, not a subscription.
	if got.Topics["customers/redact"].State != channel.TopicUnsupported {
		t.Errorf("customers/redact: %+v", got.Topics["customers/redact"])
	}
	// The buyer's name, address, email and phone never leave Shopify in a webhook.
	want := map[string]string{"ORDERS_CREATE": "id,admin_graphql_api_id,updated_at", "ORDERS_UPDATED": "id,admin_graphql_api_id,updated_at", "APP_UNINSTALLED": "id"}
	for _, s := range e.shop.Subscriptions() {
		if f := strings.Join(s.IncludeFields, ","); f != want[s.Topic] {
			t.Errorf("%s include fields %q, want %q", s.Topic, f, want[s.Topic])
		}
	}
	if n := len(e.shop.Subscriptions()); n != 3 {
		t.Fatalf("%d subscriptions, want 3", n)
	}
}

// An order topic is never subscribed without the field filter: a refusal of the
// filter leaves the topic failed (the tick still reads the order) instead of
// asking Shopify to send the buyer's details.
func TestOrderTopicsAreNeverSubscribedWithTheFullBody(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	e.shop.RefuseIncludeFields(true)
	got, err := e.register(cb, append([]string{"products/update"}, orderTopics...), channel.WebhookModeEnsure)
	if err != nil {
		t.Fatal(err)
	}
	if got.Topics["products/update"].State != channel.TopicRegistered {
		t.Errorf("products/update: %+v", got.Topics["products/update"])
	}
	for _, tp := range orderTopics {
		if got.Topics[tp].State != channel.TopicFailed || got.Topics[tp].Code != "fields_refused" {
			t.Errorf("%s: %+v, want failed:fields_refused", tp, got.Topics[tp])
		}
	}
	if n := len(e.shop.Subscriptions()); n != 1 {
		t.Fatalf("%d subscriptions, want only the product one", n)
	}
}

// The reduced body still names the order.
func TestTheReducedOrderBodyIsADoorbell(t *testing.T) {
	e := newEnv(t, fakeshop.Options{})
	body := []byte(`{"id":5001,"admin_graphql_api_id":"gid://shopify/Order/5001","updated_at":"2026-10-22T10:12:00Z"}`)
	for _, tp := range orderTopics {
		var out channel.WebhookResult
		raw := e.ask(channel.AskWebhook, channel.WebhookInput{Headers: e.shop.WebhookHeaders("w-1", tp, body), Body: body})
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if out.Event != channel.EventOrderChanged || len(out.ResourceIDs) != 1 || out.ResourceIDs[0] != "gid://shopify/Order/5001" {
			t.Errorf("%s: %+v", tp, out)
		}
	}
}
