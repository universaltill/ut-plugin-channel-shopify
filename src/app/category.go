package app

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/universaltill/universal-till/sdk/plugin/channel"
)

// Categories two ways (ut-docs#7848, ADR-0244). This file is the whole category
// mapping: the pure pick of the ONE category path of a product (import, pull and
// the doorbell re-read share it), the product metafield unitill.category_path that
// remembers the path Universal Till wrote, and the retitle of a collection this
// plugin made. Everything read from Shopify here is untrusted text: clipped,
// invalid UTF-8 dropped, never logged.

const (
	srcMetafield   = "metafield"
	srcStandard    = "standard"
	srcProductType = "product_type"
	srcCollection  = "collection"

	noteNotInCollection = "not_in_collection"

	catPathKey    = "category_path" // product metafield unitill.category_path (type json)
	catSep        = " > "
	maxCatDepth   = 8
	maxAlsoIn     = 20
	maxAlsoInRune = 120
	maxMetaBytes  = 2048
	// collectionsRead is how many collections the product read lists (fCategory, first: N).
	collectionsRead = 10
)

// gqlTaxonomy is Product.category (TaxonomyCategory): name and fullName are both
// String! on shopify.dev (verified 2026-12-04).
type gqlTaxonomy struct {
	Name     string `json:"name"`
	FullName string `json:"fullName"`
}

// collNode is a collection as the product read lists it (title and ruleSet only).
type collNode struct {
	Title   string `json:"title"`
	RuleSet *struct {
		Disjunctive bool `json:"appliedDisjunctively"`
	} `json:"ruleSet"`
}

func (c collNode) manual() bool { return c.RuleSet == nil }

// catPick is the decision for one product.
type catPick struct {
	Path   []string
	Source string
	AlsoIn []string
	Legacy []string // the pre-0.11 rule's single category, only when it differs from Path
	Notes  []string
}

// foldName is the ONE name normaliser (cloud and plugin agree): trim, collapse
// inner whitespace, NFC. Compare with sameName (case-insensitive).
func foldName(s string) string {
	return norm.NFC.String(strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " "))
}

func sameName(a, b string) bool { return strings.EqualFold(foldName(a), foldName(b)) }

func samePath(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameName(a[i], b[i]) {
			return false
		}
	}
	return true
}

// cleanPath clips every level (60 runes), drops empty ones and keeps the top 8.
func cleanPath(parts []string) []string {
	var out []string
	for _, p := range parts {
		if c := categoryName(p); c != "" {
			out = append(out, c)
		}
		if len(out) == maxCatDepth {
			break
		}
	}
	return out
}

// splitProductType reads a productType as a path: only the exact separator " > "
// splits, empty parts are dropped, at most 8 levels, each clipped.
func splitProductType(s string) []string { return cleanPath(strings.Split(s, catSep)) }

// fullNamePath reads the standard taxonomy's fullName the same way.
func fullNamePath(s string) []string { return splitProductType(s) }

// parseMetaPath validates the metafield value: a JSON array of 1..8 non-empty
// strings (each clipped to 60 runes). Anything else is ignored by the reader.
func parseMetaPath(raw string) ([]string, bool) {
	if raw == "" || len(raw) > maxMetaBytes {
		return nil, false
	}
	var in []string
	if json.Unmarshal([]byte(raw), &in) != nil || len(in) == 0 || len(in) > maxCatDepth {
		return nil, false
	}
	out := cleanPath(in)
	if len(out) != len(in) {
		return nil, false // an empty level: not something we wrote
	}
	return out, true
}

// metaPathJSON is the value written to the metafield: the cleaned path, 1..8 levels.
func metaPathJSON(path []string) (string, bool) {
	c := cleanPath(path)
	if len(c) == 0 {
		return "", false
	}
	b, err := json.Marshal(c)
	if err != nil || len(b) > maxMetaBytes {
		return "", false
	}
	return string(b), true
}

func lastOf(p []string) string {
	if len(p) == 0 {
		return ""
	}
	return p[len(p)-1]
}

