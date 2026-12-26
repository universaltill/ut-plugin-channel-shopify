package app

// Every GraphQL operation the adapter sends. The texts are compile-time
// constants: a value, an id or a cursor is NEVER put into a text, it goes in
// the variables object (contract section 3). queries_test.go pins that, and
// that no operation deletes anything (the contract has no delete).
//
// Field and input names are written against the Admin GraphQL API 2026-10 and
// have only been exercised against internal/fakeshop; the owner's development
// store run (ut-docs#4773 OWNER ACTION) is what proves them against Shopify.
// Costs are hand-counted upper bounds of the REQUESTED cost, kept under
// Shopify's 1,000-point single-query limit, and go to the host as the
// channel_http cost_hint. The host stores the hint and does not pace by it yet
// (budget.go).

// VERIFY FIRST ON THE DEV STORE (README, "Verify first on the dev store"):
// every Shopify name written from memory lives in this block, so a correction
// is one line. None of them has been run against Shopify yet.
const (
	// Every discount taken off a line: the line's own and its allocated share
	// of an order-level code. discountAllocations is Shopify's documented
	// complete source; a line's discountedTotalSet is NOT relied on (it may
	// leave the order-level allocations out). The record's discount is the
	// sum of these.
	fLineAllocations = `discountAllocations { allocatedAmountSet { shopMoney { amount currencyCode } } }`
	// The order-level tax (tax-excluded shops: tax_added_minor is this, not the
	// sum of the per-line taxes, which can be a cent off after rounding) and
	// all the shipping lines of an order (not just the first).
	fOrderTax      = `totalTaxSet { shopMoney { amount currencyCode } }`
	fShippingLines = `shippingLines(first: ` + shippingLinesAsked + `) { nodes { discountedPriceSet { shopMoney { amount currencyCode } } taxLines { rate priceSet { shopMoney { amount currencyCode } } } } }`
	// The compare-and-set field of inventorySetQuantities: required on every
	// quantity; null turns the compare off.
	fCompareField = "changeFromQuantity"
	// Location.isActive: whether the location is in use. The connect test
	// reports it as location_list[].active (ut-docs#5008).
	fLocationActive = "isActive"
	// Shopify's own idempotency directive for inventorySetQuantities. The
	// Idempotency-Key HTTP header is NOT a Shopify feature: it is only a signal
	// to the host that the POST is safe to re-send.
	dIdempotent = `@idempotent(key: $key)`
	// Suffixes that give the two mutations of one stock.set op their own
	// idempotency keys (an op id is at most 128 characters; Shopify allows more).
	keyActivate, keyNew = ":activate", ":new"
	// The location a fulfilment order is assigned to. Shopify refuses a
	// fulfillment whose fulfilment orders sit at different locations, so the
	// adapter sends one fulfillmentCreate per location.
	fFOLocation = `assignedLocation { location { id } }`

	// The category of a product (ut-docs#4944): the merchant's free-text
	// productType, the standard category (an object: only its name is read)
	// and the FIRST collection. collections needs first/last. Verified read-only
	// against the Admin API 2026-10 (README rows).
	fCategory = `productType category { name fullName } collections(first: 10, sortKey: TITLE) { nodes { title ruleSet { appliedDisjunctively } } } catMeta: metafield(namespace: $cns, key: $ckey) { value }`
	// ut-docs#7870: the import and the doorbell re-read ALSO list every collection the
	// product is in (manual and smart, the shop's order, at most collectionsAsked)
	// under the alias allCollections: they go to the cloud as the listing's
	// `collections` (it turns the ones that are not the category into item tags).
	// The category pick keeps its own read above (fCategory: 10, by title, with the
	// ruleSet; ut-docs#7848), and so does the price push (mVariantLookup).
	collectionsAsked = "50"
	fCollectionsAll  = `allCollections: collections(first: ` + collectionsAsked + `) { nodes { title } }`
	// The product's primary image for the import: the first media (Product.featuredMedia,
	// a Media; only a MediaImage has image { url }). Only its url and id are read.
	fFeatured = `featuredMedia { id ... on MediaImage { image { url } } }`
	// ut-docs#7101: every product image in the merchant's order, with its alt text.
	// Verified against shopify.dev Admin GraphQL 2026-10 (2026-11-26): Product.media(first)
	// is a MediaConnection; MediaImage has alt (String) and image { url } (null until READY);
	// Product.isGiftCard is Boolean!. ProductVariant.media is current (ProductVariant.image
	// is deprecated), so the variant's images are read with media(first: 1) and matched by id.
	fMedia        = `media(first: 10) { nodes { id ... on MediaImage { alt image { url } } } }`
	fVariantMedia = `media(first: 1) { nodes { id } }`
	// Product.isGiftCard (ut-docs#7099, ADR-0220).
	fGiftCard = `isGiftCard`
	// The product fields an import row and a doorbell re-read share.
	productFields = `id title descriptionHtml status updatedAt tags ` + fCategory + ` ` + fCollectionsAll + ` ` + fFeatured + ` ` + fMedia + ` ` + fGiftCard + ` variants(first: $vfirst) { ` + pageInfo + ` nodes { ` + variantFields + ` } }`
	// What the name and status push decide from (ut-docs#5014), read ONCE per op:
	// the title, the status, updatedAt (the "Shopify edited it later" guard) and
	// the number of variants (a title is only written to a single-variant
	// product, whose item name equals the product title). variantsCount is
	// { count } in the Admin API; README row "variantsCount".
	fProductState = `title status updatedAt variantsCount { count }`
	// ProductStatus values (README row "ProductStatus"). Only ACTIVE <-> DRAFT is
	// ever written; ARCHIVED is never touched.
	sActive, sDraft, sArchived = "ACTIVE", "DRAFT", "ARCHIVED"
	// ProductUpdateInput fields written besides productType (title, status).
	kTitle, kStatus = "title", "status"
	// The compare-at price of a variant (decimal string or null).
	fCompareAt = `compareAtPrice`
	// productUpdate takes product: ProductUpdateInput!; the adapter sets
	// productType and nothing else (never a collection, never the standard
	// category). The payload's userErrors are UserError: field and message,
	// no code.
	mProductType             = `productUpdate(product: $product) { userErrors { field } }`
	kProductID, kProductType = "id", "productType"
	// The one productUpdate of an op carries productType, title and status
	// together (only the ones to change).
	// Suffix that gives the productType write of one listing.upsert op its own
	// idempotency key (the price write uses the op id).
	keyType = ":type"

	// Product creation (ut-docs#7358, ADR-0232, contract 8.7). Every name below
	// is written from memory of the Admin API 2026-10 and has only run against
	// internal/fakeshop: README "Verify first on the dev store" lists each.
	// productCreate takes product: ProductCreateInput! (title, descriptionHtml,
	// productType, status, tags, productOptions [{name, values [{name}]}]) and
	// answers the plain UserError (field, no code); productVariantsBulkCreate
	// takes ProductVariantsBulkInput (price, barcode, inventoryItem {sku,
	// tracked}, optionValues [{optionName, name}]) and answers codes.
	mProductCreate = `productCreate(product: $product, media: $media) { product { id updatedAt variants(first: 1) { nodes { id } } media(first: 10) { nodes { id } } } userErrors { field } }`
	mVariantsBulk  = `productVariantsBulkCreate(productId: $productId, variants: $variants) { productVariants { id } userErrors { code } }`
	// What a product holds, read after a find hit and as the final read of a
	// create: status, tags, updatedAt and its variants (at most maxVariants).
	fProductVariantsRead                                           = `id updatedAt status tags variants(first: 100) { nodes { id sku barcode selectedOptions { name value } } }`
	kProductOptions, kOptionName, kOptionValues, kOptionOptionName = "productOptions", "name", "values", "optionName"
	kTags, kInventoryItem, kTracked, kBarcode, kPrice, kSKU        = "tags", "inventoryItem", "tracked", "barcode", "price", "sku"
	kVariantOptionValues                                           = "optionValues"
	// The marker tag of a product made from a Universal Till item.
	tagPrefix = "ut:"
	// keyCreate suffixes: none. The create carries NO Idempotency-Key (the host
	// would re-send it); a retry finds the product by tag or by cursor.
	// Search fields of products(query:) and productVariants(query:).
	sTag, sSKU, sBarcode = "tag", "sku", "barcode"

	// Cancel and refund (ut-docs#4774). The operation roots, the argument and
	// input names, the enum values and the user-error fields of orderCancel,
	// refundCreate and suggestedRefund, all written from memory of the Admin
	// API 2026-10. README "Verify first on the dev store" has a row for each.
	rOrderCancel  = `orderCancel`
	rRefundCreate = `refundCreate`
	rSuggested    = `suggestedRefund`
	rJob          = `job`
	// totalRefundedSet: the money refunded so far on an Order (verified on the
	// orders read) and, written from memory, the money one Refund moved
	// (Refund.totalRefundedSet, README row "Refund.totalRefundedSet").
	fTotalRefunded = `totalRefundedSet { shopMoney { amount currencyCode } }`
	// orderCancel is an asynchronous job in Shopify: the answer says the job
	// was accepted. refund:true gives the buyer the money back (the cloud's
	// confirmation marks every unit refunded); notifyCustomer stays false; the
	// staff note is a constant, never customer text.
	mOrderCancel = rOrderCancel + `(orderId: $orderId, reason: $reason, restock: $restock, refund: $refund, notifyCustomer: $notifyCustomer, staffNote: $staffNote) ` +
		`{ job { id done } orderCancelUserErrors { field message } userErrors { field message } }`
	fCancelUserErrors = `orderCancelUserErrors`
	// The state of the cancel job, read once when orderCancel says it is not
	// done. A Job has an id and a done flag and, as remembered, nothing that
	// says how it ended: a job done without the order cancelled is how a
	// failure shows (the order is read again).
	mCancelJob = rJob + `(id: $id) { id done }`
	// Text (lower case, a substring of the user error's message) of the answer
	// orderCancel gives while an earlier cancel of the same order is still
	// running. Written from memory: the wording is unverified.
	cancelInProgressText = "in progress"
	fUserErrors          = `userErrors`
	// The price push reads the variant first: the cloud's external id for an
	// item is the VARIANT id, so the product to update comes from here.
	// productVariant(id:), its product { id } and price (a decimal string) are
	// written from memory: README row "productVariant(id:)".
	mVariantLookup = `productVariant(id: $id) { id sku barcode product { id descriptionHtml tags ` + fProductState + ` ` + fCategory + ` } price }`
	// refundCreate takes the op id as Shopify's own idempotency key too
	// (ADR-0169 section 3: mandatory on refund mutations).
	// refund { totalRefundedSet } (Refund.totalRefundedSet, a MoneyBag) is what
	// the refund moved: the adapter acks it as refunded_amount_minor (R1).
	mRefundCreate = rRefundCreate + `(input: $input) ` + dIdempotent + ` { refund { id ` + fTotalRefunded + ` } userErrors { field } }`
	// What Shopify would refund for these lines: the amount (tax, discounts and
	// rounding are Shopify's) and the transactions it proposes.
	fSuggestedRefund = rSuggested + `(refundLineItems: $items) { amountSet { shopMoney { amount currencyCode } } ` +
		`suggestedTransactions { gateway parentTransaction { id } amountSet { shopMoney { amount currencyCode } presentmentMoney { amount currencyCode } } } }`
	// Input keys of refundCreate (RefundInput, RefundLineItemInput,
	// OrderTransactionInput) and of orderCancel's variables.
	kOrderID, kNotify, kNote, kRefundLines, kTransactions = "orderId", "notify", "note", "refundLineItems", "transactions"
	kLineID, kQuantity, kRestockType, kLocationID         = "lineItemId", "quantity", "restockType", "locationId"
	kParentID, kKind, kGateway, kAmount                   = "parentId", "kind", "gateway", "amount"
	vReason, vRestock, vRefund, vNotifyCustomer, vNote    = "reason", "restock", "refund", "notifyCustomer", "staffNote"
	// Enum values: OrderCancelReason, RefundLineItemRestockType, the transaction
	// kind, and the display fulfilment statuses.
	reasonCustomer, reasonInventory, reasonFraud, reasonOther = "CUSTOMER", "INVENTORY", "FRAUD", "OTHER"
	restockReturn, restockCancel, restockNone                 = "RETURN", "CANCEL", "NO_RESTOCK"
	kindRefund                                                = "REFUND"
	statusUnfulfilled, statusFulfilled                        = "UNFULFILLED", "FULFILLED"
	statusPartly, statusInProgress                            = "PARTIALLY_FULFILLED", "IN_PROGRESS"
	// The refunds of an order and their lines, as the order query reads them.
	fOrderRefunds = `refunds(first: ` + refundsAsked + `) { refundLineItems(first: ` + refundLinesAsked + `) { nodes { quantity restockType lineItem { id } } } }`
)

