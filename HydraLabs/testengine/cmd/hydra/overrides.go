package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Locators a person set on the Data tab. They live beside the crawl, not in it, so a re-crawl keeps them, and they
// are applied whenever the crawl is loaded: the bridge, drafting and the board all use the person's locator.

func (c Config) overridesPath() string {
	if c.Home != "" { // written by a person, committed in the app's repo
		return c.durable("locators", "overrides.json")
	}
	return filepath.Join(c.AppMap, c.App+".overrides.json")
}

func overrideKey(page, role, name string) string { return page + "|" + role + "|" + name }

func (c Config) loadOverrides() map[string]string {
	ov := map[string]string{}
	if b, err := os.ReadFile(c.overridesPath()); err == nil {
		json.Unmarshal(b, &ov)
	}
	return ov
}

// applyOverrides puts the person's locator on each element they changed; it counts as stable (a person chose it).
func applyOverrides(cr *Crawl, ov map[string]string) {
	for i := range cr.Pages {
		page := pagePath(cr.Pages[i].URL)
		for j := range cr.Pages[i].Elements {
			e := &cr.Pages[i].Elements[j]
			if l := ov[overrideKey(page, e.Role, e.Name)]; l != "" {
				e.Locator, e.Stable, e.Strategy = l, true, "person"
			}
		}
	}
}

// setOverride saves (or, with an empty locator, removes) a person's locator for one element. What the bridge had
// learned with the old locator is forgotten, so the next render resolves the element again and gets the new one.
func (c Config) setOverride(page, role, name, locator string) error {
	locator = strings.TrimSpace(locator)
	if strings.ContainsAny(locator, "\r\n") {
		return fmt.Errorf("a locator has to be one line")
	}
	cr, err := c.loadCrawl() // with the overrides so far: old is what the tests use now
	if err != nil || cr == nil {
		return fmt.Errorf("no crawl yet: run hydra crawl first")
	}
	old := ""
	for _, p := range cr.Pages {
		if pagePath(p.URL) != page {
			continue
		}
		for _, e := range p.Elements {
			if e.Role == role && e.Name == name {
				old = e.Locator
			}
		}
	}
	if old == "" {
		return fmt.Errorf("the crawl has no %s %q on %s", role, name, page)
	}
	ov := c.loadOverrides()
	if locator == "" {
		delete(ov, overrideKey(page, role, name))
	} else {
		ov[overrideKey(page, role, name)] = locator
	}
	if err := writeJSON(c.overridesPath(), ov); err != nil {
		return err
	}
	learned := loadConfirmed(c.learnedPath())
	forgot := false
	for k, v := range learned.Locators {
		if v == old {
			delete(learned.Locators, k)
			forgot = true
		}
	}
	if forgot {
		return writeJSON(c.learnedPath(), learned)
	}
	return nil
}