// pickCategory decides the ONE category path (ADR-0244 section 2.1):
//  1. UT's own path in the metafield, valid and still matching the productType;
//  2. the more specific of the standard category's fullName and the productType
//     (a tie goes to the productType);
//  3. the first manual collection by title (a smart one is never a source).
//
// The candidates not chosen go to AlsoIn; Legacy is the old single-name rule.
func pickCategory(p gqlCategorised) catPick {
	var pk catPick
	ptPath := splitProductType(p.ProductType)
	var std []string
	if p.Category != nil {
		std = fullNamePath(p.Category.FullName)
		if len(std) == 0 {
			std = cleanPath([]string{p.Category.Name})
		}
	}
	var colls []string // manual collection titles, in title order (the read order can flip)
	for _, c := range p.Collections.Nodes {
		if t := categoryName(c.Title); t != "" && c.manual() {
			colls = append(colls, t)
		}
	}
	sort.SliceStable(colls, func(i, j int) bool {
		a, b := strings.ToLower(foldName(colls[i])), strings.ToLower(foldName(colls[j]))
		if a != b {
			return a < b
		}
		return colls[i] < colls[j]
	})

	meta, metaOK := []string(nil), false
	if p.Meta != nil && len(ptPath) > 0 {
		if m, ok := parseMetaPath(p.Meta.Value); ok &&
			(sameName(lastOf(m), lastOf(ptPath)) || sameName(lastOf(m), strings.TrimSpace(p.ProductType))) {
			meta, metaOK = m, true
		}
	}
	switch {
	case metaOK:
		pk.Path, pk.Source = meta, srcMetafield
	case len(std) > len(ptPath):
		pk.Path, pk.Source = std, srcStandard
	case len(ptPath) > 0:
		pk.Path, pk.Source = ptPath, srcProductType
	case len(std) > 0:
		pk.Path, pk.Source = std, srcStandard
	case len(colls) > 0:
		pk.Path, pk.Source = []string{colls[0]}, srcCollection
	}
	if pk.Source == "" {
		pk.Path = nil
	}
	leaf := lastOf(pk.Path)

	// also_in: what else the channel says, distinct, never the chosen category itself.
	seen := map[string]bool{}
	add := func(s string) {
		s = foldName(s)
		k := strings.ToLower(s)
		if s == "" || seen[k] || len(pk.AlsoIn) >= maxAlsoIn {
			return
		}
		seen[k] = true
		if utf8.RuneCountInString(s) > maxAlsoInRune {
			s = string([]rune(s)[:maxAlsoInRune])
		}
		pk.AlsoIn = append(pk.AlsoIn, s)
	}
	if pk.Source != "" {
		seen[strings.ToLower(foldName(strings.Join(pk.Path, catSep)))] = true
		seen[strings.ToLower(foldName(leaf))] = true // a collection or type titled with the leaf is the same category
	}
	if t := categoryName(p.ProductType); t != "" {
		add(strings.Join(ptPath, catSep))
	}
	if len(std) > 0 {
		add(strings.Join(std, catSep))
	}
	for _, c := range colls {
		add(c)
	}

	if leg := p.single(); leg != "" && (pk.Source == "" || !samePath(pk.Path, []string{leg})) {
		pk.Legacy = []string{leg}
	}
	if pk.Source == srcMetafield && len(p.Collections.Nodes) < collectionsRead { // a full page may hide the leaf's collection
		in := false
		for _, c := range colls {
			if sameName(c, leaf) {
				in = true
			}
		}
		if !in {
			pk.Notes = append(pk.Notes, noteNotInCollection)
		}
	}
	return pk
}

// apply puts the decision on a listing record.
func (pk catPick) apply(l *channel.Listing) {
	l.CategoryPath = pk.Path
	l.CategorySource = pk.Source
	l.AlsoIn = pk.AlsoIn
	l.CategoryLegacy = pk.Legacy
	l.CategoryNotes = pk.Notes
}

// writeMetaPath remembers the path Universal Till wrote, in the product metafield
// unitill.category_path (type json, set semantics: safe to repeat). It is ours, so
// it needs no proof. A failure is soft for the caller (logged by code only): the
// read side ignores a stale or missing metafield and heals on the next category write.
func writeMetaPath(productID, opID string, path []string) *channel.Ack {
	val, ok := metaPathJSON(path)
	if !ok || !okGID(tProduct, productID) {
		return nil
	}
	var set struct {
		Set struct {
			Errors []json.RawMessage `json:"userErrors"`
		} `json:"metafieldsSet"`
	}
	mf := []map[string]any{{"ownerId": productID, "namespace": imgNamespace, "key": catPathKey, "type": "json", "value": val}}
	if err := run(qMetafieldsSet, map[string]any{"metafields": mf}, opID+keyCatMeta, &set); err != nil {
		a := failFor(err)
		return &a
	}
	if len(set.Set.Errors) > 0 {
		hostLog(channel.LevelWarn, "listing.category_metafield_rejected", nil)
		a := fail("rejected_by_channel", false)
		return &a
	}
	return nil
}

// keyCatMeta gives the metafield write of an op its own idempotency key.
const keyCatMeta = ":catmeta"