// How many refunds and refund lines per refund the order query reads. The
// query asks for ONE MORE than the cap (refundsAsked, refundLinesAsked), so an
// order that overflows is seen and refused rather than silently under-counted.
// queries_test.go pins asked == cap + 1.
const (
	maxRefunds       = 5
	maxRefundLines   = 20
	refundsAsked     = "6"
	refundLinesAsked = "21"
	// shippingLinesAsked: one more than maxShippingLines, so an order with
	// more shipping lines is seen and refused, not under-counted.
	maxShippingLines   = 10
	shippingLinesAsked = "11"
	// maxLocations is how many locations a shop is read for; a shop with more
	// is logged (stock.locations_truncated), never dropped silently.
	maxLocations = 20
)

const variantFields = `id updatedAt sku barcode price ` + fCompareAt + ` taxable selectedOptions { name value } inventoryItem { tracked } ` + fVariantMedia

const pageInfo = `pageInfo { hasNextPage endCursor }`

// The order fields select ONLY what the order record needs. Customer name,
// email, phone and street address are not selected anywhere but qContact.
const lineFields = `id name sku quantity currentQuantity variant { id } ` +
	`originalUnitPriceSet { shopMoney { amount currencyCode } } ` +
	fLineAllocations + ` ` +
	`taxLines { rate priceSet { shopMoney { amount currencyCode } } }`

