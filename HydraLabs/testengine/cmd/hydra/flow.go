package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// A flow is a requirement that goes through several pages ("create an order on A, then charge it on B"). The model
// drafts one page at a time, with only that page's context; code builds the case: the order of the pages, the
// navigation between them, and the value one page makes that the next one types (a Remember step).

// clauseBreak: where one page's part of a sentence ends and the next begins.
var clauseBreak = regexp.MustCompile(`(?:[,;.]|\band then\b|\bthen\b|\by luego\b|\bluego\b|\bdespues\b|\band\b|\by\b)\s*`)
var leadingBreak = regexp.MustCompile(`^\s*(?:(?:and then|then|and|y luego|luego|despues|y)\b|[,;.])\s*`)

// flowSegments: the words of the (folded) requirement about each page, in order. Each part runs from the end of the
// one before to the last clause break before the next page is named.
// shortcut: cuts at the last "and"/"then"/comma before the next page; a part that names the next page's action before
// its page ("charge on B what A created") is cut wrong, and the person edits the case.
func flowSegments(folded string, ms []pageMention) []string {
	out := make([]string, len(ms))
	start := 0
	for i, m := range ms {
		end := len(folded)
		if i+1 < len(ms) {
			end = ms[i+1].At
			if locs := clauseBreak.FindAllStringIndex(folded[m.At:end], -1); len(locs) > 0 {
				end = m.At + locs[len(locs)-1][0]
			}
		}
		out[i] = strings.TrimSpace(leadingBreak.ReplaceAllString(folded[start:end], ""))
		start = end
	}
	return out
}

// realPath: the page's path as the app writes it (/Generacion_Ordenes_BT), for a lowercase one from the requirement.
func realPath(cr *Crawl, lower string) string {
	for _, p := range cr.Pages {
		if pp := pagePath(p.URL); strings.EqualFold(pp, lower) {
			return pp
		}
	}
	return lower
}

// draftFlow asks the model for one case per page part, each with only that page's elements, purpose, recorded results
// and .env names, then stitches them into one case.
func (c Config) draftFlow(requirement string, ms []pageMention, cr *Crawl, envKeys map[string]bool) (Draft, int, error) {
	segs := flowSegments(plainKey(requirement), ms)
	results := c.loadResults()
	var parts []Draft
	tokens := 0
	for i, m := range ms {
		path := realPath(cr, m.Path)
		vocab, _ := vocabulary(cr, m.Path)
		sp, _ := c.loadSpine(m.Path)
		ask := fmt.Sprintf("The whole flow, across pages: %s\n\nThis case is ONLY the part on %s: %q. Write one case for that part: "+
			"step 1 navigates to %s, and the case stops when that part is done (the other pages are other cases).", requirement, path, segs[i], path) + pagePurpose(sp)
		existing := resultsPrompt(results, m.Path) + spinePrompt(sp) + envPrompt(envFor(envKeys, ask+vocab))
		ds, t, err := c.askDrafts(ask, c.accessNote(), vocab, existing, "", 1)
		tokens += t
		if err != nil {
			return Draft{}, tokens, fmt.Errorf("the part on %s: %w", path, err)
		}
		if len(ds) == 0 {
			return Draft{}, tokens, fmt.Errorf("the model wrote nothing for the part on %s", path)
		}
		parts = append(parts, ds[0])
	}
	return stitch(parts, ms, results, cr), tokens, nil
}

// stitch: the parts in page order, each starting on its page. Where a later part types a value that the earlier page's
// last click made (a recorded column or row sharing a word with the field), the value is remembered there and typed
// from it. The expected results are the last part's: what the flow ends with.
func stitch(parts []Draft, ms []pageMention, results []pageResult, cr *Crawl) Draft {
	var d Draft
	var names []string
	for i, p := range parts {
		path := realPath(cr, ms[i].Path)
		steps := []string{"Navigate to `" + path + "`."}
		for _, st := range p.Steps {
			if !strings.HasPrefix(st, "Navigate to ") { // each part is on its own page; a navigation the model added goes
				steps = append(steps, st)
			}
		}
		if i > 0 {
			if r, ok := resultAfter(results, ms[i-1].Path, lastClick(parts[i-1].Steps)); ok {
				var remember []string
				steps, remember = handOff(steps, r)
				d.Steps = append(d.Steps, remember...)
			}
		}
		d.Steps = append(d.Steps, steps...)
		names = append(names, p.Name)
		if i == len(parts)-1 {
			d.Expected, d.Precondition = p.Expected, parts[0].Precondition
		}
	}
	d.Name = strings.Join(names, ", then ")
	return d
}

func lastClick(steps []string) string {
	for i := len(steps) - 1; i >= 0; i-- {
		if clickTarget.MatchString(steps[i]) {
			return steps[i]
		}
	}
	return ""
}

func resultAfter(rs []pageResult, page, step string) (pageResult, bool) {
	for _, r := range rs {
		if strings.EqualFold(r.Page, page) && r.After == step && step != "" {
			return r, true
		}
	}
	return pageResult{}, false
}

var typedStep = regexp.MustCompile("^(Enter|Select) (.+?) `([^`]+)`\\.?$")

// handOff: each Enter/Select step whose field names one value the earlier page showed now types that value, which
// a Remember step reads there. A field that matches no value, or several, is left as the model wrote it.
func handOff(steps []string, r pageResult) (out, remember []string) {
	shown := firstRow(r)
	for _, w := range r.Rows {
		if _, ok := shown[w.Label]; !ok {
			shown[w.Label] = w.Value
		}
	}
	taken := map[string]bool{}
	for _, st := range steps {
		m := typedStep.FindStringSubmatch(st)
		if m == nil {
			out = append(out, st)
			continue
		}
		var hits []string
		for label, v := range shown {
			if sharesWord(m[2], label) && !rowNumber(v) {
				hits = append(hits, label)
			}
		}
		if len(hits) != 1 {
			out = append(out, st)
			continue
		}
		name := envName(hits[0])                          // "Orden Generada" -> ORDEN_GENERADA
		if name == "" || unicode.IsDigit(rune(name[0])) { // a [NAME] starts with a letter
			name = "V_" + name
		}
		out = append(out, fmt.Sprintf("%s %s `[%s]`.", m[1], m[2], name))
		if !taken[name] {
			taken[name] = true
			remember = append(remember, fmt.Sprintf("Remember %q as [%s].", hits[0], name))
		}
	}
	return out, remember
}

// firstRow: column -> the value in the first row under it, from the recorded lines (a header line of the columns,
// then a row; cells read as tab-separated text). Aligned from the right: a row may start with an unlabeled cell.
func firstRow(r pageResult) map[string]string {
	out := map[string]string{}
	if len(r.Columns) == 0 {
		return out
	}
	for i := 0; i+1 < len(r.Lines); i++ {
		if r.Lines[i] != strings.Join(r.Columns, "\t") {
			continue
		}
		cells := strings.Split(r.Lines[i+1], "\t")
		for j := range r.Columns {
			if k := len(cells) - len(r.Columns) + j; k >= 0 {
				out[r.Columns[j]] = strings.TrimSpace(cells[k])
			}
		}
		break
	}
	return out
}

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(plainKey(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(w) >= 4 {
			out[w] = true
		}
	}
	return out
}

func sharesWord(a, b string) bool {
	wb := words(b)
	for w := range words(a) {
		if wb[w] {
			return true
		}
	}
	return false
}

// rowNumber: "1", "001": a column that numbers the rows, not a value the app made.
func rowNumber(v string) bool {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	return err == nil && n == 1
}
