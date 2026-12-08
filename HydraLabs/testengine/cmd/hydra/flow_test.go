package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFlowSegments(t *testing.T) {
	req := "On Generacion_Ordenes_BT create an order and then charge it on cobro de órdenes."
	known := map[string]bool{"/generacion_ordenes_bt": true, "/cobro_ordenes": true}
	got := flowSegments(plainKey(req), pageMentions(req, known))
	if len(got) != 2 || got[0] != "on generacion_ordenes_bt create an order" || got[1] != "charge it on cobro de ordenes." {
		t.Fatalf("%q", got)
	}
}

// What the order page really showed after "Enviar 1 Orden" (recorded 2026-12-08).
var orderResult = pageResult{Page: "/Generacion_Ordenes_BT", After: `Click "Enviar 1 Orden".`,
	Lines:   []string{"Resultados del Procesamiento", "Total: 1", "Orden #\tOrden Generada\tTienda", "001\t9801979718\tSBB"},
	Rows:    []resultRow{{"Órdenes Generadas", "1 / 1"}},
	Columns: []string{"Orden #", "Orden Generada", "Tienda"}}

// The order number "Orden #" (a row number, 001) is not the order the next page types; "Orden Generada" is.
func TestHandOffPicksTheValueTheAppMade(t *testing.T) {
	steps := []string{"Navigate to `/cobro_ordenes`.", "Enter número de orden `[ORDER_NUMBER]`.", "Select Ingresa la tienda `LIVR`.", `Click "Agregar".`}
	out, rem := handOff(steps, orderResult)
	want := []string{"Navigate to `/cobro_ordenes`.", "Enter número de orden `[ORDEN_GENERADA]`.", "Select Ingresa la tienda `[TIENDA]`.", `Click "Agregar".`}
	if !slices.Equal(out, want) || !slices.Equal(rem, []string{`Remember "Orden Generada" as [ORDEN_GENERADA].`, `Remember "Tienda" as [TIENDA].`}) {
		t.Fatalf("%q\n%q", out, rem)
	}
}

