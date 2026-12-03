package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// spine.go: a page's spine, made from a plain-language description of what the page does. Each item is checked
// against the crawl; a name the crawl does not have becomes a question, with the closest real names as choices.
// Cases for the page wait until its questions are answered (on the draft page, or hydra design --answer).

// SpineItem is one thing the description says the page has. Status: matched | question | kept | dropped | unchecked.
type SpineItem struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"` // field | button | dropdown | option | result
	Name     string   `json:"name"`
	Said     string   `json:"said,omitempty"` // a phrase the description says that no item covers
	Of       string   `json:"of,omitempty"`   // an option's dropdown
	Status   string   `json:"status"`
	Question string   `json:"question,omitempty"`
	Options  []string `json:"options,omitempty"` // the choices a question offers
	Answer   string   `json:"answer,omitempty"`
}

type Spine struct {
	Page        string      `json:"page"`
	Description string      `json:"description"`
	Items       []SpineItem `json:"items"`
}

const (
	notOnPage = "not on this page" // the answer that drops the item
	keepAsIs  = "keep as written"  // the answer that keeps the description's name though the crawl lacks it
	notNeeded = "not needed"       // the answer that drops a phrase no item covers
)

var spineSlug = regexp.MustCompile(`[^a-z0-9]+`)

func (c Config) spinePath(page string) string {
	slug := strings.Trim(spineSlug.ReplaceAllString(strings.ToLower(page), "_"), "_")
	if slug == "" {
		slug = "root"
	}
	return filepath.Join(c.Out, "spines", slug+".json")
}

func (c Config) loadSpine(page string) (Spine, error) {
	var s Spine
	b, err := os.ReadFile(c.spinePath(page))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func (c Config) loadSpines() []Spine {
	paths, _ := filepath.Glob(filepath.Join(c.Out, "spines", "*.json"))
	var out []Spine
	for _, p := range paths {
		var s Spine
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &s) == nil {
			out = append(out, s)
		}
	}
	return out
}

// openQuestions: the questions nobody has answered yet; a page with any holds its cases.
func openQuestions(s Spine) []SpineItem {
	var out []SpineItem
	for _, it := range s.Items {
		if it.Status == "question" {
			out = append(out, it)
		}
	}
	return out
}