const orderFields = `id name createdAt updatedAt cancelledAt currencyCode taxesIncluded ` +
	`displayFinancialStatus displayFulfillmentStatus ` +
	`totalPriceSet { shopMoney { amount currencyCode } } ` +
	fTotalRefunded + ` ` +
	fOrderTax + ` ` + fShippingLines + ` ` +
	fOrderRefunds + ` ` +
	`lineItems(first: $lfirst) { ` + pageInfo + ` nodes { ` + lineFields + ` } }`

var (
	qConnectTest = queryDef{Name: "ConnectTest", Cost: 70, Text: `query ConnectTest { shop { name } ` +
		`currentAppInstallation { accessScopes { handle } } locations(first: 50, includeInactive: true) { nodes { id name ` + fLocationActive + ` } } ` +
		`productsCount { count } ordersCount { count } }`}

	// Cost: productPage (3) x 249 = 747. A product is 178 points plus the category
	// read of ut-docs#7848 (10 collections with their ruleSet and the metafield: 21)
	// plus the 50 collection titles of ut-docs#7870. Four products would be 996:
	// too close to the 1,000-point limit for a hand count, so the page is 3.
	qProducts = queryDef{Name: "Products", Cost: 747, Text: `query Products($first: Int!, $after: String, $vfirst: Int!, $cns: String!, $ckey: String!) { ` +
		`shop { currencyCode taxesIncluded } products(first: $first, after: $after, sortKey: ID) { ` + pageInfo +
		` nodes { ` + productFields + ` } } }`}

	// qProductsByID re-reads named products in ONE request (the product
	// doorbell, ut-docs#7084): the same fields as the import, so a re-read row
	// equals an imported row. A node that is null is gone or not readable.
	// Cost: productsPerRead (3) x 249, as qProducts.
	qProductsByID = queryDef{Name: "ProductsByID", Cost: 747, Text: `query ProductsByID($ids: [ID!]!, $vfirst: Int!, $cns: String!, $ckey: String!) { ` +
		`shop { currencyCode taxesIncluded } nodes(ids: $ids) { ... on Product { ` + productFields + ` } } }`}

	// Webhook subscriptions (ut-docs#7084). webhookSubscriptions lists only
	// the subscriptions this app created. userErrors select field and message
	// only to be classified (the message can echo the callback URL: it is
	// never logged or returned). Names are from the Admin API docs; none has run
	// against a real store (README, "Verify first on the dev store").
	qWebhookList = queryDef{Name: "WebhookList", Cost: 20, Text: `query WebhookList($first: Int!, $topics: [WebhookSubscriptionTopic!]) { ` +
		`webhookSubscriptions(first: $first, topics: $topics) { nodes { id topic uri } } }`}

	qWebhookCreate = queryDef{Name: "WebhookCreate", Cost: 10, Mutation: true, Text: `mutation WebhookCreate($topic: WebhookSubscriptionTopic!, $sub: WebhookSubscriptionInput!) { ` +
		`webhookSubscriptionCreate(topic: $topic, webhookSubscription: $sub) { webhookSubscription { id } userErrors { field message } } }`}

	qWebhookUpdate = queryDef{Name: "WebhookUpdate", Cost: 10, Mutation: true, Text: `mutation WebhookUpdate($id: ID!, $sub: WebhookSubscriptionInput!) { ` +
		`webhookSubscriptionUpdate(id: $id, webhookSubscription: $sub) { webhookSubscription { id } userErrors { field message } } }`}

	qMoreVariants = queryDef{Name: "MoreVariants", Cost: 200, Text: `query MoreVariants($id: ID!, $first: Int!, $after: String) { ` +
		`node(id: $id) { ... on Product { variants(first: $first, after: $after) { ` + pageInfo + ` nodes { ` + variantFields + ` } } } } }`}

	qShopCurrency = queryDef{Name: "ShopCurrency", Cost: 5, Text: `query ShopCurrency { shop { currencyCode taxesIncluded } }`}

	qLocations = queryDef{Name: "Locations", Cost: 30, Text: `query Locations($first: Int!) { locations(first: $first, sortKey: ID) { nodes { id } } }`}

	qLevels = queryDef{Name: "Levels", Cost: 300, Text: `query Levels($id: ID!, $first: Int!, $after: String) { location(id: $id) { ` +
		`inventoryLevels(first: $first, after: $after) { ` + pageInfo + ` nodes { updatedAt item { tracked variant { id } } ` +
		`quantities(names: ["available"]) { quantity } } } } }`}

	qOrders = queryDef{Name: "Orders", Cost: 560, Text: `query Orders($first: Int!, $after: String, $query: String, $lfirst: Int!) { ` +
		`orders(first: $first, after: $after, query: $query, sortKey: UPDATED_AT) { ` + pageInfo + ` nodes { ` + orderFields + ` } } }`}

	// qOpenOrders counts orders, it reads none. QueryRoot.ordersCount takes query
	// and limit (default 10,000); precision is EXACT or AT_LEAST. Cost is a guess
	// (README, "Verify first on the dev store").
	qOpenOrders = queryDef{Name: "OpenOrders", Cost: 10, Text: `query OpenOrders($query: String!, $limit: Int!) { ` +
		`ordersCount(query: $query, limit: $limit) { count precision } }`}

	qOrder = queryDef{Name: "Order", Cost: 300, Text: `query Order($id: ID!, $lfirst: Int!) { order(id: $id) { ` + orderFields + ` } }`}

	qOrderLines = queryDef{Name: "OrderLines", Cost: 250, Text: `query OrderLines($id: ID!, $first: Int!, $after: String) { ` +
		`node(id: $id) { ... on Order { lineItems(first: $first, after: $after) { ` + pageInfo + ` nodes { ` + lineFields + ` } } } } }`}

	// qContact is the ONLY operation that selects customer contact details.
	// Its answer goes to the person who opened the order and nowhere else.
	qContact = queryDef{Name: "Contact", Cost: 20, Text: `query Contact($id: ID!) { order(id: $id) { email phone ` +
		`shippingAddress { name address1 address2 city province zip country } } }`}

	qStockTarget = queryDef{Name: "StockTarget", Cost: 60, Text: `query StockTarget($id: ID!) { node(id: $id) { ... on ProductVariant { ` +
		`inventoryItem { id tracked inventoryLevels(first: 10) { nodes { location { id } quantities(names: ["available"]) { quantity } } } } } } ` +
		`locations(first: 3, sortKey: ID) { nodes { id } } }`}

	qInventorySet = queryDef{Name: "InventorySet", Cost: 10, Mutation: true, Text: `mutation InventorySet($input: InventorySetQuantitiesInput!, $key: String!) { ` +
		`inventorySetQuantities(input: $input) ` + dIdempotent + ` { userErrors { code } } }`}

	qInventoryActivate = queryDef{Name: "InventoryActivate", Cost: 10, Mutation: true, Text: `mutation InventoryActivate($item: ID!, $loc: ID!, $key: String!) { ` +
		`inventoryActivate(inventoryItemId: $item, locationId: $loc) ` + dIdempotent + ` { userErrors { field } } }`}

	qVariantPrice = queryDef{Name: "VariantPrice", Cost: 6, Text: `query VariantPrice($id: ID!, $cns: String!, $ckey: String!) { ` + mVariantLookup + ` }`}

	qProductType = queryDef{Name: "ProductType", Cost: 10, Mutation: true, Text: `mutation ProductType($product: ProductUpdateInput!) { ` + mProductType + ` }`}

	// image.upsert (ADR-0212): what the product holds (our sha in a product metafield,
	// the first media and its status), the media create from the signed URL, the
	// reorder that makes it primary, and the metafield that remembers its sha.
	// Names are from the Admin API docs; none has run against a real store.
	qProductImage = queryDef{Name: "ProductImage", Cost: 5, Text: `query ProductImage($id: ID!, $ns: String!, $key: String!, $mkey: String!, $gkey: String!) { product(id: $id) { id ` +
		`metafield(namespace: $ns, key: $key) { value } mediaRef: metafield(namespace: $ns, key: $mkey) { value } galleryRef: metafield(namespace: $ns, key: $gkey) { value } media(first: 10) { nodes { id status alt } } } }`}

	qProductCreateMedia = queryDef{Name: "ProductCreateMedia", Cost: 10, Mutation: true, Text: `mutation ProductCreateMedia($productId: ID!, $media: [CreateMediaInput!]!) { ` +
		`productCreateMedia(productId: $productId, media: $media) { media { id } mediaUserErrors { field } } }`}

	qProductReorderMedia = queryDef{Name: "ProductReorderMedia", Cost: 10, Mutation: true, Text: `mutation ProductReorderMedia($id: ID!, $moves: [MoveInput!]!) { ` +
		`productReorderMedia(id: $id, moves: $moves) { mediaUserErrors { field } } }`}

	qMetafieldsSet = queryDef{Name: "MetafieldsSet", Cost: 10, Mutation: true, Text: `mutation MetafieldsSet($metafields: [MetafieldsSetInput!]!) { ` +
		`metafieldsSet(metafields: $metafields) { userErrors { field } } }`}

	qVariantPrices = queryDef{Name: "VariantPrices", Cost: 20, Mutation: true, Text: `mutation VariantPrices($productId: ID!, $variants: [ProductVariantsBulkInput!]!) { ` +
		`productVariantsBulkUpdate(productId: $productId, variants: $variants) { userErrors { code } } }`}

	// Product creation (ut-docs#7358). The find queries read; the two mutations
	// are the only writes of a create besides qVariantPrices and qProductType.
	// Costs are hand-counted upper bounds (3 products; 50 variants with their product).
	qFindByTag = queryDef{Name: "FindByTag", Cost: 10, Text: `query FindByTag($q: String!) { products(first: 3, query: $q) { nodes { id status tags } } }`}

	qFindVariants = queryDef{Name: "FindVariants", Cost: 110, Text: `query FindVariants($q: String!, $first: Int!, $after: String) { ` +
		`productVariants(first: $first, query: $q, after: $after) { ` + pageInfo + ` nodes { id sku barcode product { id status updatedAt tags } } } }`}

	qProductVariants = queryDef{Name: "ProductVariants", Cost: 110, Text: `query ProductVariants($id: ID!) { node(id: $id) { ... on Product { ` + fProductVariantsRead + ` } } }`}

	qProductCreate = queryDef{Name: "ProductCreate", Cost: 10, Mutation: true, Text: `mutation ProductCreate($product: ProductCreateInput!, $media: [CreateMediaInput!]) { ` + mProductCreate + ` }`}

	qVariantsBulkCreate = queryDef{Name: "VariantsBulkCreate", Cost: 60, Mutation: true, Text: `mutation VariantsBulkCreate($productId: ID!, $variants: [ProductVariantsBulkInput!]!) { ` + mVariantsBulk + ` }`}

	// Collections (ut-docs#7848, ADR-0243). A category is a manual collection titled
	// with the leaf. Written against shopify.dev Admin GraphQL 2026-10 (checked 2026-12-04):
	// collectionCreate(collection: CollectionCreateInput!) with a title only (a manual collection has no
	// rule set), collectionAddProducts(id, productIds) and collectionRemoveProducts(id,
	// productIds). All three are marked Deprecated there (collectionUpdate with sources is
	// the successor) but still served: README "Verify first on the dev store". A rule-based
	// (smart) collection has a ruleSet and is never written. The create is unpublished by
	// default; it is not published here. Membership is only ever ADDED, except the one
	// move to a new leaf's collection (ADR-0243): a product leaves ONLY the manual
	// collection titled like the product type this adapter is replacing.
	fCollectionNode     = `id title ruleSet { appliedDisjunctively } managed: metafield(namespace: $ns, key: $key) { value } productsCount { count }`
	qProductCollections = queryDef{Name: "ProductCollections", Cost: 40, Text: `query ProductCollections($id: ID!, $ns: String!, $key: String!) { node(id: $id) { ... on Product { ` +
		`collections(first: 50) { nodes { ` + fCollectionNode + ` } } } } }`}

	qCollectionFind = queryDef{Name: "CollectionFind", Cost: 40, Text: `query CollectionFind($q: String!, $ns: String!, $key: String!, $after: String) { collections(first: 50, after: $after, query: $q) { nodes { ` + fCollectionNode + ` } pageInfo { hasNextPage endCursor } } }`}

	// ut-docs#7848: collectionCreate(collection: CollectionCreateInput!) and
	// collectionUpdate(collection: CollectionUpdateInput!) (id, title) are the current
	// forms; `input: CollectionInput` is deprecated. Verified on shopify.dev 2026-12-04.
	qCollectionCreate = queryDef{Name: "CollectionCreate", Cost: 10, Mutation: true, Text: `mutation CollectionCreate($collection: CollectionCreateInput!) { ` +
		`collectionCreate(collection: $collection) { collection { id } userErrors { field } } }`}
	qCollectionUpdate = queryDef{Name: "CollectionUpdate", Cost: 10, Mutation: true, Text: `mutation CollectionUpdate($collection: CollectionUpdateInput!) { ` +
		`collectionUpdate(collection: $collection) { collection { id } userErrors { field } } }`}

	qCollectionAddProducts = queryDef{Name: "CollectionAddProducts", Cost: 10, Mutation: true, Text: `mutation CollectionAddProducts($id: ID!, $productIds: [ID!]!) { ` +
		`collectionAddProducts(id: $id, productIds: $productIds) { collection { id } userErrors { field } } }`}

	qCollectionRemoveProducts = queryDef{Name: "CollectionRemoveProducts", Cost: 10, Mutation: true, Text: `mutation CollectionRemoveProducts($id: ID!, $productIds: [ID!]!) { ` +
		`collectionRemoveProducts(id: $id, productIds: $productIds) { job { id } userErrors { field } } }`}

	// One inventory item's levels (the stock doorbell, ADR-0243): the same fields the
	// tick sweep reads, for the one item a webhook named.
	qItemLevels = queryDef{Name: "ItemLevels", Cost: 40, Text: `query ItemLevels($id: ID!) { inventoryItem(id: $id) { tracked variant { id } ` +
		`inventoryLevels(first: 10) { nodes { updatedAt location { id } quantities(names: ["available"]) { quantity } } } } }`}

	qFulfilmentOrders = queryDef{Name: "FulfilmentOrders", Cost: 20, Text: `query FulfilmentOrders($id: ID!) { order(id: $id) { ` +
		`cancelledAt displayFulfillmentStatus fulfillmentOrders(first: 10) { nodes { id status ` + fFOLocation + ` } } } }`}

	qFulfillmentCreate = queryDef{Name: "FulfillmentCreate", Cost: 10, Mutation: true, Text: `mutation FulfillmentCreate($fulfillment: FulfillmentInput!) { ` +
		`fulfillmentCreate(fulfillment: $fulfillment) { userErrors { field } } }`}

	// Cancel reads with qFulfilmentOrders (cancelledAt, display status).

	qCancelJob = queryDef{Name: "CancelJob", Cost: 5, Text: `query CancelJob($id: ID!) { ` + mCancelJob + ` }`}

	qOrderCancel = queryDef{Name: "OrderCancel", Cost: 10, Mutation: true, Text: `mutation OrderCancel($orderId: ID!, $reason: OrderCancelReason!, $restock: Boolean!, ` +
		`$refund: Boolean!, $notifyCustomer: Boolean, $staffNote: String) { ` + mOrderCancel + ` }`}

	// RefundState is what a refund reads first: is the order cancelled, in which
	// currency, how fulfilled and where (for a return), and what is already
	// refunded per line.
	qRefundState = queryDef{Name: "RefundState", Cost: 150, Text: `query RefundState($id: ID!) { order(id: $id) { ` +
		`cancelledAt currencyCode displayFulfillmentStatus ` + fTotalRefunded + ` ` + fOrderRefunds + ` fulfillmentOrders(first: 10) { nodes { id status ` + fFOLocation + ` } } } }`}

	qSuggestedRefund = queryDef{Name: "SuggestedRefund", Cost: 40, Text: `query SuggestedRefund($id: ID!, $items: [RefundLineItemInput!]!) { order(id: $id) { ` +
		fSuggestedRefund + ` } }`}

	qRefundCreate = queryDef{Name: "RefundCreate", Cost: 10, Mutation: true, Text: `mutation RefundCreate($input: RefundInput!, $key: String!) { ` + mRefundCreate + ` }`}
)
