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

func TestAnswerMustBeAChoice(t *testing.T) {
	c := Config{Out: t.TempDir()}
	writeJSON(c.spinePath("/cobro"), Spine{Page: "/cobro", Items: []SpineItem{{ID: "S1", Kind: "option", Name: "Suburbia", Status: "question", Question: "x", Options: []string{"LIVR", notOnPage}}}})
	if _, err := c.AnswerSpine("/cobro", "S1", "x"); err == nil {
		t.Fatal("an answer that is not a choice should be refused")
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
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"items\":[{\"kind\":\"dropdown\",\"name\":\"Tienda\"},{\"kind\":\"option\",\"name\":\"Suburbia\",\"of\":\"Tienda\"},{\"kind\":\"option\",\"name\":\"Liverpool\",\"of\":\"Tienda\"},{\"kind\":\"button\",\"name\":\"Cobrar\"},{\"kind\":\"result\",\"name\":\"results\"}]}"}}]}`)
	}))
	defer lm.Close()
	dir := t.TempDir()
	crawl := `{"pages":[{"url":"http://127.0.0.1:3000/cobro","elements":[{"role":"combobox","name":"Tienda","options":["Liverpool","SBB"]},{"role":"button","name":"Cobrar"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "App.crawl.json"), []byte(crawl), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Config{Out: dir, AppMap: dir, App: "App", Model: "m", LMURL: lm.URL}
	s, err := c.BuildSpine("/cobro", "charges big-ticket orders with the button Cobrar, store Tienda: Suburbia or Liverpool, then shows the results")
	if err != nil {
		t.Fatal(err)
	}
	if s.Items[1].Status != "question" || s.Items[0].Status != "matched" || s.Items[4].Status != "unchecked" {
		t.Fatalf("items: %+v", s.Items)
	}
	if _, err := c.Design("Page: /cobro\nCharge a big-ticket order in Suburbia.", "test", 1); err == nil || !strings.Contains(err.Error(), "held") {
		t.Fatalf("an open question should hold the page's cases, got %v", err)
	}
	for _, q := range openQuestions(s) {
		answer := q.Options[0]
		if q.Kind == "phrase" {
			answer = notNeeded
		}
		if _, err := c.AnswerSpine("/cobro", q.ID, answer); err != nil {
			t.Fatal(err)
		}
	}
	if loaded, _ := c.loadSpine("/cobro"); len(openQuestions(loaded)) != 0 {
		t.Fatal("answered questions should no longer hold the page")
	}
}

func TestNamingTheDropdownRechecksItsOptions(t *testing.T) {
	dir := t.TempDir()
	crawl := `{"pages":[{"url":"http://127.0.0.1:3000/cobro","elements":[{"role":"combobox","name":"Ingresa la tienda","options":["LIVR","SBB"]}]}]}`
	os.WriteFile(filepath.Join(dir, "App.crawl.json"), []byte(crawl), 0o644)
	c := Config{Out: dir, AppMap: dir, App: "App"}
	writeJSON(c.spinePath("/cobro"), Spine{Page: "/cobro", Items: []SpineItem{
		{ID: "S1", Kind: "dropdown", Name: "store", Status: "question", Question: "x", Options: []string{"Slide 1", "Ingresa la tienda", notOnPage, keepAsIs}},
		{ID: "S2", Kind: "option", Name: "Suburbia", Of: "store", Status: "question", Question: "x", Options: []string{notOnPage, keepAsIs}},
	}})
	got, err := c.AnswerSpine("/cobro", "S1", "Ingresa la tienda")
	if err != nil {
		t.Fatal(err)
	}
	if got.Items[1].Of != "Ingresa la tienda" || got.Items[1].Status != "question" {
		t.Fatalf("the option should now wait on the named dropdown's options, got %+v", got.Items[1])
	}
	if got.Items[1].Options[0] != "LIVR" && got.Items[1].Options[0] != "SBB" {
		t.Fatalf("its choices should be the dropdown's real options, got %v", got.Items[1].Options)
	}
}

func TestPhraseNobodyListedIsAskedAndAnswered(t *testing.T) {
	gaps := uncoveredPhrases("charges with the button Cobrar, then shows the results", []string{"Cobrar"})
	if len(gaps) != 2 || !strings.Contains(gaps[1], "results") {
		t.Fatalf("the phrase no item covers should be a gap, got %q", gaps)
	}
	c := Config{Out: t.TempDir()}
	writeJSON(c.spinePath("/cobro"), Spine{Page: "/cobro", Items: []SpineItem{withID(phraseQuestion("shows the results"), "S1")}})
	got, err := c.AnswerSpine("/cobro", "S1", "add as result")
	if err != nil {
		t.Fatal(err)
	}
	if got.Items[0].Kind != "result" || got.Items[0].Status != "unchecked" || len(openQuestions(got)) != 0 {
		t.Fatalf("add as result should make a checked-result item that holds nothing, got %+v", got.Items[0])
	}
	writeJSON(c.spinePath("/cobro"), Spine{Page: "/cobro", Items: []SpineItem{withID(phraseQuestion("10 posiciones"), "S1")}})
	got, _ = c.AnswerSpine("/cobro", "S1", notNeeded)
	if got.Items[0].Status != "dropped" {
		t.Fatalf("not needed should drop the phrase, got %+v", got.Items[0])
	}
}

func withID(it SpineItem, id string) SpineItem {
	it.ID = id
	return it
}

func TestAnswerSurvivesARedescription(t *testing.T) {
	dir := t.TempDir()
	crawl := `{"pages":[{"url":"http://127.0.0.1:3000/cobro","elements":[{"role":"combobox","name":"Ingresa la tienda","options":["LIVR","SBB"]}]}]}`
	os.WriteFile(filepath.Join(dir, "App.crawl.json"), []byte(crawl), 0o644)
	c := Config{Out: dir, AppMap: dir, App: "App"}
	writeJSON(c.spinePath("/cobro"), Spine{Page: "/cobro", Items: []SpineItem{
		{ID: "S1", Kind: "dropdown", Name: "store", Status: "question", Question: "x", Options: []string{"Ingresa la tienda", notOnPage, keepAsIs}},
	}})
	if _, err := c.AnswerSpine("/cobro", "S1", "Ingresa la tienda"); err != nil {
		t.Fatal(err)
	}
	prior, _ := c.loadSpine("/cobro")
	if old, ok := sameItem(prior.Items, SpineItem{Kind: "dropdown", Name: "store"}); !ok || old.Answer != "Ingresa la tienda" {
		t.Fatalf("a re-described dropdown should find its answer, got %+v %v", old, ok)
	}
}

func TestPreconditionAnswerBecomesAStartingRule(t *testing.T) {
	c := Config{Out: t.TempDir()}
	writeJSON(c.spinePath("/cobro"), Spine{Page: "/cobro", Items: []SpineItem{withID(phraseQuestion("formato numerico de 10 posiciones"), "S1")}})
	got, err := c.AnswerSpine("/cobro", "S1", "add as precondition")
	if err != nil {
		t.Fatal(err)
	}
	if got.Items[0].Kind != "precondition" || got.Items[0].Status != "matched" || len(openQuestions(got)) != 0 {
		t.Fatalf("a precondition answer should settle the phrase as a rule, got %+v", got.Items[0])
	}
	if p := spinePrompt(got); !strings.Contains(p, "precondition: formato numerico de 10 posiciones") {
		t.Fatalf("the rule should reach the drafting prompt, got %q", p)
	}
}

func TestPreconditionRulesAreListed(t *testing.T) {
	s := Spine{Items: []SpineItem{{Kind: "precondition", Name: "formato numerico de 10 posiciones", Status: "matched"}, {Kind: "field", Name: "x", Status: "matched"}}}
	if got := spinePreconditions(s); len(got) != 1 || got[0] != "formato numerico de 10 posiciones" {
		t.Fatalf("precondition rules: got %v", got)
	}
}

func TestRecordingBecomesAResultChoice(t *testing.T) {
	dir := t.TempDir()
	c := Config{Out: dir}
	writeJSON(c.spinePath("/cobro"), Spine{Page: "/cobro", Items: []SpineItem{{ID: "S1", Kind: "button", Name: "Procesar", Status: "matched"}}})
	rec := filepath.Join(dir, "rec.json")
	os.WriteFile(rec, []byte(`{"page":"/cobro","events":[{"t":3.2,"fields_changed":["button: Procesar: enabled -> disabled"],"tables_added":["Orden 9800074297 Procesada"]}]}`), 0o644)
	s, err := c.RecordSpine("/cobro", rec)
	if err != nil {
		t.Fatal(err)
	}
	q := s.Items[1]
	if q.Kind != "state" || q.Status != "question" || len(openQuestions(s)) != 1 || q.Options[len(q.Options)-1] != notNeeded {
		t.Fatalf("the recording should ask one question with its changes, got %+v", q)
	}
	got, err := c.AnswerSpine("/cobro", q.ID, "Orden 9800074297 Procesada")
	if err != nil {
		t.Fatal(err)
	}
	if got.Items[1].Kind != "result" || got.Items[1].Status != "matched" || len(openQuestions(got)) != 0 {
		t.Fatalf("picking the table should make it the page's result, got %+v", got.Items[1])
	}
	if _, err := c.RecordSpine("/cobro", rec); err == nil {
		t.Fatal("the same recording should not be added twice")
	}
}

func TestRecordChoicesCarryTheirHeadingAndCatchTransientText(t *testing.T) {
	rec := recordingFile{Events: []recEvent{{
		Regions:   []recRegion{{Box: []int{0, 80, 120, 40}, Text: "Orden no válida", Anchor: "Un vistazo a tus ordenes"}},
		Mutations: []recMutation{{Kind: "text", Text: "Procesando 300 ms", Anchor: "Un vistazo a tus ordenes"}},
	}}}
	got := recordChoices(rec)
	if len(got) != 2 || got[0] != "Un vistazo a tus ordenes › Orden no válida" || got[1] != "Un vistazo a tus ordenes › Procesando 300 ms" {
		t.Fatalf("choices: %q", got)
	}
}

func TestRecordChoicesSkipPageBlocksAndStyles(t *testing.T) {
	long := "Home Cobro Ordenes Tarjetas Mensajes Simuladores Información Herramientas Soporte Manual de Uso para Cobro de Ordenes Para el uso de la herramienta sigue los pasos"
	rec := recordingFile{Events: []recEvent{{
		Mutations: []recMutation{{Kind: "added", Text: long}, {Kind: "added", Text: "[data-radix-select-viewport]{scrollbar-width:none}"}, {Kind: "added", Text: "Procesando órdenes..."}},
	}}}
	got := recordChoices(rec)
	if len(got) != 1 || got[0] != "Procesando órdenes..." {
		t.Fatalf("only the short state text should be a choice, got %q", got)
	}
}

func TestRecordChoicesPutTheOutcomeFirst(t *testing.T) {
	rec := recordingFile{
		Start:  recSnap{Lines: []string{"Un vistazo a tus ordenes", "No hay resultados disponibles"}},
		End:    recSnap{Lines: []string{"Un vistazo a tus ordenes", "1\t9800074297\tLIVR\tOrden no válida: tiene un SKU cancelado (CAN)"}},
		Events: []recEvent{{Mutations: []recMutation{{Kind: "text", Text: "Procesando órdenes..."}}}},
	}
	got := recordChoices(rec)
	if len(got) < 2 || got[0] != "1 · 9800074297 · LIVR · Orden no válida: tiene un SKU cancelado (CAN)" {
		t.Fatalf("the outcome should be the first choice, got %q", got)
	}
}

// A missing dropdown is asked about with the page's dropdowns, even when many other names are on the page.
func TestMissingDropdownOffersThePagesDropdowns(t *testing.T) {
	els := []CrawlElement{{Role: "combobox", Name: "Ingresa la tienda", Options: []string{"LIVR", "SBB"}}}
	for i := 1; i <= 20; i++ {
		els = append(els, CrawlElement{Role: "button", Name: fmt.Sprintf("Slide %d", i)})
	}
	got := checkItem(SpineItem{ID: "S1", Kind: "dropdown", Name: "store"}, els)
	if got.Status != "question" || !containsString(got.Options, "Ingresa la tienda") {
		t.Fatalf("the store dropdown must be offered as a choice, got %+v", got)
	}
}

// The same description is not sent to the model again: it would list the same sentence differently.
func TestSameDescriptionKeepsTheSpine(t *testing.T) {
	calls := 0
	lm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"items\":[{\"kind\":\"button\",\"name\":\"Cobrar\"},{\"kind\":\"field\",\"name\":\"Cobrar\"}]}"}}]}`)
	}))
	defer lm.Close()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "App.crawl.json"), []byte(`{"pages":[{"url":"http://x/cobro","elements":[{"role":"button","name":"Cobrar"}]}]}`), 0o644)
	c := Config{Out: dir, AppMap: dir, App: "App", Model: "m", LMURL: lm.URL}
	s, err := c.BuildSpine("/cobro", "con el boton Cobrar")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Items) != 1 {
		t.Fatalf("one name listed under two kinds is one item, got %+v", s.Items)
	}
	if _, err := c.BuildSpine("/cobro", "con el boton Cobrar"); err != nil || calls != 1 {
		t.Fatalf("the same description must not ask the model again (calls=%d, err=%v)", calls, err)
	}
	if _, err := c.BuildSpine("/cobro", "con el boton Cobrar y nada mas"); err != nil || calls != 2 {
		t.Fatalf("a new description asks again (calls=%d, err=%v)", calls, err)
	}
	if _, err := os.Stat(c.spinePath("/cobro") + ".prev"); err != nil {
		t.Fatal("the previous spine should be kept next to the new one")
	}
}

// A piece of the description is covered by the name the description said, even after the crawl renamed the item.
func TestPhrasesCoveredBySaidNamesAndJoinWords(t *testing.T) {
	if got := uncoveredPhrases("selecciona tienda, en liverpool", []string{"tienda", "Liverpool", "LIVR"}); len(got) != 0 {
		t.Fatalf("nothing is uncovered, got %q", got)
	}
	if got := uncoveredPhrases("cobra, en sucursales nuevas", []string{"cobra"}); len(got) != 1 || got[0] != "sucursales nuevas" {
		t.Fatalf("a leading join word is not part of the phrase, got %q", got)
	}
}

// Reopening asks again with the crawl's choices now, and the answer is cleared.
func TestReopenAsksAgainWithFreshChoices(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "App.crawl.json"), []byte(`{"pages":[{"url":"http://x/cobro","elements":[{"role":"combobox","name":"Ingresa la tienda","options":["LIVR"]}]}]}`), 0o644)
	c := Config{Out: dir, AppMap: dir, App: "App"}
	writeJSON(c.spinePath("/cobro"), Spine{Page: "/cobro", Items: []SpineItem{
		{ID: "S1", Kind: "dropdown", Name: "Otra cosa", Said: "store", Status: "matched", Answer: "Otra cosa", Options: []string{"Otra cosa", notOnPage, keepAsIs}},
		{ID: "S2", Kind: "precondition", Name: "monto alto", Said: "monto alto", Status: "matched", Answer: "add as precondition", Options: []string{"add as field", notNeeded}},
	}})
	s, err := c.ReopenSpine("/cobro", "S1")
	if err != nil {
		t.Fatal(err)
	}
	if it := s.Items[0]; it.Status != "question" || it.Answer != "" || it.Name != "store" || !containsString(it.Options, "Ingresa la tienda") || it.ID != "S1" {
		t.Fatalf("reopened item: %+v", it)
	}
	if s, _ = c.ReopenSpine("/cobro", "S2"); s.Items[1].Kind != "phrase" || s.Items[1].Status != "question" {
		t.Fatalf("a reopened phrase is asked as a phrase again, got %+v", s.Items[1])
	}
	if _, err := c.ReopenSpine("/cobro", "S1"); err == nil {
		t.Fatal("an open question cannot be reopened")
	}
}

// Naming a dropdown renames the answered options that belong to it, so the draft checks find the dropdown.
func TestNamingTheDropdownRenamesAnsweredOptions(t *testing.T) {
	s := Spine{Page: "/cobro_ordenes", Items: []SpineItem{
		{ID: "S1", Kind: "dropdown", Name: "store", Status: "question"},
		{ID: "S2", Kind: "option", Name: "SBB", Of: "store", Status: "matched", Answer: "SBB"},
	}}
	c := Config{Out: t.TempDir()}
	c.recheckOptions(&s, "store", "Ingresa la tienda")
	if s.Items[1].Of != "Ingresa la tienda" || s.Items[1].Status != "matched" {
		t.Fatalf("an answered option must follow the new dropdown name and stay answered, got %+v", s.Items[1])
	}
}
