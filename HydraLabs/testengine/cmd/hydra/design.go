package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Stage 0, design: a requirement in, test cases drafted, a person approves. The model only chooses steps and expected
// results from closed lists (code writes the sentences the renderer maps), from the requirement and the page's real elements (the crawl).
// Code judges every draft the way the pipeline later will: the draft becomes the same Jira description a person
// writes, is read back by intake, and must pass the maturity gate, use only values the requirement or the app gives,
// and render at T1 with every step mapped and every expected result asserted. Drafts are saved for reading; with
// --create the good ones go to Jira labeled hydra-draft, never automate: adding automate is the person's approval.
// shortcut: data comes from the requirement; code-enumerated boundary/invalid data is the next step for this stage.

type Draft struct {
	Name         string   `json:"name"`
	Precondition string   `json:"precondition"`
	Steps        []string `json:"steps"`
	Expected     []string `json:"expected"`
}

type DraftResult struct {
	ID       string   `json:"id"`
	Draft    Draft    `json:"draft"`
	OK       bool     `json:"ok"`
	Problems []string `json:"problems,omitempty"`
	StepsOK  bool     `json:"stepsOk,omitempty"` // every problem, if any, is about the expected results
	Confirm  bool     `json:"confirm,omitempty"` // saved with its expected results "to confirm": the first run shows what appeared
	Issue    string   `json:"issue,omitempty"`   // the Jira key once created
	Case     string   `json:"case,omitempty"`    // the cases/ key once saved
}

type Design struct {
	Source      string        `json:"source"`
	Requirement string        `json:"requirement,omitempty"` // what the drafts are checked against, again on a recheck
	Model       string        `json:"model"`
	Tokens      int           `json:"tokens"`
	Dir         string        `json:"dir"`
	Needs       []Need        `json:"needs,omitempty"` // what the tester must supply, so nobody has to guess it
	Drafts      []DraftResult `json:"drafts"`
}

// Need is one input the requirement depends on: a value from .env, a dropdown's options, or a table's exact title.
type Need struct {
	Kind   string   `json:"kind"`   // "value" | "options" | "table"
	Name   string   `json:"name"`   // the .env name, the dropdown's name, or what the requirement calls the table
	Status string   `json:"status"` // "defined in .env" | "missing from .env" | "" (options and table)
	Hint   string   `json:"hint,omitempty"`
	Values []string `json:"values,omitempty"` // a dropdown's options on the page
}

var tableWord = regexp.MustCompile(`(?i)\b(tabla|table)\b\s*(?:de\s+\w+\s*)?(?:"([^"]+)")?`)

// computeNeeds: the inputs a requirement names, checked against .env and the crawl. Nothing is guessed.
func computeNeeds(requirement string, envKeys map[string]bool, cr *Crawl) []Need {
	var out []Need
	seen := map[string]bool{}
	for _, m := range bracketName.FindAllStringSubmatch(requirement, -1) {
		if seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		st := "missing from .env"
		if envKeys[m[1]] {
			st = "defined in .env"
		}
		out = append(out, Need{Kind: "value", Name: m[1], Status: st, Hint: "set " + m[1] + " in the project's .env"})
	}
	low := strings.ToLower(requirement)
	for _, p := range pagesNamed(cr, low) { // the page's own controls the test must fill: dropdown options, text boxes
		for _, e := range p.Elements {
			switch {
			case e.Role == "combobox" && e.Name != "" && len(e.Options) > 0:
				out = append(out, Need{Kind: "options", Name: e.Name, Values: e.Options, Hint: "pick one of the page's options"})
			case e.Role == "textbox" && e.Name != "" && !strings.Contains(low, strings.ToLower(e.Name)):
				out = append(out, Need{Kind: "value", Name: e.Name, Status: "not given", Hint: "the requirement gives no value for \"" + e.Name + "\": name it as [NAME] and set NAME in .env"})
			}
		}
	}
	for _, e := range crawlOptions(cr) {
		if strings.Contains(low, strings.ToLower(e.Name)) && !seenOptions(out, e.Name) {
			out = append(out, Need{Kind: "options", Name: e.Name, Values: e.Options, Hint: "pick one of the page's options"})
		}
	}
	if m := tableWord.FindStringSubmatch(requirement); m != nil {
		out = append(out, Need{Kind: "table", Name: strings.TrimSpace(m[2]), Hint: "give the table's exact title as the page shows it"})
	}
	return out
}

type crawlSelect struct {
	Name    string
	Options []string
}

// crawlOptions: the dropdowns on the crawled pages that have options.
func crawlOptions(cr *Crawl) []crawlSelect {
	var out []crawlSelect
	if cr == nil {
		return nil
	}
	for _, p := range cr.Pages {
		for _, e := range p.Elements {
			if e.Role == "combobox" && e.Name != "" && len(e.Options) > 0 {
				out = append(out, crawlSelect{Name: e.Name, Options: e.Options})
			}
		}
	}
	return out
}

const designRules = `You write manual test cases for a web app from a requirement.
Write ONLY what the requirement and what the page is for state. If they do not say what happens in a situation (empty
fields, errors, limits), write no case for that situation. Never contradict them. Each case covers a different workflow
of the page (or a different outcome of one): never two cases that differ only in one value.
Step 1 is always navigate, to the page the requirement is about: the precondition describes the state, the steps
create it. Each step is one action, picked from a fixed list, with its target and value:
- navigate: value = a path of the app (from the page list)
- enter: target = only the field's name (e.g. "cuenta" for the field "Ingresa la cuenta", never the instruction), value = the text to type; if the requirement names a value as ENV:NAME, the value is that ENV:NAME token
- select: target = the dropdown in plain English words (e.g. "store"), value = one of its options
- click / verify_enabled / verify_disabled: target = the button's exact visible name
- remember: only when a later page needs a value this case makes (e.g. the number of the order it creates): target = the
  exact label or column header the page shows that value under, value = a NAME in capitals; a later step types it as [NAME]
When the requirement goes from one page to another ("create an order and then charge it on ..."), that is ONE case:
its steps go through each page in the order it says, and remember carries the value the first page makes to the next.
Each expected result is one kind, picked from a fixed list:
- disabled_then_enabled: target = a button, between = what the requirement says happens in between (e.g. "the order is added"); never empty
- text_shown: target = the exact text the page shows after the steps (a result, a status, a heading that what the page is for names)
- field_shows: target = a field or dropdown this case typed into or picked from: it then shows that value
- appears_in: only on a page that processes orders: target = the section heading where the processed order shows
- control_visible: target = a button, tab or text box as its exact visible name (the page shows it)
- empty_state_disappears / no_message: target = the exact visible text
- error_shown: an error toast or alert is shown (no target)
The page's fields usually come filled in already. Enter a field only when the case is about changing that value, and
then only with a value from the requirement, what the page is for, or one of the .env names listed below as [NAME];
never make up a variable name. A combobox (dropdown) is selected, never entered.
Every value must come from the requirement or from a dropdown's options; never invent data.
A value the test types or picks is written as [name] (e.g. [QA_CARD]), never the value itself: the name is a variable in the app's .env.
Never write a file path or a placeholder value. If a case would need a file the requirement does not name, write no case for it.
A precondition is optional: leave it empty unless the requirement asks for a starting state other than the app's default (the app's access note below). Never write the default yourself.
Each case has a short name, a precondition (the starting state), 2 to 8 steps and 1 to 3 expected results.`

