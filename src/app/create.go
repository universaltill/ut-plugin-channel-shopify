package app

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/universaltill/universal-till/sdk/plugin/channel"
)

// Product creation (ut-docs#7358, ADR-0232, contract 8.7): a listing.upsert
// without an external id. Look before creating (our tag, then SKU, then
// barcode), create one product as a DRAFT with its first variant, write that
// variant's absolute values, add the other variants, set ACTIVE last when the
// owner asked for it, and ack the first variant. Nothing is ever deleted: a
// failure after the product exists leaves it as a draft for the next attempt
// (which finds it by cursor or tag) and for the owner.

const (
	curPending = "create.pending"
	// maxPending bounds the cursor entries (oldest dropped); maxPendingBytes
	// keeps the whole value small next to the import cursors.
	maxPending      = 50
	maxPendingBytes = 8 << 10
	// bulkChunk is how many variants one productVariantsBulkCreate carries.
	bulkChunk = 50
	// skuChunk is how many SKUs one search ORs together.
	skuChunk    = 20
	maxFindPage = 2 // pages of findPage variants a search may read
	findPage    = 50
	maxNameRune = 255
	psDraft     = "draft"
	psActive    = "active"
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type createOption struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

type createVariant struct {
	CloudID       string   `json:"cloud_id"`
	SKU           string   `json:"sku"`
	Barcodes      []string `json:"barcodes"`
	PriceMinor    int64    `json:"price_minor"`
	Currency      string   `json:"currency"`
	TaxIncl       bool     `json:"tax_included"`
	TrackStock    *bool    `json:"track_stock"`
	Stock         *int64   `json:"stock"`          // ADR-0243: absolute quantity to set after the create; nil = none
	StockLocation string   `json:"stock_location"` // optional Location gid: activate and set the quantity THERE; "" = the shop's one location
	OptionVals    []string `json:"option_values"`
	sku, barcode  string   // trimmed, validated
}

// createImage is one entry of the create's images array (ADR-0243, ADR-0212): the
// shape of an image.upsert payload without the ids. Entry 0 is the primary.
type createImage struct {
	SHA256      string `json:"sha256"`
	ContentType string `json:"content_type"`
	FetchURL    string `json:"fetch_url"`
	Alt         string `json:"alt"`
}

const maxCreateImages = 10

type createPayload struct {
	Images        []createImage   `json:"images"`
	CloudID       string          `json:"cloud_id"`
	Name          string          `json:"name"`
	Description   string          `json:"description"`
	PublishStatus string          `json:"publish_status"`
	CategoryPath  []string        `json:"category_path"`
	Tags          json.RawMessage `json:"tags"` // ut-docs#7870: item tags, written as collection membership only
	Options       []createOption  `json:"options"`
	Variants      []createVariant `json:"variants"`
	// Attempts are the ids of earlier create operations of this item that the
	// cloud sent in the connection's current life (ut-docs#7757 review round 4
	// M1): a tagged product one of them made is resumed. Absent from an older
	// cloud: only this operation's own product is resumed.
	Attempts []string `json:"attempts"`
}

func (v createVariant) tracked() bool { return v.TrackStock == nil || *v.TrackStock }

// ownTag is the marker tag of an item.
func ownTag(cloudID string) string { return tagPrefix + strings.ToLower(cloudID) }

// opTag marks the product a create operation made (ut-docs#7757 review round 4
// M1). It starts with tagPrefix, so every reader of tags skips it like ownTag,
// and it is no uuid, so tagCloudID ignores it.
func opTag(opID string) string { return tagPrefix + "op:" + strings.ToLower(opID) }

// resumableBy reports whether a tagged product was made by this operation or
// by an earlier attempt the cloud names.
func resumableBy(tags []string, op channel.OutboxOp, p createPayload) bool {
	if hasTag(tags, opTag(op.ID)) {
		return true
	}
	for _, id := range p.Attempts {
		if id != "" && hasTag(tags, opTag(id)) {
			return true
		}
	}
	return false
}

// tagCloudID reads the cloud id out of a tag ut:<uuid>; "" when it is not one.
func tagCloudID(tag string) string {
	id, ok := strings.CutPrefix(tag, tagPrefix)
	if !ok || !uuidRe.MatchString(id) {
		return ""
	}
	return strings.ToLower(id)
}

func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, want) {
			return true
		}
	}
	return false
}

