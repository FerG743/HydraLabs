package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A locator a person sets on the Data tab: every crawl load uses it, the bridge forgets what it learned with the old
// one, a re-crawl keeps it (it is not in the crawl), and clearing it goes back to the crawl's.
func TestALocatorAPersonSetWinsOverTheCrawl(t *testing.T) {
	dir := t.TempDir()
	c := Config{AppMap: dir, App: "A", Out: dir, Home: dir} // Home: the overrides go in the app repo, .env is read there
	os.WriteFile(c.crawlPath(), []byte(`{"pages":[{"url":"http://x/cobro","elements":[
		{"role":"button","name":"Procesar","locator":"role=button[name=\"Procesar\"]","stable":true},
		{"role":"textbox","name":"SKU 1","locator":"#sku","stable":true},
		{"role":"button","name":"Ver","locator":"role=button[name=\"Ver\"] >> nth=0","stable":false},
		{"role":"button","name":"Ver","locator":"role=button[name=\"Ver\"] >> nth=1","stable":false}]}]}`), 0o600)
	writeJSON(c.learnedPath(), Confirmed{Locators: map[string]string{"COBRO__BOTON_PROCESAR": `role=button[name="Procesar"]`, "COBRO__INPUT_SKU": "#sku"}})

	if err := c.setOverride("/cobro", "button", "Procesar", "#go"); err != nil {
		t.Fatal(err)
	}
	cr, _ := c.loadCrawl()
	if e := cr.Pages[0].Elements[0]; e.Locator != "#go" || !e.Stable || e.Strategy != "person" {
		t.Fatalf("override not applied: %+v", e)
	}
	if l := loadConfirmed(c.learnedPath()).Locators; l["COBRO__BOTON_PROCESAR"] != "" || l["COBRO__INPUT_SKU"] != "#sku" {
		t.Fatalf("learned: %v", l)
	}
	if err := c.setOverride("/cobro", "button", "Nope", "#x"); err == nil {
		t.Fatal("an element the crawl does not have got a locator")
	}
	if err := c.setOverride("/cobro", "button", "Procesar", "#a\n#b"); err == nil {
		t.Fatal("a two-line locator was accepted")
	}

	os.WriteFile(filepath.Join(dir, ".env"), []byte("ORDER_SKU=5006113496\n"), 0o600)
	ps, err := c.dataPages()
	if err != nil {
		t.Fatal(err)
	}
	p := ps[0]
	if p.Page != "/cobro" || len(p.Elements) != 3 || p.Inputs != 1 || p.Ready != 1 || p.Elements[1].EnvName != "ORDER_SKU" || p.Elements[1].Env.Value != "5006113496" {
		t.Fatalf("page: %+v", p)
	}
	if v := p.Elements[2]; v.Name != "Ver" || v.Count != 2 {
		t.Fatalf("repeated control: %+v", v)
	}
	if b := p.Elements[0]; b.Locator != "#go" || b.Crawled != `role=button[name="Procesar"]` {
		t.Fatalf("changed locator: %+v", b)
	}

	if err := c.setOverride("/cobro", "button", "Procesar", ""); err != nil {
		t.Fatal(err)
	}
	if cr, _ := c.loadCrawl(); cr.Pages[0].Elements[0].Locator != `role=button[name="Procesar"]` {
		t.Fatal("clearing the override did not go back to the crawl's locator")
	}
}

// A field's .env name: the one existing name its words point to, else one made from its name.
func TestEnvFieldName(t *testing.T) {
	keys := map[string]bool{"ORDER_SKU": true, "ORDER_TIENDA": true, "ORDER_LADA": true}
	for field, want := range map[string]string{"SKU 1": "ORDER_SKU", "Tienda": "ORDER_TIENDA", "Cantidad 1": "CANTIDAD_1"} {
		if got := envFieldName(field, keys); got != want {
			t.Errorf("envFieldName(%q) = %q, want %q", field, got, want)
		}
	}
}
