package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckItemMatchesOrAsks(t *testing.T) {
	els := []CrawlElement{
		{Role: "combobox", Name: "Tienda", Options: []string{"Liverpool", "SBB"}},
		{Role: "textbox", Name: "Número de orden"},
		{Role: "button", Name: "Cobrar"},
	}
	if got := checkItem(SpineItem{ID: "S1", Kind: "button", Name: "Cobrar"}, els); got.Status != "matched" {
		t.Fatalf("a button the crawl has should match, got %+v", got)
	}
	if got := checkItem(SpineItem{ID: "S2", Kind: "option", Name: "Liverpool", Of: "Tienda"}, els); got.Status != "matched" {
		t.Fatalf("an option the dropdown has should match, got %+v", got)
	}
	got := checkItem(SpineItem{ID: "S3", Kind: "option", Name: "Suburbia", Of: "Tienda"}, els)
	if got.Status != "question" || len(got.Options) < 2 || got.Options[len(got.Options)-2] != notOnPage || got.Options[len(got.Options)-1] != keepAsIs {
		t.Fatalf("a missing option should ask with the real choices, got %+v", got)
	}
	if got := checkItem(SpineItem{ID: "S4", Kind: "button", Name: "Cancelar"}, els); got.Status != "question" {
		t.Fatalf("a missing button should ask, got %+v", got)
	}
	if got := checkItem(SpineItem{ID: "S5", Kind: "result", Name: "Resultados"}, els); got.Status != "unchecked" {
		t.Fatalf("a result is not checked against the crawl, got %+v", got)
	}
}

func TestAnswerSpineSettlesTheQuestion(t *testing.T) {
	c := Config{Out: t.TempDir()}
	s := Spine{Page: "/cobro", Items: []SpineItem{
		{ID: "S1", Kind: "option", Name: "Suburbia", Of: "Tienda", Status: "question", Options: []string{"Liverpool", notOnPage, keepAsIs}},
		{ID: "S2", Kind: "button", Name: "Cobrar", Status: "matched"},
	}}
	if err := writeJSON(c.spinePath("/cobro"), s); err != nil {
		t.Fatal(err)
	}
	if open := openQuestions(s); len(open) != 1 {
		t.Fatalf("one question should be open, got %d", len(open))
	}
	got, err := c.AnswerSpine("/cobro", "S1", "Liverpool")
	if err != nil {
		t.Fatal(err)
	}
	if got.Items[0].Status != "matched" || got.Items[0].Name != "Liverpool" || len(openQuestions(got)) != 0 {
		t.Fatalf("a crawl choice should settle the item under that name, got %+v", got.Items[0])
	}
	if _, err := c.AnswerSpine("/cobro", "S2", "x"); err == nil {
		t.Fatal("an item with no question should refuse an answer")
	}
	if _, err := c.AnswerSpine("/cobro", "S9", "x"); err == nil {
		t.Fatal("an unknown item should refuse an answer")
	}
	if loaded, err := c.loadSpine("/cobro"); err != nil || loaded.Items[0].Answer != "Liverpool" {
		t.Fatalf("the answer should be saved in the spine file, got %+v %v", loaded, err)
	}
}

func TestEditDistanceAndClosest(t *testing.T) {
	if d := editDistance("kitten", "sitting"); d != 3 {
		t.Fatalf("edit distance: got %d want 3", d)
	}
	if got := closest([]string{"SBB", "Liverpool", "Tienda"}, "Liverpoll", 1); len(got) != 1 || got[0] != "Liverpool" {
		t.Fatalf("closest: got %v", got)
	}
}

func TestSpinePathSlugsThePage(t *testing.T) {
	c := Config{Out: "/out"}
	if got := c.spinePath("/cobro/ordenes"); got != "/out/spines/cobro_ordenes.json" {
		t.Fatalf("spine path: got %s", got)
	}
}

func TestBuildSpineHoldsTheCasesUntilAnswered(t *testing.T) {
	lm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"items\":[{\"kind\":\"dropdown\",\"name\":\"Tienda\"},{\"kind\":\"option\",\"name\":\"Suburbia\",\"of\":\"Tienda\"},{\"kind\":\"button\",\"name\":\"Cobrar\"},{\"kind\":\"result\",\"name\":\"Resultados\"}]}"}}]}`)
	}))
	defer lm.Close()
	dir := t.TempDir()
	crawl := `{"pages":[{"url":"http://127.0.0.1:3000/cobro","elements":[{"role":"combobox","name":"Tienda","options":["Liverpool","SBB"]},{"role":"button","name":"Cobrar"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "App.crawl.json"), []byte(crawl), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Config{Out: dir, AppMap: dir, App: "App", Model: "m", LMURL: lm.URL}
	s, err := c.BuildSpine("/cobro", "charges big-ticket orders for Suburbia or Liverpool, then shows the results")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Items) != 4 || s.Items[1].Status != "question" || s.Items[0].Status != "matched" || s.Items[3].Status != "unchecked" {
		t.Fatalf("items: %+v", s.Items)
	}
	if _, err := c.Design("Page: /cobro\nCharge a big-ticket order in Suburbia.", "test", 1); err == nil || !strings.Contains(err.Error(), "held") {
		t.Fatalf("an open question should hold the page's cases, got %v", err)
	}
	if _, err := c.AnswerSpine("/cobro", s.Items[1].ID, "Liverpool"); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := c.loadSpine("/cobro"); len(openQuestions(loaded)) != 0 {
		t.Fatal("answered question should no longer hold the page")
	}
}
