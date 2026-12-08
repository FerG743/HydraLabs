package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Passing drafts become cases/<PROJECT>-n.md after the last existing number; a failed draft and an already-saved one are skipped.
func TestSaveDraftsWritesPassingDraftsOnce(t *testing.T) {
	dir := t.TempDir()
	c := Config{Home: dir, Out: dir, Project: "PQA"}
	os.MkdirAll(c.localCaseDir(), 0o755)
	os.WriteFile(filepath.Join(c.localCaseDir(), "PQA-3.md"), []byte("# old\n"), 0o644)
	os.WriteFile(filepath.Join(c.localCaseDir(), "OTHER-9.md"), []byte("# other\n"), 0o644)
	d := Design{Drafts: []DraftResult{
		{OK: true, Draft: Draft{Name: "Tarjetas shows Agregar", Precondition: "No sign-in is needed.", Steps: []string{"Navigate to /Tarjetas."}, Expected: []string{"The page shows \"Agregar\": it appears in \"Agregar\"."}}},
		{OK: false, Draft: Draft{Name: "rejected"}},
	}}
	keys, err := c.saveDrafts(&d)
	if err != nil || len(keys) != 1 || keys[0] != "PQA-4" {
		t.Fatalf("keys %v err %v", keys, err)
	}
	b, _ := os.ReadFile(filepath.Join(c.localCaseDir(), "PQA-4.md"))
	for _, want := range []string{"# Tarjetas shows Agregar", "labels: automate", "- Preconditions: No sign-in is needed.", "  1. Navigate to /Tarjetas.", "- Expected result:", "  - The page shows"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %q in:\n%s", want, b)
		}
	}
	if again, _ := c.saveDrafts(&d); len(again) != 0 {
		t.Fatalf("saved twice: %v", again)
	}
	if _, err := os.Stat(filepath.Join(c.localCaseDir(), "PQA-5.md")); err == nil {
		t.Fatal("a second case was written for a draft already saved")
	}
}

func TestSaveOnlyTheChosenDraft(t *testing.T) {
	dir := t.TempDir()
	c := Config{Home: dir, Out: dir, Project: "PQA"}
	ok := func(id string) DraftResult {
		return DraftResult{ID: id, OK: true, Draft: Draft{Name: id, Steps: []string{"Navigate to /SPDH."}, Expected: []string{`The page shows "x".`}}}
	}
	d := Design{Drafts: []DraftResult{ok("DRAFT-2"), ok("DRAFT-3")}}
	keys, err := c.saveDrafts(&d, "DRAFT-2")
	if err != nil || len(keys) != 1 || d.Drafts[0].Case == "" || d.Drafts[1].Case != "" {
		t.Fatalf("only DRAFT-2 is saved: %v %v %+v", keys, err, d.Drafts)
	}
}

// A draft whose only problems are its expected results is saved with them "to confirm", and the picks replace them.
func TestSaveToConfirmThenPick(t *testing.T) {
	dir := t.TempDir()
	c := Config{Home: dir, Out: dir, Project: "PQA"}
	d := Design{Drafts: []DraftResult{
		{ID: "DRAFT-1", StepsOK: true, Confirm: true, Draft: Draft{Name: "send", Steps: []string{"Navigate to /SPDH.", `Click "Enviar".`}, Expected: []string{`The page shows "respuesta del switch".`}}},
		{ID: "DRAFT-2", StepsOK: true, Draft: Draft{Name: "not asked to confirm", Steps: []string{"Navigate to /SPDH."}}},
	}}
	keys, err := c.saveDrafts(&d)
	if err != nil || len(keys) != 1 {
		t.Fatalf("only the to-confirm draft saves: %v %v", keys, err)
	}
	b, _ := os.ReadFile(filepath.Join(c.localCaseDir(), keys[0]+".md"))
	if !strings.Contains(string(b), `  - (to confirm) The page shows "respuesta del switch".`) {
		t.Fatalf("not marked to confirm:\n%s", b)
	}
	md, err := confirmedCase(string(b), []string{"Respuesta de 172.22.64.229:8101", ` `, `say "hi"`}, []resultRow{{"Codigo_Respuesta", "02 Declinado"}, {"Monto", ""}})
	if err != nil || strings.Contains(md, "to confirm") || !strings.Contains(md, `  - The page shows "Respuesta de 172.22.64.229:8101".`) ||
		!strings.Contains(md, `  - The page shows "say 'hi'".`) || !strings.Contains(md, `  - The "Codigo_Respuesta" row shows "02 Declinado".`) || strings.Contains(md, "Monto") || !strings.Contains(md, `  2. Click "Enviar".`) {
		t.Fatalf("picks not placed: %v\n%s", err, md)
	}
	if _, err := confirmedCase(md, []string{"x"}, nil); err == nil {
		t.Fatal("a case with nothing to confirm took picks")
	}
	if _, err := confirmedCase(string(b), nil, nil); err == nil {
		t.Fatal("no picks accepted")
	}
}

// A confirmed run's page state is kept beside the crawl and reaches the next drafts of that page, one per page and step.
func TestResultsReachThePrompt(t *testing.T) {
	c := Config{AppMap: t.TempDir(), App: "PortalQA"}
	r := pageResult{Page: "/SPDH", After: `Click "Enviar".`, Lines: []string{"Respuesta de 172.22.64.229:8101"}, Rows: []resultRow{{"Codigo_Respuesta", "02 Declinado"}}, Columns: []string{"Orden #"},
		Confirmed: []string{`The "Codigo_Respuesta" row shows "02 Declinado".`}}
	if err := c.saveResult(r); err != nil {
		t.Fatal(err)
	}
	r.Lines = []string{"newer"}
	c.saveResult(r)
	rs := c.loadResults()
	if len(rs) != 1 || rs[0].Lines[0] != "newer" {
		t.Fatalf("one result per page and step: %+v", rs)
	}
	p := resultsPrompt(rs, "/spdh")
	r.Lines = []string{"newer", "Tiempo transcurrido: 34s", "001\t98\tSBB"}
	c.saveResult(r)
	rs = c.loadResults()
	p = resultsPrompt(rs, "/spdh")
	if strings.Contains(p, "34s") || strings.Contains(p, "SBB") {
		t.Fatalf("a per-run value reached the prompt:\n%s", p)
	}
	for _, want := range []string{`after Click "Enviar".`, `"newer"`, `"Codigo_Respuesta"`, `a person confirmed: The "Codigo_Respuesta" row shows "02 Declinado".`, `table columns (remember can read the new row's value under one): "Orden #"`} {
		if !strings.Contains(p, want) {
			t.Fatalf("missing %q in:\n%s", want, p)
		}
	}
	if resultsPrompt(rs, "/Tarjetas") != "" {
		t.Fatal("another page's result leaked into the prompt")
	}
}