// spinePrompt: the page's settled items, for the drafting prompt (questions are never here: they hold the page).
func spinePrompt(s Spine) string {
	var b strings.Builder
	for _, it := range s.Items {
		if it.Status == "question" || it.Status == "dropped" {
			continue
		}
		if it.Kind == "precondition" {
			fmt.Fprintf(&b, "  precondition: %s\n", it.Name)
			continue
		}
		if it.Kind == "option" {
			fmt.Fprintf(&b, "  option %q of the dropdown %q\n", it.Name, it.Of)
		} else {
			fmt.Fprintf(&b, "  %s %q\n", it.Kind, it.Name)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "The page's spine (what the person described, answered where the crawl differed):\n" + b.String()
}

// BuildSpine turns a description into the page's items, checks each against the crawl and saves the spine. An item
// answered before keeps its answer when the description still names it.
func (c Config) BuildSpine(page, description string) (Spine, error) {
	s := Spine{Page: page, Description: description}
	if c.Model == "" || c.LMURL == "" {
		return s, fmt.Errorf("the spine needs a model: set model in the profile or pass --model")
	}
	cr, err := c.loadCrawl()
	if err != nil || cr == nil {
		return s, fmt.Errorf("no crawl yet: run hydra crawl --project %s first", c.Project)
	}
	els, found := pageElements(cr, page)
	if !found {
		return s, fmt.Errorf("the crawl has no page %s", page)
	}
	listed, err := c.askSpine(page, description)
	if err != nil {
		return s, err
	}
	prior, _ := c.loadSpine(page)
	rename := map[string]string{} // a dropdown answered before keeps its answered name, so its options still find it
	for _, l := range listed {
		if l.Kind == "dropdown" {
			if old, ok := sameItem(prior.Items, SpineItem{Kind: "dropdown", Name: l.Name}); ok && old.Answer != "" {
				rename[plainKey(l.Name)] = old.Name
			}
		}
	}
	for i := range listed {
		if n, ok := rename[plainKey(listed[i].Of)]; ok && listed[i].Kind == "option" {
			listed[i].Of = n
		}
	}
	for _, l := range listed {
		it := SpineItem{Kind: l.Kind, Name: l.Name, Of: l.Of}
		if old, ok := sameItem(prior.Items, it); ok && old.Answer != "" {
			s.Items = append(s.Items, old)
			continue
		}
		s.Items = append(s.Items, checkItem(it, els))
	}
	for _, phrase := range uncoveredPhrases(description, s.Items) {
		if old, ok := samePhrase(prior.Items, phrase); ok && old.Answer != "" {
			s.Items = append(s.Items, old)
			continue
		}
		s.Items = append(s.Items, phraseQuestion(phrase))
	}
	for i := range s.Items {
		s.Items[i].ID = fmt.Sprintf("S%d", i+1)
	}
	if err := os.MkdirAll(filepath.Dir(c.spinePath(page)), 0o755); err != nil {
		return s, err
	}
	return s, writeJSON(c.spinePath(page), s)
}

// AnswerSpine records a person's answer to one question and saves the spine. A crawl name makes the item matched
// under that name, "not on this page" drops it, "keep as written" keeps it as described.
func (c Config) AnswerSpine(page, id, answer string) (Spine, error) {
	s, err := c.loadSpine(page)
	if err != nil {
		return s, fmt.Errorf("no spine for %s yet: describe the page first", page)
	}
	answer = strings.TrimSpace(answer)
	for i := range s.Items {
		it := &s.Items[i]
		if it.ID != id {
			continue
		}
		if len(it.Options) == 0 {
			return s, fmt.Errorf("%s on %s has no question to answer", id, page)
		}
		if answer == "" {
			return s, fmt.Errorf("give an answer for %s", id)
		}
		if !containsString(it.Options, answer) {
			return s, fmt.Errorf("%s: %q is not one of the choices (%s)", id, answer, strings.Join(it.Options, " | "))
		}
		it.Answer = answer
		if it.Said == "" {
			it.Said = it.Name // the name the description gave, kept so a re-description still finds this answer
		}
		if it.Kind == "dropdown" && answer != notOnPage && answer != keepAsIs {
			c.recheckOptions(&s, it.Name, answer)
		}
		switch answer {
		case notOnPage, notNeeded:
			it.Status = "dropped"
		case keepAsIs:
			it.Status = "kept"
		case "add as precondition":
			it.Kind, it.Status = "precondition", "matched" // a rule the cases start from; the crawl does not check it
		case "add as field", "add as button", "add as result":
			it.Kind = strings.TrimPrefix(answer, "add as ")
			*it = withAnswer(c.checkNow(*it, s.Page), answer)
		default:
			if it.Kind == "state" { // a recorded change a person picked is the page's result
				it.Kind = "result"
			}
			it.Name = answer
			it.Status = "matched"
		}
		return s, writeJSON(c.spinePath(page), s)
	}
	return s, fmt.Errorf("no item %s on %s", id, page)
}

// checkItem: the crawl decides whether the item is on the page; when it is not, the item becomes a question.
func checkItem(it SpineItem, els []CrawlElement) SpineItem {
	if it.Kind == "result" { // the crawl does not record result sections, so a result is not checked
		it.Status = "unchecked"
		return it
	}
	if it.Kind == "option" {
		dd := findElement(els, it.Of)
		if dd == nil {
			return askAbout(it, fmt.Sprintf("the dropdown %q is not on this page", it.Of), comboNames(els))
		}
		if o := matchName(dd.Options, it.Name); o != "" {
			it.Name, it.Status = o, "matched"
			return it
		}
		return askAbout(it, fmt.Sprintf("option %q is not in the dropdown %q", it.Name, dd.Name), dd.Options)
	}
	if findElement(els, it.Name) != nil {
		it.Status = "matched"
		return it
	}
	return askAbout(it, fmt.Sprintf("%s %q is not on this page", it.Kind, it.Name), pageNameList(els))
}

func askAbout(it SpineItem, text string, candidates []string) SpineItem {
	it.Status = "question"
	it.Question = text + ". Which one is it?"
	it.Options = append(closest(candidates, it.Name, 12), notOnPage, keepAsIs)
	return it
}

// sameName: the same name ignoring case and accents, or one contains the other (a crawl name may add a suffix).
func sameName(a, b string) bool {
	ka, kb := plainKey(a), plainKey(b)
	if ka == "" || kb == "" {
		return false
	}
	if ka == kb {
		return true
	}
	return len(ka) >= 4 && len(kb) >= 4 && (strings.Contains(ka, kb) || strings.Contains(kb, ka))
}

func findElement(els []CrawlElement, name string) *CrawlElement {
	for i := range els {
		if sameName(els[i].Name, name) {
			return &els[i]
		}
	}
	return nil
}

func matchName(list []string, want string) string {
	for _, n := range list {
		if sameName(n, want) {
			return n
		}
	}
	return ""
}

func sameItem(items []SpineItem, it SpineItem) (SpineItem, bool) {
	for _, o := range items {
		if o.Kind == it.Kind && o.Of == it.Of && (plainKey(o.Name) == plainKey(it.Name) || o.Said != "" && plainKey(o.Said) == plainKey(it.Name)) {
			return o, true
		}
	}
	return SpineItem{}, false
}

// closest: the n candidates nearest to want, by edit distance on the plain names.
func closest(candidates []string, want string, n int) []string {
	seen := map[string]bool{}
	var uniq []string
	for _, c := range candidates {
		if c != "" && !seen[c] {
			seen[c] = true
			uniq = append(uniq, c)
		}
	}
	sort.SliceStable(uniq, func(i, j int) bool {
		return editDistance(plainKey(uniq[i]), plainKey(want)) < editDistance(plainKey(uniq[j]), plainKey(want))
	})
	if len(uniq) > n {
		uniq = uniq[:n]
	}
	return uniq
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

func pageElements(cr *Crawl, page string) ([]CrawlElement, bool) {
	for _, p := range cr.Pages {
		if pagePath(p.URL) == page {
			return p.Elements, true
		}
	}
	return nil, false
}

func pageNameList(els []CrawlElement) []string {
	var out []string
	for _, e := range els {
		if e.Name != "" && e.Role != "link" && e.Role != "menuitem" {
			out = append(out, e.Name)
		}
	}
	return out
}

func comboNames(els []CrawlElement) []string {
	var out []string
	for _, e := range els {
		if e.Role == "combobox" && e.Name != "" {
			out = append(out, e.Name)
		}
	}
	return out
}

const spineRules = `You list what one page of a web app has, from a plain-language description a tester wrote.
Answer ONLY a JSON object: {"items":[{"kind":"field|button|dropdown|option|result","name":"...","of":"..."}]}
- field: a text box or input the page takes. button: a button the page offers. dropdown: a select the page has.
- option: one choice of a dropdown; "of" is that dropdown's name. result: what the page shows at the end.
Each name is a short phrase copied from the description, never a whole sentence. Each option of a dropdown is its own item, with "of" set to the dropdown. Do not correct or look up names. List only what the description says the page has. No prose.
Example. Description: "This page takes a store, Suburbia or Liverpool, and an order number, with a Cobrar button, and shows the results." Answer: {"items":[{"kind":"dropdown","name":"store","of":""},{"kind":"option","name":"Suburbia","of":"store"},{"kind":"option","name":"Liverpool","of":"store"},{"kind":"field","name":"order number","of":""},{"kind":"button","name":"Cobrar","of":""},{"kind":"result","name":"results","of":""}]}`

type spineListed struct{ Kind, Name, Of string }

// askSpine: the model's one job here is listing what the description says; the crawl check is code.
func (c Config) askSpine(page, description string) ([]spineListed, error) {
	body, _ := json.Marshal(map[string]any{"model": c.Model, "temperature": 0, "max_tokens": 2000, "reasoning_effort": "none",
		"messages": []map[string]string{
			{"role": "system", "content": spineRules},
			{"role": "user", "content": fmt.Sprintf("Page: %s\n\nDescription:\n%s\n\nAnswer ONLY with the JSON object.", page, description)}}})
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Post(c.LMURL+"/chat/completions", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("the model is not reachable at %s: %w", c.LMURL, err)
	}
	defer resp.Body.Close()
	var r struct {
		Choices []struct{ Message struct{ Content string } }
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || len(r.Choices) == 0 {
		return nil, fmt.Errorf("the model gave no answer (status %d)", resp.StatusCode)
	}
	var out struct{ Items []spineListed }
	if err := json.Unmarshal([]byte(closeJSON(r.Choices[0].Message.Content)), &out); err != nil {
		return nil, fmt.Errorf("the model's answer is not the agreed JSON (%v): %.300s", err, r.Choices[0].Message.Content)
	}
	var items []spineListed
	for _, it := range out.Items {
		it.Kind, it.Name, it.Of = strings.TrimSpace(it.Kind), strings.TrimSpace(it.Name), strings.TrimSpace(it.Of)
		switch it.Kind {
		case "field", "button", "dropdown", "result":
		case "option":
			if it.Of == "" {
				continue
			}
		default:
			continue
		}
		if it.Name != "" {
			items = append(items, it)
		}
	}
	// a name the description never mentions is not on the page as described: dropped; a dropdown an option names is kept
	ofs, low := map[string]bool{}, plainKey(description)
	for _, it := range items {
		if it.Kind == "option" {
			ofs[plainKey(it.Of)] = true
		}
	}
	var grounded []spineListed
	for _, it := range items {
		if strings.Contains(low, plainKey(it.Name)) || ofs[plainKey(it.Name)] {
			grounded = append(grounded, it)
		}
	}
	return grounded, nil
}

func (c Config) printSpine(s Spine) {
	fmt.Printf("spine for %s: %d item(s)\n", s.Page, len(s.Items))
	for _, it := range s.Items {
		fmt.Printf("  %s %-8s %q  %s\n", it.ID, it.Kind, it.Name, it.Status)
		if it.Question != "" && it.Answer == "" {
			fmt.Printf("      %s\n      choices: %s\n", it.Question, strings.Join(it.Options, " | "))
		}
	}
	if open := openQuestions(s); len(open) > 0 {
		fmt.Printf("cases for %s are held until these are answered: hydra design --project %s --page %s --answer %s=<choice>\n", s.Page, c.Project, s.Page, open[0].ID)
	}
}

// recheckOptions: an option waiting on a dropdown that was just named gets checked against that dropdown's options.
func (c Config) recheckOptions(s *Spine, oldName, newName string) {
	cr, err := c.loadCrawl()
	if err != nil || cr == nil {
		return
	}
	els, found := pageElements(cr, s.Page)
	if !found {
		return
	}
	for i := range s.Items {
		it := &s.Items[i]
		if it.Kind != "option" || it.Status != "question" || !sameName(it.Of, oldName) {
			continue
		}
		it.Of = newName
		checked := checkItem(SpineItem{ID: it.ID, Kind: it.Kind, Name: it.Name, Of: it.Of}, els)
		it.Status, it.Name, it.Question, it.Options = checked.Status, checked.Name, checked.Question, checked.Options
	}
}

// phraseSplit cuts a description into the pieces a person would name one thing per: punctuation and connecting words.
var phraseSplit = regexp.MustCompile(`(?i)[,;.:\n]|\s(?:y|o|en|con|and|or|with)\s`)

var contentStop = map[string]bool{"esta": true, "este": true, "pagina": true, "page": true, "this": true, "that": true, "shows": true, "muestra": true, "takes": true, "para": true, "with": true, "final": true, "entre": true, "tambien": true, "también": true}

// contentWords: the words of a phrase that say something (the stop words and short words do not count).
func contentWords(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(plainKey(s), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127) }) {
		if len(w) >= 4 && !contentStop[w] || strings.ContainsAny(w, "0123456789") {
			out = append(out, w)
		}
	}
	return out
}

// uncoveredPhrases: the pieces of the description that say something no item covers.
func uncoveredPhrases(description string, items []SpineItem) []string {
	var out []string
	for _, chunk := range phraseSplit.Split(description, -1) {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" || len(contentWords(chunk)) == 0 {
			continue
		}
		covered := false
		for _, it := range items {
			for _, w := range contentWords(it.Name) {
				if strings.Contains(plainKey(chunk), w) {
					covered = true
				}
			}
		}
		if !covered {
			out = append(out, chunk)
		}
	}
	return out
}

func phraseQuestion(phrase string) SpineItem {
	return SpineItem{Kind: "phrase", Name: phrase, Said: phrase, Status: "question",
		Question: fmt.Sprintf("the description says %q, and no item of the page covers it. Which is it?", phrase),
		Options:  []string{"add as field", "add as button", "add as result", "add as precondition", notNeeded}}
}

func samePhrase(items []SpineItem, phrase string) (SpineItem, bool) {
	for _, o := range items {
		if o.Said != "" && o.Said == phrase {
			return o, true
		}
	}
	return SpineItem{}, false
}

// checkNow: the item checked against the page's crawl now (a person's "add as" answer).
func (c Config) checkNow(it SpineItem, page string) SpineItem {
	cr, err := c.loadCrawl()
	if err != nil || cr == nil {
		it.Status = "unchecked"
		return it
	}
	els, found := pageElements(cr, page)
	if !found {
		it.Status = "unchecked"
		return it
	}
	return checkItem(it, els)
}

func withAnswer(it SpineItem, answer string) SpineItem {
	it.Answer = answer
	return it
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// spinePreconditions: the rules a person marked as starting conditions, added to every case of the page.
func spinePreconditions(s Spine) []string {
	var out []string
	for _, it := range s.Items {
		if it.Kind == "precondition" && it.Status == "matched" {
			out = append(out, it.Name)
		}
	}
	return out
}

func spinePreconditionsIfAny(s Spine, err error, start string) []string {
	if err != nil || start == "" {
		return nil
	}
	return spinePreconditions(s)
}
