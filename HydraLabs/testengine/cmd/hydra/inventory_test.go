package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpineGapsNameWhatIsMissing(t *testing.T) {
	if got := spineGaps(Spine{Items: []SpineItem{{Kind: "field", Name: "Número", Status: "matched"}, {Kind: "button", Name: "Procesar", Status: "matched"}, {Kind: "result", Name: "Resultado", Status: "matched"}}}); len(got) != 0 {
		t.Fatalf("a complete spine has no gaps, got %v", got)
	}
	got := spineGaps(Spine{Items: []SpineItem{{Kind: "phrase", Name: "algo", Status: "question"}}})
	if len(got) != 3 {
		t.Fatalf("an empty spine lacks the enter, press and see parts, got %v", got)
	}
	// a dropped item does not count as something the tester enters
	got = spineGaps(Spine{Items: []SpineItem{{Kind: "field", Name: "Número", Status: "dropped"}, {Kind: "button", Name: "Procesar", Status: "matched"}, {Kind: "result", Name: "R", Status: "matched"}}})
	if len(got) != 1 || !strings.Contains(got[0], "enters") {
		t.Fatalf("a dropped field is not an entry, got %v", got)
	}
}

func TestPageInventoryOffersFieldsDropdownsAndButtons(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "App.crawl.json"), []byte(`{"pages":[{"url":"http://x/cobro","elements":[{"role":"textbox","name":"Ingresa el número de orden"},{"role":"combobox","name":"Ingresa la tienda","options":["LIVR","SBB"]},{"role":"button","name":"Procesar"},{"role":"button","name":"Ver"},{"role":"button","name":"Ver"},{"role":"link","name":"Inicio"}]}]}`), 0o644)
	c := Config{Out: dir, AppMap: dir, App: "App"}
	items, err := c.pageInventory("/cobro")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, it := range items {
		kinds[it.Kind]++
	}
	if kinds["field"] != 1 || kinds["dropdown"] != 1 || kinds["option"] != 2 || kinds["button"] != 2 || len(items) != 6 {
		t.Fatalf("expected 1 field, 1 dropdown, 2 options, 2 buttons (repeats once), got %+v", items)
	}
}

func TestPickItemsAddsTheTickedItemsToTheSpine(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "App.crawl.json"), []byte(`{"pages":[{"url":"http://x/cobro","elements":[{"role":"textbox","name":"Ingresa el número de orden"},{"role":"button","name":"Procesar"}]}]}`), 0o644)
	c := Config{Out: dir, AppMap: dir, App: "App", Project: "PQA"}
	s, err := c.PickItems("/cobro", []InventoryItem{{Kind: "field", Name: "Ingresa el número de orden"}, {Kind: "button", Name: "Procesar"}, {Kind: "button", Name: "Cancelar"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Items) != 3 || s.Items[0].Status != "matched" || s.Items[1].Status != "matched" || s.Items[2].Status != "question" {
		t.Fatalf("crawl names match, a name the crawl lacks is asked about, got %+v", s.Items)
	}
	again, _ := c.PickItems("/cobro", []InventoryItem{{Kind: "button", Name: "Procesar"}})
	if len(again.Items) != 3 {
		t.Fatalf("picking an item twice must not repeat it, got %d items", len(again.Items))
	}
	if _, err := c.PickItems("/cobro", []InventoryItem{{Kind: "", Name: "x"}}); err == nil {
		t.Fatal("a pick without a kind must be refused")
	}
}
