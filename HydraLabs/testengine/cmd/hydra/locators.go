package main

// Locator is one name the app shows on a page: a button, tab, text box or dropdown, as its visible name.
type Locator struct {
	Role string `json:"role"`
	Name string `json:"name"`
}

var locatorRole = map[string]bool{"button": true, "tab": true, "textbox": true, "combobox": true}

// pageLocators: the names each crawled page shows, for the draft page to insert into a requirement.
// Text boxes with no word in their name (values the crawl took for labels, like "0002") are left out.
func pageLocators(cr *Crawl) map[string][]Locator {
	out := map[string][]Locator{}
	seen := map[string]bool{}
	for _, p := range cr.Pages {
		page := pagePath(p.URL)
		for _, e := range p.Elements {
			if e.Name == "" || !locatorRole[e.Role] || (e.Role == "textbox" && !labelLike(e.Name)) {
				continue
			}
			key := page + "|" + e.Role + "|" + e.Name
			if seen[key] {
				continue
			}
			seen[key] = true
			out[page] = append(out[page], Locator{Role: e.Role, Name: e.Name})
		}
	}
	return out
}
