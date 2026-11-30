package main

import "testing"

// The draft page offers each page's real names, once each, and no bare values as text boxes.
func TestPageLocatorsListTheNamesOfEachPage(t *testing.T) {
	cr := &Crawl{Pages: []struct {
		URL      string
		Elements []CrawlElement
	}{{URL: "http://x/SPDH", Elements: []CrawlElement{
		{Role: "button", Name: "Agregar"},
		{Role: "button", Name: "Agregar"},
		{Role: "textbox", Name: "Monto (BCD, 8 hex)"},
		{Role: "textbox", Name: "0002"},
		{Role: "link", Name: "Inicio"},
	}}}}
	got := pageLocators(cr)["/SPDH"]
	if len(got) != 2 || got[0].Name != "Agregar" || got[1].Name != "Monto (BCD, 8 hex)" {
		t.Fatalf("locators: %+v", got)
	}
}