// vocabulary: what the model may refer to, from the crawl (paths, fields, buttons, dropdown options).
// vocabulary: the elements the model may name. With a page (only), just that page's, and the other pages by path:
// every page's elements make a long prompt that pulls the cases off the page they are about.
func vocabulary(cr *Crawl, only ...string) (string, map[string]bool) {
	var b strings.Builder
	known := map[string]bool{}
	want := map[string]bool{}
	for _, o := range only {
		if o != "" {
			want[o] = true
		}
	}
	var others []string
	for _, p := range cr.Pages {
		u, _ := url.Parse(p.URL)
		path := "/"
		if u != nil && u.Path != "" {
			path = u.Path
		}
		known[strings.ToLower(path)] = true
		if len(want) > 0 && !want[strings.ToLower(path)] {
			if !slices.Contains(others, path) {
				others = append(others, path)
			}
			for _, e := range p.Elements { // still known: a value from another page is not invented
				for _, o := range e.Options {
					known[strings.ToLower(o)] = true
				}
			}
			continue
		}
		fmt.Fprintf(&b, "Page %s:\n", path)
		for _, e := range p.Elements {
			if e.Name == "" || e.Role == "link" || e.Role == "menuitem" {
				continue
			}
			fmt.Fprintf(&b, "  %s %q", e.Role, e.Name)
			if e.Role == "slider" {
				b.WriteString(" (a slider: no step can set it, leave it as it is)")
			}
			switch { // where it is: a case must open that tab, or press that button, before it uses the control
			case e.UnderButton != "":
				fmt.Fprintf(&b, " (shown after clicking %q)", e.UnderButton)
			case e.Under != "":
				fmt.Fprintf(&b, " (on tab %q)", e.Under)
			}
			if len(e.Options) > 0 {
				fmt.Fprintf(&b, " options: %s", strings.Join(e.Options, ", "))
				for _, o := range e.Options {
					known[strings.ToLower(o)] = true
				}
			}
			b.WriteString("\n")
		}
	}
	if len(others) > 0 {
		fmt.Fprintf(&b, "Other pages of the app: %s\n", strings.Join(others, ", "))
	}
	return b.String(), known
}

const designExample = `{"cases":[{"name":"Tarjetas shows Agregar","precondition":"","steps":[{"action":"navigate","target":"","value":"/Tarjetas"},{"action":"verify_enabled","target":"Agregar","value":""}],"expected":[{"kind":"control_visible","target":"Agregar","between":""}]}]}`

// closeJSON: from the first "{" to the end, with the braces the model left open closed.
// shortcut: counts braces inside strings too, so a case text with a brace would be closed wrongly; the case checks still judge every draft.
func closeJSON(content string) string {
	if i := strings.Index(content, "{"); i >= 0 {
		content = content[i:]
	}
	content = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(content), "```"))
	if open := strings.Count(content, "{") - strings.Count(content, "}"); open > 0 {
		content += strings.Repeat("}", open)
	}
	return content
}

// accessNote: from the profile's login (set by init). The model decides per case whether it needs a signed-in user.
func (c Config) accessNote() string {
	if c.LoginFile == "" {
		return "no sign-in: the pages open without a user."
	}
	return "the app has a sign-in page at " + c.LoginPath + ". A page behind it needs a signed-in user, so a case about it starts signed in; a case about the sign-in page itself starts signed out."
}

// defaultPrecondition: the app's starting state, read from its profile (the same login that the board shows).
func (c Config) defaultPrecondition() string {
	if c.LoginFile == "" {
		return "No sign-in is needed."
	}
	return "The user is signed in."
}

// askDrafts is the model's one bounded job. Structured output keeps the answer to the shape; code checks the content.
func (c Config) askDrafts(requirement, access, vocab, existing, plan string, max int) ([]Draft, int, error) {
	rules := designRules
	if c.PlainDrafts {
		rules = plainRules
	}
	var out struct{ Cases []modelCase }
	total, content, err := c.askJSON(rules, fmt.Sprintf("Requirement:\n%s\n\nThe app's access: %s\n\nThe app (from its crawl):\n%s\n%s\n%sWrite up to %d cases. Answer ONLY with a JSON object shaped like this example, no prose: %s", requirement, access, vocab, existing, planText(plan), max, designExample), 3000, &out)
	if err != nil {
		return nil, total, err
	}
	if len(out.Cases) == 0 { // say what the model said, so an empty answer is not silent
		return nil, total, fmt.Errorf("the model returned no cases; its answer: %.300s", content)
	}
	if len(out.Cases) > max {
		out.Cases = out.Cases[:max]
	}
	var drafts []Draft
	for _, mc := range out.Cases {
		drafts = append(drafts, mc.draft())
	}
	return drafts, total, nil
}

// askJSON: one chat call whose answer must parse into out. Malformed JSON is sent back once with the parse error, since
// the same prompt at temperature 0 would give the same broken answer.
func (c Config) askJSON(system, user string, maxTokens int, out any) (int, string, error) {
	msgs := []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}}
	total := 0
	for attempt := 0; ; attempt++ {
		body, _ := json.Marshal(map[string]any{"model": c.Model, "temperature": 0, "max_tokens": maxTokens, "reasoning_effort": "none", "messages": msgs})
		resp, err := (&http.Client{Timeout: 5 * time.Minute}).Post(c.LMURL+"/chat/completions", "application/json", bytes.NewReader(body))
		if err != nil {
			return total, "", fmt.Errorf("the model is not reachable at %s: %w", c.LMURL, err)
		}
		var r struct {
			Choices []struct{ Message struct{ Content string } }
			Usage   struct {
				Total int `json:"total_tokens"`
			}
		}
		derr := json.NewDecoder(resp.Body).Decode(&r)
		resp.Body.Close()
		if derr != nil || len(r.Choices) == 0 {
			return total, "", fmt.Errorf("the model gave no answer (status %d)", resp.StatusCode)
		}
		total += r.Usage.Total
		content := r.Choices[0].Message.Content
		err = json.NewDecoder(strings.NewReader(closeJSON(content))).Decode(out) // the first object; a stray "}" after it is not an answer
		if err == nil {
			return total, content, nil
		}
		if attempt == 1 {
			bad := filepath.Join(c.Out, "design", "last-bad-answer.txt") // the whole answer, to read what broke
			os.MkdirAll(filepath.Dir(bad), 0o755)
			os.WriteFile(bad, []byte(content), 0o644)
			return total, content, fmt.Errorf("the model's answer is not the agreed JSON, even after one retry (%v); whole answer in %s; it starts: %.300s", err, bad, content)
		}
		msgs = append(msgs, map[string]string{"role": "assistant", "content": content},
			map[string]string{"role": "user", "content": fmt.Sprintf("That answer is not valid JSON (%v). Answer again with ONLY the JSON object.", err)})
	}
}

// modelCase is what the model answers: closed choices. Code turns it into the sentences the renderer maps, so the
// model's wording can never drift from the grammar; what it chose is still judged like any other case.
type modelCase struct {
	Name, Precondition string
	Steps              []struct{ Action, Target, Value string }
	Expected           []struct{ Kind, Target, Between string }
}

