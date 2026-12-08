package main

import "testing"

// A step points the board at the element it names: exact name before a looser one, and no box for an element that
// only shows after something is opened (the page picture has it elsewhere or not at all).
func TestWhereAStepsElementIs(t *testing.T) {
	for step, want := range map[string]string{
		`Click "Agregar".`:                      "Agregar",
		"Enter SKU 1 `[ORDER_SKU]`.":            "SKU 1",
		"Select Ingresa la tienda `SBB`.":       "Ingresa la tienda",
		`Remember "Orden Generada" as [ORDEN].`: "Orden Generada",
		"Navigate to `/cobro_ordenes`.":         "",
	} {
		if got := stepTarget(step); got != want {
			t.Errorf("stepTarget(%q) = %q, want %q", step, got, want)
		}
	}
	cr := &Crawl{Pages: []struct {
		URL      string
		Elements []CrawlElement
	}{{URL: "http://x/Generacion_Ordenes_BT", Elements: []CrawlElement{
		{Role: "button", Name: "Agregar Nueva Orden", Rect: &Rect{1, 2, 3, 4}},
		{Role: "button", Name: "Agregar", Rect: &Rect{10, 20, 30, 40}},
		{Role: "textbox", Name: "Puerto", UnderButton: "Configurar servidor", Rect: &Rect{5, 5, 5, 5}, Pic: "00-007.png"},
	}}}}
	clean := map[string]string{"http://x/Generacion_Ordenes_BT": "00-clean.png"}
	w, ok := whereIs(cr, clean, "/generacion_ordenes_bt", "Agregar")
	if !ok || w.Name != "Agregar" || w.Rect == nil || w.Rect.X != 10 || w.Shot != "00-clean.png" {
		t.Fatalf("Agregar: %+v %v", w, ok)
	}
	w, ok = whereIs(cr, clean, "/Generacion_Ordenes_BT", "Puerto")
	if !ok || w.Rect != nil || w.Pic != "00-007.png" || w.Under != "the Configurar servidor panel" {
		t.Fatalf("Puerto: %+v %v", w, ok)
	}
	if _, ok := whereIs(cr, clean, "/Generacion_Ordenes_BT", "Teléfono"); ok {
		t.Fatal("an element the crawl does not have was found")
	}
}