// searchTerm builds one term of a Shopify search query: field:"value" with
// backslash and double quote escaped. The result still travels as a VARIABLE.
// A value with a control character is refused (never searched, never written).
func searchTerm(field, v string) (string, bool) {
	if v == "" || !utf8.ValidString(v) {
		return "", false
	}
	var b strings.Builder
	b.WriteString(field + `:"`)
	for _, r := range v {
		switch {
		case r < 0x20 || r == 0x7f:
			return "", false
		case r == '\\' || r == '"':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String(), true
}

// codeOK is a SKU or barcode to write and search: valid, no control character.
func codeOK(s string) (string, bool) {
	t, ok := validCode(s)
	if !ok {
		return "", false
	}
	if t != "" {
		if _, ok := searchTerm(sSKU, t); !ok {
			return "", false
		}
	}
	return t, true
}

func foldKey(parts ...string) string {
	return strings.ToLower(strings.Join(parts, "\x00"))
}

// validateCreate checks every rule before any request (contract 8.7). It returns
// the ack code, or "" when the payload is fine.
func validateCreate(op channel.OutboxOp, p *createPayload) string {
	if !uuidRe.MatchString(p.CloudID) || (op.CloudID != "" && !strings.EqualFold(op.CloudID, p.CloudID)) {
		return "invalid_payload"
	}
	switch p.PublishStatus {
	case "", psDraft, psActive:
	default:
		return "invalid_payload"
	}
	if len(p.Options) > maxOptions || len(p.Variants) > maxVariants {
		return "variant_limit"
	}
	if len(p.Variants) == 0 {
		return "invalid_payload"
	}
	if _, ok := validTitle(p.Name); !ok || utf8.RuneCountInString(NormalizeText(p.Description)) > maxDescRunes {
		return "invalid_payload"
	}
	if len(p.Images) > maxCreateImages {
		return "invalid_payload"
	}
	for _, im := range p.Images {
		if !shaRe.MatchString(im.SHA256) || !imageTypes[im.ContentType] || !okImageURL(im.FetchURL) || len([]rune(im.Alt)) > maxAltRunes {
			return "invalid_payload"
		}
	}
	seenOpt := map[string]bool{}
	optVals := make([]map[string]bool, len(p.Options))
	for i, o := range p.Options {
		n := strings.TrimSpace(o.Name)
		if n == "" || utf8.RuneCountInString(n) > maxNameRune || !utf8.ValidString(n) || seenOpt[strings.ToLower(n)] || len(o.Values) == 0 || len(o.Values) > maxVariants {
			return "invalid_payload"
		}
		seenOpt[strings.ToLower(n)] = true
		optVals[i] = map[string]bool{}
		for _, v := range o.Values {
			tv := strings.TrimSpace(v)
			if tv == "" || tv != v || utf8.RuneCountInString(v) > maxNameRune || !utf8.ValidString(v) || optVals[i][strings.ToLower(v)] {
				return "invalid_payload"
			}
			optVals[i][strings.ToLower(v)] = true
		}
	}
	grouped := len(p.Options) > 0
	if !grouped && len(p.Variants) != 1 {
		return "invalid_payload"
	}
	combos := map[string]bool{}
	for i := range p.Variants {
		v := &p.Variants[i]
		if len(v.OptionVals) != len(p.Options) {
			return "invalid_payload"
		}
		for j, ov := range v.OptionVals {
			if !optVals[j][strings.ToLower(ov)] {
				return "invalid_payload"
			}
		}
		k := foldKey(v.OptionVals...)
		if combos[k] {
			return "invalid_payload"
		}
		combos[k] = true
		if !grouped && !strings.EqualFold(v.CloudID, p.CloudID) {
			return "invalid_payload"
		}
		if !uuidRe.MatchString(v.CloudID) {
			return "invalid_payload"
		}
		if v.PriceMinor <= 0 {
			return "invalid_price"
		}
		if v.Stock != nil && (*v.Stock < 0 || *v.Stock > 1_000_000_000) {
			return "invalid_payload"
		}
		if v.StockLocation != "" && !okGID(tLocation, v.StockLocation) {
			return "invalid_payload"
		}
		if v.PriceMinor > 999_999_999_999 || !curRe.MatchString(v.Currency) {
			return "invalid_payload"
		}
		var ok bool
		if v.sku, ok = codeOK(v.SKU); !ok {
			return "invalid_payload"
		}
		if len(v.Barcodes) > 0 {
			if i > 0 {
				return "invalid_payload" // barcodes are item-level: only the first variant has them
			}
			if v.barcode, ok = codeOK(v.Barcodes[0]); !ok {
				return "invalid_payload"
			}
		}
	}
	return ""
}

// ---- the bounded cursor of creates in flight ------------------------------

type pendingEntry struct {
	Op string `json:"op"`
	V  string `json:"v"`
}

// pendingAdd records op -> the first variant's gid, newest last, at most
// maxPending entries and maxPendingBytes. An entry whose id is not a variant gid
// is not stored.
func pendingAdd(list []byte, op, variant string) []byte {
	es := []pendingEntry{}
	_ = json.Unmarshal(list, &es)
	if es == nil {
		es = []pendingEntry{}
	}
	if !okGID(tVariant, variant) || !opIDRe.MatchString(op) {
		out, _ := json.Marshal(es)
		return out
	}
	kept := es[:0]
	for _, e := range es {
		if e.Op != op && okGID(tVariant, e.V) && opIDRe.MatchString(e.Op) {
			kept = append(kept, e)
		}
	}
	es = append(kept, pendingEntry{op, variant})
	if len(es) > maxPending {
		es = es[len(es)-maxPending:]
	}
	for {
		out, _ := json.Marshal(es)
		if len(out) <= maxPendingBytes || len(es) <= 1 {
			return out
		}
		es = es[1:]
	}
}

func pendingFind(list []byte, op string) (string, bool) {
	var es []pendingEntry
	if json.Unmarshal(list, &es) != nil {
		return "", false
	}
	for _, e := range es {
		if e.Op == op && okGID(tVariant, e.V) {
			return e.V, true
		}
	}
	return "", false
}

func pendingRead(op string) (string, bool) {
	spent.host++
	b, err := channel.CursorGet(curPending)
	if err != nil {
		return "", false
	}
	return pendingFind(b, op)
}

func pendingWrite(op, variant string) error {
	spent.host++
	old, _ := channel.CursorGet(curPending)
	return cursorSet(curPending, pendingAdd(old, op, variant))
}

// ---- reads -----------------------------------------------------------------

type foundVariant struct {
	ID      string `json:"id"`
	SKU     string `json:"sku"`
	Barcode string `json:"barcode"`
	Product *struct {
		ID        string   `json:"id"`
		Status    string   `json:"status"`
		UpdatedAt string   `json:"updatedAt"`
		Tags      []string `json:"tags"`
	} `json:"product"`
}

// findExact searches variants by one term and returns the DISTINCT variants whose
// field equals want (trimmed, case-insensitive): the channel's ranking is never
// trusted. more is true when the result list is longer than two pages.
func findExact(field, want string) (hits []foundVariant, tooMany bool, err error) {
	return findAny(field, []string{want})
}

func findAny(field string, wants []string) (hits []foundVariant, tooMany bool, err error) {
	var terms []string
	for _, w := range wants {
		t, ok := searchTerm(field, w)
		if !ok {
			continue
		}
		terms = append(terms, t)
	}
	if len(terms) == 0 {
		return nil, false, nil
	}
	q := strings.Join(terms, " OR ")
	after := ""
	for page := 0; ; page++ {
		var d struct {
			Variants struct {
				PageInfo pageInfoT      `json:"pageInfo"`
				Nodes    []foundVariant `json:"nodes"`
			} `json:"productVariants"`
		}
		vars := map[string]any{"q": q, "first": findPage}
		if after != "" {
			vars["after"] = after
		}
		if err := run(qFindVariants, vars, "", &d); err != nil {
			return nil, false, err
		}
		for _, n := range d.Variants.Nodes {
			have := n.SKU
			if field == sBarcode {
				have = n.Barcode
			}
			for _, w := range wants {
				if w != "" && strings.EqualFold(strings.TrimSpace(have), w) && n.Product != nil && okGID(tVariant, n.ID) && okGID(tProduct, n.Product.ID) {
					hits = append(hits, n)
					break
				}
			}
		}
		if !d.Variants.PageInfo.HasNextPage {
			return hits, false, nil
		}
		if page+1 >= maxFindPage || !cursorRe.MatchString(d.Variants.PageInfo.EndCursor) {
			return hits, true, nil
		}
		after = d.Variants.PageInfo.EndCursor
	}
}

type productState struct {
	ID        string   `json:"id"`
	UpdatedAt string   `json:"updatedAt"`
	Status    string   `json:"status"`
	Tags      []string `json:"tags"`
	Variants  struct {
		Nodes []struct {
			ID              string `json:"id"`
			SKU             string `json:"sku"`
			Barcode         string `json:"barcode"`
			SelectedOptions []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"selectedOptions"`
		} `json:"nodes"`
	} `json:"variants"`
}

// readProduct reads a product's state; nil with no error means it is gone.
func readProduct(id string) (*productState, error) {
	var d struct {
		Node *productState `json:"node"`
	}
	if err := run(qProductVariants, map[string]any{"id": id}, "", &d); err != nil {
		return nil, err
	}
	if d.Node == nil || d.Node.ID != id || len(d.Node.Variants.Nodes) == 0 || !okGID(tVariant, d.Node.Variants.Nodes[0].ID) {
		return nil, nil
	}
	return d.Node, nil
}

// ---- the create ------------------------------------------------------------

// ours is one product the create resumes.
type ours struct {
	productID string
	variant0  string
	// fresh: this attempt just made the product (a draft with the first
	// variant only), so there is nothing to read before the writes.
	fresh bool
	// mediaID: the primary media this attempt made with the product ("" = none known).
	mediaID string
}

func listingCreate(op channel.OutboxOp) channel.Ack {
	var p createPayload
	if json.Unmarshal(op.Payload, &p) != nil {
		return fail("invalid_payload", false)
	}
	if code := validateCreate(op, &p); code != "" {
		return fail(code, false)
	}
	var shop struct {
		Shop shopInfo `json:"shop"`
	}
	if err := run(qShopCurrency, nil, "", &shop); err != nil {
		return failFor(err)
	}
	for _, v := range p.Variants {
		if v.Currency != shop.Shop.Currency {
			return fail("currency_mismatch", false)
		}
		// The payload's tax_included is the Universal Till price basis; a create
		// needs the shop to hold prices on the same basis (either direction), else
		// net prices would be created as gross or the reverse (ADR-0232 8).
		if v.TaxIncl != shop.Shop.TaxesIncluded {
			return fail("tax_basis_mismatch", false)
		}
	}
	tag := ownTag(p.CloudID)

	var mine *ours
	// Resume 1: the cursor knows the first variant of an earlier attempt.
	if gid, ok := pendingRead(op.ID); ok {
		cur, bad := readVariant(gid)
		switch {
		case bad == nil && hasTag(cur.Variant.Product.Tags, tag):
			mine = &ours{productID: cur.Variant.Product.ID, variant0: gid}
		case bad != nil && bad.Error != nil && bad.Error.Retryable:
			return *bad
		}
	}
	// Resume 2 / link: look before creating.
	if mine == nil {
		m, linked, bad := lookupExisting(op, p, tag)
		if bad != nil {
			return *bad
		}
		if linked != nil {
			return *linked
		}
		mine = m
	}
	if mine == nil {
		m, bad := createProduct(op, p, tag)
		if bad != nil {
			return *bad
		}
		mine = m
	}
	return finishCreate(op, p, mine)
}

// linkedAck links a product of ours that this create may not resume (an
// earlier connection's, or an attempt the cloud does not name): linked true,
// nothing written.
func linkedAck(st *productState) *channel.Ack {
	linked := true
	a := channel.Ack{ExternalID: st.Variants.Nodes[0].ID, Linked: &linked}
	if timeRe.MatchString(st.UpdatedAt) {
		a.ExternalVersion = st.UpdatedAt
	}
	return &a
}

// lookupExisting is steps 4 of the design: our tag, then SKU, then barcode.
// It returns our own product to resume, or an ack that links a foreign one, or
// an ack that refuses; all three nil means "nothing found: create".
func lookupExisting(op channel.OutboxOp, p createPayload, tag string) (m *ours, link *channel.Ack, bad *channel.Ack) {
	refuse := func(code string, retry bool) (*ours, *channel.Ack, *channel.Ack) {
		a := fail(code, retry)
		return nil, nil, &a
	}
	if t, ok := searchTerm(sTag, tag); ok {
		var d struct {
			Products struct {
				Nodes []struct {
					ID     string   `json:"id"`
					Status string   `json:"status"`
					Tags   []string `json:"tags"`
				} `json:"nodes"`
			} `json:"products"`
		}
		if err := run(qFindByTag, map[string]any{"q": t}, "", &d); err != nil {
			a := failFor(err)
			return nil, nil, &a
		}
		var tagged []string
		archived, resumable := false, false
		for _, n := range d.Products.Nodes {
			if okGID(tProduct, n.ID) && hasTag(n.Tags, tag) {
				tagged = append(tagged, n.ID)
				archived = archived || n.Status == sArchived
				resumable = resumableBy(n.Tags, op, p)
			}
		}
		switch {
		case len(tagged) > 1 || (len(tagged) == 1 && archived):
			return refuse("ambiguous_match", false)
		case len(tagged) == 1:
			st, err := readProduct(tagged[0])
			if err != nil {
				a := failFor(err)
				return nil, nil, &a
			}
			if st == nil {
				return refuse("ambiguous_match", false)
			}
			if !resumable {
				// Ours from an earlier connection (the cloud's listing is gone),
				// or from an attempt the cloud does not name: the shop's product
				// now. Linked, nothing written (review round 4 M1).
				return nil, linkedAck(st), nil
			}
			return &ours{productID: tagged[0], variant0: st.Variants.Nodes[0].ID}, nil, nil
		}
	}
	first := p.Variants[0]
	distinct := map[string]foundVariant{}
	note := func(hits []foundVariant) *channel.Ack {
		for _, h := range hits {
			if h.Product.Status == sArchived {
				a := fail("ambiguous_match", false)
				return &a
			}
			distinct[h.ID] = h
		}
		return nil
	}
	var byKey [2]map[string]bool
	for i, f := range []struct{ field, want string }{{sSKU, first.sku}, {sBarcode, first.barcode}} {
		if f.want == "" {
			continue
		}
		hits, tooMany, err := findExact(f.field, f.want)
		if err != nil {
			a := failFor(err)
			return nil, nil, &a
		}
		if tooMany {
			return refuse("ambiguous_match", false)
		}
		byKey[i] = map[string]bool{}
		for _, h := range hits {
			byKey[i][h.ID] = true
			if h.Product != nil && hasTag(h.Product.Tags, tag) { // our own product, not yet in the tag index
				if resumableBy(h.Product.Tags, op, p) {
					return &ours{productID: h.Product.ID, variant0: h.ID}, nil, nil
				}
				// The same rule as the tag search: an earlier connection's
				// product is linked, not resumed (review round 5).
				st, err := readProduct(h.Product.ID)
				if err != nil {
					a := failFor(err)
					return nil, nil, &a
				}
				if st == nil {
					return refuse("ambiguous_match", false)
				}
				return nil, linkedAck(st), nil
			}
		}
		if a := note(hits); a != nil {
			return nil, nil, a
		}
		if len(byKey[i]) > 1 {
			return refuse("ambiguous_match", false)
		}
	}
	if len(distinct) > 1 {
		return refuse("ambiguous_match", false)
	}
	if len(p.Variants) > 1 {
		var others []string
		for _, v := range p.Variants[1:] {
			if v.sku != "" {
				others = append(others, v.sku)
			}
		}
		for i := 0; i < len(others); i += skuChunk {
			end := min(i+skuChunk, len(others))
			hits, tooMany, err := findAny(sSKU, others[i:end])
			if err != nil {
				a := failFor(err)
				return nil, nil, &a
			}
			if tooMany || len(hits) > 0 {
				return refuse("ambiguous_match", false)
			}
		}
	}
	for _, h := range distinct {
		// The shop's own product: linked, not made (ut-docs#7757). While the
		// shop starts from Shopify's stock the cloud holds it until counted.
		linked := true
		a := channel.Ack{ExternalID: h.ID, Linked: &linked}
		if timeRe.MatchString(h.Product.UpdatedAt) {
			a.ExternalVersion = h.Product.UpdatedAt
		}
		return nil, &a, nil
	}
	return nil, nil, nil
}

func createProduct(op channel.OutboxOp, p createPayload, tag string) (*ours, *channel.Ack) {
	first := p.Variants[0]
	in := map[string]any{
		kTitle:  strings.TrimSpace(p.Name),
		kStatus: sDraft,
		kTags:   []string{tag, opTag(op.ID)},
	}
	if d := descriptionHTML(strings.ToValidUTF8(p.Description, "")); d != "" {
		in[kDescriptionHTML] = d
	}
	if n := len(p.CategoryPath); n > 0 {
		if c := categoryName(p.CategoryPath[n-1]); c != "" {
			in[kProductType] = c
		}
		if mf, ok := createMetaPath(p.CategoryPath); ok { // ut-docs#7848: the full path rides on the create
			in["metafields"] = mf
		}
	}
	if len(p.Options) > 0 {
		var opts []map[string]any
		for i, o := range p.Options {
			opts = append(opts, map[string]any{kOptionName: strings.TrimSpace(o.Name), kOptionValues: []map[string]any{{kOptionName: first.OptionVals[i]}}})
		}
		in[kProductOptions] = opts
	}
	vars := map[string]any{"product": in}
	if len(p.Images) > 0 {
		var media []map[string]any
		for _, im := range p.Images {
			m := map[string]any{"originalSource": im.FetchURL, "mediaContentType": "IMAGE"}
			if im.Alt != "" {
				m["alt"] = im.Alt
			}
			media = append(media, m)
		}
		vars["media"] = media
	}
	var r struct {
		Create *struct {
			Product *struct {
				ID       string `json:"id"`
				Variants struct {
					Nodes []struct {
						ID string `json:"id"`
					} `json:"nodes"`
				} `json:"variants"`
				Media struct {
					Nodes []struct {
						ID string `json:"id"`
					} `json:"nodes"`
				} `json:"media"`
			} `json:"product"`
			Errors []json.RawMessage `json:"userErrors"`
		} `json:"productCreate"`
	}
	// No Idempotency-Key: the mutation is NOT safe to repeat blindly.
	if err := run(qProductCreate, vars, "", &r); err != nil {
		a := failFor(err)
		return nil, &a
	}
	if r.Create == nil || len(r.Create.Errors) > 0 {
		hostLog(channel.LevelWarn, "listing.create_rejected", nil)
		a := fail("rejected_by_channel", false)
		return nil, &a
	}
	if r.Create.Product == nil || !okGID(tProduct, r.Create.Product.ID) || len(r.Create.Product.Variants.Nodes) != 1 || !okGID(tVariant, r.Create.Product.Variants.Nodes[0].ID) {
		// The product may exist: a retry finds it by tag. Never an ack without ids.
		a := fail("channel_error", true)
		return nil, &a
	}
	m := &ours{productID: r.Create.Product.ID, variant0: r.Create.Product.Variants.Nodes[0].ID, fresh: true}
	if len(p.Images) > 0 && len(r.Create.Product.Media.Nodes) > 0 {
		m.mediaID = r.Create.Product.Media.Nodes[0].ID
	}
	if err := pendingWrite(op.ID, m.variant0); err != nil {
		logErr("create.cursor_failed", err)
		a := fail("channel_error", true)
		return nil, &a
	}
	return m, nil
}

// finishCreate re-writes the first variant's absolute values (a resume must not
// trust an earlier half), adds the other variants, activates when asked, and acks
// from a final read.
func finishCreate(op channel.OutboxOp, p createPayload, m *ours) channel.Ack {
	first := p.Variants[0]
	vin := map[string]any{
		"id":           m.variant0,
		kPrice:         formatMoney(first.PriceMinor, first.Currency),
		kInventoryItem: map[string]any{kTracked: first.tracked()},
	}
	if first.sku != "" {
		vin[kInventoryItem] = map[string]any{kSKU: first.sku, kTracked: first.tracked()}
	}
	if first.barcode != "" {
		vin[kBarcode] = first.barcode
	}
	var w struct {
		Update struct {
			Errors []userError `json:"userErrors"`
		} `json:"productVariantsBulkUpdate"`
	}
	if err := run(qVariantPrices, map[string]any{"productId": m.productID, "variants": []map[string]any{vin}}, op.ID, &w); err != nil {
		return failFor(err)
	}
	if code := userErrCode(w.Update.Errors); code != "" {
		return fail("rejected_by_channel", false)
	}
	st := freshState(p, m)
	if !m.fresh {
		var err error
		if st, err = readProduct(m.productID); err != nil {
			return failFor(err)
		}
		if st == nil {
			return fail("channel_error", true)
		}
	}
	if len(p.Variants) > 1 {
		if ack := ensureVariants(p, m, st); ack != nil {
			return *ack
		}
	}
	// Everything the product carries comes before ACTIVE: a live product is complete.
	if ack := createExtras(op, p, m); ack != nil {
		return *ack
	}
	if p.PublishStatus == psActive && st.Status != sActive && st.Status != sArchived {
		ok, bad := sendProductUpdate(op, map[string]any{kProductID: m.productID, kStatus: sActive})
		if bad != nil {
			return *bad
		}
		if !ok {
			hostLog(channel.LevelWarn, "listing.product_update_rejected", nil)
			return fail("rejected_by_channel", false)
		}
	}
	fin, err := readProduct(m.productID)
	if err != nil {
		return failFor(err)
	}
	if fin == nil || !okGID(tVariant, fin.Variants.Nodes[0].ID) {
		return fail("channel_error", true)
	}
	made := false // our own product, made now or resumed (ut-docs#7757)
	a := channel.Ack{ExternalID: fin.Variants.Nodes[0].ID, Linked: &made}
	if timeRe.MatchString(fin.UpdatedAt) {
		a.ExternalVersion = fin.UpdatedAt
	}
	return a
}

// createExtras is what a create carries beyond the product and its variants
// (ADR-0243 decision 3), each step after the one before it succeeded and each
// safe to repeat on a resume: the image bookkeeping, the category's manual
// collection, and the stock quantity per variant. A retryable failure returns an
// ack (the create resumes); any other failure is logged and the create goes on: the
// product exists, and the allocation engine / the next sync repairs the rest.
func createExtras(op channel.OutboxOp, p createPayload, m *ours) *channel.Ack {
	soft := func(a *channel.Ack, what string) *channel.Ack {
		if a == nil {
			return nil
		}
		if a.Error != nil && a.Error.Retryable {
			return a
		}
		hostLog(channel.LevelWarn, "listing.create_extra_skipped", map[string]any{"step": what})
		return nil
	}
	if len(p.Images) > 0 {
		rememberCreatedImage(op, p.Images[0].SHA256, m)
	}
	if n := len(p.CategoryPath); n > 0 {
		if c := categoryName(p.CategoryPath[n-1]); c != "" {
			if a := soft(addToCollection(m.productID, c, op.ID, m.fresh), "collection"); a != nil {
				return a
			}
			if !m.fresh { // a fresh product got the metafield in its productCreate
				if a := soft(writeMetaPath(m.productID, op.ID, p.CategoryPath), "category_metafield"); a != nil {
					return a
				}
			}
		}
	}
	// Item tags (ut-docs#7870): add-only manual-collection membership, never the
	// product's own tags (those hold only our ut:<cloud id> marker here).
	if tags, _ := payloadTags(p.Tags); len(tags) > 0 {
		if a := soft(addTags(m.productID, tags, op.ID), "tags"); a != nil {
			return a
		}
	}
	var stocked []int
	for i, v := range p.Variants {
		if v.Stock != nil && v.tracked() {
			stocked = append(stocked, i)
		}
	}
	if len(stocked) == 0 {
		return nil
	}
	gids := map[int]string{0: m.variant0}
	if len(p.Variants) > 1 {
		st, err := readProduct(m.productID)
		if err != nil {
			a := failFor(err)
			return soft(&a, "stock")
		}
		if st == nil {
			return nil
		}
		gids = variantGIDs(p, st)
	}
	for _, i := range stocked {
		gid, ok := gids[i]
		if !ok || !okGID(tVariant, gid) {
			continue
		}
		a := setStock(op.ID+":s"+strconv.Itoa(i), gid, gid, p.Variants[i].StockLocation, *p.Variants[i].Stock, nil)
		if a.Error == nil {
			continue
		}
		if a.Error.Retryable {
			return &a
		}
		hostLog(channel.LevelWarn, "listing.create_stock_skipped", map[string]any{"code": a.Error.Code})
	}
	return nil
}

// variantGIDs maps each payload variant (by index) to the product's variant with
// the same option values.
func variantGIDs(p createPayload, st *productState) map[int]string {
	byKey := map[string]string{}
	for _, v := range st.Variants.Nodes {
		var vals []string
		for _, o := range v.SelectedOptions {
			vals = append(vals, o.Name+"="+o.Value)
		}
		byKey[foldKey(vals...)] = v.ID
	}
	out := map[int]string{}
	for i, v := range p.Variants {
		var vals []string
		for j, o := range p.Options {
			vals = append(vals, strings.TrimSpace(o.Name)+"="+v.OptionVals[j])
		}
		if id, ok := byKey[foldKey(vals...)]; ok {
			out[i] = id
		}
	}
	return out
}

// rememberCreatedImage stores the pushed image's sha (and the primary media id) in
// the product metafields, like image.upsert does, so the next image.upsert of the
// same image is a skip and not a second copy. Best effort, logged.
func rememberCreatedImage(op channel.OutboxOp, sha string, m *ours) {
	mediaID := m.mediaID
	if mediaID == "" { // a resume: read what the product holds first
		var held struct {
			Product *struct {
				Metafield *struct {
					Value string `json:"value"`
				} `json:"metafield"`
				Media struct {
					Nodes []struct {
						ID string `json:"id"`
					} `json:"nodes"`
				} `json:"media"`
			} `json:"product"`
		}
		if err := run(qProductImage, map[string]any{"id": m.productID, "ns": imgNamespace, "key": imgKey, "mkey": imgMediaKey}, "", &held); err != nil ||
			held.Product == nil || held.Product.Metafield != nil || len(held.Product.Media.Nodes) == 0 {
			return
		}
		mediaID = held.Product.Media.Nodes[0].ID
	}
	if mediaID == "" {
		return
	}
	var set struct {
		Set struct {
			Errors []struct{} `json:"userErrors"`
		} `json:"metafieldsSet"`
	}
	mf := []any{
		map[string]any{"ownerId": m.productID, "namespace": imgNamespace, "key": imgKey, "type": "single_line_text_field", "value": sha},
		map[string]any{"ownerId": m.productID, "namespace": imgNamespace, "key": imgMediaKey, "type": "single_line_text_field", "value": mediaID},
	}
	if err := run(qMetafieldsSet, map[string]any{"metafields": mf}, op.ID+":sha", &set); err != nil || len(set.Set.Errors) > 0 {
		hostLog(channel.LevelWarn, "image.sha_not_stored", nil)
	}
}

// ensureVariants creates the payload's variants the product does not have yet.
func ensureVariants(p createPayload, m *ours, st *productState) *channel.Ack {
	have := map[string]bool{}
	for _, v := range st.Variants.Nodes {
		var vals []string
		for _, o := range v.SelectedOptions {
			vals = append(vals, o.Name+"="+o.Value)
		}
		have[foldKey(vals...)] = true
	}
	var missing []map[string]any
	for _, v := range p.Variants {
		var vals []string
		var ovs []map[string]any
		for i, o := range p.Options {
			name := strings.TrimSpace(o.Name)
			vals = append(vals, name+"="+v.OptionVals[i])
			ovs = append(ovs, map[string]any{kOptionOptionName: name, kOptionName: v.OptionVals[i]})
		}
		if have[foldKey(vals...)] {
			continue
		}
		in := map[string]any{kPrice: formatMoney(v.PriceMinor, v.Currency), kVariantOptionValues: ovs}
		if v.sku != "" {
			in[kInventoryItem] = map[string]any{kSKU: v.sku, kTracked: v.tracked()}
		} else {
			in[kInventoryItem] = map[string]any{kTracked: v.tracked()}
		}
		missing = append(missing, in)
	}
	for i := 0; i < len(missing); i += bulkChunk {
		end := min(i+bulkChunk, len(missing))
		var r struct {
			Create *struct {
				Errors []userError `json:"userErrors"`
			} `json:"productVariantsBulkCreate"`
		}
		if err := run(qVariantsBulkCreate, map[string]any{"productId": m.productID, "variants": missing[i:end]}, "", &r); err != nil {
			a := failFor(err)
			return &a
		}
		if r.Create == nil || len(r.Create.Errors) > 0 {
			// The product stays as a draft with the variants it has: nothing is deleted.
			hostLog(channel.LevelWarn, "listing.variants_rejected", nil)
			a := fail("rejected_by_channel", false)
			return &a
		}
	}
	return nil
}

// freshState is what a product this attempt just made holds: a draft with the
// first variant carrying the first value of every option.
func freshState(p createPayload, m *ours) *productState {
	st := &productState{ID: m.productID, Status: sDraft}
	type vn = struct {
		ID              string `json:"id"`
		SKU             string `json:"sku"`
		Barcode         string `json:"barcode"`
		SelectedOptions []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"selectedOptions"`
	}
	n := vn{ID: m.variant0}
	for i, o := range p.Options {
		n.SelectedOptions = append(n.SelectedOptions, struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}{strings.TrimSpace(o.Name), p.Variants[0].OptionVals[i]})
	}
	st.Variants.Nodes = append(st.Variants.Nodes, n)
	return st
}