// The model answers one page at a time; the case is built by code: page order, navigation, hand-off, last expected.
func TestDesignAFlowAcrossPages(t *testing.T) {
	create := `{"name": "Create an order", "precondition": "", "steps": [{"action": "navigate", "target": "", "value": "/Generacion_Ordenes_BT"},
	  {"action": "enter", "target": "SKU 1", "value": "[ORDER_SKU]"}, {"action": "click", "target": "Enviar 1 Orden", "value": ""}],
	  "expected": [{"kind": "text_shown", "target": "Resultados del Procesamiento", "between": ""}]}`
	charge := `{"name": "Charge it", "precondition": "", "steps": [{"action": "navigate", "target": "", "value": "/cobro_ordenes"},
	  {"action": "enter", "target": "número de orden", "value": "[ORDER_NUMBER]"}, {"action": "select", "target": "Ingresa la tienda", "value": "LIVR"},
	  {"action": "click", "target": "Agregar", "value": ""}, {"action": "click", "target": "Procesar", "value": ""}],
	  "expected": [{"kind": "text_shown", "target": "Proceso completado", "between": ""}]}`
	var asked []string
	lm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asked = append(asked, string(b))
		answer := create
		if strings.Contains(string(b), `part on /cobro_ordenes`) {
			answer = charge
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": `{"cases": [` + answer + `]}`}}},
			"usage": map[string]int{"total_tokens": 500}})
	}))
	defer lm.Close()
	c := designConfig(t, lm.URL)
	c.Home = t.TempDir()
	os.WriteFile(filepath.Join(c.Home, ".env"), []byte("ORDER_SKU=1\nORDER_NUMBER=2\n"), 0o644)
	writeJSON(c.crawlPath(), map[string]any{"pages": []any{
		map[string]any{"url": "http://127.0.0.1:3000/Generacion_Ordenes_BT", "elements": []any{
			map[string]any{"role": "textbox", "name": "SKU 1", "locator": `role=textbox[name="SKU 1"]`, "strategy": "role+name", "stable": true},
			map[string]any{"role": "button", "name": "Enviar 1 Orden", "locator": `role=button[name="Enviar 1 Orden"]`, "strategy": "role+name", "stable": true}}},
		map[string]any{"url": "http://127.0.0.1:3000/cobro_ordenes", "elements": []any{
			map[string]any{"role": "textbox", "name": "Ingresa el número de orden", "locator": "#orderNumber", "strategy": "id", "stable": true},
			map[string]any{"role": "combobox", "name": "Ingresa la tienda", "locator": "#name", "strategy": "id", "stable": true, "options": []string{"LIVR", "SBB"}},
			map[string]any{"role": "button", "name": "Agregar", "locator": `role=button[name="Agregar"]`, "strategy": "role+name", "stable": true},
			map[string]any{"role": "button", "name": "Procesar", "locator": `role=button[name="Procesar"]`, "strategy": "role+name", "stable": true}}},
	}})
	c.saveResult(orderResult)

	d, err := c.Design("On Generacion_Ordenes_BT create an order and then charge it on cobro de órdenes.", "req.txt", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || strings.Contains(asked[0], "Procesar") || strings.Contains(asked[1], "Enviar 1 Orden") {
		t.Fatalf("each part is asked with only its page's elements (%d calls)", len(asked))
	}
	if len(d.Drafts) != 1 {
		t.Fatalf("one case for the flow, got %d", len(d.Drafts))
	}
	g := d.Drafts[0]
	want := []string{"Navigate to `/Generacion_Ordenes_BT`.", "Enter SKU 1 `[ORDER_SKU]`.", `Click "Enviar 1 Orden".`,
		`Remember "Orden Generada" as [ORDEN_GENERADA].`, `Remember "Tienda" as [TIENDA].`, "Navigate to `/cobro_ordenes`.",
		"Enter número de orden `[ORDEN_GENERADA]`.", "Select Ingresa la tienda `[TIENDA]`.", `Click "Agregar".`, `Click "Procesar".`}
	if !slices.Equal(g.Draft.Steps, want) {
		t.Fatalf("steps:\n%s", strings.Join(g.Draft.Steps, "\n"))
	}
	if !slices.Equal(g.Draft.Expected, []string{`The page shows "Proceso completado".`}) {
		t.Fatalf("the flow ends with the last page's result: %q", g.Draft.Expected)
	}
	if !g.StepsOK {
		t.Fatalf("the stitched steps hold: %v", g.Problems)
	}
}

// A model that closes its JSON once too often still gave a whole answer.
func TestAStrayClosingBraceIsIgnored(t *testing.T) {
	lm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": `{"cases":[{"name":"x"}]}}`}}}})
	}))
	defer lm.Close()
	var out struct{ Cases []struct{ Name string } }
	if _, _, err := (Config{LMURL: lm.URL, Model: "m"}).askJSON("s", "u", 10, &out); err != nil || len(out.Cases) != 1 {
		t.Fatalf("%v %+v", err, out)
	}
}

// What PQA-10's first run recorded after "Procesar" (2026-12-08): the picks prove the charge, never a per-run value.
func TestAutoPicksFromWhatTheLastStepChanged(t *testing.T) {
	o := observedRun{
		Lines: []string{"Avance del proceso", "100.0%", "Órdenes Procesadas", "1 / 1", "Proceso completado", "Tiempo transcurrido: 23s",
			"Num\tOrden\tTienda\tEstatus", "1\t9801979817\tSBB\tCobrado", "12/8/2026, 8:33:41 AM\tCompletado\t0 / 1\tProceso completado\tAbierto"},
		Columns:    []string{"Num", "Orden", "Tienda", "Estatus"},
		Remembered: map[string]string{"ORDEN_GENERADA": "9801979817", "TIENDA": "SBB"},
	}
	picks, why := autoPicks(o)
	if !slices.Equal(picks, []string{"Proceso completado", "Cobrado", "[ORDEN_GENERADA]"}) {
		t.Fatalf("%q %s", picks, why)
	}
	o.Lines = append(o.Lines, "Error en el proceso")
	if picks, why := autoPicks(o); picks != nil || !strings.Contains(why, "error") {
		t.Fatalf("an error confirms nothing: %q", picks)
	}
	if picks, _ := autoPicks(observedRun{Lines: []string{"Tiempo transcurrido: 3s", "12/8/2026"}}); picks != nil {
		t.Fatalf("only per-run values: nothing to pick, got %q", picks)
	}
}
