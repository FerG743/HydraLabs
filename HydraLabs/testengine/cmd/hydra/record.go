package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// record.go: the recorder. "hydra record" watches the page while a person does one action by hand; "hydra design
// --record FILE" turns what changed into a choice on the page's spine (the result is whichever change the person picks).

type recMutation struct {
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	Name   string `json:"name"`
	El     string `json:"el"`
	Anchor string `json:"anchor"`
}

type recRegion struct {
	Box    []int  `json:"box"`
	Text   string `json:"text"`
	Anchor string `json:"anchor"`
}

type recEvent struct {
	T             float64       `json:"t"`
	FieldsAdded   []string      `json:"fields_added"`
	FieldsRemoved []string      `json:"fields_removed"`
	FieldsChanged []string      `json:"fields_changed"`
	HeadingsAdded []string      `json:"headings_added"`
	AlertsAdded   []string      `json:"alerts_added"`
	TablesAdded   []string      `json:"tables_added"`
	LinesAdded    []string      `json:"lines_added"`
	LinesRemoved  []string      `json:"lines_removed"`
	Mutations     []recMutation `json:"mutations"`
	Regions       []recRegion   `json:"regions"`
}

type recordingFile struct {
	Page   string     `json:"page"`
	Start  recSnap    `json:"start"`
	End    recSnap    `json:"end"`
	Events []recEvent `json:"events"`
}

type recSnap struct {
	Lines []string `json:"lines"`
}

const maxChoices = 40

// runRecorder starts record.py beside the crawler: a headed browser, one action by hand, Enter to stop.
func (c Config) runRecorder(page string) (string, error) {
	dir := filepath.Join(c.Out, "recordings")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	out := filepath.Join(dir, strings.Trim(spineSlug.ReplaceAllString(strings.ToLower(page), "_"), "_")+"-"+time.Now().Format("20060102-150405")+".json")
	script := filepath.Join(filepath.Dir(c.Crawler), "record.py")
	if !fileExists(script) {
		return "", fmt.Errorf("the recorder is missing: %s", script)
	}
	if c.PortalURL == "" {
		return "", fmt.Errorf("the recorder needs the app's base URL: set baseUrl in the profile")
	}
	cmd := exec.Command(c.Python, script, "--base-url", c.PortalURL, "--page", page, "--out", out)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("the recorder stopped: %w", err)
	}
	return out, nil
}

// recordChoices: every change the recording shows, labelled with the heading above it, most specific first. Each
// choice is text the person can pick, so the result name is what the page really shows.
func recordChoices(rec recordingFile) []string {
	var out []string
	seen := map[string]bool{}
	before := map[string]bool{}
	for _, l := range rec.Start.Lines {
		before[l] = true
	}
	add := func(anchor, text string) {
		text = strings.ReplaceAll(strings.TrimSpace(text), "\t", " · ")
		if text == "" || len(out) >= maxChoices || strings.ContainsAny(text, "{}") || len([]rune(text)) > 120 { // a block of page text or a style is not a state
			return
		}
		label := text
		if anchor != "" && anchor != text {
			label = short(anchor+" › "+text, 160)
		}
		if !seen[label] {
			seen[label] = true
			out = append(out, label)
		}
	}
	// what the page shows at the end and did not before comes first: the action's outcome, not the noise on the way
	for _, l := range rec.End.Lines {
		if !before[l] {
			add("", l)
		}
	}
	for _, ev := range rec.Events {
		for _, r := range ev.Regions {
			add(r.Anchor, r.Text)
		}
		for _, m := range ev.Mutations {
			if m.Kind == "text" || m.Kind == "added" {
				add(m.Anchor, m.Text)
			}
		}
		for _, h := range ev.HeadingsAdded {
			add("", h)
		}
		for _, t := range ev.TablesAdded {
			add("", t)
		}
		for _, t := range ev.AlertsAdded {
			add("", t)
		}
		for _, t := range ev.LinesAdded {
			add("", t)
		}
		for _, t := range ev.LinesRemoved {
			add("", "gone: "+t)
		}
		for _, t := range ev.FieldsChanged {
			add("", t)
		}
		for _, t := range ev.FieldsAdded {
			add("", t)
		}
	}
	return out
}

// RecordSpine adds one question to the page's spine: which of the recorded changes is the result. Nothing is asked
// when nothing changed.
func (c Config) RecordSpine(page, path string) (Spine, error) {
	s, err := c.loadSpine(page)
	if err != nil {
		return s, fmt.Errorf("no spine for %s yet: describe the page first", page)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	var rec recordingFile
	if err := json.Unmarshal(raw, &rec); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	said := "recording: " + filepath.Base(path)
	for _, it := range s.Items {
		if it.Said == said {
			return s, fmt.Errorf("this recording is already on the spine as %s", it.ID)
		}
	}
	choices := recordChoices(rec)
	if len(choices) == 0 {
		return s, fmt.Errorf("the recording shows no change on %s: nothing to ask", page)
	}
	s.Items = append(s.Items, SpineItem{Kind: "state", Name: "the result of the recorded action", Said: said, Status: "question",
		Question: "The recording shows these changes after your action. Which one is the result?",
		Options:  append(choices, notNeeded)})
	for i := range s.Items {
		s.Items[i].ID = fmt.Sprintf("S%d", i+1)
	}
	return s, writeJSON(c.spinePath(page), s)
}

func short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
