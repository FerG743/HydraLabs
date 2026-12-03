package main

import (
	"fmt"
	"os"
)

// spineGaps: what a spine still lacks before a test can be drafted from it: something the tester enters,
// something they press, and what the page shows at the end. Items the tester dropped do not count.
func spineGaps(s Spine) []string {
	var enter, press, see bool
	for _, it := range s.Items {
		if it.Status == "dropped" {
			continue
		}
		switch it.Kind {
		case "field", "dropdown", "option":
			enter = true
		case "button":
			press = true
		case "result":
			see = true
		}
	}
	var out []string
	if !enter {
		out = append(out, "what the tester enters (a field, dropdown or option)")
	}
	if !press {
		out = append(out, "what the tester presses (a button)")
	}
	if !see {
		out = append(out, "what the page shows at the end (a result)")
	}
	return out
}

// InventoryItem is one thing the crawl found on a page, offered to the tester to tick.
type InventoryItem struct {
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Of      string   `json:"of,omitempty"`
	Options []string `json:"options,omitempty"`
}

// pageInventory: the fields, dropdowns (with their options) and buttons the crawl has on a page, one entry per name.
func (c Config) pageInventory(page string) ([]InventoryItem, error) {
	cr, err := c.crawlForSpine()
	if err != nil || cr == nil {
		return nil, fmt.Errorf("no crawl yet: run hydra crawl --project %s first", c.Project)
	}
	els, found := pageElements(cr, page)
	if !found {
		return nil, fmt.Errorf("the crawl has no page %s", page)
	}
	var out []InventoryItem
	seen := map[string]bool{}
	add := func(it InventoryItem) {
		key := it.Kind + "|" + plainKey(it.Of) + "|" + plainKey(it.Name)
		if it.Name == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, it)
	}
	for _, e := range els {
		switch e.Role {
		case "textbox":
			add(InventoryItem{Kind: "field", Name: e.Name})
		case "combobox":
			add(InventoryItem{Kind: "dropdown", Name: e.Name, Options: e.Options})
			for _, o := range e.Options {
				add(InventoryItem{Kind: "option", Name: o, Of: e.Name})
			}
		case "button":
			add(InventoryItem{Kind: "button", Name: e.Name})
		}
	}
	return out, nil
}

// PickItems adds the things the tester ticked to the page's spine. Each one is checked against the crawl like any
// other item, so a ticked item that the crawl does not have still comes back as a question.
func (c Config) PickItems(page string, picks []InventoryItem) (Spine, error) {
	s, err := c.loadSpine(page)
	if err != nil && !os.IsNotExist(err) {
		return s, err
	}
	s.Page = page
	cr, err := c.crawlForSpine()
	if err != nil || cr == nil {
		return s, fmt.Errorf("no crawl yet: run hydra crawl --project %s first", c.Project)
	}
	els, found := pageElements(cr, page)
	if !found {
		return s, fmt.Errorf("the crawl has no page %s", page)
	}
	for _, p := range picks {
		if p.Name == "" || (p.Kind != "field" && p.Kind != "dropdown" && p.Kind != "option" && p.Kind != "button") {
			return s, fmt.Errorf("a pick needs a name and a kind of field, dropdown, option or button")
		}
		it := checkItem(SpineItem{Kind: p.Kind, Name: p.Name, Of: p.Of}, els)
		if !duplicateItem(s.Items, it) {
			s.Items = append(s.Items, it)
		}
	}
	for i := range s.Items {
		s.Items[i].ID = fmt.Sprintf("S%d", i+1)
	}
	return s, writeJSON(c.spinePath(page), s)
}
