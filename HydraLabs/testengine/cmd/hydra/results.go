package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// resultRow is one label-value row a page showed ("Codigo_Respuesta" -> "02 Declinado").
type resultRow struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// observedRun is what a to-confirm case's first run wrote (observed.json, from guardar_observado_flujo).
type observedRun struct {
	Page       string            `json:"page"`
	After      string            `json:"after"`
	Guesses    []string          `json:"guesses"`
	Lines      []string          `json:"lines_added"`
	Rows       []resultRow       `json:"rows_added"`
	Columns    []string          `json:"columns_added"`
	Remembered map[string]string `json:"remembered"` // the [NAME]s the case remembered, with this run's values
}

// pageResult: what a real run saw a page show after a step, and what a person confirmed of it. Kept beside the crawl,
// not in it: a re-crawl rewrites the crawl file, and these are results, not controls to click.
type pageResult struct {
	Page      string      `json:"page"`
	After     string      `json:"after"`
	Lines     []string    `json:"lines"`
	Rows      []resultRow `json:"rows"`
	Columns   []string    `json:"columns"` // headers of a table the step filled: a remember step reads its first row
	Confirmed []string    `json:"confirmed"`
}

func (c Config) resultsPath() string { return filepath.Join(c.AppMap, c.App+".results.json") }

func (c Config) loadResults() []pageResult {
	var rs []pageResult
	if b, err := os.ReadFile(c.resultsPath()); err == nil {
		json.Unmarshal(b, &rs)
	}
	return rs
}

// saveResult keeps one result per page and step: a newer run of the same step replaces the older one.
func (c Config) saveResult(r pageResult) error {
	rs := c.loadResults()
	out := []pageResult{r}
	for _, o := range rs {
		if !(strings.EqualFold(o.Page, r.Page) && o.After == r.After) {
			out = append(out, o)
		}
	}
	return writeJSON(c.resultsPath(), out)
}

// resultsPrompt: what real runs showed on this page, so drafts expect texts the page really shows.
func resultsPrompt(rs []pageResult, page string) string {
	var b strings.Builder
	for _, r := range rs {
		if page == "" || !strings.EqualFold(r.Page, page) {
			continue
		}
		if b.Len() == 0 {
			b.WriteString("What a real run of this page showed (text_shown may use these exact texts):\n")
		}
		fmt.Fprintf(&b, "- after %s\n", r.After)
		if lines := stableLines(r.Lines); len(lines) > 0 {
			fmt.Fprintf(&b, "  texts (expect at most 2 of these that prove the result): %s\n", quoteList(lines, 40))
		}
		if len(r.Rows) > 0 {
			labels := make([]string, 0, len(r.Rows))
			for _, w := range r.Rows {
				labels = append(labels, w.Label)
			}
			fmt.Fprintf(&b, "  rows (label: its value changes per run unless confirmed): %s\n", quoteList(labels, 40))
		}
		if len(r.Columns) > 0 {
			fmt.Fprintf(&b, "  table columns (remember can read the new row's value under one): %s\n", quoteList(r.Columns, 20))
		}
		if len(r.Confirmed) > 0 {
			fmt.Fprintf(&b, "  a person confirmed: %s\n", strings.Join(r.Confirmed, " "))
		}
	}
	return b.String()
}

// stableLines: the recorded texts with no digits or table cells, since a number, a time or a table row changes per run.
func stableLines(lines []string) []string {
	var out []string
	for _, l := range lines {
		if !strings.ContainsAny(l, "0123456789\t") {
			out = append(out, l)
		}
	}
	return out
}

// resultsText: every text, row label and column the named pages were seen to show, for the checks.
func resultsText(rs []pageResult, pages []string) string {
	var b strings.Builder
	for _, r := range rs {
		for _, p := range pages {
			if strings.EqualFold(r.Page, p) {
				b.WriteString(strings.Join(stableLines(r.Lines), "\n") + "\n" + strings.Join(r.Columns, "\n") + "\n")
				for _, w := range r.Rows {
					b.WriteString(w.Label + "\n")
				}
			}
		}
	}
	return b.String()
}

func quoteList(xs []string, max int) string {
	if len(xs) > max {
		xs = xs[:max]
	}
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = fmt.Sprintf("%q", x)
	}
	return strings.Join(q, ", ")
}