func (m modelCase) draft() Draft {
	d := Draft{Name: caseKeyPrefix.ReplaceAllString(m.Name, ""), Precondition: m.Precondition}
	q := func(s string) string { return strings.Trim(strings.TrimSpace(s), "\"'`") }
	for _, s := range m.Steps {
		t, v := q(s.Target), q(s.Value)
		if s.Action == "navigate" && v == "" { // the path given as the target instead of the value
			v = t
		}
		line := map[string]string{
			"navigate":        "Navigate to `" + v + "`.",
			"enter":           "Enter " + fieldName(t) + " `" + v + "`.",
			"select":          "Select " + t + " `" + v + "`.",
			"click":           `Click "` + t + `".`,
			"verify_enabled":  `Verify "` + t + `" is enabled.`,
			"verify_disabled": `Verify "` + t + `" is disabled.`,
			"remember":        `Remember "` + t + `" as [` + strings.Trim(v, "[]") + `].`,
		}[s.Action]
		if line == "" { // outside the closed list (a model ignoring the schema): kept visible, and the gate rejects it
			line = strings.TrimSpace(s.Action + " " + t + " " + v)
		}
		d.Steps = append(d.Steps, line)
	}
	for _, e := range m.Expected {
		t := q(e.Target)
		line := map[string]string{
			"disabled_then_enabled":  `"` + t + `" is disabled before ` + strings.TrimSpace(e.Between) + ` and enabled after.`,
			"appears_in":             `After processing, the order appears in "` + t + `".`,
			"control_visible":        `The page shows "` + t + `".`,
			"text_shown":             `The page shows "` + t + `".`,
			"field_shows":            `The "` + t + `" field shows the value entered.`,
			"empty_state_disappears": `The "` + t + `" empty state disappears.`,
			"no_message":             `No "` + t + `" message appears.`,
			"error_shown":            "An error toast or alert is shown to the user.",
		}[e.Kind]
		if line == "" {
			line = strings.TrimSpace(e.Kind + " " + t)
		}
		d.Expected = append(d.Expected, line)
	}
	return d
}

// draftHTML is the Jira description in the shape people write (and intake reads); values go in <code>.
func draftHTML(d Draft) string {
	inline := func(s string) string {
		parts := strings.Split(s, "`")
		for i := range parts {
			parts[i] = html.EscapeString(parts[i])
			if i%2 == 1 {
				parts[i] = "<code>" + parts[i] + "</code>"
			}
		}
		return strings.Join(parts, "")
	}
	var b strings.Builder
	b.WriteString("<ul><li><p><strong>Preconditions:</strong> " + inline(d.Precondition) + "</p></li><li><p><strong>Steps:</strong></p><ol>")
	for _, s := range d.Steps {
		b.WriteString("<li><p>" + inline(s) + "</p></li>")
	}
	b.WriteString("</ol></li><li><p><strong>Expected Result:</strong></p><ul>")
	for _, e := range d.Expected {
		b.WriteString("<li><p>" + inline(e) + "</p></li>")
	}
	b.WriteString("</ul></li></ul>")
	return b.String()
}

var backticked = regexp.MustCompile("`([^`]+)`")

// Design drafts cases and judges each one; nothing leaves the machine.
func (c Config) Design(requirement, source string, max int) (Design, error) {
	d := Design{Source: source, Model: c.Model}
	if c.Model == "" || c.LMURL == "" {
		return d, fmt.Errorf("design needs a model: set model in the profile or pass --model (e.g. prism-ml/bonsai-27b)")
	}
	cr, err := c.crawlForSpine() // with the dropdown options a person typed in where the crawl had none
	if err != nil {
		return d, err
	}
	if cr == nil {
		return d, fmt.Errorf("no crawl of %s yet: run hydra crawl --project %s first (the model may only use real elements)", c.App, c.Project)
	}
	_, known := vocabulary(cr, "")
	envKeys := readEnvKeys(filepath.Join(c.Home, ".env"))
	roles := elementRoles(cr)
	pages := namedPages(requirement, known)
	start := pageNamed(requirement, known) // one page: its spine holds the drafts; several: each page's purpose only
	vocab, _ := vocabulary(cr, pages...)
	spine, spineErr := c.loadSpine(start) // the page's described items; its open questions hold the cases
	for _, p := range pages {
		if sp, err := c.loadSpine(p); err == nil {
			if open := openQuestions(sp); len(open) > 0 {
				return d, fmt.Errorf("held: %d question(s) on %s are not answered yet (%s): answer them on the draft page, or hydra design --project %s --page %s --answer %s=<choice>", len(open), p, open[0].Question, c.Project, p, open[0].ID)
			}
		}
	}
	existing := ""
	if ix, err := c.BuildIndex(); err == nil { // cases already written for this page or these names: do not repeat them
		if rel := ix.Related(requirement, 5); len(rel) > 0 {
			var b strings.Builder
			b.WriteString("Existing cases about this (do not repeat them):\n")
			for _, r := range rel {
				fmt.Fprintf(&b, "- %s: %s\n", r.Key, r.Title)
			}
			existing = b.String()
		}
	}
	observed := observedStates(c.Out, start)
	d.Needs = computeNeeds(requirement, readEnvKeys(filepath.Join(c.Home, ".env")), cr)
	if c.NoStates {
		observed = nil
	}
	existing += observed.prompt()
	for _, p := range pages {
		existing += resultsPrompt(c.loadResults(), p)
	}
	if start != "" && spineErr == nil {
		existing += spinePrompt(spine)
	}
	if start != "" && spineErr == nil {
		existing += envPrompt(envFor(envKeys, requirement+pagePurpose(spine)+vocab))
	} else if len(pages) > 0 {
		existing += envPrompt(envFor(envKeys, requirement+c.pagesPurpose(pages)+vocab))
	} else {
		existing += envPrompt(envKeys)
	}
	if start == "" || spineErr != nil {
		spine = Spine{} // no page, or no spine for it: nothing to hold the drafts to
	}
	asked := requirement + pagePurpose(spine) // what the page is for travels with the requirement, so it is read first
	if len(pages) > 1 {
		asked = requirement + c.pagesPurpose(pages)
	}
	var drafts []Draft
	if len(pages) > 1 { // a flow across pages: the model drafts each page's part, code builds the one case
		flow, tokens, err := c.draftFlow(requirement, pageMentions(requirement, known), cr, envKeys)
		d.Tokens = tokens
		if err != nil {
			return d, err
		}
		drafts = []Draft{flow}
	} else {
		plan, ptokens := "", 0
		if !c.PlainDrafts {
			if plan, ptokens, err = c.askPlan(asked, c.accessNote(), vocab, existing, max); err != nil {
				d.Tokens = ptokens
				return d, err
			}
		}
		d.Tokens = ptokens
		var tokens int
		drafts, tokens, err = c.askDrafts(asked, c.accessNote(), vocab, existing, plan, max)
		d.Tokens += tokens
		if err != nil {
			return d, err
		}
	}
	for i := range drafts { // the states the exploration observed, for the actions this draft takes
		drafts[i].Expected = append(drafts[i].Expected, observed.expectationsFor(drafts[i].Steps, roles)...)
	}
	for i := range drafts { // the app's default starting state, unless the case asked for another
		if drafts[i].Precondition == "" {
			drafts[i].Precondition = c.defaultPrecondition()
		}
	}
	for i := range drafts { // the rules a person marked as starting conditions hold for every case of the page
		for _, rule := range spinePreconditionsIfAny(spine, spineErr, start) {
			drafts[i].Precondition += " Data rule: " + rule + "."
		}
	}
	d.Requirement = requirement
	if err := c.checkDrafts(&d, drafts); err != nil {
		return d, err
	}
	d.Dir = filepath.Join(c.Out, "design", time.Now().Format("20060102-150405"))
	return d, d.write()
}

// write: the run's design.json and one HTML per draft, in its folder.
func (d Design) write() error {
	if err := os.MkdirAll(d.Dir, 0o755); err != nil {
		return err
	}
	for _, r := range d.Drafts {
		os.WriteFile(filepath.Join(d.Dir, r.ID+".html"), []byte(draftHTML(r.Draft)), 0o644)
	}
	return writeJSON(filepath.Join(d.Dir, "design.json"), d)
}

