package app

import (
	"errors"

	"github.com/universaltill/universal-till/sdk/plugin/channel"
)

// Per-ask budgets. The host gives the outbox and tick asks (and every ask but
// import) a 30 second deadline, import 5 minutes (ut-cloud channelhost Call),
// and a run killed at the deadline is lost work.
//
// The host paces a request by its cost_hint against the bucket the previous
// answer of the ask reported (bucket in api.go; ut-cloud channelhost pacing.go,
// ut-docs#4892/#4914): it waits for the points, and refuses with -5 a wait that
// does not fit the ask's deadline (acked rate_limited, retryable). A request
// without a report (the first of an ask) is not paced; there the host's
// back-off on THROTTLED (500 ms doubling, six attempts) remains. The budgets
// below are accounting INSIDE the plugin on top of that: call counts and
// Shopify-point sums that keep one ask small. A refusal ends the ask with an
// error and leaves the cursor or outbox untouched, so the next ask resumes.
//
// The budgets stop BETWEEN units of work, so every stop leaves the cursor or
// the outbox exactly where the next ask resumes. The host-call counts bound the
// chatter inside the host's own caps (2,000 HTTP, 5,000 host calls); a
// throttled request is retried by the host up to six times, so 40 requests are
// at most 240 HTTP calls on the wire.
const (
	drainHTTPBudget = 40  // outbox: requests before it stops starting operations
	drainHostBudget = 150 // outbox: all host calls (next, ack, log, cursor, submit, http)
	drainCostBudget = 600 // outbox: requested points before it stops starting operations
	// askCostBudget is when a paging loop (orders) stops starting another
	// page; askCostCap is the hard limit inside a page (line completion).
	askCostBudget = 1500
	askCostCap    = 1800
	// productFetchBudget stops a product re-read (the doorbell, ut-docs#7084)
	// from starting another batch: six batches of productsPerRead (6 x 747 points).
	productFetchBudget = 4600
	// importCostBudget is a points sum kept for the 5 minute deadline.
	importCostBudget = 9000
)

// Order throughput. These are deliberately small and NOT measured against
// Shopify: the hand-counted cost of the orders query (queries.go, Cost 560 for
// two orders) is an upper bound, and the real cost
// (extensions.cost.actualQueryCost) is only known after the development store
// run (README, "Verify first on the dev store"). Until then a tick reads at
// most orderPage*maxOrderPages = 4 orders. A shop with more says so in the
// answer ("more"), and the host asks again at its next pass instead of after
// 15 minutes (ut-docs#7757): 4 orders every 2 minutes are 2,880 a day. The
// first sweep starts when the shop connected, never at its oldest order. After
// the dev store run: read actualQueryCost, raise orderPage and maxOrderPages,
// lower the cost hint.
const (
	orderPage     = 2
	maxOrderPages = 2 // per tick; the rest resumes from orders.after
	// maxOpenCount bounds the count of old open orders; more is "at least".
	maxOpenCount = 1000
	// maxFetchIDs is the most resource ids the host hands one fetch ask. A fetch
	// reads what its budget allows and defers the rest to the tick sweep.
	maxFetchIDs = 250
	// productsPerRead is how many named products one ProductsByID request
	// carries; with variantPage variants, the category read (ut-docs#7848) and
	// the 50 collection titles each (ut-docs#7870): 249 points a product, 747 a
	// request, well under 1,000 points (4 would be 996). It was 5 before the
	// collections were read.
	productsPerRead = 3
)

// spent counts what the current ask has used: requests, host calls
// (channel_http, submit, outbox, cursor, log) and requested GraphQL cost.
var spent struct {
	http, host, cost int
	// ignoredLogged: listing.fields_ignored is logged once per ask.
	ignoredLogged bool
	// multiVariantSkipped counts the names not pushed because the product has
	// several variants; logged once at the end of the outbox ask.
	multiVariantSkipped int
}

// errOverBudget stops an ask between units of work; the work resumes next ask.
var errOverBudget = errors.New("the ask used its budget")

// budgetedHandlers resets the counters at the start of every ask.
func budgetedHandlers(h channel.Handlers) channel.Handlers {
	out := channel.Handlers{}
	for k, f := range h {
		f := f
		out[k] = func(ev channel.Event) (any, error) {
			spent.http, spent.host, spent.cost, spent.ignoredLogged = 0, 0, 0, false
			spent.multiVariantSkipped = 0
			madeCollections = nil
			bucket = nil
			pullOrdersAfterDrain = false
			return f(ev)
		}
	}
	return out
}

// hostLog and cursorSet are the only ways the adapter logs or writes a
// cursor, so every host call is counted.
func hostLog(level int, code string, fields map[string]any) {
	spent.host++
	channel.Log(level, code, fields)
}

func cursorSet(key string, val []byte) error {
	spent.host++
	return channel.CursorSet(key, val)
}
