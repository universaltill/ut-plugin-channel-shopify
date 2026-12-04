package fakeshop

import (
	"strconv"
	"strings"
)

// Collections (ut-docs#7848, ADR-0243). A product's membership is the title list
// product.Collections (the order Shopify lists them); a collection record gives
// the title an id and says whether it is a smart (rule-based) one, which refuses
// writes. Names follow the Admin API 2026-10 docs (collectionCreate(collection:),
// collectionAddProducts, collectionRemoveProducts: deprecated there, still served).

type fakeColl struct {
	ID, Title string
	Smart     bool
	Managed   bool // carries the adapter's unitill.managed marker (it made the collection)
	viaAPI    bool // made by collectionCreate (not yet in the search index under CollectionSearchLag)
}

// collPage is the page size of collections(first: 50), as the adapter asks.
const collPage = 50

// AddManagedCollection registers a manual collection the adapter itself made (it
// carries the unitill.managed marker).
func (s *Shop) AddManagedCollection(title string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.addColl(title, false)
	c.Managed = true
	return c.ID
}

// AddCollection registers a collection of the merchant's (smart = rule-based).
func (s *Shop) AddCollection(title string, smart bool) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addColl(title, smart).ID
}

func (s *Shop) addColl(title string, smart bool) *fakeColl {
	s.collSeq++
	c := &fakeColl{ID: gid("Collection", 700000+s.collSeq), Title: title, Smart: smart}
	s.colls = append(s.colls, c)
	return c
}

// CollectionCount is how many collections the shop has.
func (s *Shop) CollectionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.colls)
}

// CollectionTitles lists every collection's title.
func (s *Shop) CollectionTitles() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.colls {
		out = append(out, c.Title)
	}
	return out
}

// CollectionManaged says whether a collection with exactly this title carries the
// adapter's unitill.managed marker (the adapter made it).
func (s *Shop) CollectionManaged(title string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.colls {
		if c.Title == title && c.Managed {
			return true
		}
	}
	return false
}

