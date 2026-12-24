package fakeshop

import (
	"regexp"
	"strings"
)

// Product creation (ut-docs#7358): productCreate, productVariantsBulkCreate and
// the searches an adapter does before it creates (products by tag, variants by
// SKU or barcode). The names and input shapes are written from memory of the
// Admin API 2026-10, like the adapter's: nothing here proves them against a
// real store.

func tagsJSON(p product) []string {
	if p.Tags == nil {
		return []string{}
	}
	return p.Tags
}

// SetIndexLag makes a product created from now on invisible to search for the
// next n search calls (Shopify's index is eventually consistent).
func (s *Shop) SetIndexLag(n int) {
	s.mu.Lock()
	s.indexLag = n
	s.mu.Unlock()
}

// HideFromSearch makes an existing product invisible to the next n search
// calls, as if Shopify's index had not caught up with it (a tag search misses
// it, a later SKU search finds it).
func (s *Shop) HideFromSearch(productID string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.products {
		if s.products[i].ID == productID {
			s.products[i].VisibleAt = s.searchCalls + n + 1
		}
	}
}

// SetFuzzySearch makes variant search answer every variant whose SKU or
// barcode CONTAINS the term, as Shopify's ranking may: the adapter must compare
// the returned values itself.
func (s *Shop) SetFuzzySearch(on bool) {
	s.mu.Lock()
	s.fuzzy = on
	s.mu.Unlock()
}

// FailNext answers the next n requests of the named operation with a 503 and
// performs nothing (the shop is briefly down).
func (s *Shop) FailNext(operation string, n int) {
	s.mu.Lock()
	if s.down == nil {
		s.down = map[string]int{}
	}
	s.down[operation] = n
	s.mu.Unlock()
}

// RefuseBulkCreate makes productVariantsBulkCreate answer a userError.
func (s *Shop) RefuseBulkCreate(on bool) {
	s.mu.Lock()
	s.refuseBulk = on
	s.mu.Unlock()
}

// AddProduct adds a one-variant product the merchant made, with the given SKU,
// barcode and status ("ACTIVE", "DRAFT", "ARCHIVED"), and returns its product
// and variant ids.
func (s *Shop) AddProduct(title, sku, barcode, status string) (productID, variantID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.createSeq++
	n := 800000 + s.createSeq
	p := product{ID: gid("Product", n), Title: title, Status: status, UpdatedAt: s.bump(), Tags: []string{}}
	v := variant{ID: gid("ProductVariant", n), SKU: sku, Barcode: barcode, Price: "1.00", ItemID: gid("InventoryItem", n), Taxable: true, Tracked: true,
		Options: [][2]string{{"Title", "Default Title"}}}
	p.Variants = []variant{v}
	s.products = append(s.products, p)
	return p.ID, v.ID
}

// AddTag adds a tag to a product, as a merchant (or a duplicate) would.
func (s *Shop) AddTag(productID, tag string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.products {
		if s.products[i].ID == productID {
			s.products[i].Tags = append(s.products[i].Tags, tag)
		}
	}
}

// Tags returns a product's tags.
func (s *Shop) Tags(productID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.products {
		if p.ID == productID {
			return append([]string(nil), p.Tags...)
		}
	}
	return nil
}

// ProductsWithTag returns the ids of the products that carry the tag.
func (s *Shop) ProductsWithTag(tag string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, p := range s.products {
		for _, t := range p.Tags {
			if strings.EqualFold(t, tag) {
				out = append(out, p.ID)
				break
			}
		}
	}
	return out
}

// VariantInfo is a variant as the shop holds it.
type VariantInfo struct {
	ID, SKU, Barcode, Price string
	Tracked                 bool
	Options                 [][2]string
}

// VariantsOf returns a product's variants in order.
func (s *Shop) VariantsOf(productID string) []VariantInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []VariantInfo
	for _, p := range s.products {
		if p.ID == productID {
			for _, v := range p.Variants {
				out = append(out, VariantInfo{ID: v.ID, SKU: v.SKU, Barcode: v.Barcode, Price: v.Price, Tracked: v.Tracked, Options: v.Options})
			}
		}
	}
	return out
}

// ProductInfo is what the shop holds of a product besides its variants.
type ProductInfo struct {
	Title, DescriptionHTML, ProductType, Status string
	Tags                                        []string
}

// Product returns a product's own fields.
func (s *Shop) Product(productID string) (ProductInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.products {
		if p.ID == productID {
			return ProductInfo{Title: p.Title, DescriptionHTML: p.DescHTML, ProductType: p.ProductType, Status: p.Status, Tags: append([]string(nil), p.Tags...)}, true
		}
	}
	return ProductInfo{}, false
}

// ProductOfVariant returns the id of the product that holds the variant ("" if none).
func (s *Shop) ProductOfVariant(variantID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.products {
		for _, v := range p.Variants {
			if v.ID == variantID {
				return p.ID
			}
		}
	}
	return ""
}

