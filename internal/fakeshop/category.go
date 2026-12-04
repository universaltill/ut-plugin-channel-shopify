package fakeshop

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"
)

// Categories two ways (ut-docs#7848, ADR-0244). Everything the category sync needs
// beyond collections.go lives here: the standard category as {name, fullName}
// (SetCategory's taxonomy is the full path "A > B > C"; its name is the last
// level), collections in title order with their ruleSet (collections(first: 10,
// sortKey: TITLE)), the product metafield unitill.category_path, and
// collectionUpdate(collection: {id, title}). RefuseCollections is the plan that
// cannot create collections (Starter/Retail).

const catCollPage = 10 // collections(first: 10, ...) as the adapter asks

func taxonomyJSON(p product) any {
	if p.Taxonomy == "" {
		return nil
	}
	name := p.Taxonomy
	if i := strings.LastIndex(name, " > "); i >= 0 {
		name = name[i+3:]
	}
	return obj{"name": name, "fullName": p.Taxonomy}
}

// collectionsJSON answers collections(first: 10, sortKey: TITLE) { nodes { title ruleSet } }.
func (s *Shop) collectionsJSON(p product) obj {
	titles := append([]string(nil), p.Collections...)
	sort.SliceStable(titles, func(i, j int) bool { return strings.ToLower(titles[i]) < strings.ToLower(titles[j]) })
	n := []obj{}
	for _, t := range titles {
		if len(n) == catCollPage {
			break
		}
		var rs any
		if c := s.ensureKnown(t); c.Smart {
			rs = obj{"appliedDisjunctively": false}
		}
		n = append(n, obj{"title": t, "ruleSet": rs})
	}
	return obj{"nodes": n}
}

// catMetaJSON answers metafield(namespace: "unitill", key: "category_path"): null or { value }.
func (s *Shop) catMetaJSON(productID string) any {
	if v := s.catMeta[productID]; v != "" {
		return obj{"value": v}
	}
	return nil
}

// setCatMeta stores the metafield; Shopify refuses a value that is not JSON for a json type.
func (s *Shop) setCatMeta(owner, typ, value string) bool {
	if typ != "json" || !json.Valid([]byte(value)) || !utf8.ValidString(value) {
		return false
	}
	for i := range s.products {
		if s.products[i].ID == owner {
			if s.catMeta == nil {
				s.catMeta = map[string]string{}
			}
			s.catMeta[owner] = value
			s.acts["catmeta:"+owner]++
			return true
		}
	}
	return false
}

// SetCategoryMetafield plants the metafield as a merchant/earlier sync left it.
func (s *Shop) SetCategoryMetafield(productID, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.catMeta == nil {
		s.catMeta = map[string]string{}
	}
	s.catMeta[productID] = value
}

// CategoryMetafield is the stored unitill.category_path value ("" = none).
func (s *Shop) CategoryMetafield(productID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.catMeta[productID]
}

// CollectionWrites is how many times a collection mutation of that kind ran for
// the title: kind is "create", "add", "remove" or "update".
func (s *Shop) CollectionWrites(kind, title string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acts["collection"+kind+":"+title]
}

// opCollectionUpdate is collectionUpdate(collection: {id, title}): it retitles a
// manual collection and every product in it follows the new title.
func (s *Shop) opCollectionUpdate(req gqlRequest) obj {
	bad := obj{"collectionUpdate": obj{"collection": nil, "userErrors": []obj{{"field": []string{"id"}}}}}
	var in struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	s.vars(req, "collection", &in)
	c := s.collByID(in.ID)
	if c == nil || c.Smart || s.refuseColl || strings.TrimSpace(in.Title) == "" || len([]rune(in.Title)) > 255 {
		return bad
	}
	old := c.Title
	c.Title = in.Title
	for i := range s.products {
		for j, t := range s.products[i].Collections {
			if strings.EqualFold(t, old) {
				s.products[i].Collections[j] = in.Title
			}
		}
	}
	s.acts["collectionupdate:"+in.Title]++
	return obj{"collectionUpdate": obj{"collection": obj{"id": c.ID}, "userErrors": []obj{}}}
}

// collJSONc is collJSON plus productsCount { count } (members, by title).
func (s *Shop) collJSONc(c *fakeColl) obj {
	n := 0
	for _, p := range s.products {
		for _, t := range p.Collections {
			if strings.EqualFold(t, c.Title) {
				n++
			}
		}
	}
	o := collJSON(c)
	o["productsCount"] = obj{"count": n}
	return o
}

// createMetafields applies productCreate(product: {metafields: [...]}): only the
// category metafield is modelled; any other key is ignored like the fake ignores
// other unmodelled input.
func (s *Shop) createMetafields(req gqlRequest, productID string) {
	var in struct {
		Metafields []struct {
			Namespace string `json:"namespace"`
			Key       string `json:"key"`
			Type      string `json:"type"`
			Value     string `json:"value"`
		} `json:"metafields"`
	}
	s.vars(req, "product", &in)
	for _, m := range in.Metafields {
		if m.Namespace == "unitill" && m.Key == "category_path" {
			s.setCatMeta(productID, m.Type, m.Value)
		}
	}
}