func (s *Shop) collByID(id string) *fakeColl {
	for _, c := range s.colls {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func collJSON(c *fakeColl) obj {
	var rs any
	if c.Smart {
		rs = obj{"appliedDisjunctively": false}
	}
	var mark any
	if c.Managed {
		mark = obj{"value": "1"}
	}
	return obj{"id": c.ID, "title": c.Title, "ruleSet": rs, "managed": mark}
}

// ensureKnown makes sure every title a product is in has a record (collections a
// merchant put a product in through SetCategory).
func (s *Shop) ensureKnown(title string) *fakeColl {
	for _, c := range s.colls {
		if strings.EqualFold(c.Title, title) {
			return c
		}
	}
	return s.addColl(title, false)
}

func (s *Shop) opProductCollections(req gqlRequest) obj {
	for i := range s.products {
		if s.products[i].ID == s.str(req, "id") {
			nodes := []obj{}
			for _, t := range s.products[i].Collections {
				nodes = append(nodes, s.collJSONc(s.ensureKnown(t)))
			}
			return obj{"node": obj{"collections": obj{"nodes": nodes}}}
		}
	}
	return obj{"node": nil}
}

func (s *Shop) opCollectionFind(req gqlRequest) obj {
	q := s.str(req, "q") // title:"X" with backslash and quote escaped
	want := strings.TrimSuffix(strings.TrimPrefix(q, `title:"`), `"`)
	want = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(want)
	var hits []obj
	for _, c := range s.colls {
		if s.opt.CollectionSearchLag && c.viaAPI {
			continue
		}
		if strings.Contains(strings.ToLower(c.Title), strings.ToLower(want)) { // fuzzy like the real search
			hits = append(hits, s.collJSONc(c))
		}
	}
	start := 0 // the cursor is the index of the first node of the page
	if after := s.str(req, "after"); after != "" {
		start, _ = strconv.Atoi(after)
	}
	start = min(max(start, 0), len(hits))
	end := min(start+collPage, len(hits))
	nodes := append([]obj{}, hits[start:end]...)
	return obj{"collections": obj{"nodes": nodes, "pageInfo": obj{"hasNextPage": end < len(hits), "endCursor": strconv.Itoa(end)}}}
}

func (s *Shop) opCollectionCreate(req gqlRequest) obj {
	var in struct {
		Title      string `json:"title"`
		RuleSet    any    `json:"ruleSet"`
		Metafields []struct {
			Namespace string `json:"namespace"`
			Key       string `json:"key"`
			Value     string `json:"value"`
		} `json:"metafields"`
	}
	s.vars(req, "collection", &in)
	if strings.TrimSpace(in.Title) == "" || len([]rune(in.Title)) > 255 || s.refuseColl {
		return obj{"collectionCreate": obj{"collection": nil, "userErrors": []obj{{"field": []string{"title"}}}}}
	}
	c := s.addColl(in.Title, false)
	c.viaAPI = true
	for _, m := range in.Metafields {
		c.Managed = c.Managed || (m.Namespace == "unitill" && m.Key == "managed" && m.Value == "1")
	}
	s.acts["collectioncreate:"+c.Title]++
	return obj{"collectionCreate": obj{"collection": obj{"id": c.ID}, "userErrors": []obj{}}}
}

func (s *Shop) opCollectionAdd(req gqlRequest) obj {
	bad := obj{"collectionAddProducts": obj{"collection": nil, "userErrors": []obj{{"field": []string{"id"}}}}}
	var ids []string
	s.vars(req, "productIds", &ids)
	c := s.collByID(s.str(req, "id"))
	if c == nil || c.Smart || len(ids) != 1 || s.refuseColl {
		return bad
	}
	for i := range s.products {
		if s.products[i].ID != ids[0] {
			continue
		}
		for _, t := range s.products[i].Collections {
			if strings.EqualFold(t, c.Title) { // Shopify: already present is an error
				return bad
			}
		}
		s.products[i].Collections = append(s.products[i].Collections, c.Title)
		s.products[i].UpdatedAt = s.bump()
		s.acts["collectionadd:"+c.Title]++
		return obj{"collectionAddProducts": obj{"collection": obj{"id": c.ID}, "userErrors": []obj{}}}
	}
	return bad
}

func (s *Shop) opCollectionRemove(req gqlRequest) obj {
	bad := obj{"collectionRemoveProducts": obj{"job": nil, "userErrors": []obj{{"field": []string{"id"}}}}}
	var ids []string
	s.vars(req, "productIds", &ids)
	c := s.collByID(s.str(req, "id"))
	if c == nil || c.Smart || len(ids) != 1 || s.refuseColl {
		return bad
	}
	for i := range s.products {
		if s.products[i].ID != ids[0] {
			continue
		}
		var keep []string
		for _, t := range s.products[i].Collections {
			if !strings.EqualFold(t, c.Title) {
				keep = append(keep, t)
			}
		}
		s.products[i].Collections = keep
		s.products[i].UpdatedAt = s.bump()
		s.acts["collectionremove:"+c.Title]++
		return obj{"collectionRemoveProducts": obj{"job": obj{"id": gid("Job", 1)}, "userErrors": []obj{}}}
	}
	return bad
}

// RefuseCollections makes every collection write answer a userError.
func (s *Shop) RefuseCollections(on bool) {
	s.mu.Lock()
	s.refuseColl = on
	s.mu.Unlock()
}

// opItemLevels answers inventoryItem(id){tracked variant{id} inventoryLevels}.
func (s *Shop) opItemLevels(req gqlRequest) obj {
	for _, p := range s.products {
		for _, v := range p.Variants {
			if v.ItemID != s.str(req, "id") {
				continue
			}
			var ls []obj
			for _, l := range s.locations {
				if lv := s.levels[v.ID+"@"+l]; lv != nil {
					ls = append(ls, obj{"updatedAt": lv.UpdatedAt, "location": obj{"id": l}, "quantities": []obj{{"quantity": lv.Qty}}})
				}
			}
			return obj{"inventoryItem": obj{"tracked": v.Tracked, "variant": obj{"id": v.ID}, "inventoryLevels": obj{"nodes": ls}}}
		}
	}
	return obj{"inventoryItem": nil}
}

// ItemID is a variant's inventory item gid ("" when unknown).
func (s *Shop) ItemID(variantID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, _ := s.findVariant(variantID); v != nil {
		return v.ItemID
	}
	return ""
}
