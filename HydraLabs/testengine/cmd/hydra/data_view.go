package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
)

// The Data tab: each crawled page with every element on it (fields, dropdowns, buttons, tabs), its locator to change,
// and for the fields the .env value a case types into them. Setting the data up here is what makes a page ready to
// draft cases against.

type dataElement struct {
	Role       string   `json:"role"`
	Name       string   `json:"name"`
	Locator    string   `json:"locator"`
	Crawled    string   `json:"crawled"` // the crawl's own locator (the person's, when changed, is in Locator)
	Stable     bool     `json:"stable"`
	Rect       *Rect    `json:"rect,omitempty"`
	Pic        string   `json:"pic,omitempty"`
	Under      string   `json:"under,omitempty"`
	Count      int      `json:"count,omitempty"` // repeated controls (ten "Ver" buttons) are listed once
	EnvName    string   `json:"envName,omitempty"`
	Env        envValue `json:"env"`
	Options    []string `json:"options,omitempty"`
	Incomplete string   `json:"incomplete,omitempty"`
}

type dataPage struct {
	Page     string        `json:"page"`
	Shot     string        `json:"shot,omitempty"`
	Elements []dataElement `json:"elements"`
	Inputs   int           `json:"inputs"`
	Ready    int           `json:"ready"` // inputs with a value in .env
}

var dataRoles = map[string]bool{"textbox": true, "combobox": true, "button": true, "tab": true, "checkbox": true, "radio": true}

// envFieldName: the .env name for a field — an existing name the field's words point to ("SKU 1" -> ORDER_SKU)
// when exactly one does, else one made from the field's name.
func envFieldName(field string, keys map[string]bool) string {
	if m := envFor(keys, field); len(m) == 1 {
		return sortedKeys(m)[0]
	}
	return envName(field)
}

func (c Config) dataPages() ([]dataPage, error) {
	cr, err := c.loadCrawl()
	if err != nil || cr == nil {
		return nil, fmt.Errorf("no crawl yet: run hydra crawl first")
	}
	raw := &Crawl{} // the crawl's own locators, to tell which ones a person changed
	if b, e := c.loadCrawlRaw(); e == nil && b != nil {
		raw = b
	}
	keys := readEnvKeys(filepath.Join(c.Home, ".env"))
	hand := loadHandOptions(c.handOptionsPath())
	shots := c.cleanShots()
	var out []dataPage
	seenPage := map[string]bool{}
	for pi, p := range cr.Pages {
		page := pagePath(p.URL)
		if seenPage[page] {
			continue
		}
		seenPage[page] = true
		dp := dataPage{Page: page, Shot: shots[p.URL]}
		at := map[string]int{}
		var names []string
		for ei, e := range p.Elements {
			if e.Name == "" || !dataRoles[e.Role] || (e.Role == "textbox" && !labelLike(e.Name)) {
				continue
			}
			k := e.Role + "|" + e.Name
			if i, ok := at[k]; ok {
				dp.Elements[i].Count++
				continue
			}
			at[k] = len(dp.Elements)
			d := dataElement{Role: e.Role, Name: e.Name, Locator: e.Locator, Crawled: e.Locator, Stable: e.Stable, Rect: e.Rect, Pic: e.Pic, Count: 1}
			if pi < len(raw.Pages) && ei < len(raw.Pages[pi].Elements) {
				d.Crawled = raw.Pages[pi].Elements[ei].Locator
			}
			switch {
			case e.Under != "":
				d.Under = "the " + e.Under + " tab"
			case e.UnderButton != "":
				d.Under = "the " + e.UnderButton + " panel"
			case len(e.ShownWhen) > 0:
				d.Under = "choosing " + strings.Join(e.ShownWhen, " or ")
			}
			if e.Role == "textbox" || e.Role == "combobox" {
				d.EnvName = envFieldName(e.Name, keys)
				d.Options = e.Options
				if e.Role == "combobox" && len(d.Options) == 0 {
					d.Options = hand[e.Name]
				}
				d.Incomplete = incompleteReason(Input{Name: e.Name, Field: e.Role, Options: d.Options, Labelled: true})
				names = append(names, d.EnvName)
				dp.Inputs++
			}
			dp.Elements = append(dp.Elements, d)
		}
		vals := c.envValues(names)
		for i := range dp.Elements {
			if n := dp.Elements[i].EnvName; n != "" {
				dp.Elements[i].Env = vals[n]
				if vals[n].Set {
					dp.Ready++
				}
			}
		}
		out = append(out, dp)
	}
	return out, nil
}

func (c Config) dataView() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, strings.ReplaceAll(dataPageHTML, "{{APP}}", c.App))
	})
	mux.Handle("/shots/", http.StripPrefix("/shots/", http.FileServer(http.Dir(filepath.Join(c.Out, "crawl", "shots")))))
	mux.HandleFunc("/api/data", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ps, err := c.dataPages()
		if err != nil {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(ps)
	})
	mux.HandleFunc("/api/locator", func(w http.ResponseWriter, r *http.Request) { // a person's locator for one element
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct{ Page, Role, Name, Locator string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		if err := c.setOverride(in.Page, in.Role, in.Name, in.Locator); err != nil {
			reply(409, map[string]string{"error": err.Error()})
			return
		}
		reply(200, map[string]string{"saved": in.Name})
	})
	return mux
}
