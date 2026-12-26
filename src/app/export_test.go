//go:build !wasip1

package app

import "encoding/json"

// AllQueries lists every operation text, for the pinning tests.
func AllQueries() []string {
	var out []string
	for _, q := range []queryDef{qConnectTest, qProducts, qMoreVariants, qShopCurrency, qLocations, qLevels, qOrders, qOpenOrders, qOrder, qOrderLines, qContact,
		qProductsByID, qWebhookList, qWebhookCreate, qWebhookUpdate, qStockTarget, qInventorySet, qInventoryActivate, qVariantPrice, qVariantPrices, qProductType, qProductImage, qProductCreateMedia, qProductReorderMedia, qMetafieldsSet, qFulfilmentOrders, qFulfillmentCreate, qFindByTag, qFindVariants, qProductVariants, qProductCreate, qVariantsBulkCreate, qProductCollections, qCollectionFind, qCollectionCreate, qCollectionUpdate, qCollectionAddProducts, qCollectionRemoveProducts, qItemLevels,
		qOrderCancel, qCancelJob, qRefundState, qSuggestedRefund, qRefundCreate} {
		out = append(out, q.Text)
	}
	return out
}

// Clip, MaxTitleBytes and Budgets expose the text and cost limits to tests.
func Clip(s string, n int) string { return clip(s, n) }

const (
	MaxTitleBytes     = maxTitleBytes
	OrderPage         = orderPage
	MaxFetchIDs       = maxFetchIDs
	MaxOrderPages     = maxOrderPages
	DrainHTTPBudget   = drainHTTPBudget
	DrainHostBudget   = drainHostBudget
	DrainCostBudget   = drainCostBudget
	AskCostBudget     = askCostBudget
	AskCostCap        = askCostCap
	ImportCostBudget  = importCostBudget
	MaxTickStockPages = maxTickStockPages
	MaxProductFetch   = productsPerRead * 6
	MaxOpenCount      = maxOpenCount
)

// FirstOrderCost is the most the first order of an ask can cost: the orders
// page and every extra line page it may need.
var FirstOrderCost = qOrders.Cost + maxExtraLinePgs*qOrderLines.Cost

// ParseMoney, FormatMoney and RateBP expose the money helpers to tests.
func ParseMoney(a, c string) (int64, bool) { return parseMoney(a, c) }
func FormatMoney(m int64, c string) string { return formatMoney(m, c) }
func RateBP(r float64) (int64, bool)       { return rateBP(r) }

// OKGID exposes the id check to the tests.
func OKGID(t, id string) bool { return okGID(t, id) }

// Caps and patterns the pinning tests compare against the query texts.
const (
	MaxRefunds     = maxRefunds
	MaxRefundLines = maxRefundLines
	RefundsAsked   = refundsAsked
	LinesAsked     = refundLinesAsked
	MaxLocations   = maxLocations
	MaxShipLines   = maxShippingLines
	ShipLinesAsked = shippingLinesAsked
)

// Names written from memory, for the "verify first" test.
const (
	FLineAllocations     = fLineAllocations
	FFOLocation          = fFOLocation
	FOrderTax            = fOrderTax
	FShippingLines       = fShippingLines
	FCompareField        = fCompareField
	FCategory            = fCategory
	FCompareAt           = fCompareAt
	FLocationActive      = fLocationActive
	MProductType         = mProductType
	FProductState        = fProductState
	DIdempotent          = dIdempotent
	MOrderCancel         = mOrderCancel
	MCancelJob           = mCancelJob
	MRefundCreate        = mRefundCreate
	FTotalRefunded       = fTotalRefunded
	FSuggestedRefund     = fSuggestedRefund
	FOrderRefunds        = fOrderRefunds
	MProductCreate       = mProductCreate
	MVariantsBulk        = mVariantsBulk
	FProductVariantsRead = fProductVariantsRead
)

func CursorOK(s string) bool  { return cursorRe.MatchString(s) }
func AccountOK(s string) bool { return accountRe.MatchString(s) }
func AccountPattern() string  { return accountRe.String() }

// SpentHTTP is the requests the latest ask counted against its budget.
func SpentHTTP() int { return spent.http }

// StampAfter reports whether instant a is after b; ok is false when either does not parse.
func StampAfter(a, b string) (after, ok bool) {
	x, ok1 := parseStamp(a)
	y, ok2 := parseStamp(b)
	return x.after(y), ok1 && ok2
}

// MapProductJSON maps one Shopify product (the JSON of the import query's node)
// to the listing JSON the plugin submits, for the mapping tests.
func MapProductJSON(js string, taxesIncluded bool) (string, string) {
	var p gqlProduct
	if err := json.Unmarshal([]byte(js), &p); err != nil {
		return "", "bad_json:" + err.Error()
	}
	l, reason := mapProduct(&p, shopInfo{Currency: "GBP", TaxesIncluded: taxesIncluded})
	b, _ := json.Marshal(l)
	return string(b), reason
}

// SearchTerm, PendingAdd and PendingFind expose the create helpers to the tests.
func SearchTerm(field, v string) (string, bool)         { return searchTerm(field, v) }
func PendingAdd(list []byte, op, v string) []byte       { return pendingAdd(list, op, v) }
func PendingFind(list []byte, op string) (string, bool) { return pendingFind(list, op) }
