package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
)

// Where a draft step's element is: the crawl's clean picture of the page and the element's box on it, so the board can
// show the person the control a step names instead of only its name.

var stepNames = regexp.MustCompile("^(?:Click \"(.+?)\"|(?:Enter|Select) (.+?) `|Remember \"(.+?)\" as )")

// stepTarget: the element name a step names ("" for a navigation or an expected result).
func stepTarget(step string) string {
	m := stepNames.FindStringSubmatch(strings.TrimSpace(step))
	if m == nil {
		return ""
	}
	return strings.Join(m[1:], "")
}

type where struct {
	Shot  string `json:"shot"`            // the page's clean picture (under /shots/)
	Rect  *Rect  `json:"rect,omitempty"`  // the element's box on it
	Pic   string `json:"pic,omitempty"`   // the element alone, when it has no box on the page picture
	Name  string `json:"name"`            // the name the crawl recorded
	Under string `json:"under,omitempty"` // what must be opened first for it to show
}

// cleanShots: page URL -> its clean picture, read beside the Crawl (whose page type many tests build by hand).
func (c Config) cleanShots() map[string]string {
	var doc struct{ Pages []struct{ URL, Clean string } }
	b, _ := os.ReadFile(c.crawlPath())
	json.Unmarshal(b, &doc)
	out := map[string]string{}
	for _, p := range doc.Pages {
		out[p.URL] = p.Clean
	}
	return out
}

// whereIs finds the element named on the page (exact name first, then the loose match the spine uses).
func whereIs(cr *Crawl, clean map[string]string, page, name string) (where, bool) {
	for _, p := range cr.Pages {
		if !strings.EqualFold(pagePath(p.URL), page) || clean[p.URL] == "" {
			continue
		}
		e := (*CrawlElement)(nil)
		for i := range p.Elements {
			if plainKey(p.Elements[i].Name) == plainKey(name) {
				e = &p.Elements[i]
				break
			}
		}
		if e == nil {
			e = findElement(p.Elements, name)
		}
		if e == nil {
			return where{}, false
		}
		w := where{Shot: clean[p.URL], Name: e.Name, Pic: e.Pic}
		switch {
		case e.Under != "":
			w.Under = "the " + e.Under + " tab"
		case e.UnderButton != "":
			w.Under = "the " + e.UnderButton + " panel"
		case len(e.ShownWhen) > 0:
			w.Under = "choosing " + strings.Join(e.ShownWhen, " or ")
		}
		if w.Under == "" { // a box from another state of the page would point at the wrong place
			w.Rect = e.Rect
		}
		return w, true
	}
	return where{}, false
}