// Recheck judges a person's edits to a run's drafts again, with the same checks and no model call. A saved draft keeps
// its text and result. The run's folder is rewritten, so Save takes what passes now.
func (c Config) Recheck(run string, drafts []Draft) (Design, error) {
	d, err := c.LoadDesign(run)
	if err != nil {
		return d, err
	}
	if d.Requirement == "" {
		return d, fmt.Errorf("this run was drafted before rechecking existed: draft again")
	}
	if len(drafts) != len(d.Drafts) {
		return d, fmt.Errorf("the run has %d drafts, the edit sent %d", len(d.Drafts), len(drafts))
	}
	old := d.Drafts
	for i, r := range old {
		if r.Case != "" {
			drafts[i] = r.Draft
		}
	}
	if err := c.checkDrafts(&d, drafts); err != nil {
		return d, err
	}
	for i, r := range old {
		if r.Case != "" {
			d.Drafts[i] = r
		}
	}
	d.Dir = run
	return d, d.write()
}

// checkDrafts judges drafts as they are written, the model's or a person's edit, with no model call. Each draft gets
// the checks below, against d.Requirement, the crawl, the page's spine and the observed states.
func (c Config) checkDrafts(d *Design, drafts []Draft) error {
	requirement := d.Requirement
	cr, err := c.crawlForSpine()
	if err != nil {
		return err
	}
	if cr == nil {
		return fmt.Errorf("no crawl of %s yet: run hydra crawl --project %s first", c.App, c.Project)
	}
	_, known := vocabulary(cr, "")
	envKeys := readEnvKeys(filepath.Join(c.Home, ".env"))
	names, roles := elementNames(cr), elementRoles(cr)
	pages := namedPages(requirement, known)
	start := pageNamed(requirement, known)
	spine, spineErr := c.loadSpine(start)
	if start == "" || spineErr != nil {
		spine = Spine{}
	}
	pageEls, _ := pageElements(cr, start)
	observed := observedStates(c.Out, start)
	if c.NoStates {
		observed = nil
	}
	stored, _ := c.loadCases() // siblings give the renderer its default values, as in the router
	tmp, err := os.MkdirTemp("", "hydra-design-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	low := strings.ToLower(requirement + pagePurpose(spine))         // a case may come from the page's description as well
	recorded := strings.ToLower(resultsText(c.loadResults(), pages)) // what real runs showed: results, not invented
	first := start
	if len(pages) > 1 {
		low, first = strings.ToLower(requirement+c.pagesPurpose(pages)), pages[0]
	}
	d.Drafts = nil
	seen := map[string]string{} // steps + expected -> the first draft that had them
	for i, dr := range drafts {
		for j, st := range dr.Steps { // "Navigate to Tarjetas" is the page /Tarjetas when the app has that page
			if m := navigateName.FindStringSubmatch(st); m != nil && !strings.HasPrefix(m[1], "/") && known["/"+strings.ToLower(m[1])] {
				dr.Steps[j] = "Navigate to `/" + m[1] + "`."
			}
		}
		if first != "" && (len(dr.Steps) == 0 || !strings.HasPrefix(dr.Steps[0], "Navigate to ")) {
			dr.Steps = append([]string{"Navigate to `" + realPath(cr, first) + "`."}, dr.Steps...) // where the requirement says it happens
		}
		dr.Steps = openTabsByPage(dr.Steps, cr, first)
		res := DraftResult{ID: fmt.Sprintf("DRAFT-%d", i+1), Draft: dr}
		cs, err := ToCase(draftHTML(dr), res.ID, dr.Name, "en", "", "")
		if err != nil {
			res.Problems = append(res.Problems, "unreadable as a case: "+err.Error())
			d.Drafts = append(d.Drafts, res)
			continue
		}
		bad, _ := Maturity(cs)
		if len(cs.Steps) > 0 && !strings.HasPrefix(cs.Steps[0].Action, "Navigate to ") {
			bad = append(bad, "does not start by opening a page (step 1 must be navigate): the test would have nowhere to begin")
		}
		key := strings.Join(dr.Steps, "\n") + "\n=>" + strings.Join(dr.Expected, "\n")
		if first, dup := seen[key]; dup {
			bad = append(bad, "same steps and expected results as "+first)
		} else {
			seen[key] = res.ID
		}
		res.Problems = append(res.Problems, bad...)
		sources := maps.Clone(envKeys) // a [NAME] comes from .env, or from a Remember step before it
		for _, st := range dr.Steps {
			if m := rememberStep.FindStringSubmatch(st); m != nil {
				sources[m[2]] = true
				continue // a label the page shows after an action: a result, not a control of the crawl
			}
			res.Problems = append(res.Problems, unsourced(st, sources)...)
			res.Problems = append(res.Problems, unmatched(st, names)...)
			res.Problems = append(res.Problems, fieldClicks(st, roles)...)
		}
		res.Problems = append(res.Problems, offSpine(dr, spine, pageEls)...)
		res.Problems = append(res.Problems, missedPages(dr.Steps, pages)...)
		var expBad []string // about the expected results only: a first run can settle those (StepsOK)
		if len(dr.Expected) > 3 {
			expBad = append(expBad, fmt.Sprintf("%d expected results: keep the 1 to 3 that prove the result", len(dr.Expected)))
		}
		for _, ex := range dr.Expected {
			expBad = append(expBad, unrequested(ex, low)...)
			expBad = append(expBad, pressedOnly(ex, dr.Steps, low+" "+spineResults(spine)+" "+recorded)...)
			expBad = append(expBad, observed.unobserved(ex)...)
			if emptyBefore.MatchString(ex) {
				expBad = append(expBad, fmt.Sprintf("%q: nothing says what happens in between: write the step that changes the state", ex))
			}
		}
		for _, s := range cs.Steps {
			for _, m := range backticked.FindAllStringSubmatch(s.Action, -1) {
				v := strings.ToLower(m[1])
				// the requirement is untrusted text too: these two never pass because it mentions them
				if strings.HasPrefix(v, "env:") && !isEnvPointer(m[1]) {
					res.Problems = append(res.Problems, fmt.Sprintf("step %s uses %q: a draft may only point at a variable (ENV:NAME), never write the secret", s.N, m[1]))
					continue
				}
				if strings.HasPrefix(s.Action, "Navigate to ") && !known[v] {
					res.Problems = append(res.Problems, fmt.Sprintf("step %s opens %q, which is not a page of the app (crawl)", s.N, m[1]))
					continue
				}
				if sources[strings.Trim(m[1], "[]")] && strings.HasPrefix(m[1], "[") {
					continue // a [NAME] the project .env defines: a variable, not a value the requirement must state
				}
				if !strings.Contains(low, v) && !known[v] {
					res.Problems = append(res.Problems, fmt.Sprintf("step %s uses %q, which is neither in the requirement nor in the app", s.N, m[1]))
				}
			}
		}
		if len(bad) == 0 { // dry render in a throwaway folder: what poll would build from this text
			r := c
			r.Out = filepath.Join(tmp, res.ID)
			pending, spent, _, err := r.render(cs, append(append([]*Case{}, stored...), cs))
			d.Tokens += spent
			switch {
			case err != nil:
				res.Problems = append(res.Problems, "does not render: "+err.Error())
			case len(pending) > 0:
				res.Problems = append(res.Problems, "steps the rules cannot map: "+strings.Join(pending, "; "))
			default:
				test, _ := os.ReadFile(filepath.Join(r.bundleDir(res.ID), "tests", c.App, "test_"+token(res.ID)+".py"))
				if n := strings.Count(string(test), "PENDIENTE: resultado esperado"); n > 0 {
					expBad = append(expBad, fmt.Sprintf("%d expected result(s) would not be asserted", n))
				}
			}
		}
		res.StepsOK = len(res.Problems) == 0
		res.Problems = append(res.Problems, expBad...)
		res.OK = len(res.Problems) == 0
		d.Drafts = append(d.Drafts, res)
	}
	return nil
}

// openTabs puts a click on a control's tab before the first step that uses it while another tab is open. The page
// opens on whichever tab it chooses (SPDH on "Stub (autorizador)"), so a case that skips the click finds nothing.
func openTabs(steps []string, els []CrawlElement) []string {
	tabs := map[string]bool{}
	for _, e := range els {
		if e.Role == "tab" {
			tabs[e.Name] = true
		}
	}
	usesOn := func(st string) string { // the tab of the control this step uses, if it has one
		for _, e := range els {
			if e.Under == "" || e.Name == "" || !tabs[e.Under] {
				continue
			}
			for _, p := range []string{"Select " + e.Name + " `", "Enter " + e.Name + " `", `Click "` + e.Name + `"`, `Verify "` + e.Name + `"`} {
				if strings.HasPrefix(st, p) {
					return e.Under
				}
			}
		}
		return ""
	}
	var out []string
	open := ""
	for _, st := range steps {
		if m := clickTarget.FindStringSubmatch(st); m != nil && tabs[m[1]] {
			open = m[1]
		} else if t := usesOn(st); t != "" && t != open {
			out = append(out, `Click "`+t+`".`)
			open = t
		}
		out = append(out, st)
	}
	return out
}

var clickTarget = regexp.MustCompile(`^Click "(.+)"\.?$`)

// pagePurpose: the page's description in the person's own words: why the page exists and its workflows, which the
// element list alone cannot say.
func pagePurpose(s Spine) string {
	if strings.TrimSpace(s.Description) == "" {
		return ""
	}
	return "\n\nWhat this page is for (the person who knows it, in their words):\n" + strings.TrimSpace(s.Description)
}

// pageNamed: the one app path the requirement mentions ("" when it names none or several: then the model must say).
func pageNamed(requirement string, known map[string]bool) string {
	if p := namedPages(requirement, known); len(p) == 1 {
		return p[0]
	}
	return ""
}

// namedPages: the app pages the requirement mentions, in the order it mentions them. A page is named by its path
// ("/cobro_ordenes") or, when its name has two words or more, by those words in order with up to two between
// ("cobro de órdenes", "Generacion_Ordenes_BT").
// shortcut: a one-word page (/Tarjetas) still needs its path; the bare word is too common to mean the page.
func namedPages(requirement string, known map[string]bool) []string {
	var out []string
	for _, m := range pageMentions(requirement, known) {
		out = append(out, m.Path)
	}
	return out
}

// pageMention: a page the requirement names, and where (a byte offset in plainKey(requirement)).
type pageMention struct {
	Path string
	At   int
}

// pageMentions: namedPages, with where each is named, in that order.
func pageMentions(requirement string, known map[string]bool) []pageMention {
	if m := pageLine.FindStringSubmatch(strings.ToLower(requirement)); m != nil && known[m[1]] {
		return []pageMention{{m[1], 0}}
	}
	folded := plainKey(requirement)
	at := map[string]int{}
	for k := range known {
		if !strings.HasPrefix(k, "/") || len(k) < 2 {
			continue
		}
		i := strings.Index(folded, plainKey(k))
		words := strings.FieldsFunc(plainKey(k), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if len(words) >= 2 {
			for j, w := range words {
				words[j] = regexp.QuoteMeta(w)
			}
			re := regexp.MustCompile(`(?:^|[^a-z0-9])` + strings.Join(words, `(?:[^a-z0-9]+[a-z0-9]+){0,2}?[^a-z0-9]+`) + `(?:[^a-z0-9]|$)`)
			if loc := re.FindStringIndex(folded); loc != nil && (i < 0 || loc[0] < i) {
				i = loc[0]
			}
		}
		if i >= 0 {
			at[k] = i
		}
	}
	var out []string
	for k := range at {
		inside := false // "/cobro" is inside "/cobro_ordenes": only the longer one is named
		for o := range at {
			if o != k && strings.Contains(o, k) {
				inside = true
			}
		}
		if !inside {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(a, b int) bool { return at[out[a]] < at[out[b]] || at[out[a]] == at[out[b]] && out[a] < out[b] })
	ms := make([]pageMention, len(out))
	for i, k := range out {
		ms[i] = pageMention{k, at[k]}
	}
	return ms
}

// pagesPurpose: each named page's description, for a requirement that spans pages.
func (c Config) pagesPurpose(pages []string) string {
	var b strings.Builder
	for _, p := range pages {
		if sp, err := c.loadSpine(p); err == nil && strings.TrimSpace(sp.Description) != "" {
			fmt.Fprintf(&b, "\n\nWhat %s is for (the person who knows it, in their words):\n%s", p, strings.TrimSpace(sp.Description))
		}
	}
	return b.String()
}

var navigatePath = regexp.MustCompile("^Navigate to `(/[^`]*)`")
var rememberStep = regexp.MustCompile(`^Remember "(.+?)" as \[([A-Za-z][A-Za-z0-9_]*)\]\.?$`)

// missedPages: a requirement that goes through several pages is one case through all of them, in its order; two cases,
// one per page, would never carry the first page's value to the next.
func missedPages(steps []string, pages []string) []string {
	if len(pages) < 2 {
		return nil
	}
	i := 0
	for _, st := range steps {
		if m := navigatePath.FindStringSubmatch(st); m != nil && i < len(pages) && strings.EqualFold(m[1], pages[i]) {
			i++
		}
	}
	if i == len(pages) {
		for _, st := range steps {
			if rememberStep.MatchString(st) {
				return nil
			}
		}
		return []string{fmt.Sprintf("nothing carries a value from %s to the next page: record what its last click shows (explore.py --results) so Hydra can tell which value the next page types, or add a Remember step", pages[0])}
	}
	return []string{fmt.Sprintf("the requirement goes through %s in that order: one case visits them all, and remembers what the first page makes for the next", strings.Join(pages, " then "))}
}

// openTabsByPage: openTabs for each page the steps visit, each with that page's own controls.
func openTabsByPage(steps []string, cr *Crawl, first string) []string {
	var out, seg []string
	page := first
	flush := func() {
		els, _ := pageElements(cr, page)
		out = append(out, openTabs(seg, els)...)
		seg = nil
	}
	for _, st := range steps {
		if m := navigatePath.FindStringSubmatch(st); m != nil {
			flush()
			page = strings.ToLower(m[1])
		}
		seg = append(seg, st)
	}
	flush()
	return out
}

var pageLine = regexp.MustCompile(`(?m)^\s*page:\s*(/\S*)`)

// envPrompt: the variable names the project's .env defines (names only, never values), so a [NAME] the model writes is real.
func envPrompt(envKeys map[string]bool) string {
	if len(envKeys) == 0 {
		return ""
	}
	return "Variables in the app's .env (a typed value is written as [NAME] with one of these exact names): " + strings.Join(sortedKeys(envKeys), ", ") + "\n"
}

// envFor: the .env names a word of which the page or the requirement uses. Offered every name, the model types one
// that means nothing here (ORDER_NUMBER into an SPDH amount).
// shortcut: words must match as written, so an English name (QA_CARD) is dropped on a Spanish page (Tarjeta) unless the
// requirement names it; add per-app synonyms if that bites.
func envFor(keys map[string]bool, text string) map[string]bool {
	words := map[string]bool{}
	for _, w := range tokens(text) {
		words[w] = true
	}
	out := map[string]bool{}
	for k := range keys {
		for _, w := range tokens(strings.ReplaceAll(k, "_", " ")) {
			if len(w) >= 3 && words[w] {
				out[k] = true
				break
			}
		}
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// spineResults: the result texts the spine settled (a recorded change a person picked), which a case may check.
func spineResults(s Spine) string {
	var b strings.Builder
	for _, it := range s.Items {
		if it.Kind == "result" && it.Status != "dropped" {
			b.WriteString(strings.ToLower(it.Name) + "\n")
		}
	}
	return b.String()
}

var selectStep = regexp.MustCompile("^Select (.+?) `([^`]+)`")

// offSpine: the spine's answered options are the only ones a case may pick for that dropdown, and a case whose name
// says one of them must pick that one (a case named for Suburbia that selects LIVR tests the wrong store).
func offSpine(d Draft, s Spine, els []CrawlElement) []string {
	allowed := map[string][]SpineItem{} // dropdown -> its settled options
	for _, it := range s.Items {
		if it.Kind == "option" && (it.Status == "matched" || it.Status == "kept") {
			allowed[it.Of] = append(allowed[it.Of], it)
		}
	}
	var out []string
	for dd, opts := range allowed {
		var picked []string
		for _, st := range d.Steps {
			m := selectStep.FindStringSubmatch(st)
			if m == nil || strings.HasPrefix(m[2], "[") || !selectsFrom(m[1], m[2], dd, els) {
				continue
			}
			picked = append(picked, m[2])
			if !optionIn(opts, m[2]) {
				out = append(out, fmt.Sprintf("%q: the page's spine settles %q as %s, so %q is not one of its options here", st, dd, optionNames(opts), m[2]))
			}
		}
		name := plainKey(d.Name)
		for _, o := range opts {
			said := o.Said
			if said == "" {
				said = o.Name
			}
			if !wordIn(name, plainKey(said)) || optionIn([]SpineItem{o}, picked...) {
				continue
			}
			out = append(out, fmt.Sprintf("the case is named for %q, which the spine settles as option %q of %q, but its steps do not select it", said, o.Name, dd))
		}
	}
	return out
}

// selectsFrom: the step's dropdown is dd, by its name or because dd's options on the page hold the value.
func selectsFrom(target, value, dd string, els []CrawlElement) bool {
	if sameName(target, dd) {
		return true
	}
	if e := findElement(els, dd); e != nil {
		return matchName(e.Options, value) != ""
	}
	return false
}

func optionIn(opts []SpineItem, values ...string) bool {
	for _, o := range opts {
		for _, v := range values {
			if plainKey(o.Name) == plainKey(v) || o.Said != "" && plainKey(o.Said) == plainKey(v) {
				return true
			}
		}
	}
	return false
}

func optionNames(opts []SpineItem) string {
	var n []string
	for _, o := range opts {
		n = append(n, strconv.Quote(o.Name))
	}
	return strings.Join(n, " or ")
}

func wordIn(text, word string) bool {
	return word != "" && regexp.MustCompile(`(^|\W)`+regexp.QuoteMeta(word)+`(\W|$)`).MatchString(text)
}

// LoadDesign reads a saved run ("last" = the newest), so what is created in Jira is exactly what was reviewed.
func (c Config) LoadDesign(dir string) (Design, error) {
	var d Design
	if dir == "last" {
		runs, _ := filepath.Glob(filepath.Join(c.Out, "design", "*", "design.json"))
		if len(runs) == 0 {
			return d, fmt.Errorf("no saved design run yet: run hydra design --from ... first")
		}
		sort.Strings(runs) // folder names are timestamps
		dir = filepath.Dir(runs[len(runs)-1])
	}
	b, err := os.ReadFile(filepath.Join(expand(dir), "design.json"))
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return d, err
	}
	return d, nil
}

// requirementText: a file's text, or a Jira story's description without its markup.
func requirementText(from, story string) (string, string, error) {
	switch {
	case from != "" && story != "":
		return "", "", fmt.Errorf("give --from or --story, not both")
	case from != "":
		b, err := os.ReadFile(expand(from))
		return strings.TrimSpace(string(b)), from, err
	case story != "":
		j, err := JiraFromEnv()
		if err != nil {
			return "", "", err
		}
		is, err := j.Get(story)
		if err != nil {
			return "", "", err
		}
		text := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(strings.NewReplacer("</p>", "\n", "<br>", "\n", "</li>", "\n").Replace(is.HTML), "")
		return strings.TrimSpace(is.Summary + "\n" + html.UnescapeString(text)), story, nil
	}
	return "", "", fmt.Errorf("give the requirement: --from file.txt or --story KEY")
}

func printDesign(d Design) {
	for _, n := range d.Needs {
		switch n.Kind {
		case "value":
			fmt.Printf("NEEDS  [%s] %s: %s\n", n.Name, n.Status, n.Hint)
		case "options":
			fmt.Printf("NEEDS  %s options: %s\n", n.Name, strings.Join(n.Values, ", "))
		default:
			fmt.Printf("NEEDS  table title: %q (%s)\n", n.Name, n.Hint)
		}
	}
	for _, r := range d.Drafts {
		mark := "ok      "
		if !r.OK {
			mark = "rejected"
		}
		fmt.Printf("%-8s %s  %s  (%d steps, %d expected)\n", r.ID, mark, r.Draft.Name, len(r.Draft.Steps), len(r.Draft.Expected))
		for _, p := range r.Problems {
			fmt.Println("           - " + p)
		}
		if r.Issue != "" {
			fmt.Println("           → created " + r.Issue + " (label hydra-draft; add automate to approve)")
		}
	}
	fmt.Printf("\n%d tokens · drafts saved in %s\n", d.Tokens, d.Dir)
}

// ---- Jira: create the approved-for-review drafts ----

// adfInline: text with `values` as code marks, the same thing draftHTML writes as <code>.
func adfInline(s string) []any {
	var out []any
	for i, part := range strings.Split(s, "`") {
		if part == "" {
			continue
		}
		n := map[string]any{"type": "text", "text": part}
		if i%2 == 1 {
			n["marks"] = []any{map[string]any{"type": "code"}}
		}
		out = append(out, n)
	}
	return out
}

func draftADF(d Draft) map[string]any {
	para := func(content ...any) map[string]any { return map[string]any{"type": "paragraph", "content": content} }
	strong := func(s string) map[string]any {
		return map[string]any{"type": "text", "text": s, "marks": []any{map[string]any{"type": "strong"}}}
	}
	items := func(list string, lines []string) map[string]any {
		var li []any
		for _, l := range lines {
			li = append(li, map[string]any{"type": "listItem", "content": []any{para(adfInline(l)...)}})
		}
		return map[string]any{"type": list, "content": li}
	}
	pre := append([]any{strong("Preconditions:"), map[string]any{"type": "text", "text": " "}}, adfInline(d.Precondition)...)
	return map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "bulletList", "content": []any{
		map[string]any{"type": "listItem", "content": []any{para(pre...)}},
		map[string]any{"type": "listItem", "content": []any{para(strong("Steps:")), items("orderedList", d.Steps)}},
		map[string]any{"type": "listItem", "content": []any{para(strong("Expected Result:")), items("bulletList", d.Expected)}},
	}}}}
}

// CreateDraft creates one draft under parent: label hydra-draft only, so no poll picks it up before a person does.
func (j *Jira) CreateDraft(project, parent, issueType string, d Draft) (string, error) {
	fields := map[string]any{"project": map[string]string{"key": project}, "issuetype": map[string]string{"name": issueType},
		"summary": d.Name, "labels": []string{"hydra-draft"}, "description": draftADF(d)}
	if parent != "" {
		fields["parent"] = map[string]string{"key": parent}
	}
	var r struct{ Key string }
	err := j.do("POST", "/rest/api/3/issue", url.Values{}, map[string]any{"fields": fields}, &r)
	return r.Key, err
}

// createDrafts sends the drafts that passed, in order; the report records each key.
func (c Config) createDrafts(d *Design, parent, issueType string) error {
	j, err := JiraFromEnv()
	if err != nil {
		return err
	}
	project := c.JiraProject
	if project == "" {
		project = c.Project
	}
	for i := range d.Drafts {
		if !d.Drafts[i].OK || d.Drafts[i].Issue != "" { // already created from this run: never twice
			continue
		}
		key, err := j.CreateDraft(project, parent, issueType, d.Drafts[i].Draft)
		if err != nil {
			return fmt.Errorf("%s: %w", d.Drafts[i].ID, err)
		}
		d.Drafts[i].Issue = key
	}
	return writeJSON(filepath.Join(d.Dir, "design.json"), d)
}

// fieldName: the field's name without an instruction the model copied in ("Ingresa la cuenta" -> "cuenta").
var instruction = regexp.MustCompile(`(?i)^(ingresa|escribe|escriba|ingrese|enter|type|fill|write)\s+(en\s+|la\s+|el\s+|the\s+|a\s+|the\s+)?`)

func fieldName(t string) string {
	if n := strings.TrimSpace(instruction.ReplaceAllString(t, "")); n != "" {
		return n
	}
	return t
}

// isEnvPointer: ENV:NAME, the name of a variable in the project's .env. The value itself never goes into a draft.
var envPointer = regexp.MustCompile(`^ENV:[A-Z][A-Z0-9_]*$`)

func isEnvPointer(v string) bool { return envPointer.MatchString(v) }

// [name] in a step is a value the test reads: it must be a variable in the app's .env (the value never goes into a draft).
var bracketName = regexp.MustCompile(`\[([A-Za-z][A-Za-z0-9_]*)\]`)

// unsourced: one problem for each [name] in the step that .env does not define.
func unsourced(step string, envKeys map[string]bool) []string {
	var out []string
	for _, m := range bracketName.FindAllStringSubmatch(step, -1) {
		if !envKeys[m[1]] {
			hint := ""
			// only a name that shares a word: VAL1 is not a misspelt ORDER_NUMBER, ORDER_NUM_10 is
			if near := closest(sortedKeys(envKeys), m[1], 1); len(near) > 0 && len(envFor(map[string]bool{near[0]: true}, strings.ReplaceAll(m[1], "_", " "))) > 0 {
				hint = fmt.Sprintf(" (the .env has %s: did you mean [%s]?)", near[0], near[0])
			}
			out = append(out, fmt.Sprintf("%q: [%s] has no source: add %s to the project's .env%s", step, m[1], m[1], hint))
		}
	}
	return out
}

// readEnvKeys: the variable names in a .env file (values are never read here).
func readEnvKeys(path string) map[string]bool {
	keys := map[string]bool{}
	b, err := os.ReadFile(path)
	if err != nil {
		return keys
	}
	for _, line := range strings.Split(string(b), "\n") {
		if k, _, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(k, "#") {
			keys[strings.TrimSpace(k)] = true
		}
	}
	return keys
}

// elementNames: the names of the app's fields, buttons and dropdowns in the crawl (links are navigation, not targets).
func elementNames(cr *Crawl) []string {
	var out []string
	for _, p := range cr.Pages {
		for _, e := range p.Elements {
			if e.Name != "" && e.Role != "link" && e.Role != "menuitem" {
				out = append(out, e.Name)
			}
		}
	}
	return out
}

var quotedName = regexp.MustCompile(`"([^"]+)"`)
var fieldTarget = regexp.MustCompile("^(?:Enter|Select) (.+?) `")
var accents = strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ñ", "n", "Á", "a", "É", "e", "Í", "i", "Ó", "o", "Ú", "u", "Ñ", "n")

func plainKey(s string) string { return strings.ToLower(accents.Replace(strings.TrimSpace(s))) }

// unmatched: each field or button a step names must be on the app's page (a name in the crawl, ignoring case and accents).
func unmatched(step string, names []string) []string {
	var targets []string
	if m := fieldTarget.FindStringSubmatch(step); m != nil {
		targets = append(targets, m[1])
	}
	for _, m := range quotedName.FindAllStringSubmatch(step, -1) {
		targets = append(targets, m[1])
	}
	var out []string
	for _, t := range targets {
		found := false
		for _, n := range names {
			if strings.Contains(plainKey(n), plainKey(t)) {
				found = true
				break
			}
		}
		if !found {
			out = append(out, fmt.Sprintf("%q: %q is not on the page (crawl)", step, t))
		}
	}
	return out
}

// planRules: the first call reasons in plain words; the second call turns the plan into the agreed JSON, and code checks it.
const planRules = `You plan manual test cases for a web app from a requirement. Reason it through in plain words, not JSON.
For each case, in a numbered list: its name; its starting state (only what the requirement or the app's access note says);
each action in order, named with the exact names from the app's page list; each typed value written as [NAME]
(a variable in the app's .env), never the value itself; each dropdown option is written as the option's own name from the page list; and the expected result. Do not invent names, values or pages.
First list the page's workflows, one line each: what a person comes to this page to do, from what the page is for and
the requirement. Then plan the cases: each covers a different workflow, or a different outcome of one; never two cases that
differ only in one value. Every case comes from one sentence of the requirement or of what the page is for: quote that
sentence first, then the case. Write no case for behavior they do not state (no reset, no second item, no error, unless
they say it). Never write an error, message or result they do not state. Never click a text box or dropdown: enter or select it; a combobox is selected, never entered. Fields usually come filled
in: a case enters one only when it is about changing that value, with a value the requirement, what the page is for or
the listed .env names give. When the requirement says a
control is enabled or disabled, the expected result states that change (disabled before, enabled after), never only that the
control exists. If the requirement needs something the page list does not show, write one line starting with "Missing:".
When the requirement goes from one page to another ("create an order and then charge it on ..."), the whole chain is ONE
workflow and ONE case: it visits each page in that order, and the value the first page makes (e.g. the new order's number,
under its column or label in what a real run showed) is remembered as [NAME] and typed on the next page.`

// askPlan: free text, no JSON. The model may reason here; its plan is a hint for askDrafts, which still must pass the checks.
func (c Config) askPlan(requirement, access, vocab, existing string, max int) (string, int, error) {
	body, _ := json.Marshal(map[string]any{"model": c.Model, "temperature": 0, "max_tokens": 6000, "reasoning_effort": "medium",
		"messages": []map[string]string{
			{"role": "system", "content": planRules},
			{"role": "user", "content": fmt.Sprintf("Requirement:\n%s\n\nThe app's access: %s\n\nThe app (from its crawl):\n%s\n%s\nPlan up to %d cases.", requirement, access, vocab, existing, max)}}})
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Post(c.LMURL+"/chat/completions", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", 0, fmt.Errorf("the model is not reachable at %s: %w", c.LMURL, err)
	}
	defer resp.Body.Close()
	var r struct {
		Choices []struct{ Message struct{ Content string } }
		Usage   struct {
			Total int `json:"total_tokens"`
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || len(r.Choices) == 0 {
		return "", 0, fmt.Errorf("the model gave no plan (status %d)", resp.StatusCode)
	}
	plan := strings.TrimSpace(r.Choices[0].Message.Content)
	if plan == "" {
		return "", r.Usage.Total, fmt.Errorf("the model gave an empty plan")
	}
	return plan, r.Usage.Total, nil
}

// planText: the plan as input to the drafting call ("" when there is none).
func planText(plan string) string {
	if plan == "" {
		return ""
	}
	return "The plan written from the requirement (use it, and only what the requirement and the page list support):\n" + plan + "\n\n"
}

// elementRoles: each named element's role, by its plain name (a Click on a text box or dropdown is a mistake).
func elementRoles(cr *Crawl) map[string]string {
	out := map[string]string{}
	for _, p := range cr.Pages {
		for _, e := range p.Elements {
			if e.Name != "" {
				out[plainKey(e.Name)] = e.Role
			}
		}
	}
	return out
}

// fieldClicks: "Click <field>" where the field is a text box or dropdown on the page: it must be entered or selected.
func fieldClicks(step string, roles map[string]string) []string {
	if !strings.HasPrefix(step, "Click ") {
		return nil
	}
	var out []string
	for _, m := range quotedName.FindAllStringSubmatch(step, -1) {
		if r := roles[plainKey(m[1])]; r == "textbox" || r == "combobox" {
			out = append(out, fmt.Sprintf("%q: %q is a %s: enter or select it, do not click it", step, m[1], r))
		}
	}
	return out
}

// plainRules: the comparison arm of design --plain. The model gets only the shape and the page list; the checks still run.
const plainRules = `You write manual test cases for a web app from a requirement. Answer with JSON only.`

// caseKeyPrefix: a case key the model copied into a name ("PQA-3 Enter account") is not part of the name; the save step gives keys.
var caseKeyPrefix = regexp.MustCompile(`^[A-Z][A-Z0-9]*-\d+[:\s]+`)

// errorExpected: an expected error the requirement never mentions is invented, so it is refused.
var errorExpected = regexp.MustCompile(`(?i)\berror\b|alert|toast`)
var errorWords = regexp.MustCompile(`(?i)error|alerta|mensaje|toast|falla|rechaz`)

var pageShows = regexp.MustCompile(`^The page shows "([^"]+)"\.?$`)

// pressedOnly: a case that presses something must check what the press produced. "The page shows X" is refused when the
// steps press X, or when the case presses something and X is neither typed by a step nor named by the requirement.
func pressedOnly(expected string, steps []string, lowRequirement string) []string {
	m := pageShows.FindStringSubmatch(strings.TrimSpace(expected))
	if m == nil {
		return nil
	}
	x := m[1]
	word := regexp.MustCompile(`(?i)(^|\W)` + regexp.QuoteMeta(x) + `(\W|$)`) // "Ver" is not part of "Liverpool"
	pressed, typed := false, false
	for _, st := range steps {
		if strings.HasPrefix(st, "Click") {
			pressed = true
			if strings.Contains(st, `"`+x+`"`) {
				return []string{fmt.Sprintf("%q: the steps already click %q, so this proves nothing: expect what the click produces (a value the steps typed, or a result on the page)", expected, x)}
			}
		}
		if word.MatchString(st) {
			typed = true
		}
	}
	if pressed && !typed && !word.MatchString(lowRequirement) {
		return []string{fmt.Sprintf("%q: the case presses something, but this check names neither a value it typed nor text the requirement names, so it proves nothing about the result", expected)}
	}
	return nil
}

// unrequested: an expected error that the requirement does not describe.
func unrequested(expected, lowRequirement string) []string {
	if errorExpected.MatchString(expected) && !errorWords.MatchString(lowRequirement) {
		return []string{fmt.Sprintf("%q: the requirement does not describe an error, so this expected result is invented", expected)}
	}
	return nil
}

// observedChange is one state change the exploration saw on a page (out/explore/*.json, from explore.py).
type observedChange struct {
	AfterAction string `json:"after_action"`
	Control     string `json:"control"`
	Field       string `json:"field"`
	From        bool   `json:"from"`
	To          bool   `json:"to"`
}

type observedPage []observedChange

// observedStates: every exploration result for this page path, from the project's out/explore folder.
func observedStates(out, path string) observedPage {
	if path == "" {
		return nil
	}
	var all observedPage
	files, _ := filepath.Glob(filepath.Join(out, "explore", "*.json"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var r struct {
			Path       string           `json:"path"`
			Candidates []observedChange `json:"candidates"`
		}
		if json.Unmarshal(b, &r) == nil && strings.EqualFold(r.Path, path) { // pageNamed gives the lowercase path
			all = append(all, r.Candidates...)
		}
	}
	return all
}

// prompt: the observed changes as the only states the drafting may use for expected results.
func (o observedPage) prompt() string {
	if len(o) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("States the app was observed to show on this page (use only these for enabled, disabled or visible expected results):\n")
	for _, c := range o {
		fmt.Fprintf(&b, "- after %s: %q %s %v -> %v\n", c.AfterAction, c.Control, c.Field, c.From, c.To)
	}
	return b.String()
}

var stateBeforeAfter = regexp.MustCompile(`^"(.+?)" is (enabled|disabled) before .+? and (enabled|disabled) after\.?$`)

// unobserved: an expected "X is enabled|disabled before ... and ... after" must match a change the exploration saw.
// When nothing was observed for the page, there is nothing to check against, so nothing is refused.
func (o observedPage) unobserved(expected string) []string {
	m := stateBeforeAfter.FindStringSubmatch(expected)
	if m == nil || len(o) == 0 {
		return nil
	}
	want := m[3] == "enabled"
	for _, c := range o {
		if c.Control == m[1] && c.Field == "enabled" && c.To == want {
			return nil
		}
	}
	return []string{fmt.Sprintf("%q: the exploration never saw %q become %s", expected, m[1], m[3])}
}

// expectationsFor: an observed enable change that this draft's own steps cause becomes a state expectation, written in the
// form the renderer asserts. Code writes these; the model never does.
func (o observedPage) expectationsFor(steps []string, roles map[string]string) []string {
	var out []string
	joined := strings.ToLower(strings.Join(steps, "\n"))
	for _, c := range o {
		if c.Field != "enabled" || c.From == c.To || roles[plainKey(c.Control)] != "button" {
			continue // the renderer checks the state of buttons only
		}
		key := actionKey(c.AfterAction)
		if key == "" || !strings.Contains(joined, strings.ToLower(key)) {
			continue
		}
		out = append(out, fmt.Sprintf(`"%s" is %s before %s and %s after.`, c.Control, stateWord(c.From), c.AfterAction, stateWord(c.To)))
	}
	return out
}

func stateWord(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

// actionKey: the value a step picks ("DESBLOQUEO" from select "..." = DESBLOQUEO), or the button a step clicks ("Agregar").
var clickedName = regexp.MustCompile(`^click "(.+?)"$`)

func actionKey(action string) string {
	if i := strings.LastIndex(action, "="); i >= 0 {
		return strings.TrimSpace(action[i+1:])
	}
	if m := clickedName.FindStringSubmatch(action); m != nil {
		return m[1]
	}
	return ""
}

var navigateName = regexp.MustCompile("^Navigate to `?([^`.]+?)`?\\.$")

// emptyBefore: a state expectation with nothing between "before" and "and" (the between text is required).
var emptyBefore = regexp.MustCompile(`is (enabled|disabled) before\s+(and|after)\b`)

// pagesNamed: the crawled pages whose path the requirement mentions.
func pagesNamed(cr *Crawl, lowRequirement string) []struct {
	URL      string
	Elements []CrawlElement
} {
	var out []struct {
		URL      string
		Elements []CrawlElement
	}
	if cr == nil {
		return nil
	}
	seen := map[string]bool{} // the crawl can list one page twice
	for _, p := range cr.Pages {
		u, _ := url.Parse(p.URL)
		if u != nil && u.Path != "/" && !seen[u.Path] && strings.Contains(lowRequirement, strings.ToLower(u.Path)) {
			seen[u.Path] = true
			out = append(out, p)
		}
	}
	return out
}

func seenOptions(needs []Need, name string) bool {
	for _, n := range needs {
		if n.Kind == "options" && n.Name == name {
			return true
		}
	}
	return false
}
