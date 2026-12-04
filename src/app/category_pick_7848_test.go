//go:build !wasip1

package app

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// ut-docs#7848 (ADR-0244): the pure category pick. Expected values are named.

func fixtureProduct(t *testing.T, name string) gqlCategorised {
	t.Helper()
	b, err := os.ReadFile("../../testdata/category/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var p gqlCategorised
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func prod(ptype, fullName string, meta string, colls ...string) gqlCategorised {
	var p gqlCategorised
	p.ProductType = ptype
	if fullName != "" {
		parts := strings.Split(fullName, " > ")
		p.Category = &gqlTaxonomy{Name: parts[len(parts)-1], FullName: fullName}
	}
	for _, c := range colls {
		n := collNode{Title: strings.TrimPrefix(c, "~")}
		if strings.HasPrefix(c, "~") { // smart
			n.RuleSet = &struct {
				Disjunctive bool `json:"appliedDisjunctively"`
			}{}
		}
		p.Collections.Nodes = append(p.Collections.Nodes, n)
	}
	if meta != "" {
		p.Meta = &struct {
			Value string `json:"value"`
		}{Value: meta}
	}
	return p
}

func TestPickCategoryFixtureAlpineBoard(t *testing.T) {
	got := pickCategory(fixtureProduct(t, "product_alpine_board.json"))
	want := "Sporting Goods > Outdoor Recreation > Snowboarding > Snowboards"
	if fmt.Sprint(got.Path) != fmt.Sprint(strings.Split(want, " > ")) || got.Source != "standard" {
		t.Errorf("path %v source %q", got.Path, got.Source)
	}
	// Boards (productType), Sale and Winter (manual, title order). The smart one is never listed.
	if fmt.Sprint(got.AlsoIn) != "[Boards Sale Winter]" {
		t.Errorf("also_in %v, want [Boards Sale Winter]", got.AlsoIn)
	}
	if fmt.Sprint(got.Legacy) != "[Boards]" {
		t.Errorf("legacy %v, want [Boards]", got.Legacy)
	}
}

func TestPickCategoryFixtureMetafieldIsUTsOwnPath(t *testing.T) {
	got := pickCategory(fixtureProduct(t, "product_footwear_shoes_meta.json"))
	if fmt.Sprint(got.Path) != "[Footwear Shoes]" || got.Source != "metafield" {
		t.Errorf("path %v source %q, want [Footwear Shoes] metafield (never flipped to the standard category)", got.Path, got.Source)
	}
	if len(got.Notes) != 0 {
		t.Errorf("notes %v: the product is in the Shoes collection", got.Notes)
	}
}

func TestPickCategoryTable(t *testing.T) {
	for _, c := range []struct {
		name   string
		p      gqlCategorised
		path   string
		src    string
		also   string
		legacy string
		notes  string
	}{
		{"product type only", prod("Mugs", "", ""), "[Mugs]", "product_type", "[]", "[]", "[]"},
		{"standard longer wins", prod("Boots", "Apparel > Shoes", ""), "[Apparel Shoes]", "standard", "[Boots]", "[Boots]", "[]"},
		{"tie goes to product type", prod("Mugs", "Kitchen Cups", ""), "[Mugs]", "product_type", "[Kitchen Cups]", "[]", "[]"},
		{"product type path split", prod("Footwear > Shoes", "", ""), "[Footwear Shoes]", "product_type", "[]", "[Footwear > Shoes]", "[]"},
		{"stale metafield ignored", prod("Boots", "", `["Footwear","Shoes"]`), "[Boots]", "product_type", "[]", "[]", "[]"},
		{"metafield wins over longer standard", prod("Shoes", "A > B > C > Shoes", `["Footwear","Shoes"]`), "[Footwear Shoes]", "metafield", "[A > B > C > Shoes]", "[Shoes]", "[not_in_collection]"},
		{"metafield leaf case-insensitive", prod("shoes", "", `["Footwear","SHOES"]`, "Shoes"), "[Footwear SHOES]", "metafield", "[]", "[shoes]", "[]"},
		{"manual collection last resort sorted", prod("", "", "", "Winter", "~Smart", "Sale"), "[Sale]", "collection", "[Winter]", "[Winter]", "[]"},
		{"smart collection never a source", prod("", "", "", "~Smart"), "[]", "", "[]", "[Smart]", "[]"},
		{"nothing", prod("", "", ""), "[]", "", "[]", "[]", "[]"},
		{"tv name with > inside as one type with metafield", prod("TVs > 50in", "", `["TVs > 50in"]`), "[TVs > 50in]", "metafield", "[]", "[]", "[not_in_collection]"},
	} {
		got := pickCategory(c.p)
		if g := fmt.Sprint(got.Path); g != c.path || got.Source != c.src || fmt.Sprint(got.AlsoIn) != c.also || fmt.Sprint(got.Notes) != c.notes {
			t.Errorf("%s: path %s src %q also %v notes %v; want %s %q %s %s", c.name, g, got.Source, got.AlsoIn, got.Notes, c.path, c.src, c.also, c.notes)
		}
		if g := fmt.Sprint(got.Legacy); g != c.legacy && (c.legacy != "[]" || len(got.Legacy) != 0) {
			t.Errorf("%s: legacy %s, want %s", c.name, g, c.legacy)
		}
	}
}

func TestPickCategoryClipsDepthAndNameLength(t *testing.T) {
	deep := prod("", "L1 > L2 > L3 > L4 > L5 > L6 > L7 > L8 > L9", "")
	if got := pickCategory(deep); len(got.Path) != 8 || got.Path[7] != "L8" {
		t.Errorf("depth %v, want the top 8 levels", got.Path)
	}
	long := strings.Repeat("x", 70)
	if got := pickCategory(prod(long, "", "")); len([]rune(got.Path[0])) != 60 {
		t.Errorf("name length %d, want 60", len([]rune(got.Path[0])))
	}
}

func TestFoldNameNormalisesCaseSpaceAndUnicode(t *testing.T) {
	nfc, nfd := "Café", "Café"
	if !sameName(nfc, nfd) || !sameName("  Winter   Sale ", "winter sale") || sameName("Winter", "Winters") {
		t.Error("sameName must fold NFC/NFD, case and inner whitespace and nothing else")
	}
}

func TestMetaPathParseAndBuild(t *testing.T) {
	if p, ok := parseMetaPath(`["Footwear","Shoes"]`); !ok || fmt.Sprint(p) != "[Footwear Shoes]" {
		t.Errorf("valid: %v %v", p, ok)
	}
	for _, bad := range []string{``, `null`, `[]`, `["a",""]`, `{"a":1}`, `[1]`, `["1","2","3","4","5","6","7","8","9"]`, `not json`} {
		if _, ok := parseMetaPath(bad); ok {
			t.Errorf("%q must be refused", bad)
		}
	}
	s, ok := metaPathJSON([]string{"Footwear", "Shoes"})
	if !ok || s != `["Footwear","Shoes"]` {
		t.Errorf("build %q %v", s, ok)
	}
	if _, ok := metaPathJSON(nil); ok {
		t.Error("an empty path writes nothing")
	}
}

func TestSplitProductType(t *testing.T) {
	if g := splitProductType(" A >  > B "); fmt.Sprint(g) != "[A B]" {
		t.Errorf("%v: empty parts are dropped", g)
	}
	if g := splitProductType("TVs>50in"); fmt.Sprint(g) != "[TVs>50in]" {
		t.Errorf("%v: only the exact separator splits", g)
	}
}

// Review 7848: the product read lists only the first collectionsRead collections.
// A product in more than that may be in the leaf's collection beyond the page, so
// "not in a collection" cannot be claimed (a false Review item on every such product).
func TestPickCategoryNoNotInCollectionNoteWhenCollectionsPageIsFull(t *testing.T) {
	meta := `["Footwear","Shoes"]`
	var titles []string
	for i := 0; i < collectionsRead; i++ {
		titles = append(titles, fmt.Sprintf("C%02d", i))
	}
	got := pickCategory(prod("Shoes", "", meta, titles...))
	if len(got.Notes) != 0 {
		t.Errorf("a full collections page must not claim not_in_collection, got %v", got.Notes)
	}
	short := pickCategory(prod("Shoes", "", meta, titles[:collectionsRead-1]...))
	if fmt.Sprint(short.Notes) != "[not_in_collection]" {
		t.Errorf("a short page that lacks the leaf still notes it, got %v", short.Notes)
	}
}