// renameCollection retitles the collection called oldTitle to newTitle when it is
// provably a rename and nothing else: the collection is one THIS plugin made
// (marker), manual, the product is in it and is its ONLY member, and no collection
// carries the new title yet. A collection other products are in is never retitled
// by one item's move (the cloud sends the same change for "this item moved to
// another category" and for "the category was renamed"; only the single-member case
// is the same in both). Otherwise done=false, bad=nil and the caller moves the
// product. It never touches a merchant's collection.
func renameCollection(productID, oldTitle, newTitle string) (done bool, bad *channel.Ack) {
	oldTitle, newTitle = categoryName(oldTitle), categoryName(newTitle)
	if oldTitle == "" || newTitle == "" || sameTitle(oldTitle, newTitle) {
		return false, nil
	}
	have, bad := productCollections(productID)
	if bad != nil {
		return false, bad
	}
	var old *collRef
	for i := range have {
		if have[i].ours() && sameTitle(have[i].Title, oldTitle) {
			old = &have[i]
		}
	}
	if old == nil || old.Count == nil || old.Count.Count != 1 {
		return false, nil
	}
	if twin, bad := findCollection(newTitle); bad != nil || twin != nil {
		return false, bad
	}
	var r struct {
		Update *struct {
			Errors []json.RawMessage `json:"userErrors"`
		} `json:"collectionUpdate"`
	}
	vars := map[string]any{"collection": map[string]any{"id": old.ID, "title": newTitle}}
	if err := run(qCollectionUpdate, vars, "", &r); err != nil { // absolute title: a repeat finds the new title (twin check)
		a := failFor(err)
		return false, &a
	}
	if r.Update == nil || len(r.Update.Errors) > 0 {
		hostLog(channel.LevelWarn, "listing.collection_rename_rejected", nil)
		return false, nil
	}
	return true, nil
}

// moveOrRename is the collection step of a category change.
func moveOrRename(productID, oldTitle, newTitle, key string) *channel.Ack {
	if done, bad := renameCollection(productID, oldTitle, newTitle); bad != nil || done {
		return bad
	}
	return moveCollection(productID, oldTitle, newTitle, key)
}

// catPlan is what a category op does beyond the existing proof rules.
type catPlan struct {
	Reparent bool   // same leaf, new parent: the metafield is the only thing to write
	Meta     string // the metafield value to write ("" = none)
}

// planCategory decides the metafield write and the re-parent case. The metafield is
// ours (no proof needed): it is written with every applied category write, and alone
// when the leaf equals the product's type and the cloud's old path had the same leaf.
func planCategory(catWrite bool, ch changedField, wantType string, path []string, cur gqlCategorised, writeType, moveColl bool) catPlan {
	var pl catPlan
	if !catWrite {
		return pl
	}
	var was []string
	if len(ch.Was) > 0 && string(ch.Was) != "null" && json.Unmarshal(ch.Was, &was) != nil {
		return pl // a malformed was: not provable, nothing written
	}
	pl.Reparent = len(was) > 0 && sameName(lastOf(was), wantType) && sameName(categoryName(cur.ProductType), wantType) && !samePath(was, path)
	if !pl.Reparent && !writeType && !moveColl {
		return pl
	}
	val, ok := metaPathJSON(path)
	if !ok || (cur.Meta != nil && cur.Meta.Value == val) {
		return pl
	}
	pl.Meta = val
	return pl
}

// findCollection returns the MANUAL collection with exactly this title (never a
// smart one), nil when there is none. Same paged, exact-title search as
// ensureCollection (the search is fuzzy and index-lagged).
func findCollection(title string) (*collRef, *channel.Ack) {
	q, ok := searchTerm("title", title)
	if !ok {
		a := fail("invalid_payload", false)
		return nil, &a
	}
	after := ""
	for range maxCollPages {
		var d struct {
			Collections struct {
				Nodes    []collRef `json:"nodes"`
				PageInfo struct {
					HasNext bool   `json:"hasNextPage"`
					End     string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"collections"`
		}
		vars := map[string]any{"q": q, "ns": imgNamespace, "key": collKey}
		if after != "" {
			vars["after"] = after
		}
		if err := run(qCollectionFind, vars, "", &d); err != nil {
			a := failFor(err)
			return nil, &a
		}
		for i, c := range d.Collections.Nodes {
			if c.manual() && sameTitle(c.Title, title) {
				return &d.Collections.Nodes[i], nil
			}
		}
		if !d.Collections.PageInfo.HasNext || d.Collections.PageInfo.End == "" {
			break
		}
		after = d.Collections.PageInfo.End
	}
	return nil, nil
}

// withCatMeta adds the variables of the unitill.category_path metafield read that
// every product query now carries (fCategory), so no literal sits in a query text.
func withCatMeta(v map[string]any) map[string]any {
	v["cns"], v["ckey"] = imgNamespace, catPathKey
	return v
}

// createMetaPath is the metafield input of a productCreate.
func createMetaPath(path []string) ([]map[string]any, bool) {
	val, ok := metaPathJSON(path)
	if !ok {
		return nil, false
	}
	return []map[string]any{{"namespace": imgNamespace, "key": catPathKey, "type": "json", "value": val}}, true
}