// Creates is how many products productCreate made.
func (s *Shop) Creates() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, c := range s.acts {
		if strings.HasPrefix(k, "create:") {
			n += c
		}
	}
	return n
}

// BulkCreates is how many productVariantsBulkCreate calls took effect.
func (s *Shop) BulkCreates() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, c := range s.acts {
		if strings.HasPrefix(k, "bulkcreate:") {
			n += c
		}
	}
	return n
}

var termRe = regexp.MustCompile(`(sku|barcode|tag):"((?:[^"\\]|\\.)*)"`)

func unescapeTerm(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) {
			i++
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

func (p product) visible(calls int) bool { return calls >= p.VisibleAt }

func (s *Shop) opFindByTag(req gqlRequest) obj {
	s.searchCalls++
	first := firstOf(req.Query, "products")
	nodes := []obj{}
	for _, m := range termRe.FindAllStringSubmatch(s.str(req, "q"), -1) {
		if m[1] != "tag" {
			continue
		}
		want := unescapeTerm(m[2])
		for _, p := range s.products {
			if !p.visible(s.searchCalls) || len(nodes) >= first {
				continue
			}
			for _, t := range p.Tags {
				if strings.EqualFold(t, want) {
					nodes = append(nodes, obj{"id": p.ID, "status": p.Status, "tags": tagsJSON(p)})
					break
				}
			}
		}
	}
	return obj{"products": obj{"nodes": nodes}}
}

func (s *Shop) opFindVariants(req gqlRequest) obj {
	s.searchCalls++
	type term struct{ field, val string }
	var terms []term
	for _, m := range termRe.FindAllStringSubmatch(s.str(req, "q"), -1) {
		terms = append(terms, term{m[1], strings.ToLower(unescapeTerm(m[2]))})
	}
	var hits []obj
	for _, p := range s.products {
		if !p.visible(s.searchCalls) {
			continue
		}
		for _, v := range p.Variants {
			for _, t := range terms {
				have := strings.ToLower(strings.TrimSpace(v.SKU))
				if t.field == "barcode" {
					have = strings.ToLower(strings.TrimSpace(v.Barcode))
				}
				if t.field == "tag" || have == "" {
					continue
				}
				if have == t.val || (s.fuzzy && strings.Contains(have, t.val)) {
					hits = append(hits, obj{"id": v.ID, "sku": v.SKU, "barcode": nullIfEmpty(v.Barcode),
						"product": obj{"id": p.ID, "status": p.Status, "updatedAt": p.UpdatedAt, "tags": tagsJSON(p)}})
					break
				}
			}
		}
	}
	st, en, ec, more := page(len(hits), s.num(req, "first", 50), s.str(req, "after"))
	return obj{"productVariants": obj{"pageInfo": pi(more, ec), "nodes": hits[st:en]}}
}

func (s *Shop) opProductVariants(req gqlRequest) obj {
	for _, p := range s.products {
		if p.ID != s.str(req, "id") {
			continue
		}
		vs := obj{"nodes": s.variantPage(p, 100, "")["nodes"]}
		return obj{"node": obj{"id": p.ID, "updatedAt": p.UpdatedAt, "status": p.Status, "tags": tagsJSON(p), "variants": vs}}
	}
	return obj{"node": nil}
}

func userErrs(fields ...string) []obj {
	out := []obj{}
	for _, f := range fields {
		out = append(out, obj{"field": []string{f}})
	}
	return out
}

func (s *Shop) opProductCreate(req gqlRequest) obj {
	var in struct {
		Title       string   `json:"title"`
		DescHTML    *string  `json:"descriptionHtml"`
		ProductType *string  `json:"productType"`
		Status      string   `json:"status"`
		Tags        []string `json:"tags"`
		Options     []struct {
			Name   string `json:"name"`
			Values []struct {
				Name string `json:"name"`
			} `json:"values"`
		} `json:"productOptions"`
		Extra map[string]any `json:"-"`
	}
	s.vars(req, "product", &in)
	bad := func(f string) obj {
		return obj{"productCreate": obj{"product": nil, "userErrors": userErrs(f)}}
	}
	var media []struct {
		Source string `json:"originalSource"`
		Alt    string `json:"alt"`
		Type   string `json:"mediaContentType"`
	}
	s.vars(req, "media", &media)
	if s.refuseMedia && len(media) > 0 {
		return bad("media")
	}
	for _, m := range media {
		if !strings.HasPrefix(m.Source, "https://") || m.Type != "IMAGE" {
			return bad("media")
		}
	}
	if strings.TrimSpace(in.Title) == "" || len([]rune(in.Title)) > 255 {
		return bad("title")
	}
	if in.Status != "DRAFT" && in.Status != "ACTIVE" {
		return bad("status")
	}
	if len(in.Options) > 3 {
		return bad("productOptions")
	}
	s.createSeq++
	n := 900000 + s.createSeq
	p := product{ID: gid("Product", n), Title: in.Title, Status: in.Status, UpdatedAt: s.bump(), Tags: append([]string{}, in.Tags...), VisibleAt: s.searchCalls + s.indexLag}
	if in.DescHTML != nil {
		p.DescHTML, p.Desc = *in.DescHTML, htmlToPlain(*in.DescHTML)
	}
	if in.ProductType != nil {
		p.ProductType = *in.ProductType
	}
	// Shopify makes the first variant from the first value of each option (or
	// "Title / Default Title" when there are no options). It is untracked until
	// told otherwise and priced 0.
	v := variant{ID: gid("ProductVariant", n), Price: "0.00", ItemID: gid("InventoryItem", n), Taxable: true, Tracked: false}
	for _, o := range in.Options {
		if len(o.Values) == 0 {
			return bad("productOptions")
		}
		v.Options = append(v.Options, [2]string{o.Name, o.Values[0].Name})
	}
	if len(v.Options) == 0 {
		v.Options = [][2]string{{"Title", "Default Title"}}
	}
	p.Variants = []variant{v}
	var mnodes []obj
	for _, m := range media {
		s.mediaSeq++
		md := Media{ID: gid("MediaImage", 9000+s.mediaSeq), Source: m.Source, Alt: m.Alt, Status: "UPLOADED"}
		p.Media = append(p.Media, md)
		mnodes = append(mnodes, obj{"id": md.ID})
	}
	if mnodes == nil {
		mnodes = []obj{}
	}
	s.products = append(s.products, p)
	s.createMetafields(req, p.ID) // category.go
	s.acts["create:"+p.ID]++
	s.acts["createmedia:"+p.ID] += len(media)
	return obj{"productCreate": obj{"product": obj{"id": p.ID, "updatedAt": p.UpdatedAt, "variants": obj{"nodes": []obj{{"id": v.ID}}}, "media": obj{"nodes": mnodes}}, "userErrors": []obj{}}}
}

func (s *Shop) opVariantsBulkCreate(req gqlRequest) obj {
	fail := func(code string) obj {
		return obj{"productVariantsBulkCreate": obj{"productVariants": nil, "userErrors": []obj{{"code": code}}}}
	}
	var in []struct {
		Price     string
		Barcode   *string
		Inventory *struct {
			SKU     *string
			Tracked *bool
		} `json:"inventoryItem"`
		OptionValues []struct {
			OptionName string
			Name       string
		} `json:"optionValues"`
	}
	s.vars(req, "variants", &in)
	if s.refuseBulk {
		return fail("INVALID")
	}
	var p *product
	for i := range s.products {
		if s.products[i].ID == s.str(req, "productId") {
			p = &s.products[i]
		}
	}
	if p == nil {
		return fail("PRODUCT_DOES_NOT_EXIST")
	}
	if len(in) == 0 || len(in) > 250 || len(p.Variants)+len(in) > 100 {
		return fail("TOO_MANY_VARIANTS")
	}
	key := func(opts [][2]string) string {
		var parts []string
		for _, o := range opts {
			parts = append(parts, strings.ToLower(o[0]+"="+o[1]))
		}
		return strings.Join(parts, "|")
	}
	have := map[string]bool{}
	for _, v := range p.Variants {
		have[key(v.Options)] = true
	}
	var made []variant
	for _, x := range in { // all or nothing, like Shopify
		if x.Price != "" && !priceRe.MatchString(x.Price) {
			return fail("INVALID")
		}
		var opts [][2]string
		for _, o := range x.OptionValues {
			opts = append(opts, [2]string{o.OptionName, o.Name})
		}
		if len(opts) != len(p.Variants[0].Options) {
			return fail("OPTION_VALUES_MISMATCH")
		}
		for i, o := range opts {
			if !strings.EqualFold(o[0], p.Variants[0].Options[i][0]) {
				return fail("OPTION_DOES_NOT_EXIST")
			}
		}
		if have[key(opts)] {
			return fail("VARIANT_ALREADY_EXISTS")
		}
		have[key(opts)] = true
		s.createSeq++
		n := 910000 + s.createSeq
		v := variant{ID: gid("ProductVariant", n), Price: x.Price, ItemID: gid("InventoryItem", n), Taxable: true, Options: opts}
		if x.Barcode != nil {
			v.Barcode = *x.Barcode
		}
		if x.Inventory != nil {
			if x.Inventory.SKU != nil {
				v.SKU = *x.Inventory.SKU
			}
			if x.Inventory.Tracked != nil {
				v.Tracked = *x.Inventory.Tracked
			}
		}
		made = append(made, v)
	}
	p.Variants = append(p.Variants, made...)
	p.UpdatedAt = s.bump()
	s.acts["bulkcreate:"+p.ID]++
	var ids []obj
	for _, v := range made {
		ids = append(ids, obj{"id": v.ID})
	}
	return obj{"productVariantsBulkCreate": obj{"productVariants": ids, "userErrors": []obj{}}}
}
